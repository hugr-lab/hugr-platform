// The load generator of spec 020: virtual users of several principals at once over Flight SQL, each with its own
// token and session (a cookie) or a session per call, running query classes by weight and judging each answer -
// rows within bounds, or the refusal the principal must get. It reports per class the count, the outcomes and the
// latencies (whole and to the first batch) as JSON, and a table on stdout.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/flight"
	"github.com/apache/arrow-go/v18/arrow/flight/flightsql"
	pb "github.com/apache/arrow-go/v18/arrow/flight/gen/flight"
	"github.com/apache/arrow-go/v18/arrow/memory"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
)

// Workload: who runs what. Read from a JSON file the run writes.
type Workload struct {
	Principals []Principal       `json:"principals"`
	Classes    map[string]*Class `json:"classes"`
	// Catalog: the administrator who changes the catalog while the load runs (spec 028); none without it
	Catalog *CatalogCycle `json:"catalog,omitempty"`
	// Churn: further administrators, each with a pace of its own (spec 034)
	Churn []*CatalogCycle `json:"churn,omitempty"`
	// QuietS: the run's first seconds with no change of the catalog - what the changes cost is the difference
	QuietS int `json:"quiet_s,omitempty"`
}

// Principal: a client of the IdP and how many virtual users run as it
type Principal struct {
	Name       string   `json:"name"`
	Client     string   `json:"client"`
	SecretFile string   `json:"secret_file"`
	Users      int      `json:"users"`
	Session    string   `json:"session"` // "cookie" (one session per user) or "call" (a session per call)
	Classes    []string `json:"classes"`
	// Think: the pause between a user's statements
	ThinkMs int `json:"think_ms"`
}

// Class: one kind of statement and what its answer must be
type Class struct {
	SQL    string `json:"sql"`
	Weight int    `json:"weight"`
	// Expect: the answer's bounds, or the refusal's words
	RowsMin       *int64 `json:"rows_min,omitempty"`
	RowsMax       *int64 `json:"rows_max,omitempty"`
	ErrorContains string `json:"error_contains,omitempty"`
	// Expect: the first value of the answer, as text - what the loader computed when it made the data
	Expect string `json:"expect,omitempty"`
	// MayRefuse: an error with these words is an answer too - a group's limit reached by a statement made to reach it
	MayRefuse string `json:"may_refuse,omitempty"`
	// CancelAfterFirst: read the first batch, then cancel the call (a client that stops reading)
	CancelAfterFirst bool `json:"cancel_after_first,omitempty"`
	// RetryContains: an error with these words is tried again, up to Retries times (3 by default) - a writer's
	// transaction conflict, as an ETL job retries it
	RetryContains string `json:"retry_contains,omitempty"`
	Retries       int    `json:"retries,omitempty"`
	// Kind: "sql" (the default: SQL as a statement), "get_tables" (Flight SQL's GetTables with the tables' schemas,
	// as DBeaver lists a catalog) or "ingest" (Flight's DoPut of a stream into a table, spec 020's ETL)
	Kind   string  `json:"kind,omitempty"`
	Ingest *Ingest `json:"ingest,omitempty"`
}

// Ingest: the stream an "ingest" class writes - Rows rows of Columns, each value drawn from its range; Options are
// the door's backend options (acl.mode = merge | remove). The answer is the rows the load affected.
type Ingest struct {
	Table   string            `json:"table"`
	Catalog string            `json:"catalog,omitempty"`
	Schema  string            `json:"schema,omitempty"`
	Rows    int               `json:"rows"`
	Options map[string]string `json:"options,omitempty"`
	Columns []Column          `json:"columns"`
}

// Column of an ingest: Type date (days after 2024-01-01), int32, int64 or float64, its values in [From, To]
type Column struct {
	Name string `json:"name"`
	Type string `json:"type"`
	From int64  `json:"from"`
	To   int64  `json:"to"`
}

// Record: the ingest's rows as one Arrow record
func (in *Ingest) Record(r *rand.Rand) (arrow.RecordBatch, error) {
	fields := make([]arrow.Field, len(in.Columns))
	for i, c := range in.Columns {
		var dt arrow.DataType
		switch c.Type {
		case "date":
			dt = arrow.FixedWidthTypes.Date32
		case "int32":
			dt = arrow.PrimitiveTypes.Int32
		case "int64":
			dt = arrow.PrimitiveTypes.Int64
		case "float64":
			dt = arrow.PrimitiveTypes.Float64
		default:
			return nil, fmt.Errorf("ingest column %s: the type %q is none of date, int32, int64, float64", c.Name, c.Type)
		}
		fields[i] = arrow.Field{Name: c.Name, Type: dt}
	}
	b := array.NewRecordBuilder(memory.DefaultAllocator, arrow.NewSchema(fields, nil))
	defer b.Release()
	draw := func(c Column) int64 { return c.From + r.Int64N(c.To-c.From+1) }
	epoch := int64(time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC).Unix() / 86400)
	for row := 0; row < in.Rows; row++ {
		for i, c := range in.Columns {
			switch c.Type {
			case "date":
				b.Field(i).(*array.Date32Builder).Append(arrow.Date32(epoch + draw(c)))
			case "int32":
				b.Field(i).(*array.Int32Builder).Append(int32(draw(c)))
			case "int64":
				b.Field(i).(*array.Int64Builder).Append(draw(c))
			case "float64":
				b.Field(i).(*array.Float64Builder).Append(float64(draw(c)) + r.Float64())
			}
		}
	}
	return b.NewRecordBatch(), nil
}

// Retry: whether a statement that failed with err is tried again, after tried retries
func (c *Class) Retry(err error, tried int) bool {
	if err == nil || c.RetryContains == "" || !strings.Contains(err.Error(), c.RetryContains) {
		return false
	}
	limit := c.Retries
	if limit <= 0 {
		limit = 3
	}
	return tried < limit
}

// Outcome of one statement
type Outcome string

const (
	OutcomeOK        Outcome = "ok"
	OutcomeRefused   Outcome = "refused_as_expected"
	OutcomeCancelled Outcome = "cancelled"
	OutcomeWrong     Outcome = "wrong"
	OutcomeError     Outcome = "error"
)

// Sample: one statement's measurement
type Sample struct {
	Class     string
	Principal string
	Outcome   Outcome
	Total     time.Duration
	First     time.Duration // to the first batch; 0 when none came
	Rows      int64
	Detail    string // a wrong or failed statement's reason, redacted
	Retries   int    // the tries again before its outcome
	Quiet     bool   // begun while the catalog did not change
	Trace     string // its trace's id, sent with it
}

var param = regexp.MustCompile(`\{rand:(-?\d+):(-?\d+)\}|\{pick:([^}]*)\}|\{object:([a-z]+):(\d+):(\d+)\}`)

// Render the class's SQL: {rand:a:b} an integer in [a, b], {pick:x|y|z} one of the words, {object:t:n:s} one of the big
// catalog's n tables (v its views, f its functions) laid over s schemas (lib/big.sh)
func Render(sql string, r *rand.Rand) string {
	return param.ReplaceAllStringFunc(sql, func(m string) string {
		parts := param.FindStringSubmatch(m)
		if parts[3] != "" {
			words := strings.Split(parts[3], "|")
			return words[r.IntN(len(words))]
		}
		if parts[4] != "" {
			n, _ := strconv.Atoi(parts[5])
			schemas, _ := strconv.Atoi(parts[6])
			i := r.IntN(max(n, 1))
			return fmt.Sprintf("s%03d.%s%05d", i%max(schemas, 1), parts[4], i)
		}
		lo, _ := strconv.Atoi(parts[1])
		hi, _ := strconv.Atoi(parts[2])
		if hi < lo {
			lo, hi = hi, lo
		}
		return strconv.Itoa(lo + r.IntN(hi-lo+1))
	})
}

// Pick a class by weight among the principal's
func Pick(names []string, classes map[string]*Class, r *rand.Rand) string {
	total := 0
	for _, name := range names {
		total += max(classes[name].Weight, 1)
	}
	at := r.IntN(total)
	for _, name := range names {
		at -= max(classes[name].Weight, 1)
		if at < 0 {
			return name
		}
	}
	return names[len(names)-1]
}

// Differs says what is wrong with the first value of an answer, where one is expected
func (c *Class) Differs(got string) string {
	if c.Expect == "" || got == c.Expect {
		return ""
	}
	return fmt.Sprintf("answered %q, expected %q", got, c.Expect)
}

// Judge a statement's answer against its class
func Judge(class *Class, rows int64, err error, cancelled bool) (Outcome, string) {
	if class.ErrorContains != "" {
		if err == nil {
			return OutcomeWrong, fmt.Sprintf("answered %d rows, expected the refusal %q", rows, class.ErrorContains)
		}
		if strings.Contains(err.Error(), class.ErrorContains) {
			return OutcomeRefused, ""
		}
		return OutcomeWrong, "refused otherwise: " + redact(err.Error())
	}
	if cancelled && class.CancelAfterFirst {
		return OutcomeCancelled, ""
	}
	if err != nil && class.MayRefuse != "" && strings.Contains(err.Error(), class.MayRefuse) {
		return OutcomeRefused, ""
	}
	if err != nil {
		return OutcomeError, redact(err.Error())
	}
	if class.RowsMin != nil && rows < *class.RowsMin {
		return OutcomeWrong, fmt.Sprintf("%d rows, fewer than %d", rows, *class.RowsMin)
	}
	if class.RowsMax != nil && rows > *class.RowsMax {
		return OutcomeWrong, fmt.Sprintf("%d rows, more than %d", rows, *class.RowsMax)
	}
	return OutcomeOK, ""
}

var jwt = regexp.MustCompile(`eyJ[A-Za-z0-9._-]*`)

func redact(text string) string {
	text = jwt.ReplaceAllString(text, "<token>")
	if len(text) > 300 {
		text = text[:300]
	}
	return text
}

// Percentile of sorted durations (nearest rank)
func Percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	rank := int(p/100*float64(len(sorted))+0.5) - 1
	rank = min(max(rank, 0), len(sorted)-1)
	return sorted[rank]
}

// ClassReport: what a class did over the run
type ClassReport struct {
	Class    string             `json:"class"`
	Count    int                `json:"count"`
	Outcomes map[Outcome]int    `json:"outcomes"`
	Latency  map[string]float64 `json:"latency_ms"`
	First    map[string]float64 `json:"first_batch_ms"`
	Rows     int64              `json:"rows"`
	Retries  int                `json:"retries"`
	Details  []string           `json:"details,omitempty"`     // up to ten reasons of wrong or failed statements
	Quiet    map[string]float64 `json:"quiet_ms,omitempty"`    // while the catalog did not change ...
	Changing map[string]float64 `json:"changing_ms,omitempty"` // ... and from then on
	Slowest  string             `json:"slowest,omitempty"`     // the slowest statement's trace
}

// Summarize samples per class
func Summarize(samples []Sample) []ClassReport {
	by := map[string][]Sample{}
	for _, s := range samples {
		by[s.Class] = append(by[s.Class], s)
	}
	var reports []ClassReport
	for name, list := range by {
		report := ClassReport{Class: name, Count: len(list), Outcomes: map[Outcome]int{}}
		var totals, firsts, quiet, changing []time.Duration
		var slowest time.Duration
		for _, s := range list {
			report.Outcomes[s.Outcome]++
			report.Rows += s.Rows
			report.Retries += s.Retries
			if s.Outcome == OutcomeOK || s.Outcome == OutcomeCancelled {
				totals = append(totals, s.Total)
				if s.Quiet {
					quiet = append(quiet, s.Total)
				} else {
					changing = append(changing, s.Total)
				}
				if s.Total > slowest {
					slowest, report.Slowest = s.Total, s.Trace
				}
				if s.First > 0 {
					firsts = append(firsts, s.First)
				}
			}
			if s.Detail != "" && len(report.Details) < 10 {
				detail := s.Principal + ": " + s.Detail
				if s.Trace != "" {
					detail += " (trace " + s.Trace + ")"
				}
				report.Details = append(report.Details, detail)
			}
		}
		sort.Slice(totals, func(i, j int) bool { return totals[i] < totals[j] })
		sort.Slice(firsts, func(i, j int) bool { return firsts[i] < firsts[j] })
		report.Latency = quantiles(totals)
		report.First = quantiles(firsts)
		if len(quiet) > 0 {
			report.Quiet, report.Changing = quantiles(sorted(quiet)), quantiles(sorted(changing))
		}
		reports = append(reports, report)
	}
	sort.Slice(reports, func(i, j int) bool { return reports[i].Class < reports[j].Class })
	return reports
}

func quantiles(sorted []time.Duration) map[string]float64 {
	ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
	return map[string]float64{"p50": ms(Percentile(sorted, 50)), "p95": ms(Percentile(sorted, 95)),
		"p99": ms(Percentile(sorted, 99)), "max": ms(Percentile(sorted, 100))}
}

// Report: the whole run
type Report struct {
	Started  time.Time       `json:"started"`
	Seconds  float64         `json:"seconds"`
	Users    int             `json:"users"`
	Classes  []ClassReport   `json:"classes"`
	Catalog  []CatalogReport `json:"catalog,omitempty"`
	Failures int             `json:"failures"` // wrong + unexpected errors, and failed catalog cycles
}

type tokenSource struct {
	url, host, scope, client, secretFile string
	pool                                 *x509.CertPool
	mu                                   sync.Mutex
	token                                string
	until                                time.Time
}

// Token: the principal's access token, asked again a minute before it ends (a token without exp is asked every 4 min)
func (t *tokenSource) Token(ctx context.Context) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.token != "" && time.Now().Before(t.until) {
		return t.token, nil
	}
	secret, err := os.ReadFile(t.secretFile)
	if err != nil {
		return "", err
	}
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {t.client},
		"client_secret": {strings.TrimSpace(string(secret))}}
	if t.scope != "" { // Entra issues a token per resource
		form.Set("scope", t.scope)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.url, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	config := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: t.pool}
	if t.host != "" {
		config.ServerName = t.host
	}
	resp, err := (&http.Client{Transport: &http.Transport{TLSClientConfig: config}}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var answer struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		Error       string `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
		return "", fmt.Errorf("the IdP answered %d, not JSON: %w", resp.StatusCode, err)
	}
	if answer.AccessToken == "" {
		return "", fmt.Errorf("the IdP answered %d %s", resp.StatusCode, answer.Error)
	}
	life := time.Duration(answer.ExpiresIn) * time.Second
	if life <= 2*time.Minute {
		life = 5 * time.Minute
	}
	t.token, t.until = answer.AccessToken, time.Now().Add(life-time.Minute)
	return t.token, nil
}

type user struct {
	principal *Principal
	tokens    *tokenSource
	client    *flightsql.Client
	rand      *rand.Rand
	answer    string // the last statement's first value, for a class that expects one
}

// one statement: Execute, then every endpoint's DoGet to its end (or its first batch, for a cancelling class)
// close the user's session on the node (Flight's CloseSession, routed by its cookie); a per-call user holds none
func (u *user) close(session bool) {
	if !session {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	token, err := u.tokens.Token(ctx)
	if err != nil {
		return
	}
	ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token)
	if _, err := u.client.CloseSession(ctx, &flight.CloseSessionRequest{}); err != nil {
		fmt.Fprintln(os.Stderr, "close session: "+redact(err.Error()))
	}
}

// traceparent is a new trace's header and its id. One in twenty asks to be recorded: a run is hundreds of thousands
func traceparent(r *rand.Rand) (header, id string) {
	id = fmt.Sprintf("%016x%016x", r.Uint64(), r.Uint64()|1)
	flags := "00"
	if r.IntN(20) == 0 {
		flags = "01"
	}
	return fmt.Sprintf("00-%s-%016x-%s", id, r.Uint64()|1, flags), id
}

func (u *user) statement(ctx context.Context, class *Class, sql string, wait time.Duration, trace string) (int64, time.Duration, bool, error) {
	token, err := u.tokens.Token(ctx)
	if err != nil {
		return 0, 0, false, fmt.Errorf("token: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token, "traceparent", trace)
	started := time.Now()
	var info *flight.FlightInfo
	switch class.Kind {
	case "ingest":
		record, err := class.Ingest.Record(u.rand)
		if err != nil {
			return 0, 0, false, err
		}
		defer record.Release()
		reader, err := array.NewRecordReader(record.Schema(), []arrow.RecordBatch{record})
		if err != nil {
			return 0, 0, false, err
		}
		defer reader.Release()
		opts := &flightsql.ExecuteIngestOpts{Table: class.Ingest.Table, Options: class.Ingest.Options,
			TableDefinitionOptions: &pb.CommandStatementIngest_TableDefinitionOptions{
				IfNotExist: pb.CommandStatementIngest_TableDefinitionOptions_TABLE_NOT_EXIST_OPTION_FAIL,
				IfExists:   pb.CommandStatementIngest_TableDefinitionOptions_TABLE_EXISTS_OPTION_APPEND}}
		if class.Ingest.Catalog != "" {
			opts.Catalog = &class.Ingest.Catalog
		}
		if class.Ingest.Schema != "" {
			opts.Schema = &class.Ingest.Schema
		}
		affected, err := u.client.ExecuteIngest(ctx, reader, opts)
		return affected, time.Since(started), false, err
	case "get_tables":
		info, err = u.client.GetTables(ctx, &flightsql.GetTablesOpts{IncludeSchema: true})
	default:
		info, err = u.client.Execute(ctx, sql)
	}
	if err != nil {
		return 0, 0, false, err
	}
	var rows int64
	var first time.Duration
	u.answer = ""
	for _, endpoint := range info.Endpoint {
		reader, err := u.client.DoGet(ctx, endpoint.Ticket)
		if err != nil {
			return rows, first, false, err
		}
		for reader.Next() {
			if first == 0 {
				first = time.Since(started)
			}
			batch := reader.RecordBatch()
			if class.Expect != "" && rows == 0 && batch.NumRows() > 0 && batch.NumCols() > 0 {
				u.answer = batch.Column(0).ValueStr(0)
			}
			rows += batch.NumRows()
			if class.CancelAfterFirst {
				reader.Release()
				cancel()
				return rows, first, true, nil
			}
		}
		err = reader.Err()
		reader.Release()
		if err != nil {
			return rows, first, false, err
		}
	}
	return rows, first, false, nil
}

func main() {
	var (
		workloadFile = flag.String("workload", "", "the workload's JSON")
		node         = flag.String("node", "", "the front's Flight address")
		serverName   = flag.String("server-name", "", "the front's TLS name")
		caFile       = flag.String("ca", "", "the run's CA")
		tokenURL     = flag.String("token-url", "", "the IdP's token endpoint")
		tokenScope   = flag.String("token-scope", "", "the scope asked for with a token (Entra: api://<the nodes' app>/.default)")
		tokenHost    = flag.String("token-host", "", "the IdP's TLS name, when reached by another one")
		duration     = flag.Duration("duration", 2*time.Minute, "how long the load runs")
		wait         = flag.Duration("timeout", 2*time.Minute, "how long one statement may take")
		out          = flag.String("out", "", "the report's JSON file; - prints it after the table, past a line ---")
	)
	flag.Parse()
	if err := runLoad(*workloadFile, *node, *serverName, *caFile, *tokenURL, *tokenHost, *tokenScope, *duration, *wait, *out); err != nil {
		fmt.Fprintln(os.Stderr, redact(err.Error()))
		os.Exit(1)
	}
}

func runLoad(workloadFile, node, serverName, caFile, tokenURL, tokenHost, tokenScope string, duration, wait time.Duration,
	out string) error {
	raw, err := os.ReadFile(workloadFile)
	if err != nil {
		return err
	}
	var workload Workload
	if err := json.Unmarshal(raw, &workload); err != nil {
		return fmt.Errorf("the workload: %w", err)
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return err
	}
	// the system's roots beside the run's CA: Entra's token endpoint
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pem) {
		return errors.New("the CA file holds no certificate")
	}
	creds := credentials.NewTLS(&tls.Config{RootCAs: pool, ServerName: serverName, MinVersion: tls.VersionTLS12})
	ctx, stop := context.WithTimeout(context.Background(), duration)
	defer stop()
	var (
		mu      sync.Mutex
		samples []Sample
		wg      sync.WaitGroup
		users   int
	)
	changes := time.Now().Add(time.Duration(workload.QuietS) * time.Second)
	for i := range workload.Principals {
		p := &workload.Principals[i]
		for _, name := range p.Classes {
			if workload.Classes[name] == nil {
				return fmt.Errorf("principal %s names the class %q, which the workload does not define", p.Name, name)
			}
		}
		tokens := &tokenSource{url: tokenURL, host: tokenHost, scope: tokenScope, client: p.Client, secretFile: p.SecretFile, pool: pool}
		for n := 0; n < p.Users; n++ {
			var middleware []flight.ClientMiddleware
			if p.Session != "call" {
				middleware = append(middleware, flight.NewClientCookieMiddleware())
			}
			client, err := flightsql.NewClient(node, nil, middleware, grpc.WithTransportCredentials(creds))
			if err != nil {
				return err
			}
			u := &user{principal: p, tokens: tokens, client: client,
				rand: rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), uint64(users)))}
			users++
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer client.Close()
				// a client that leaves closes its session: the node counts it gone at once, not at its idle expiry
				defer u.close(p.Session == "cookie")
				for ctx.Err() == nil {
					name := Pick(p.Classes, workload.Classes, u.rand)
					class := workload.Classes[name]
					started := time.Now()
					sql := Render(class.SQL, u.rand)
					// a statement started is judged whole: the run's end stops the next one, never cuts one short
					// (a server enforces the call's deadline before the client's own timer fires)
					trace, id := traceparent(u.rand)
					rows, first, cancelled, err := u.statement(context.Background(), class, sql, wait, trace)
					retries := 0
					for class.Retry(err, retries) {
						retries++
						rows, first, cancelled, err = u.statement(context.Background(), class, sql, wait, trace)
					}
					outcome, detail := Judge(class, rows, err, cancelled)
					if differs := class.Differs(u.answer); outcome == OutcomeOK && differs != "" {
						outcome, detail = OutcomeWrong, differs
					}
					mu.Lock()
					samples = append(samples, Sample{Class: name, Principal: p.Name, Outcome: outcome,
						Total: time.Since(started), First: first, Rows: rows, Detail: detail, Retries: retries,
						Quiet: started.Before(changes), Trace: id})
					mu.Unlock()
					if p.ThinkMs > 0 {
						select {
						case <-ctx.Done():
						case <-time.After(time.Duration(p.ThinkMs) * time.Millisecond):
						}
					}
				}
			}()
		}
	}
	var catalog []CatalogReport
	cycles := workload.Churn
	if workload.Catalog != nil {
		cycles = append([]*CatalogCycle{workload.Catalog}, cycles...)
	}
	for _, cc := range cycles {
		client := func(cookie bool) (*flightsql.Client, error) {
			var middleware []flight.ClientMiddleware
			if cookie {
				middleware = append(middleware, flight.NewClientCookieMiddleware())
			}
			return flightsql.NewClient(node, nil, middleware, grpc.WithTransportCredentials(creds))
		}
		a, err := client(cc.Admin.Session != "call") // per call: the writes meet from several nodes
		if err != nil {
			return err
		}
		r, err := client(false)
		if err != nil {
			return err
		}
		adminUser := &user{principal: &cc.Admin, client: a,
			tokens: &tokenSource{url: tokenURL, host: tokenHost, scope: tokenScope, client: cc.Admin.Client, secretFile: cc.Admin.SecretFile, pool: pool}}
		reader := &user{principal: &cc.Reader, client: r,
			tokens: &tokenSource{url: tokenURL, host: tokenHost, scope: tokenScope, client: cc.Reader.Client, secretFile: cc.Reader.SecretFile, pool: pool}}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer a.Close()
			defer r.Close()
			defer adminUser.close(cc.Admin.Session != "call")
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Until(changes)):
			}
			got := RunCatalog(ctx, cc, adminUser, reader, wait)
			mu.Lock()
			catalog = append(catalog, got)
			mu.Unlock()
		}()
	}
	began := time.Now()
	wg.Wait()
	report := Report{Started: began, Seconds: time.Since(began).Seconds(), Users: users, Classes: Summarize(samples),
		Catalog: catalog}
	for _, c := range report.Classes {
		report.Failures += c.Outcomes[OutcomeWrong] + c.Outcomes[OutcomeError]
	}
	for _, c := range catalog {
		report.Failures += c.Failed
	}
	fmt.Printf("%-22s %7s %5s %5s %6s %5s %9s %9s %9s %9s\n", "class", "count", "ok", "fail", "refusd", "retry",
		"p50 ms", "p95 ms", "p99 ms", "1st p95")
	for _, c := range report.Classes {
		fmt.Printf("%-22s %7d %5d %5d %6d %5d %9.1f %9.1f %9.1f %9.1f\n", c.Class, c.Count,
			c.Outcomes[OutcomeOK]+c.Outcomes[OutcomeCancelled], c.Outcomes[OutcomeWrong]+c.Outcomes[OutcomeError],
			c.Outcomes[OutcomeRefused], c.Retries, c.Latency["p50"], c.Latency["p95"], c.Latency["p99"], c.First["p95"])
		for _, d := range c.Details {
			fmt.Println("    " + d)
		}
	}
	if workload.QuietS > 0 && len(cycles) > 0 {
		fmt.Printf("\nthe changes' price, the first %d s without any:\n%-22s %10s %10s %10s %10s\n", workload.QuietS, "class", "p50 quiet",
			"changing", "p95 quiet", "changing")
		for _, c := range report.Classes {
			if c.Quiet != nil {
				fmt.Printf("%-22s %10.1f %10.1f %10.1f %10.1f\n", c.Class, c.Quiet["p50"], c.Changing["p50"], c.Quiet["p95"], c.Changing["p95"])
			}
		}
	}
	for _, c := range catalog {
		PrintCatalog(c)
	}
	if out != "" {
		data, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return err
		}
		if out == "-" {
			// a Job's log carries it: the table, then the JSON past a line of its own
			fmt.Printf("---\n%s\n", data)
		} else if err := os.WriteFile(out, data, 0o644); err != nil {
			return err
		}
	}
	if report.Failures > 0 {
		return fmt.Errorf("%d statements answered wrong or failed", report.Failures)
	}
	return nil
}

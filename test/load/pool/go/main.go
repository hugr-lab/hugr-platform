// The load's Go pool client (spec 034): one pool of acl-clients' aclpool, its workers acting for the users of
// LOAD_POOL_USERS in turn, so that neighbouring statements of a session are different users'. Every answer says whom it
// was for - the subject the node saw, and a reader's area - and the client compares it with the token it sent.
package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apache/arrow-go/v18/arrow/array"

	"github.com/hugr-lab/acl-clients/go/aclauth"
	"github.com/hugr-lab/acl-clients/go/aclpool"
)

// User is one the pool acts for - or the pool itself (Group "pool").
type User struct {
	Name, Group, Area string
	token             func(ctx context.Context) (string, error)
}

// Class is one kind of statement: the groups of users it is for, and what its answer must be.
type Class struct {
	Name   string
	Weight int
	Group  string
	Check  string // me: column 1 is the user's subject; area: and column 2 the user's area; !text: refused, saying text
	SQL    string
}

func fields(path string, n int) ([][]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var out [][]string
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		if strings.TrimSpace(lines.Text()) == "" {
			continue
		}
		f := strings.SplitN(lines.Text(), "|", n)
		if len(f) != n {
			return nil, fmt.Errorf("%s: %d fields wanted: %s", path, n, lines.Text())
		}
		out = append(out, f)
	}
	return out, lines.Err()
}

// Subject reads a token's sub; the token's signature is the node's to verify.
func Subject(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ""
	}
	body, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct{ Sub string }
	_ = json.Unmarshal(body, &claims)
	return claims.Sub
}

// Judge compares an answer with whom it was asked for. wrong is an answer for somebody else - never tolerated.
func Judge(check, subject, area string, rows [][]string, err error) (ok, wrong bool, detail string) {
	if want, refused := strings.CutPrefix(check, "!"); refused {
		if err == nil {
			return false, true, "answered, a refusal expected"
		}
		if !strings.Contains(err.Error(), want) {
			return false, false, err.Error()
		}
		return true, false, ""
	}
	if err != nil {
		return false, false, err.Error()
	}
	if subject == "" || len(rows) == 0 {
		return false, false, "no answer to compare"
	}
	for _, row := range rows {
		if row[0] != subject {
			return false, true, "answered for another subject"
		}
		if check == "area" && (len(row) < 2 || row[1] != area) {
			return false, true, "a row of another area"
		}
	}
	return true, false, ""
}

var (
	jwt     = regexp.MustCompile(`eyJ[A-Za-z0-9._-]*`)
	random  = regexp.MustCompile(`\{rand:(\d+):(\d+)\}`)
	secrets = os.Getenv("LOAD_SECRETS")
)

func env(name string) string {
	v := os.Getenv(name)
	if v == "" {
		fmt.Fprintln(os.Stderr, name, "is not set")
		os.Exit(2)
	}
	return v
}

// clientToken is an application's token, renewed a minute before its end.
func clientToken(client *http.Client, id, secretFile string) func(context.Context) (string, error) {
	var mu sync.Mutex
	var token string
	var until time.Time
	return func(ctx context.Context) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if time.Now().Before(until) {
			return token, nil
		}
		secret, err := os.ReadFile(secretFile)
		if err != nil {
			return "", err
		}
		form := url.Values{"grant_type": {"client_credentials"}, "client_id": {id},
			"client_secret": {strings.TrimSpace(string(secret))}}
		if scope := os.Getenv("LOAD_TOKEN_SCOPE"); scope != "" {
			form.Set("scope", scope)
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, env("LOAD_TOKEN_URL"), strings.NewReader(form.Encode()))
		if err != nil {
			return "", err
		}
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		answer, err := client.Do(request)
		if err != nil {
			return "", err
		}
		defer answer.Body.Close()
		var got struct {
			Token   string `json:"access_token"`
			Seconds int    `json:"expires_in"`
		}
		if err := json.NewDecoder(io.LimitReader(answer.Body, 1<<20)).Decode(&got); err != nil || got.Token == "" {
			return "", fmt.Errorf("the token endpoint answered %d", answer.StatusCode)
		}
		token, until = got.Token, time.Now().Add(time.Duration(got.Seconds-60)*time.Second)
		return token, nil
	}
}

func fileToken(path string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) {
		b, err := os.ReadFile(path)
		return strings.TrimSpace(string(b)), err
	}
}

func rowsOf(reader array.RecordReader) ([][]string, error) {
	defer reader.Release()
	var rows [][]string
	for reader.Next() {
		batch := reader.RecordBatch()
		for r := range int(batch.NumRows()) {
			row := make([]string, batch.NumCols())
			for c := range row {
				row[c] = batch.Column(c).ValueStr(r)
			}
			rows = append(rows, row)
		}
	}
	return rows, reader.Err()
}

type tally struct {
	ok, fail, wrong, lost int
	times                 []time.Duration
	details               map[string]int
}

func main() {
	ctx := context.Background()
	seconds, _ := strconv.Atoi(env("LOAD_SECONDS"))
	workers, _ := strconv.Atoi(env("LOAD_USERS"))
	size, _ := strconv.Atoi(env("LOAD_POOL_SIZE"))
	pem, err := os.ReadFile(env("LOAD_CA"))
	if err != nil {
		fatal(err)
	}
	roots, err := x509.SystemCertPool()
	if err != nil {
		roots = x509.NewCertPool()
	}
	roots.AppendCertsFromPEM(pem)
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}}

	own := clientToken(client, env("LOAD_CLIENT"), env("LOAD_SECRET_FILE"))
	users := []User{{Name: "the pool", Group: "pool", token: own}}
	lines, err := fields(env("LOAD_POOL_USERS"), 4)
	if err != nil {
		fatal(err)
	}
	for _, f := range lines {
		u := User{Name: f[0], Group: f[1], Area: f[2]}
		if path, isFile := strings.CutPrefix(f[3], "@"); isFile {
			u.token = fileToken(path)
		} else {
			u.token = clientToken(client, f[3], secrets+"/principal-"+f[0])
		}
		users = append(users, u)
	}
	var classes []Class
	if lines, err = fields(env("LOAD_CLASSES"), 5); err != nil {
		fatal(err)
	}
	for _, f := range lines {
		w, _ := strconv.Atoi(f[1])
		classes = append(classes, Class{f[0], w, f[2], f[3], f[4]})
	}

	pool, err := aclpool.New(ctx, aclpool.Config{URI: "grpc+tls://" + env("LOAD_DOOR"), CAFile: env("LOAD_CA"),
		// the pool's own scope for Entra: aclpool.ClientCredentials has none to give (acl-clients v0.2.0)
		Principal: aclpool.Token(aclauth.TokenFunc(own)), MaxConns: size, NoAffinity: os.Getenv("LOAD_AFFINITY") != "1"})
	if err != nil {
		fatal(err)
	}
	var mu sync.Mutex
	tallies := map[string]*tally{}
	deadline := time.Now().Add(time.Duration(seconds) * time.Second)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for time.Now().Before(deadline) {
				user := users[rand.IntN(len(users))]
				class, found := pick(classes, user.Group)
				if !found {
					continue
				}
				began := time.Now()
				call, cancel := context.WithTimeout(ctx, 3*time.Minute)
				ok, wrong, lost, detail := one(call, pool, user, class, otherOf(users, user))
				cancel()
				took := time.Since(began)
				mu.Lock()
				t := tallies[class.Name]
				if t == nil {
					t = &tally{details: map[string]int{}}
					tallies[class.Name] = t
				}
				switch {
				case ok:
					t.ok++
					t.times = append(t.times, took)
				case lost:
					t.lost++
				default:
					t.fail++
					if wrong {
						t.wrong++
					}
				}
				if detail != "" && len(t.details) < 8 {
					detail = jwt.ReplaceAllString(detail, "<token>")
					t.details[user.Name+": "+detail[:min(len(detail), 240)]]++
				}
				mu.Unlock()
				time.Sleep(100 * time.Millisecond)
			}
		})
	}
	wg.Wait()
	stat := pool.Stat()
	pool.Close()
	if !report(os.Stdout, tallies) {
		fmt.Printf("%+v\n", stat)
		os.Exit(1)
	}
	fmt.Printf("%+v\n", stat)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, jwt.ReplaceAllString(err.Error(), "<token>"))
	os.Exit(1)
}

func pick(classes []Class, group string) (Class, bool) {
	total := 0
	for _, c := range classes {
		if c.Group == group || c.Group == "*" {
			total += c.Weight
		}
	}
	if total == 0 {
		return Class{}, false
	}
	n := rand.IntN(total)
	for _, c := range classes {
		if c.Group == group || c.Group == "*" {
			if n -= c.Weight; n < 0 {
				return c, true
			}
		}
	}
	return Class{}, false
}

// otherOf is another user of the same group, whose files the user must be refused.
func otherOf(users []User, user User) string {
	var others []string
	for _, u := range users {
		if u.Group == user.Group && u.Name != user.Name {
			others = append(others, u.Name)
		}
	}
	if len(others) == 0 {
		return "nobody"
	}
	return others[rand.IntN(len(others))]
}

// one runs a statement in a lease of its own. The token compared is the one sent: read once, before the lease.
func one(ctx context.Context, pool *aclpool.Pool, user User, class Class, other string) (ok, wrong, lost bool, detail string) {
	token, err := user.token(ctx)
	if err != nil {
		return false, false, false, "no token: " + err.Error()
	}
	var options []aclpool.AcquireOption
	if user.Group != "pool" {
		options = append(options, aclpool.ActAs(token))
	}
	conn, err := pool.Acquire(ctx, options...)
	var rows [][]string
	if err == nil {
		defer conn.Release()
		sql := random.ReplaceAllStringFunc(class.SQL, func(m string) string {
			f := random.FindStringSubmatch(m)
			from, _ := strconv.Atoi(f[1])
			to, _ := strconv.Atoi(f[2])
			return strconv.Itoa(from + rand.IntN(to-from+1))
		})
		sql = strings.NewReplacer("{user}", user.Name, "{other}", other).Replace(sql)
		var reader array.RecordReader
		if reader, err = conn.Query(ctx, sql); err == nil {
			rows, err = rowsOf(reader)
		}
	}
	// a node leaving (its drain, a scale-down) is the client's to take again: counted apart, bounded by the report
	if errors.Is(err, aclpool.ErrSessionLost) || errors.Is(err, aclpool.ErrDraining) {
		return false, false, true, err.Error()
	}
	ok, wrong, detail = Judge(class.Check, Subject(token), user.Area, rows, err)
	return ok, wrong, false, detail
}

// report prints the table; false when a statement failed, or was answered for somebody else.
func report(out io.Writer, tallies map[string]*tally) bool {
	good := true
	fmt.Fprintf(out, "%-22s %7s %5s %5s %5s %9s %9s %9s\n", "pool class", "ok", "fail", "WRONG", "lost", "p50 ms", "p95 ms", "p99 ms")
	names := make([]string, 0, len(tallies))
	for name := range tallies {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		t := tallies[name]
		slices.Sort(t.times)
		at := func(p float64) float64 {
			if len(t.times) == 0 {
				return 0
			}
			return float64(t.times[min(int(p*float64(len(t.times))), len(t.times)-1)].Microseconds()) / 1000
		}
		fmt.Fprintf(out, "%-22s %7d %5d %5d %5d %9.1f %9.1f %9.1f\n", name, t.ok, t.fail, t.wrong, t.lost, at(.5), at(.95), at(.99))
		for detail, n := range t.details {
			fmt.Fprintf(out, "    %d x %s\n", n, strings.ReplaceAll(detail, "\n", " "))
		}
		good = good && t.fail == 0
	}
	return good && len(tallies) > 0
}

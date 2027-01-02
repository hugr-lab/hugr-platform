// The load test's TDS clients (spec 020): LOAD_USERS virtual users of one principal, each a go-mssqldb connection of
// its own through the front's TDS door with the principal's token, running the classes of LOAD_CLASSES (lines
// name|weight|rows_min|rows_max|sql, -1 for no bound; {rand:a:b} an integer in [a, b]) for LOAD_SECONDS, signing in
// again with a fresh token every four minutes. It prints a table per class - and the sign-ins as one - and exits 1 when
// a statement answered wrong or failed.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	mssql "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"
)

type class struct {
	name           string
	weight, lo, hi int
	sql            string
}

type sample struct {
	name   string
	ms     float64
	detail string // empty: answered as its class expects
}

var random = regexp.MustCompile(`\{rand:(-?\d+):(-?\d+)\}`)
var jwt = regexp.MustCompile(`eyJ[A-Za-z0-9._-]*`)

func must[T any](v T, err error) T {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	return v
}

func token(ctx context.Context, pool *x509.CertPool, secret string) (string, error) {
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {os.Getenv("LOAD_CLIENT")}, "client_secret": {secret}}
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, os.Getenv("LOAD_TOKEN_URL"), strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the token endpoint answered %s", res.Status)
	}
	var answer struct {
		AccessToken string `json:"access_token"`
	}
	err = json.NewDecoder(res.Body).Decode(&answer)
	return answer.AccessToken, err
}

// count reads the whole result, each value too, and counts its rows
func count(ctx context.Context, db *sql.DB, statement string) (int, error) {
	rows, err := db.QueryContext(ctx, statement)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return 0, err
	}
	cells, into := make([]any, len(columns)), make([]any, len(columns))
	for i := range cells {
		into[i] = &cells[i]
	}
	n := 0
	for rows.Next() {
		if err := rows.Scan(into...); err != nil {
			return n, err
		}
		n++
	}
	return n, rows.Err()
}

func main() {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(must(os.ReadFile(os.Getenv("LOAD_CA")))) {
		fmt.Fprintln(os.Stderr, "the CA file holds no certificate")
		os.Exit(2)
	}
	secret := strings.TrimSpace(string(must(os.ReadFile(os.Getenv("LOAD_SECRET_FILE")))))
	host, portText, err := net.SplitHostPort(os.Getenv("LOAD_DOOR"))
	must(host, err)
	port := must(strconv.ParseUint(portText, 10, 16))
	users := must(strconv.Atoi(os.Getenv("LOAD_USERS")))
	seconds := must(strconv.Atoi(os.Getenv("LOAD_SECONDS")))
	var classes []class
	total := 0
	for _, line := range strings.Split(string(must(os.ReadFile(os.Getenv("LOAD_CLASSES")))), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.SplitN(line, "|", 5)
		c := class{f[0], must(strconv.Atoi(f[1])), must(strconv.Atoi(f[2])), must(strconv.Atoi(f[3])), f[4]}
		classes, total = append(classes, c), total+c.weight
	}
	var mu sync.Mutex
	var samples []sample
	add := func(name string, began time.Time, detail string) {
		mu.Lock()
		defer mu.Unlock()
		samples = append(samples, sample{name, float64(time.Since(began).Microseconds()) / 1000, detail})
	}
	said := func(err error) string {
		s := jwt.ReplaceAllString(err.Error(), "<token>")
		return s[:min(len(s), 200)]
	}
	deadline := time.Now().Add(time.Duration(seconds) * time.Second)
	user := func(seed uint64) {
		r := rand.New(rand.NewPCG(seed, 1))
		var db *sql.DB
		var opened time.Time
		closeDB := func() {
			if db != nil {
				db.Close()
				db = nil
			}
		}
		defer closeDB()
		for time.Now().Before(deadline) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			if db == nil || time.Since(opened) > 4*time.Minute {
				closeDB()
				config := msdsn.Config{Host: host, Port: port, Protocols: []string{"tcp"}, AppName: "load",
					Encryption: msdsn.EncryptionRequired, HostInCertificateProvided: true,
					TLSConfig: &tls.Config{RootCAs: pool, ServerName: host, MinVersion: tls.VersionTLS12}}
				bearer, err := token(ctx, pool, secret)
				began := time.Now()
				if err == nil {
					var connector *mssql.Connector
					connector, err = mssql.NewSecurityTokenConnector(config, func(context.Context) (string, error) { return bearer, nil })
					if err == nil {
						db = sql.OpenDB(connector)
						db.SetMaxOpenConns(1)
						err = db.PingContext(ctx)
					}
				}
				if err != nil {
					add("tds_sign_in", began, said(err))
					closeDB()
					cancel()
					time.Sleep(time.Second)
					continue
				}
				add("tds_sign_in", began, "")
				opened = time.Now()
			}
			pick := r.IntN(total)
			c := classes[0]
			for _, c = range classes {
				if pick -= c.weight; pick < 0 {
					break
				}
			}
			statement := random.ReplaceAllStringFunc(c.sql, func(m string) string {
				p := random.FindStringSubmatch(m)
				a, b := must(strconv.Atoi(p[1])), must(strconv.Atoi(p[2]))
				return strconv.Itoa(a + r.IntN(b-a+1))
			})
			began := time.Now()
			n, err := count(ctx, db, statement)
			cancel()
			switch {
			case err != nil:
				add(c.name, began, said(err))
				closeDB()
			case (c.lo >= 0 && n < c.lo) || (c.hi >= 0 && n > c.hi):
				add(c.name, began, fmt.Sprintf("%d rows, outside [%d, %d]", n, c.lo, c.hi))
			default:
				add(c.name, began, "")
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	var wg sync.WaitGroup
	for i := range users {
		wg.Go(func() { user(uint64(i)) })
	}
	wg.Wait()

	byName := map[string][]sample{}
	for _, s := range samples {
		byName[s.name] = append(byName[s.name], s)
	}
	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	sort.Strings(names)
	failures := 0
	fmt.Printf("%-22s %7s %5s %5s %9s %9s %9s\n", "tds class", "count", "ok", "fail", "p50 ms", "p95 ms", "p99 ms")
	for _, name := range names {
		var oks []float64
		var bad []string
		for _, s := range byName[name] {
			if s.detail == "" {
				oks = append(oks, s.ms)
			} else {
				bad = append(bad, s.detail)
			}
		}
		sort.Float64s(oks)
		q := func(p float64) float64 {
			if len(oks) == 0 {
				return 0
			}
			return oks[min(max(int(math.Round(p/100*float64(len(oks))))-1, 0), len(oks)-1)]
		}
		failures += len(bad)
		fmt.Printf("%-22s %7d %5d %5d %9.1f %9.1f %9.1f\n", name, len(byName[name]), len(oks), len(bad), q(50), q(95), q(99))
		for _, d := range bad[:min(len(bad), 5)] {
			fmt.Println("    " + d)
		}
	}
	fmt.Printf("tds users %d\n", users)
	if failures > 0 {
		fmt.Printf("%d tds statements answered wrong or failed\n", failures)
		os.Exit(1)
	}
}

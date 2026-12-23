// The catalog administrator of spec 028: while the load runs, it attaches a source, publishes a virtual catalog over
// it with its grants, waits for a reader to see it, and takes an older one back - through the front, as an
// administrator would in the middle of the day. Each cycle's times say how long a policy write takes to reach the
// nodes that serve the readers.
package main

import (
	"cmp"
	"context"
	"fmt"
	"math/rand/v2"
	"sort"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc/metadata"
)

// CatalogCycle: what the administrator does each cycle. {i} in a statement is the cycle's number; in Revoke, Probe
// and Drop it is the number of the cycle taken back (Keep cycles before).
type CatalogCycle struct {
	Name    string    `json:"name,omitempty"`
	Admin   Principal `json:"admin"`  // its session is kept by a cookie
	Reader  Principal `json:"reader"` // a session per call: the front seats each try anew
	CycleS  int       `json:"cycle_s"`
	CycleMs int       `json:"cycle_ms,omitempty"` // the pace, when a second is too long
	// Immediate: what a cycle published it takes back itself, once the reader saw it (Keep is not used)
	Immediate bool `json:"immediate,omitempty"`
	// StaleS: a statement begun later than this after a revoke must not be answered (0: measured only)
	StaleS int `json:"stale_s,omitempty"`
	// VisibleS bounds a wait for the reader: to see a published catalog, or to be refused a revoked one
	VisibleS int `json:"visible_s"`
	// VisibleTries: the answers in a row that count as "every node has it" (a try lands where the front seats it)
	VisibleTries int `json:"visible_tries"`
	Keep         int `json:"keep"`
	// Cycles: at most this many (0: as many as the load's time holds)
	Cycles  int      `json:"cycles,omitempty"`
	Publish []string `json:"publish"`
	// Check: the reader's statement, its one value Expect once the catalog and its grants reached the node; none: the
	// cycle is written and nobody is asked
	Check  string   `json:"check"`
	Expect string   `json:"expect"`
	Revoke []string `json:"revoke"`
	// Probe: the reader's read of a revoked catalog, refused once the revoke reached the node
	Probe string   `json:"probe"`
	Drop  []string `json:"drop"`
}

// CatalogReport: the cycles over the run
type CatalogReport struct {
	Name       string             `json:"name,omitempty"`
	Cycles     int                `json:"cycles"`
	Failed     int                `json:"failed"`
	Publish    map[string]float64 `json:"publish_ms"`
	Visible    map[string]float64 `json:"visible_ms"`     // the first answer
	VisibleAll map[string]float64 `json:"visible_all_ms"` // VisibleTries answers in a row
	Revoked    map[string]float64 `json:"revoked_ms"`     // VisibleTries refusals in a row
	Stale      map[string]float64 `json:"stale_ms"`       // from a revoke to the last statement begun and still answered
	Tries      map[string]int     `json:"tries"`
	Details    []string           `json:"details,omitempty"`
}

// the outcome of one try of the reader
const (
	tryAnswered = "answered"       // the expected value
	tryNotYet   = "not_yet"        // refused or not found: the node has not got the change yet
	tryWrong    = "wrong"          // another value: the catalog read without its grants' filter or mask
	tryRefused  = "refused"        // a revoked catalog refused
	tryReadable = "still_readable" // a revoked catalog read
)

// Fill: a statement of the cycle with its number; what it picks at random ({rand:}, {object:}) is the same in every
// statement of the cycle
func Fill(sql string, n int) string {
	return Render(strings.ReplaceAll(sql, "{i}", strconv.Itoa(n)), rand.New(rand.NewPCG(uint64(n), 34)))
}

// Await: try until want holds `inRow` times in a row, or until the deadline. It answers the time to the first success
// and to the last of the row (both 0 when the row was never reached), when the last try with another outcome began, and
// counts every try by its outcome.
func Await(try func() string, want string, inRow int, deadline time.Duration, pause time.Duration,
	tries map[string]int) (first, all, stale time.Duration, ok bool) {
	started := time.Now()
	row := 0
	for time.Since(started) < deadline {
		began := time.Since(started)
		outcome := try()
		tries[outcome]++
		if outcome == want {
			if first == 0 {
				first = time.Since(started)
			}
			row++
			if row >= max(inRow, 1) {
				return first, time.Since(started), stale, true
			}
		} else {
			row, stale = 0, began
		}
		time.Sleep(pause)
	}
	return first, 0, stale, false
}

// value: a statement's first value as text (one row, one column expected), or its error
func (u *user) value(ctx context.Context, sql string, wait time.Duration) (string, error) {
	token, err := u.tokens.Token(ctx)
	if err != nil {
		return "", fmt.Errorf("token: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token)
	info, err := u.client.Execute(ctx, sql)
	if err != nil {
		return "", err
	}
	got := ""
	for _, endpoint := range info.Endpoint {
		reader, err := u.client.DoGet(ctx, endpoint.Ticket)
		if err != nil {
			return "", err
		}
		for reader.Next() {
			rec := reader.RecordBatch()
			if got == "" && rec.NumRows() > 0 && rec.NumCols() > 0 {
				got = rec.Column(0).ValueStr(0)
			}
		}
		err = reader.Err()
		reader.Release()
		if err != nil {
			return "", err
		}
	}
	return got, nil
}

// admin: one statement of the administrator; a management statement answers (ok, message) - a false ok fails it
func admin(ctx context.Context, u *user, sql string, wait time.Duration) error {
	got, err := u.value(ctx, sql, wait)
	if err != nil {
		return err
	}
	if got == "false" {
		return fmt.Errorf("answered ok = false")
	}
	return nil
}

// RunCatalog: the administrator's cycles until ctx ends
func RunCatalog(ctx context.Context, cc *CatalogCycle, adminUser, reader *user, wait time.Duration) CatalogReport {
	report := CatalogReport{Name: cc.Name, Tries: map[string]int{}}
	var publish, visible, visibleAll []time.Duration
	var taken retracted
	note := func(format string, args ...any) {
		if len(report.Details) < 20 {
			report.Details = append(report.Details, redact(fmt.Sprintf(format, args...)))
		}
	}
	pause := 300 * time.Millisecond
	deadline := time.Duration(max(cc.VisibleS, 1)) * time.Second
	published := map[int]bool{}
	for n := 1; ctx.Err() == nil && (cc.Cycles == 0 || n <= cc.Cycles); n++ {
		began := time.Now()
		report.Cycles++
		failed := func(format string, args ...any) {
			report.Failed++
			note("cycle %d: "+format, append([]any{n}, args...)...)
		}
		ok := true
		for _, s := range cc.Publish {
			if err := admin(context.Background(), adminUser, Fill(s, n), wait); err != nil {
				failed("%v - in %s", err, short(Fill(s, n)))
				ok = false
				break
			}
		}
		if !ok {
			// what the cycle made before it failed goes at once: the next cycle's names are its own
			for _, s := range cc.Drop {
				if err := admin(context.Background(), adminUser, Fill(s, n), wait); err != nil {
					note("cycle %d, after its failure: %v - in %s", n, err, short(Fill(s, n)))
				}
			}
		}
		if ok {
			published[n] = true
			publish = append(publish, time.Since(began))
		}
		if ok && cc.Check != "" {
			check := Fill(cc.Check, n)
			first, all, _, seen := Await(func() string {
				got, err := reader.value(context.Background(), check, wait)
				switch {
				case err != nil:
					return tryNotYet
				case got == cc.Expect:
					return tryAnswered
				default:
					note("cycle %d: the reader read %q, expected %q", n, got, cc.Expect)
					return tryWrong
				}
			}, tryAnswered, cc.VisibleTries, deadline, pause, report.Tries)
			if first > 0 {
				visible = append(visible, first)
			}
			if seen {
				visibleAll = append(visibleAll, all)
			} else {
				failed("the reader did not see it %d times in a row within %v", cc.VisibleTries, deadline)
			}
		}
		old := n - cc.Keep
		if cc.Immediate {
			old = n
		}
		if (cc.Keep > 0 || cc.Immediate) && published[old] {
			if retract(cc, adminUser, reader, old, wait, deadline, pause, &report, &taken, failed) {
				delete(published, old)
			}
		}
		pace := time.Duration(cc.CycleS)*time.Second + time.Duration(cc.CycleMs)*time.Millisecond
		if rest := pace - time.Since(began); rest > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(rest):
			}
		}
	}
	// what is still published goes too: the next run starts clean (its sources stay - a DETACH is the next run's)
	for n := range published {
		for _, s := range cc.Drop {
			if err := admin(context.Background(), adminUser, Fill(s, n), wait); err != nil {
				note("after the load, cycle %d: %v - in %s", n, err, short(Fill(s, n)))
			}
		}
	}
	report.Publish, report.Visible = quantiles(sorted(publish)), quantiles(sorted(visible))
	report.VisibleAll, report.Revoked = quantiles(sorted(visibleAll)), quantiles(sorted(taken.all))
	report.Stale = quantiles(sorted(taken.stale))
	return report
}

// retracted: per revoke, the time until every node refused, and until the last statement begun and still answered
type retracted struct{ all, stale []time.Duration }

// retract: revoke an older cycle's catalog, wait for the reader's refusal, drop it
func retract(cc *CatalogCycle, adminUser, reader *user, old int, wait, deadline, pause time.Duration,
	report *CatalogReport, taken *retracted, failed func(string, ...any)) bool {
	for _, s := range cc.Revoke {
		if err := admin(context.Background(), adminUser, Fill(s, old), wait); err != nil {
			failed("%v - in %s", err, short(Fill(s, old)))
			return false
		}
	}
	if cc.Probe != "" {
		probe := Fill(cc.Probe, old)
		_, all, stale, refused := Await(func() string {
			if _, err := reader.value(context.Background(), probe, wait); err != nil {
				return tryRefused
			}
			return tryReadable
		}, tryRefused, cc.VisibleTries, deadline, pause, report.Tries)
		if refused {
			taken.all, taken.stale = append(taken.all, all), append(taken.stale, stale)
		} else {
			failed("cycle %d's catalog still read %v after its revoke", old, deadline)
		}
		if limit := time.Duration(cc.StaleS) * time.Second; limit > 0 && stale > limit {
			failed("cycle %d: a statement begun %v after the revoke was still answered", old, stale.Round(time.Millisecond))
		}
	}
	for _, s := range cc.Drop {
		if err := admin(context.Background(), adminUser, Fill(s, old), wait); err != nil {
			failed("%v - in %s", err, short(Fill(s, old)))
			return false
		}
	}
	return true
}

// short: a statement's head, for a failure's note (the error first: a note is cut at 300 characters)
func short(sql string) string {
	if len(sql) > 60 {
		return sql[:60] + "..."
	}
	return sql
}

func sorted(d []time.Duration) []time.Duration {
	sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
	return d
}

// PrintCatalog: the cycles' table, after the classes'
func PrintCatalog(r CatalogReport) {
	fmt.Printf("\ncatalog changes (%s): %d cycles, %d failed\n", cmp.Or(r.Name, "spec 028"), r.Cycles, r.Failed)
	fmt.Printf("%-26s %9s %9s %9s\n", "step", "p50 ms", "p95 ms", "max ms")
	for _, row := range []struct {
		name string
		q    map[string]float64
	}{{"publish (attach..grants)", r.Publish}, {"visible (first answer)", r.Visible},
		{"visible (in a row)", r.VisibleAll}, {"revoked (in a row)", r.Revoked},
		{"last read after a revoke", r.Stale}} {
		fmt.Printf("%-26s %9.1f %9.1f %9.1f\n", row.name, row.q["p50"], row.q["p95"], row.q["max"])
	}
	var names []string
	for k := range r.Tries {
		names = append(names, k)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, k := range names {
		parts = append(parts, fmt.Sprintf("%s %d", k, r.Tries[k]))
	}
	fmt.Println("reader's tries: " + strings.Join(parts, ", "))
	for _, d := range r.Details {
		fmt.Println("    " + d)
	}
}

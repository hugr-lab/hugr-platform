package main

import (
	"errors"
	"math/rand/v2"
	"regexp"
	"testing"
	"time"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
)

func TestRender(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	got := Render("SELECT * FROM t WHERE id = {rand:5:5} AND region = '{pick:eu}'", r)
	if got != "SELECT * FROM t WHERE id = 5 AND region = 'eu'" {
		t.Fatalf("rendered %q", got)
	}
	for i := 0; i < 200; i++ {
		got = Render("{rand:1:3}/{pick:a|b}", r)
		if !regexp.MustCompile(`^[123]/[ab]$`).MatchString(got) {
			t.Fatalf("rendered %q", got)
		}
	}
}

func TestRenderObject(t *testing.T) {
	got := Render("SELECT id FROM big.{object:t:1:20}", rand.New(rand.NewPCG(1, 2)))
	if got != "SELECT id FROM big.s000.t00000" {
		t.Fatalf("rendered %q", got)
	}
}

func TestTraceparent(t *testing.T) {
	header, id := traceparent(rand.New(rand.NewPCG(1, 2)))
	if !regexp.MustCompile("^00-"+id+"-[0-9a-f]{16}-0[01]$").MatchString(header) || len(id) != 32 {
		t.Fatalf("%q, %q", header, id)
	}
}

func TestExpect(t *testing.T) {
	class := &Class{Expect: "6001215:1.5", MayRefuse: "memory"}
	if class.Differs("6001215:1.5") != "" || class.Differs("6001214:1.5") == "" || class.Differs("") == "" {
		t.Fatal("another answer passed, or the right one did not")
	}
	if (&Class{}).Differs("x") != "" {
		t.Fatal("a class that expects nothing")
	}
	if got, _ := Judge(class, 0, errors.New("over the memory limit"), false); got != OutcomeRefused {
		t.Fatalf("a refusal it may get: %v", got)
	}
	if got, _ := Judge(class, 0, errors.New("node lost"), false); got != OutcomeError {
		t.Fatalf("another error: %v", got)
	}
}

func TestPickByWeight(t *testing.T) {
	classes := map[string]*Class{"heavy": {Weight: 9}, "light": {Weight: 1}}
	r := rand.New(rand.NewPCG(3, 4))
	heavy := 0
	for i := 0; i < 10000; i++ {
		if Pick([]string{"heavy", "light"}, classes, r) == "heavy" {
			heavy++
		}
	}
	if heavy < 8500 || heavy > 9500 {
		t.Fatalf("heavy picked %d of 10000", heavy)
	}
}

func TestJudge(t *testing.T) {
	one, three := int64(1), int64(3)
	bounded := &Class{RowsMin: &one, RowsMax: &three}
	refusal := &Class{ErrorContains: "no access"}
	cancelling := &Class{CancelAfterFirst: true}
	cases := []struct {
		class     *Class
		rows      int64
		err       error
		cancelled bool
		want      Outcome
	}{
		{bounded, 2, nil, false, OutcomeOK},
		{bounded, 0, nil, false, OutcomeWrong},
		{bounded, 4, nil, false, OutcomeWrong},
		{bounded, 0, errors.New("boom"), false, OutcomeError},
		{refusal, 0, errors.New("acl: no access to object \"x\""), false, OutcomeRefused},
		{refusal, 5, nil, false, OutcomeWrong},
		{refusal, 0, errors.New("other"), false, OutcomeWrong},
		{cancelling, 1, nil, true, OutcomeCancelled},
	}
	for i, c := range cases {
		if got, _ := Judge(c.class, c.rows, c.err, c.cancelled); got != c.want {
			t.Errorf("case %d: %s, want %s", i, got, c.want)
		}
	}
	// a token in a message never reaches the report
	_, detail := Judge(bounded, 0, errors.New("bad eyJabc.def.ghi"), false)
	if detail != "bad <token>" {
		t.Errorf("detail %q", detail)
	}
}

func TestSummarize(t *testing.T) {
	var samples []Sample
	for i := 1; i <= 100; i++ {
		samples = append(samples, Sample{Class: "q", Outcome: OutcomeOK, Total: time.Duration(i) * time.Millisecond,
			First: time.Duration(i) * time.Millisecond / 2, Rows: 1})
	}
	samples = append(samples, Sample{Class: "q", Outcome: OutcomeError, Detail: "x", Principal: "p"})
	reports := Summarize(samples)
	if len(reports) != 1 || reports[0].Count != 101 || reports[0].Rows != 100 {
		t.Fatalf("reports %+v", reports)
	}
	r := reports[0]
	if r.Latency["p50"] != 50 || r.Latency["p95"] != 95 || r.Latency["p99"] != 99 || r.Latency["max"] != 100 {
		t.Errorf("latency %v", r.Latency)
	}
	if r.Outcomes[OutcomeError] != 1 || len(r.Details) != 1 || r.Details[0] != "p: x" {
		t.Errorf("outcomes %v details %v", r.Outcomes, r.Details)
	}
}

func TestRetry(t *testing.T) {
	conflict := errors.New("rpc error: Transaction conflict - attempting to insert")
	c := &Class{RetryContains: "Transaction conflict"}
	if !c.Retry(conflict, 0) || !c.Retry(conflict, 2) || c.Retry(conflict, 3) {
		t.Fatal("a conflict is tried again three times by default, then judged")
	}
	if c.Retry(errors.New("Binder Error: no such column"), 0) || c.Retry(nil, 0) {
		t.Fatal("another error, or none, is not tried again")
	}
	if (&Class{}).Retry(conflict, 0) {
		t.Fatal("a class without retry_contains never retries")
	}
	if one := (&Class{RetryContains: "conflict", Retries: 1}); !one.Retry(conflict, 0) || one.Retry(conflict, 1) {
		t.Fatal("retries bounds the tries again")
	}
}

func TestIngestRecord(t *testing.T) {
	in := &Ingest{Table: "daily", Rows: 50, Columns: []Column{{Name: "day", Type: "date", From: 0, To: 30},
		{Name: "vendor", Type: "int32", From: 1, To: 2}, {Name: "trips", Type: "int64", From: 1, To: 9},
		{Name: "fares", Type: "float64", From: 10, To: 20}}}
	record, err := in.Record(rand.New(rand.NewPCG(1, 2)))
	if err != nil {
		t.Fatal(err)
	}
	defer record.Release()
	if record.NumRows() != 50 || record.NumCols() != 4 || record.Schema().Field(0).Type.ID() != arrow.DATE32 {
		t.Fatalf("a record of 50 rows and 4 columns, the first a date: %s, %d rows", record.Schema(), record.NumRows())
	}
	vendors := record.Column(1).(*array.Int32)
	for i := 0; i < vendors.Len(); i++ {
		if v := vendors.Value(i); v < 1 || v > 2 {
			t.Fatalf("vendor %d is out of [1, 2]", v)
		}
	}
	if _, err := (&Ingest{Rows: 1, Columns: []Column{{Name: "x", Type: "text"}}}).Record(rand.New(rand.NewPCG(1, 2))); err == nil {
		t.Fatal("an unknown column type is refused")
	}
}

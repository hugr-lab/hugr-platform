package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr/funcr"
	otellog "go.opentelemetry.io/otel/log"
	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	"google.golang.org/protobuf/proto"

	"github.com/hugr-lab/hugr-platform/api/v1alpha1"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// fakeCollector is a fake OTLP/HTTP destination: what it received, with the headers of each request.
type fakeCollector struct {
	server *httptest.Server
	mu     sync.Mutex
	logs   []*collogs.ExportLogsServiceRequest
	auth   []string
	paths  []string
	status int    // the status to answer with (0: 200)
	body   string // the body of a refusal: what an exporter error could quote
}

func newCollector(t *testing.T) *fakeCollector {
	c := &fakeCollector{}
	c.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		defer c.mu.Unlock()
		c.auth = append(c.auth, r.Header.Get("Authorization"))
		c.paths = append(c.paths, r.URL.Path)
		if c.status != 0 && c.status != http.StatusOK {
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(c.body))
			return
		}
		if r.URL.Path == "/otlp/v1/logs" {
			var req collogs.ExportLogsServiceRequest
			if err := proto.Unmarshal(data, &req); err == nil {
				c.logs = append(c.logs, &req)
			}
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(c.server.Close)
	return c
}

func (c *fakeCollector) ca() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.server.Certificate().Raw})
}

func (c *fakeCollector) config() *Config {
	return &Config{Endpoint: c.server.URL + "/otlp", Resource: map[string]string{"service.name": ServiceName,
		"hugr.platform": "hugr"}, CA: c.ca()}
}

// bodies are the records' bodies received, in order.
func (c *fakeCollector) bodies() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, req := range c.logs {
		for _, rl := range req.ResourceLogs {
			for _, sl := range rl.ScopeLogs {
				for _, lr := range sl.LogRecords {
					out = append(out, lr.Body.GetStringValue())
				}
			}
		}
	}
	return out
}

func (c *fakeCollector) received() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var b strings.Builder
	for _, req := range c.logs {
		data, _ := json.Marshal(req)
		b.Write(data)
	}
	return b.String()
}

func (c *fakeCollector) set(status int, body string) {
	c.mu.Lock()
	c.status, c.body = status, body
	c.mu.Unlock()
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("not within 10s: %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func run(t *testing.T, a *Auditor) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		_ = a.Start(ctx)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

// the golden records: severity, body and attributes of an event of each shape
func TestRecordGolden(t *testing.T) {
	events := []Event{
		{Kind: "group.change", Actor: Person, Subject: "https://idp.example|alice", Via: ViaConsole,
			Resource: "HugrNodeGroup/etl", Group: "etl",
			Change: Diff(v1alpha1.HugrNodeGroupSpec{Replicas: 2, Size: "s"}, v1alpha1.HugrNodeGroupSpec{Replicas: 3, Size: "s"})},
		{Kind: "resource.change", Actor: Kubernetes, Subject: "kubernetes-admin", Via: ViaAPI,
			Resource: "HugrPlatform/hugr", Attrs: []Attr{String("hugr.operation", "UPDATE")}},
		{Kind: "autoscale", Actor: Orchestrator, Reason: "below the minimum of 1", Group: "users",
			Attrs: []Attr{Int("hugr.from", 0), Int("hugr.to", 1)}},
		{Kind: "node.refused", Outcome: Refused, ReasonCode: "token", Reason: "the pod is not of the group's Deployment",
			Actor: Node, Subject: "hugr-node-etl-7d9-abc", Via: ViaNodeAPI, Pod: "hugr-node-etl-7d9-abc"},
		{Kind: "upgrade.phase", Outcome: Failed, Reason: "the canary did not roll", Actor: Orchestrator, Group: "etl",
			Attrs: []Attr{String("hugr.phase", "Blocked"), String("hugr.from", "a:1"), String("hugr.to", "a:2")}},
	}
	type golden struct {
		Severity int            `json:"severity"`
		Text     string         `json:"severity_text"`
		Body     string         `json:"body"`
		Attrs    map[string]any `json:"attributes"`
	}
	var got []golden
	for i, e := range events {
		r := e.Record(uint64(i + 1))
		g := golden{Severity: int(r.Severity()), Text: r.SeverityText(), Body: r.Body().AsString(), Attrs: map[string]any{}}
		r.WalkAttributes(func(kv otelKeyValue) bool {
			g.Attrs[kv.Key] = valueOf(kv)
			return true
		})
		got = append(got, g)
	}
	data, _ := json.MarshalIndent(got, "", "  ")
	path := filepath.Join("testdata", "records.golden.json")
	if *update {
		_ = os.MkdirAll("testdata", 0o755)
		if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update)", err)
	}
	if string(want) != string(append(data, '\n')) {
		t.Errorf("the records differ from %s:\n%s", path, data)
	}
}

func TestChangeIsCutAtWholeFields(t *testing.T) {
	var c Change
	for i := 0; i < 50; i++ {
		c = append(c, FieldChange{Field: "spec.f" + strings.Repeat("x", 10) + string(rune('a'+i%26)) + string(rune('a'+i/26)),
			Old: strings.Repeat("o", 40), New: strings.Repeat("n", 40)})
	}
	out := c.JSON(512)
	if len(out) > 512 {
		t.Fatalf("%d bytes past 512", len(out))
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("not JSON: %v: %s", err, out)
	}
	more, ok := m["…"].(string)
	if !ok || !strings.HasSuffix(more, " more") {
		t.Fatalf("no count of the fields left out: %s", out)
	}
	if len(m)-1+atoi(strings.TrimSuffix(more, " more")) != 50 {
		t.Errorf("the fields kept and left out are not 50: %s", out)
	}
	for k, v := range m {
		if k != "…" {
			if pair, ok := v.([]any); !ok || len(pair) != 2 {
				t.Errorf("a field cut inside: %s", k)
			}
		}
	}
	// uncut
	small := Change{{Field: "spec.replicas", Old: 2.0, New: 3.0}}
	if got := small.JSON(512); got != `{"spec.replicas":[2,3]}` {
		t.Errorf("small change: %s", got)
	}
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		n = n*10 + int(c-'0')
	}
	return n
}

func TestDiff(t *testing.T) {
	before := v1alpha1.HugrNodeGroupSpec{Replicas: 2, Size: "s", Doors: v1alpha1.DoorsSpec{Quack: true}}
	after := v1alpha1.HugrNodeGroupSpec{Replicas: 3, Size: "s"}
	got := Diff(before, after)
	if len(got) != 2 || got[0].Field != "doors.quack" || got[1].Field != "replicas" {
		t.Fatalf("diff: %+v", got)
	}
	if created := Diff(nil, after); len(created) == 0 || created[0].Old != nil {
		t.Errorf("a create: %+v", created)
	}
	if deleted := Diff(after, nil); len(deleted) == 0 || deleted[0].New != nil {
		t.Errorf("a delete: %+v", deleted)
	}
	if same := Diff(after, after); len(same) != 0 {
		t.Errorf("no change: %+v", same)
	}
}

func TestNoDestinationCountsNoExporter(t *testing.T) {
	a := New(funcr.New(func(string, string) {}, funcr.Options{}), nil)
	run(t, a)
	a.Emit(context.Background(), Event{Kind: "autoscale"}) // before it is known: it waits, and is dropped then
	if err := a.Configure(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	a.Emit(context.Background(), Event{Kind: "drain"})
	eventually(t, "both are dropped, no exporter", func() bool { return a.Dropped(DropNoExporter) == 2 })
	if st := a.State(); !st.Healthy || st.Dropped != 2 {
		t.Errorf("state: %+v", st)
	}
	if a.Records("autoscale", Done) != 1 {
		t.Error("the record is counted by kind and outcome whatever became of it")
	}
}

func TestFullQueueDropsAndCounts(t *testing.T) {
	c := newCollector(t)
	a := newAuditor(funcr.New(func(string, string) {}, funcr.Options{}), nil, 2)
	if err := a.Configure(context.Background(), c.config()); err != nil {
		t.Fatal(err)
	}
	// the worker does not run: the queue of 2 fills, the rest drop without waiting
	start := time.Now()
	for i := 0; i < 5; i++ {
		a.Emit(context.Background(), Event{Kind: "drain"})
	}
	if time.Since(start) > time.Second {
		t.Fatal("Emit waited")
	}
	if got := a.Dropped(DropQueueFull); got != 3 {
		t.Errorf("queue full: %d dropped, want 3", got)
	}
	run(t, a)
	eventually(t, "the two queued records arrive", func() bool { return len(c.bodies()) == 2 })
}

func TestRecordsArriveWithTheirTrace(t *testing.T) {
	c := newCollector(t)
	a := New(funcr.New(func(string, string) {}, funcr.Options{}), nil)
	run(t, a)
	if err := a.Configure(context.Background(), c.config()); err != nil {
		t.Fatal(err)
	}
	ctx := StartTrace(context.Background())
	a.Emit(ctx, Event{Kind: "group.create", Actor: Person, Subject: "iss|alice", Via: ViaConsole})
	eventually(t, "the record arrives", func() bool { return len(c.bodies()) == 1 })
	if got := c.bodies()[0]; got != "group.create done" {
		t.Errorf("body %q", got)
	}
	c.mu.Lock()
	lr := c.logs[0].ResourceLogs[0].ScopeLogs[0].LogRecords[0]
	res := c.logs[0].ResourceLogs[0].Resource.Attributes
	c.mu.Unlock()
	tp := Traceparent(ctx)
	if len(lr.TraceId) != 16 || !strings.Contains(tp, hexOf(lr.TraceId)) {
		t.Errorf("the record's trace %x is not the action's %s", lr.TraceId, tp)
	}
	if attr(res, "service.name") != ServiceName || attr(res, "hugr.platform") != "hugr" {
		t.Errorf("resource: %v", res)
	}
	if attr(lr.Attributes, "hugr.subject") != "iss|alice" || attr(lr.Attributes, "hugr.via") != ViaConsole {
		t.Errorf("attributes: %v", lr.Attributes)
	}
}

func hexOf(b []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, 0, 2*len(b))
	for _, x := range b {
		out = append(out, digits[x>>4], digits[x&15])
	}
	return string(out)
}

func attr(kvs []*commonpb.KeyValue, key string) string {
	for _, kv := range kvs {
		if kv.Key == key {
			return kv.Value.GetStringValue()
		}
	}
	return ""
}

func TestAChangedDestinationReplacesTheExporter(t *testing.T) {
	first, second := newCollector(t), newCollector(t)
	a := New(funcr.New(func(string, string) {}, funcr.Options{}), nil)
	run(t, a)
	if err := a.Configure(context.Background(), first.config()); err != nil {
		t.Fatal(err)
	}
	a.Emit(context.Background(), Event{Kind: "drain"})
	eventually(t, "the first destination has it", func() bool { return len(first.bodies()) == 1 })
	// the same destination again changes nothing
	if err := a.Configure(context.Background(), first.config()); err != nil {
		t.Fatal(err)
	}
	if err := a.Configure(context.Background(), second.config()); err != nil {
		t.Fatal(err)
	}
	a.Emit(context.Background(), Event{Kind: "autoscale"})
	eventually(t, "the second destination has the next", func() bool { return len(second.bodies()) == 1 })
	if len(first.bodies()) != 1 {
		t.Error("the replaced destination got a record after the change")
	}
	// none: inert again
	if err := a.Configure(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	a.Emit(context.Background(), Event{Kind: "drain"})
	if a.Dropped(DropNoExporter) != 1 {
		t.Error("with no destination a record is dropped, no exporter")
	}
}

// the destination's credential - a tresor secret's value - appears in no record, log line, state or exporter error,
// and the credential is read again after a 401
func TestNoSecretAnywhere(t *testing.T) {
	const secret = "s3cr3t-bearer-0f9a8b7c6d5e"
	c := newCollector(t)
	reads := 0
	var mu sync.Mutex
	cred := func(_ context.Context, name string) (map[string]string, error) {
		mu.Lock()
		defer mu.Unlock()
		if name != "otel-destination" {
			t.Errorf("credential %q read", name)
		}
		reads++
		return map[string]string{"Authorization": "Bearer " + secret}, nil
	}
	var logs bytes.Buffer
	var logMu sync.Mutex
	logger := funcr.New(func(prefix, args string) {
		logMu.Lock()
		logs.WriteString(prefix + " " + args + "\n")
		logMu.Unlock()
	}, funcr.Options{Verbosity: 9})
	a := New(logger, cred)
	run(t, a)
	cfg := c.config()
	cfg.Auth = "otel-destination"
	if err := a.Configure(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	a.Emit(context.Background(), Event{Kind: "group.change", Actor: Person, Subject: "iss|alice"})
	eventually(t, "the record arrives", func() bool { return len(c.bodies()) == 1 })
	c.mu.Lock()
	sent := c.auth[0]
	c.mu.Unlock()
	if sent != "Bearer "+secret {
		t.Fatal("the destination did not get the credential")
	}
	// the destination refuses, echoing what it was sent: the error must not carry it on
	c.set(http.StatusUnauthorized, "refused "+sent)
	a.Emit(context.Background(), Event{Kind: "drain"})
	eventually(t, "the 401 is seen and the credential read again", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return reads >= 2
	})
	c.set(http.StatusInternalServerError, "broken "+sent+" at "+c.server.URL+"?token="+secret)
	a.Emit(context.Background(), Event{Kind: "drain"})
	eventually(t, "the failure is in the state", func() bool {
		return strings.Contains(a.State().LastError, "500")
	})
	st := a.State()
	if st.Healthy || a.Dropped(DropExportFailed) < 1 {
		t.Errorf("state after failures: %+v, export failed %d", st, a.Dropped(DropExportFailed))
	}
	logMu.Lock()
	logged := logs.String()
	logMu.Unlock()
	for where, text := range map[string]string{"the log": logged, "the state": st.LastError,
		"the records": c.received()} {
		if strings.Contains(text, secret) {
			t.Errorf("the secret is in %s: %s", where, text)
		}
		if strings.Contains(text, "?token=") {
			t.Errorf("a URL query is in %s", where)
		}
	}
}

func TestConfigOf(t *testing.T) {
	p := &v1alpha1.HugrPlatform{}
	p.Name, p.Namespace = "hugr", "hugr"
	if ConfigOf(p, "op-0", nil) != nil {
		t.Fatal("no telemetry: no destination")
	}
	p.Spec.Telemetry = &v1alpha1.TelemetrySpec{Endpoint: "https://otel:4318", Auth: "otel",
		ResourceAttributes: map[string]string{"deployment.environment": "prod", "service.name": "mine"}}
	cfg := ConfigOf(p, "op-0", []byte("ca"))
	if cfg.Resource["service.name"] != ServiceName || cfg.Resource["deployment.environment"] != "prod" ||
		cfg.Resource["service.instance.id"] != "op-0" || cfg.Resource["k8s.namespace.name"] != "hugr" ||
		cfg.Resource["hugr.platform"] != "hugr" {
		t.Errorf("resource: %v", cfg.Resource)
	}
	other := ConfigOf(p, "op-0", []byte("another ca"))
	if cfg.key() == other.key() {
		t.Error("a new CA bundle is another destination")
	}
}

func TestSanitize(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"failed to send logs to https://otel:4318/v1/logs?k=v: 503 Service Unavailable (body: x)",
			"the destination answered 503"},
		{"dial tcp 10.0.0.1:4318: connect: connection refused", "the destination is unreachable"},
		{"dial tcp: lookup otel: x509 is only a word here", "the destination is unreachable"},
		{"context deadline exceeded", "the export timed out"},
		{`the destination's credential: the secret "otel" is not granted to role:hugr-orchestrator in tresor`,
			`the destination's credential: the secret "otel" is not granted to role:hugr-orchestrator in tresor`},
	} {
		if got := Sanitize(errString(tc.in)); got != tc.want {
			t.Errorf("Sanitize(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

type errString string

func (e errString) Error() string { return string(e) }

// the leader alone reconciles and writes status.telemetry; every replica sends what it serves
func TestWhoRunsWhere(t *testing.T) {
	if (&Auditor{}).NeedLeaderElection() || (&Watcher{}).NeedLeaderElection() {
		t.Error("every replica numbers and sends its own records")
	}
	if !(&StatusWriter{}).NeedLeaderElection() {
		t.Error("status.telemetry has one writer, the leader")
	}
}

type otelKeyValue = otellog.KeyValue

func valueOf(kv otellog.KeyValue) any {
	switch kv.Value.Kind() {
	case otellog.KindInt64:
		return kv.Value.AsInt64()
	case otellog.KindBool:
		return kv.Value.AsBool()
	default:
		return kv.Value.AsString()
	}
}

// a batch that goes through a sink shut down by a new destination is kept for the next one, never passed for sent
func TestABatchThroughAReplacedSinkIsKept(t *testing.T) {
	c := newCollector(t)
	a := newAuditor(funcr.New(func(string, string) {}, funcr.Options{}), nil, 8)
	if err := a.Configure(context.Background(), c.config()); err != nil {
		t.Fatal(err)
	}
	a.mu.RLock()
	s := a.sink
	a.mu.RUnlock()
	s.shutdown(context.Background())
	if a.export(context.Background(), []queued{{event: Event{Kind: "drain"}, seq: 1, at: time.Now()}}) {
		t.Error("the batch passes for done with")
	}
	if !a.State().Healthy {
		t.Error("a replaced exporter is no unhealthy destination")
	}
}

// the counters go to the same destination, at <endpoint>/v1/metrics, with the metrics added to the auditor
func TestMetricsAreExported(t *testing.T) {
	c := newCollector(t)
	a := New(funcr.New(func(string, string) {}, funcr.Options{}), nil)
	read := make(chan struct{}, 1)
	a.Observe(Gauge{Name: "hugr.groups", Read: func(context.Context) []Point {
		select {
		case read <- struct{}{}:
		default:
		}
		return []Point{{Value: 2}}
	}})
	run(t, a)
	cfg := c.config()
	cfg.MetricInterval = 100 * time.Millisecond
	if err := a.Configure(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a metrics export", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, p := range c.paths {
			if p == "/otlp/v1/metrics" {
				return true
			}
		}
		return false
	})
	select {
	case <-read:
	default:
		t.Error("an observed metric was not read for the export")
	}
}

package audit

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	otellog "go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/metric"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
)

// The protocols of spec.telemetry.
const (
	ProtocolHTTP = "http/protobuf"
	ProtocolGRPC = "grpc"
)

// Config is a destination: spec.telemetry, the platform it serves and the CA bundle its TLS trusts.
type Config struct {
	Endpoint string
	Protocol string
	// Auth is the tresor secret of the credential ("" none)
	Auth string
	// Resource is every record's resource: service.name and the rest, spec.telemetry.resourceAttributes last
	Resource map[string]string
	// CA is the platform's CA bundle (PEM); nil: the system's roots
	CA []byte
	// MetricInterval is how often the metrics are exported (0: 30 s)
	MetricInterval time.Duration
	// Traces exports spans too (spec 035): those whose caller sampled the trace, none of the process's own choice
	Traces bool
}

// key says whether two configs are the same destination.
func (c *Config) key() string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00%t\x00", c.Endpoint, c.protocol(), c.Auth, c.MetricInterval, c.Traces)
	keys := make([]string, 0, len(c.Resource))
	for k := range c.Resource {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(h, "%s=%s\x00", k, c.Resource[k])
	}
	h.Write(c.CA)
	return hex.EncodeToString(h.Sum(nil))
}

func (c *Config) protocol() string {
	if c.Protocol == "" {
		return ProtocolHTTP
	}
	return c.Protocol
}

// errUnauthorized: the destination refused the credential (401, or gRPC's Unauthenticated) - read it again.
var errUnauthorized = errors.New("the destination refused the credential")

// errReplaced: the sink was shut down while a batch went through it (a new destination): the batch goes to the next
// one, and the destination is not unhealthy for it.
var errReplaced = errors.New("the exporter was replaced during the export")

// sink is one destination set up: a log exporter fed by the auditor's worker alone, and a meter provider.
type sink struct {
	logs      *sdklog.LoggerProvider
	logger    otellog.Logger
	collector *collector
	meters    *sdkmetric.MeterProvider
	traces    *sdktrace.TracerProvider // nil: none
}

// outcome is told how each metric or span export ended.
type outcome func(what string, err error)

type metricExports struct {
	sdkmetric.Exporter
	tell outcome
}

func (m metricExports) Export(ctx context.Context, rm *metricdata.ResourceMetrics) error {
	err := m.Exporter.Export(ctx, rm)
	m.tell(metricsSignal, err)
	return err
}

type spanExports struct {
	sdktrace.SpanExporter
	tell outcome
}

func (s spanExports) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	err := s.SpanExporter.ExportSpans(ctx, spans)
	s.tell(spansSignal, err)
	return err
}

func newSink(ctx context.Context, cfg *Config, cred Credentials, gauges []Gauge, producers []sdkmetric.Producer,
	tell outcome) (*sink, error) {
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("the telemetry endpoint is not an https URL without userinfo, query or fragment")
	}
	headers := map[string]string{}
	if cfg.Auth != "" {
		if cred == nil {
			return nil, errors.New("the destination's credential: the operator has no tresor client")
		}
		headers, err = cred(ctx, cfg.Auth)
		if err != nil {
			return nil, fmt.Errorf("the destination's credential: %w", err)
		}
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if len(cfg.CA) > 0 {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(cfg.CA) {
			return nil, errors.New("the platform's CA bundle holds no certificate")
		}
		tlsConfig.RootCAs = pool
	}
	base := strings.TrimRight(u.Path, "/")
	var logExporter sdklog.Exporter
	var metricExporter sdkmetric.Exporter
	var spanExporter sdktrace.SpanExporter
	switch cfg.protocol() {
	case ProtocolHTTP:
		retry := otlploghttp.RetryConfig{Enabled: true, InitialInterval: time.Second, MaxInterval: 5 * time.Second,
			MaxElapsedTime: 15 * time.Second}
		logExporter, err = otlploghttp.New(ctx, otlploghttp.WithEndpoint(u.Host), otlploghttp.WithURLPath(base+"/v1/logs"),
			otlploghttp.WithTLSClientConfig(tlsConfig), otlploghttp.WithHeaders(headers),
			otlploghttp.WithTimeout(10*time.Second), otlploghttp.WithRetry(retry))
		if err == nil {
			metricExporter, err = otlpmetrichttp.New(ctx, otlpmetrichttp.WithEndpoint(u.Host),
				otlpmetrichttp.WithURLPath(base+"/v1/metrics"), otlpmetrichttp.WithTLSClientConfig(tlsConfig),
				otlpmetrichttp.WithHeaders(headers), otlpmetrichttp.WithTimeout(10*time.Second),
				otlpmetrichttp.WithRetry(otlpmetrichttp.RetryConfig(retry)))
		}
		if err == nil && cfg.Traces {
			spanExporter, err = otlptracehttp.New(ctx, otlptracehttp.WithEndpoint(u.Host),
				otlptracehttp.WithURLPath(base+"/v1/traces"), otlptracehttp.WithTLSClientConfig(tlsConfig),
				otlptracehttp.WithHeaders(headers), otlptracehttp.WithTimeout(10*time.Second),
				otlptracehttp.WithRetry(otlptracehttp.RetryConfig(retry)))
		}
	case ProtocolGRPC:
		creds := credentials.NewTLS(tlsConfig)
		logExporter, err = otlploggrpc.New(ctx, otlploggrpc.WithEndpoint(u.Host), otlploggrpc.WithTLSCredentials(creds),
			otlploggrpc.WithHeaders(headers), otlploggrpc.WithTimeout(10*time.Second),
			otlploggrpc.WithRetry(otlploggrpc.RetryConfig{Enabled: true, InitialInterval: time.Second,
				MaxInterval: 5 * time.Second, MaxElapsedTime: 15 * time.Second}))
		if err == nil {
			metricExporter, err = otlpmetricgrpc.New(ctx, otlpmetricgrpc.WithEndpoint(u.Host),
				otlpmetricgrpc.WithTLSCredentials(creds), otlpmetricgrpc.WithHeaders(headers),
				otlpmetricgrpc.WithTimeout(10*time.Second))
		}
		if err == nil && cfg.Traces {
			spanExporter, err = otlptracegrpc.New(ctx, otlptracegrpc.WithEndpoint(u.Host),
				otlptracegrpc.WithTLSCredentials(creds), otlptracegrpc.WithHeaders(headers),
				otlptracegrpc.WithTimeout(10*time.Second))
		}
	default:
		return nil, fmt.Errorf("the telemetry protocol %q is not http/protobuf or grpc", cfg.Protocol)
	}
	if err != nil {
		if logExporter != nil {
			_ = logExporter.Shutdown(ctx)
		}
		if metricExporter != nil {
			_ = metricExporter.Shutdown(ctx)
		}
		return nil, fmt.Errorf("the exporter: %w", err)
	}
	attrs := make([]attribute.KeyValue, 0, len(cfg.Resource))
	for k, v := range cfg.Resource {
		attrs = append(attrs, attribute.String(k, v))
	}
	res := resource.NewSchemaless(attrs...)
	c := &collector{exporter: logExporter}
	logs := sdklog.NewLoggerProvider(sdklog.WithResource(res), sdklog.WithProcessor(c))
	interval := cfg.MetricInterval
	if interval <= 0 {
		interval = 30 * time.Second
	}
	reader := []sdkmetric.PeriodicReaderOption{sdkmetric.WithInterval(interval)}
	for _, p := range producers {
		reader = append(reader, sdkmetric.WithProducer(p))
	}
	meters := sdkmetric.NewMeterProvider(sdkmetric.WithResource(res),
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metricExports{metricExporter, tell}, reader...)))
	var traces *sdktrace.TracerProvider
	if spanExporter != nil {
		traces = sdktrace.NewTracerProvider(sdktrace.WithResource(res),
			sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.NeverSample())),
			sdktrace.WithBatcher(spanExports{spanExporter, tell})) // a full queue drops the span, never waits
	}
	if err := register(meters.Meter("github.com/hugr-lab/hugr-platform/audit"), gauges); err != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = logs.Shutdown(ctx)
		_ = meters.Shutdown(ctx)
		if traces != nil {
			_ = traces.Shutdown(ctx)
		}
		return nil, fmt.Errorf("the metrics: %w", err)
	}
	return &sink{logs: logs, logger: logs.Logger("github.com/hugr-lab/hugr-platform/audit"), collector: c,
		meters: meters, traces: traces}, nil
}

func register(meter metric.Meter, gauges []Gauge) error {
	for _, g := range gauges {
		g := g
		observe := func(ctx context.Context, o metric.Int64Observer) error {
			for _, p := range g.Read(ctx) {
				o.Observe(p.Value, metric.WithAttributes(attributes(p.Attrs)...))
			}
			return nil
		}
		var err error
		if g.Counter {
			_, err = meter.Int64ObservableCounter(g.Name, metric.WithDescription(g.Description), metric.WithUnit(g.Unit),
				metric.WithInt64Callback(observe))
		} else {
			_, err = meter.Int64ObservableGauge(g.Name, metric.WithDescription(g.Description), metric.WithUnit(g.Unit),
				metric.WithInt64Callback(observe))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func attributes(m map[string]string) []attribute.KeyValue {
	out := make([]attribute.KeyValue, 0, len(m))
	for k, v := range m {
		out = append(out, attribute.String(k, v))
	}
	return out
}

// export sends one batch: the records are emitted into the collector, which hands them to the exporter at once.
func (s *sink) export(ctx context.Context, batch []queued) error {
	for _, q := range batch {
		r := q.event.Record(q.seq)
		r.SetTimestamp(q.at)
		r.SetObservedTimestamp(q.at)
		ectx := context.Background()
		if q.span.IsValid() {
			ectx = trace.ContextWithSpanContext(ectx, q.span)
		}
		s.logger.Emit(ectx, r)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	taken, err := s.collector.flush(ctx)
	if err == nil && taken < len(batch) {
		// a provider shut down takes no record: nothing is sent, and nothing may pass for sent
		return errReplaced
	}
	return err
}

func (s *sink) shutdown(ctx context.Context) {
	if s.traces != nil {
		_ = s.traces.Shutdown(ctx)
	}
	_ = s.meters.Shutdown(ctx)
	_ = s.logs.Shutdown(ctx)
}

// collector is the log provider's processor: it keeps what the worker emits and exports it as one batch. The worker
// is its only writer.
type collector struct {
	exporter sdklog.Exporter
	mu       sync.Mutex
	records  []sdklog.Record
	// exportMu is held through an export, and by Shutdown: an exporter shut down answers nil and sends nothing, so a
	// batch is never handed to one - it is errReplaced
	exportMu sync.Mutex
	stopped  bool
}

func (c *collector) Enabled(context.Context, sdklog.EnabledParameters) bool { return true }

func (c *collector) OnEmit(_ context.Context, r *sdklog.Record) error {
	c.mu.Lock()
	c.records = append(c.records, r.Clone())
	c.mu.Unlock()
	return nil
}

// flush exports what was emitted since the last flush, and says how many records that was.
func (c *collector) flush(ctx context.Context) (int, error) {
	c.mu.Lock()
	records := c.records
	c.records = nil
	c.mu.Unlock()
	if len(records) == 0 {
		return 0, nil
	}
	c.exportMu.Lock()
	defer c.exportMu.Unlock()
	if c.stopped {
		return len(records), errReplaced
	}
	err := c.exporter.Export(ctx, records)
	if err != nil && unauthorized(err) {
		return len(records), fmt.Errorf("%w: %w", errUnauthorized, err)
	}
	return len(records), err
}

func (c *collector) ForceFlush(ctx context.Context) error {
	_, err := c.flush(ctx)
	return err
}

func (c *collector) Shutdown(ctx context.Context) error {
	c.exportMu.Lock()
	defer c.exportMu.Unlock()
	c.stopped = true
	return c.exporter.Shutdown(ctx)
}

var httpStatus = regexp.MustCompile(`: ([1-5][0-9]{2}) [A-Za-z]`)

func unauthorized(err error) bool {
	if status.Code(errors.Unwrap(err)) == codes.Unauthenticated || status.Code(err) == codes.Unauthenticated {
		return true
	}
	m := httpStatus.FindStringSubmatch(err.Error())
	return m != nil && m[1] == "401"
}

// refused says that the destination answered, and would answer the same batch so again: OTLP has the sender drop it.
// Everything else passes - a destination that cannot be reached or trusted yet, a timeout, and the answers OTLP names
// as worth another try. gRPC's ResourceExhausted is worth one only with a delay the exporter has kept to already: what
// is left of it may be a batch too large, which would hold the records behind it for good.
func refused(err error) bool {
	for _, e := range []error{err, errors.Unwrap(err)} {
		if s, ok := status.FromError(e); ok && s.Code() != codes.OK && s.Code() != codes.Unknown {
			switch s.Code() {
			case codes.Canceled, codes.DeadlineExceeded, codes.Aborted, codes.OutOfRange, codes.Unavailable,
				codes.DataLoss, codes.Unauthenticated:
				return false
			}
			return true
		}
	}
	m := httpStatus.FindStringSubmatch(err.Error())
	if m == nil {
		return false
	}
	switch m[1] {
	case "401", "429", "502", "503", "504":
		return false
	}
	return true
}

// untrusted: the TLS handshake failed at the destination's certificate (gRPC keeps only the text of it).
func untrusted(err error) bool {
	var verification *tls.CertificateVerificationError
	return errors.As(err, &verification) ||
		status.Code(err) == codes.Unavailable && strings.Contains(err.Error(), "tls: failed to verify certificate")
}

// Sanitize is an export's error as it may be logged and kept in status: a fixed sentence and a status code, never the
// exporter's text, which names the URL and may quote the destination's answer.
func Sanitize(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, errUnauthorized) {
		return "the destination refused the credential (401)"
	}
	msg := err.Error()
	// our own setup errors are fixed sentences already: they name a secret by its name at most
	for _, own := range []string{"the telemetry ", "the destination's credential", "the platform's CA bundle",
		"the exporter:", "the metrics:"} {
		if strings.HasPrefix(msg, own) {
			if own == "the exporter:" || own == "the metrics:" {
				return strings.TrimSuffix(own, ":") + " could not be made"
			}
			return msg
		}
	}
	if untrusted(err) {
		return "the destination's certificate is not signed by a CA of the platform's bundle, or not for its name"
	}
	if s, ok := status.FromError(errors.Unwrap(err)); ok && s.Code() != codes.OK && s.Code() != codes.Unknown {
		return "the destination answered gRPC " + s.Code().String()
	}
	if s, ok := status.FromError(err); ok && s.Code() != codes.OK && s.Code() != codes.Unknown {
		return "the destination answered gRPC " + s.Code().String()
	}
	if m := httpStatus.FindStringSubmatch(msg); m != nil {
		return "the destination answered " + m[1]
	}
	if errors.Is(err, context.DeadlineExceeded) || strings.Contains(msg, "deadline exceeded") ||
		strings.Contains(msg, "timeout") {
		return "the export timed out"
	}
	return "the destination is unreachable"
}

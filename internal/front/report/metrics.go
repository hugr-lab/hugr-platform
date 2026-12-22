package report

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/instrumentation"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// names of the front's metrics at the destination, with their units; one not named here is not exported.
var names = map[string]struct{ name, unit string }{
	"hugr_front_calls":                 {"hugr.front.calls", "{call}"},
	"hugr_front_call_duration_seconds": {"hugr.front.call.duration", "s"},
	"hugr_front_reseats":               {"hugr.front.reseats", "{call}"},
	"hugr_front_streams_open":          {"hugr.front.streams.open", "{call}"},
	"hugr_front_bytes":                 {"hugr.front.bytes", "By"},
	"hugr_front_nodes":                 {"hugr.front.nodes", "{node}"},
}

// Bridge exports the front's Prometheus metrics as OTLP ones, so both say the same.
type Bridge struct {
	Gatherer prometheus.Gatherer
	Started  time.Time
}

// Produce reads the metrics now.
func (b Bridge) Produce(context.Context) ([]metricdata.ScopeMetrics, error) {
	families, err := b.Gatherer.Gather()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	out := metricdata.ScopeMetrics{Scope: instrumentation.Scope{Name: "github.com/hugr-lab/hugr-platform/front"}}
	for _, f := range families {
		to, ok := names[f.GetName()]
		if !ok {
			continue
		}
		m := metricdata.Metrics{Name: to.name, Unit: to.unit, Description: f.GetHelp()}
		switch f.GetType() {
		case dto.MetricType_COUNTER:
			var points []metricdata.DataPoint[int64]
			for _, p := range f.GetMetric() {
				points = append(points, metricdata.DataPoint[int64]{Attributes: labels(p), StartTime: b.Started, Time: now,
					Value: int64(p.GetCounter().GetValue())})
			}
			m.Data = metricdata.Sum[int64]{DataPoints: points, Temporality: metricdata.CumulativeTemporality,
				IsMonotonic: true}
		case dto.MetricType_GAUGE:
			var points []metricdata.DataPoint[int64]
			for _, p := range f.GetMetric() {
				points = append(points, metricdata.DataPoint[int64]{Attributes: labels(p), Time: now,
					Value: int64(p.GetGauge().GetValue())})
			}
			m.Data = metricdata.Gauge[int64]{DataPoints: points}
		case dto.MetricType_HISTOGRAM:
			var points []metricdata.HistogramDataPoint[float64]
			for _, p := range f.GetMetric() {
				points = append(points, histogram(p, b.Started, now))
			}
			m.Data = metricdata.Histogram[float64]{DataPoints: points, Temporality: metricdata.CumulativeTemporality}
		default:
			continue
		}
		out.Metrics = append(out.Metrics, m)
	}
	if len(out.Metrics) == 0 {
		return nil, nil
	}
	return []metricdata.ScopeMetrics{out}, nil
}

func labels(m *dto.Metric) attribute.Set {
	kv := make([]attribute.KeyValue, 0, len(m.GetLabel()))
	for _, l := range m.GetLabel() {
		kv = append(kv, attribute.String(l.GetName(), l.GetValue()))
	}
	return attribute.NewSet(kv...)
}

// histogram: Prometheus counts each bucket with those below it, OTLP each alone and one more above the last bound.
func histogram(m *dto.Metric, started, now time.Time) metricdata.HistogramDataPoint[float64] {
	h := m.GetHistogram()
	p := metricdata.HistogramDataPoint[float64]{Attributes: labels(m), StartTime: started, Time: now,
		Count: h.GetSampleCount(), Sum: h.GetSampleSum()}
	var below uint64
	for _, b := range h.GetBucket() {
		p.Bounds = append(p.Bounds, b.GetUpperBound())
		p.BucketCounts = append(p.BucketCounts, b.GetCumulativeCount()-below)
		below = b.GetCumulativeCount()
	}
	p.BucketCounts = append(p.BucketCounts, h.GetSampleCount()-below)
	return p
}

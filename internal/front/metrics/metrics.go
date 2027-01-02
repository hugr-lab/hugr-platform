// Package metrics is what the front reports on its internal port (spec 002): calls and their outcome, re-seats,
// streams open, bytes through, and the fleet as the front sees it. No label holds a token, a cookie, a connection id
// or a group a client named: outcomes and reasons are fixed sets, groups are the fleet's.
package metrics

import "github.com/prometheus/client_golang/prometheus"

var (
	// Calls by protocol and outcome: routed, seated, re-seated, moved, unknown_label, no_node, holder_gone, upstream_error,
	// refused (the front's own), answer_cut (the node's answer broke off), client_gone (the client left before its end),
	// node_closed (the node ended a TDS connection).
	Calls = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "hugr_front_calls",
		Help: "Calls by protocol and outcome."}, []string{"protocol", "outcome"})
	// Seconds a call took, to its answer's end, by protocol and kind: connect, statement, fetch, other.
	Seconds = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "hugr_front_call_duration_seconds",
		Help: "How long a call took, by protocol and kind.", Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5,
			5, 10, 30, 60, 300}}, []string{"protocol", "kind"})
	// Reseats by the node's reason: wrong_resource_group, draining (or at capacity), unreachable.
	Reseats = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "hugr_front_reseats",
		Help: "Connections seated again, by the node's reason."}, []string{"reason"})
	// StreamsOpen by protocol.
	StreamsOpen = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "hugr_front_streams_open",
		Help: "Calls in flight."}, []string{"protocol"})
	// Bytes by protocol and direction (in: from clients, out: to clients).
	Bytes = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "hugr_front_bytes",
		Help: "Bytes through the front."}, []string{"protocol", "direction"})
	// Nodes by group and state: placeable, serving (keeps its connections, takes no new one), unknown (no Lease).
	Nodes = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "hugr_front_nodes",
		Help: "The fleet as the front sees it."}, []string{"group", "state"})
)

// Registry of the front's metrics.
func Registry() *prometheus.Registry {
	r := prometheus.NewRegistry()
	r.MustRegister(Calls, Seconds, Reseats, StreamsOpen, Bytes, Nodes)
	return r
}

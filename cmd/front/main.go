// The hugr platform's front (spec 002): the clients' one address for the nodes' doors, Flight SQL, quack and TDS. It
// terminates TLS, seats a new connection on a node that may take it, and sends every later call of the connection to
// that node by the label the node wrote into it. It keeps no table of sessions: any replica routes any call.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel"
	"golang.org/x/net/netutil"
	"google.golang.org/grpc/credentials"
	coordinationv1 "k8s.io/api/coordination/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/certwatcher"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/hugr-lab/hugr-platform/internal/audit"
	"github.com/hugr-lab/hugr-platform/internal/front/demand"
	"github.com/hugr-lab/hugr-platform/internal/front/fleet"
	"github.com/hugr-lab/hugr-platform/internal/front/flightproxy"
	"github.com/hugr-lab/hugr-platform/internal/front/metrics"
	"github.com/hugr-lab/hugr-platform/internal/front/quackproxy"
	"github.com/hugr-lab/hugr-platform/internal/front/report"
	"github.com/hugr-lab/hugr-platform/internal/front/tdsproxy"
	"github.com/hugr-lab/hugr-platform/internal/front/watch"
)

// Drain is how long streams in flight get after SIGTERM before they are cut.
const Drain = 30 * time.Second

// Unready is how long the front stays up, not ready, before it stops accepting: the Service's endpoints move first.
const Unready = 5 * time.Second

// FlushWait is how long the last telemetry may take once the calls have ended: inside the pod's grace.
const FlushWait = 3 * time.Second

func main() {
	var (
		namespace, certDir, caFile, flightAddr, quackAddr, internalAddr string
		heartbeat, noNodeWait, demandHold                               time.Duration
		maxConns                                                        int
		tds                                                             tdsDoor
	)
	flag.StringVar(&namespace, "namespace", os.Getenv("POD_NAMESPACE"), "the platform's namespace")
	flag.StringVar(&certDir, "cert-dir", "/etc/hugr-front/tls", "the public certificate (tls.crt, tls.key)")
	flag.StringVar(&caFile, "ca-file", "/etc/hugr-front/ca/ca.crt", "the cluster CA bundle the nodes' certificates are verified by")
	flag.StringVar(&flightAddr, "flight-address", ":32010", "where the Flight SQL door listens")
	flag.StringVar(&quackAddr, "quack-address", ":9494", "where the quack door listens")
	flag.StringVar(&tds.address, "tds-address", "", "where the TDS door for SQL Server's clients listens (empty: no such door)")
	flag.DurationVar(&tds.hold, "tds-hold", tdsproxy.DefaultHold, "how long a TDS client is held for a starting node, "+
		"then it hears that the database is not available now")
	flag.DurationVar(&tds.drain, "tds-drain", Drain, "how long the open TDS connections go on once the front stops")
	flag.StringVar(&internalAddr, "internal-address", ":8081", "where /metrics, /healthz and /readyz listen")
	flag.DurationVar(&heartbeat, "heartbeat", 15*time.Second, "the nodes' heartbeat interval: a watch lost for 3 makes the front not ready")
	flag.DurationVar(&noNodeWait, "no-node-wait", 5*time.Second, "how long a new connection waits for a node of its group")
	flag.DurationVar(&demandHold, "demand-hold", demand.DefaultMax, "how long a client of a group with no node is held "+
		"while the operator starts one (its own timeout usually ends the wait first)")
	flag.IntVar(&maxConns, "max-connections", 16384, "the most client connections each door holds at once")
	flag.Parse()
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(log, namespace, certDir, caFile, flightAddr, quackAddr, internalAddr, heartbeat, noNodeWait,
		demandHold, maxConns, tds); err != nil {
		log.Error("the front stopped", "error", err.Error())
		os.Exit(1)
	}
}

// tdsDoor is what is set of the door for SQL Server's clients (spec 037).
type tdsDoor struct {
	address     string // empty: none
	hold, drain time.Duration
}

func run(log *slog.Logger, namespace, certDir, caFile, flightAddr, quackAddr, internalAddr string, heartbeat,
	noNodeWait, demandHold time.Duration, maxConns int, tds tdsDoor) error {
	if namespace == "" {
		return errors.New("--namespace is required")
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return errors.New("the CA bundle holds no certificate")
	}
	config, err := rest.InClusterConfig()
	if err != nil {
		return err
	}
	// the informers, the demand Leases' renewers and readers share one rate limit: client-go's 5 / 10 is too little
	// for a front holding many clients of several groups (spec 011 stage 2)
	config.QPS, config.Burst = 50, 100
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		return err
	}
	certs, err := certwatcher.New(filepath.Join(certDir, "tls.crt"), filepath.Join(certDir, "tls.key"))
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	run, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = certs.Start(run) }()

	nodes := fleet.New()
	watcher := watch.New(client, namespace, nodes, heartbeat)
	go watcher.Run(run)
	checkLeasePolicy(run, client, namespace, log)
	holder := os.Getenv("POD_NAME")
	if holder == "" {
		holder, _ = os.Hostname()
	}
	// the telemetry goes last: what the front says while it stops is sent too (spec 035)
	telemetry, silence := context.WithCancel(context.Background())
	said := &report.Reporter{Log: log}
	exported := make(<-chan struct{})
	destination, err := report.ParseDestination(os.Getenv(report.EnvDestination))
	if err != nil {
		silence()
		return err
	}
	registry := metrics.Registry()
	if destination != nil {
		otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
			// the SDK's own errors name the endpoint and may quote its answer: only the fixed sentence is logged
			log.Debug("telemetry", "reason", audit.Sanitize(err))
		}))
		said.Audit, exported = destination.Start(telemetry, holder, report.Bridge{Gatherer: registry, Started: time.Now()},
			log)
	}
	defer func() {
		silence()
		if destination != nil {
			select {
			case <-exported:
			case <-time.After(FlushWait):
			}
		}
	}()
	ctrllog.SetLogger(logr.FromSlogHandler(log.Handler())) // the certificate watcher's lines, as the front's own
	wake := &demand.Demand{Client: client, Namespace: namespace, Holder: holder, Max: demandHold}
	flight := &flightproxy.Proxy{Fleet: nodes, Namespace: namespace, Roots: roots, NoNodeWait: noNodeWait,
		Demand: wake, Report: said}
	quack := &quackproxy.Proxy{Fleet: nodes, Namespace: namespace, Roots: roots, NoNodeWait: noNodeWait,
		Demand: wake, Report: said}
	sqlServer := &tdsproxy.Proxy{Fleet: nodes, Namespace: namespace, Roots: roots, Certificate: certs.GetCertificate,
		NoNodeWait: noNodeWait, Hold: tds.hold, Demand: wake, Report: said}
	go follow(run, nodes, flight)

	public := &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: certs.GetCertificate}
	grpcServer := flight.Server(credentials.NewTLS(public))
	// the doors read before anyone judged the caller: the connections they hold at once are bounded
	flightListener, err := net.Listen("tcp", flightAddr)
	if err != nil {
		return err
	}
	flightListener = netutil.LimitListener(flightListener, maxConns)
	quackListener, err := net.Listen("tcp", quackAddr)
	if err != nil {
		return err
	}
	quackListener = netutil.LimitListener(quackListener, maxConns)
	quackServer := &http.Server{Addr: quackAddr, Handler: quack.Handler(), TLSConfig: public.Clone(),
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, ErrorLog: report.ServerLog(log)}

	var stopping atomic.Bool
	internal := http.NewServeMux()
	internal.Handle("/metrics", promhttp.HandlerFor(registry, promhttp.HandlerOpts{}))
	internal.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	internal.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if stopping.Load() {
			http.Error(w, "stopping", http.StatusServiceUnavailable)
			return
		}
		if err := watcher.Ready(); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok"))
	})
	internalServer := &http.Server{Addr: internalAddr, Handler: internal, ReadHeaderTimeout: 10 * time.Second}

	failed := make(chan error, 4)
	if tds.address != "" {
		listener, err := net.Listen("tcp", tds.address)
		if err != nil {
			return err
		}
		go func() { failed <- sqlServer.Serve(netutil.LimitListener(listener, maxConns)) }()
	}
	go func() { failed <- grpcServer.Serve(flightListener) }()
	go func() { failed <- quackServer.ServeTLS(quackListener, "", "") }()
	go func() { failed <- internalServer.ListenAndServe() }()
	log.Info("serving", "flight", flightAddr, "quack", quackAddr, "tds", tds.address, "internal", internalAddr)

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	// not ready at once; the endpoints move; then GOAWAY to every client and up to Drain for streams in flight
	stopping.Store(true)
	said.Audit.Emit(run, audit.Event{Kind: "front.drain", Actor: audit.Front})
	time.Sleep(Unready)
	drained := make(chan struct{})
	go func() {
		grpcServer.GracefulStop()
		close(drained)
	}()
	ended := make(chan struct{})
	go func() {
		// a connection's work cannot go to another front: it has its own time to end
		wait, done := context.WithTimeout(context.Background(), tds.drain)
		defer done()
		_ = sqlServer.Shutdown(wait)
		close(ended)
	}()
	shutdown, done := context.WithTimeout(context.Background(), Drain)
	defer done()
	if quackServer.Shutdown(shutdown) != nil {
		said.Cut()
		_ = quackServer.Close() // the reads that did not end in time
	}
	select {
	case <-drained:
	case <-shutdown.Done():
		said.Cut()
		grpcServer.Stop()
	}
	<-ended
	said.Ended(500 * time.Millisecond)
	said.Audit.Emit(run, audit.Event{Kind: "front.stop", Actor: audit.Front})
	_ = internalServer.Close()
	return nil
}

// follow the fleet: connections to nodes it no longer has are closed, and its gauge kept.
func follow(ctx context.Context, nodes *fleet.Fleet, flight *flightproxy.Proxy) {
	for {
		view, changed := nodes.View()
		flight.Forget(view)
		metrics.Nodes.Reset()
		now := time.Now()
		for _, n := range view.Nodes() {
			state := "unknown"
			switch {
			case n.Lease == nil || !n.Current(now):
			case n.Placeable(fleet.Flight, now):
				state = "placeable"
			case n.Serving:
				state = "serving"
			}
			metrics.Nodes.WithLabelValues(n.Group(), state).Inc()
		}
		select {
		case <-changed:
		case <-time.After(time.Minute): // a Lease that expired changes no object
		case <-ctx.Done():
			return
		}
	}
}

// checkLeasePolicy: the front's Role may create and patch every Lease of the namespace; the admission policy
// front-leases (spec 011 stage 2) keeps it to its demand Leases. A cluster without it (before Kubernetes 1.30, a chart
// rendered without the API) is said once at start - a dry-run of a node's Lease must be refused.
func checkLeasePolicy(ctx context.Context, client kubernetes.Interface, namespace string, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	probe := &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Name: "hugr-node-front-policy-probe", Namespace: namespace}}
	_, err := client.CoordinationV1().Leases(namespace).Create(ctx, probe, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}})
	switch {
	case err == nil:
		log.Error("the admission policy that keeps the front to its demand Leases is not in force: the front's Role " +
			"reaches every Lease of the namespace (the operator's leader Lease, the nodes')")
	case !strings.Contains(err.Error(), "demand Leases only"):
		log.Warn("the front's Lease policy could not be checked", "error", err.Error())
	}
}

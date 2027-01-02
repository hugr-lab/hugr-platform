// The front without Kubernetes, for test/front/run.sh (spec 002): the fleet is the nodes named on the command line,
// each current and admitting; Flight and quack in the clear on localhost, TDS under the given certificate. The proxies
// are the front's own.
//
//	local -flight :41010 -quack :41494 -node node-1=127.0.0.1:41011:41495 -node node-2=127.0.0.1:41012:41496
//	local -tds :41433 -cert c.pem -key k.pem -node node-1=127.0.0.1:0:0:41434@a -node node-2=127.0.0.1:0:0:41435@b
//
// A node may be of a resource group (@a): the first node's is the default one. -drains names a file of labels: a node
// in it drains, as its Lease would say.
package main

import (
	"crypto/tls"
	"flag"
	"log/slog"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hugr-lab/hugr-platform/internal/front/fleet"
	"github.com/hugr-lab/hugr-platform/internal/front/flightproxy"
	"github.com/hugr-lab/hugr-platform/internal/front/quackproxy"
	"github.com/hugr-lab/hugr-platform/internal/front/report"
	"github.com/hugr-lab/hugr-platform/internal/front/tdsproxy"
	"github.com/hugr-lab/hugr-platform/pkg/nodeproto"
)

type nodes []fleet.Node

func (n *nodes) String() string { return "" }

// Set one node: <label>=<host>:<flight port>:<quack port>[:<tds port>][@<group>]
func (n *nodes) Set(v string) error {
	label, address, _ := strings.Cut(v, "=")
	address, group, _ := strings.Cut(address, "@")
	parts := strings.Split(address, ":")
	if len(parts) == 3 {
		parts = append(parts, "0")
	}
	if len(parts) != 4 {
		return flag.ErrHelp
	}
	flight, _ := strconv.Atoi(parts[1])
	quack, _ := strconv.Atoi(parts[2])
	tds, _ := strconv.Atoi(parts[3])
	*n = append(*n, fleet.Node{Label: label, Service: "local", Address: parts[0], FlightPort: int32(flight),
		QuackPort: int32(quack), TDSPort: int32(tds), Ready: true, Serving: true, Lease: &fleet.Lease{Until: time.Now().Add(24 * time.Hour),
			Summary: nodeproto.Summary{Group: group,
				GroupDefault: group != "" && (len(*n) == 0 || (*n)[0].Lease.Summary.Group == group), AdmitSession: true, SeatsLeft: 10}}})
	return nil
}

// watch the file of draining nodes, the fleet told of each change
func watch(file string, list nodes, f *fleet.Fleet) {
	for last := ""; ; time.Sleep(100 * time.Millisecond) {
		said, _ := os.ReadFile(file)
		if string(said) == last {
			continue
		}
		last = string(said)
		now := make(nodes, 0, len(list))
		for _, n := range list {
			lease := *n.Lease
			lease.Summary.Draining = slices.Contains(strings.Fields(last), n.Label)
			lease.Summary.AdmitSession = !lease.Summary.Draining
			n.Lease = &lease
			now = append(now, n)
		}
		f.Set(fleet.NewView(now))
	}
}

func main() {
	var list nodes
	flightAddr := flag.String("flight", "127.0.0.1:41010", "the Flight door")
	quackAddr := flag.String("quack", "127.0.0.1:41494", "the quack door")
	tdsAddr := flag.String("tds", "", "the TDS door (empty: none)")
	cert, key := flag.String("cert", "", "its certificate"), flag.String("key", "", "and key")
	flag.Var(&list, "node", "a node: <label>=<host>:<flight port>:<quack port>[:<tds port>][@<group>] (repeated)")
	drains := flag.String("drains", "", "a file with the labels of the draining nodes (empty: none)")
	flag.Parse()
	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	f := fleet.New()
	f.Set(fleet.NewView(list))
	if *drains != "" {
		go watch(*drains, list, f)
	}
	said := &report.Reporter{Log: log}
	flight := &flightproxy.Proxy{Fleet: f, NoNodeWait: time.Second, Report: said, Insecure: true}
	quack := &quackproxy.Proxy{Fleet: f, NoNodeWait: time.Second, Report: said, Insecure: true}
	l, err := net.Listen("tcp", *flightAddr)
	if err != nil {
		log.Error("listen", "error", err.Error())
		os.Exit(1)
	}
	go func() { _ = flight.Server(nil).Serve(l) }()
	if *tdsAddr != "" {
		door := &tdsproxy.Proxy{Fleet: f, NoNodeWait: time.Second, Report: said, Insecure: true,
			Certificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
				pair, err := tls.LoadX509KeyPair(*cert, *key)
				return &pair, err
			}}
		l, err := net.Listen("tcp", *tdsAddr)
		if err != nil {
			log.Error("listen", "error", err.Error())
			os.Exit(1)
		}
		go func() { _ = door.Serve(l) }()
	}
	server := &http.Server{Addr: *quackAddr, Handler: quack.Handler(), ReadHeaderTimeout: 10 * time.Second}
	log.Info("serving", "flight", *flightAddr, "quack", *quackAddr, "nodes", len(list))
	if err := server.ListenAndServe(); err != nil {
		log.Error("serve", "error", err.Error())
		os.Exit(1)
	}
}

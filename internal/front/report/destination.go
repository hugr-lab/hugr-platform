package report

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/go-logr/logr"

	"github.com/hugr-lab/hugr-platform/internal/audit"
	"github.com/hugr-lab/hugr-platform/internal/tresor"
)

// The front's telemetry destination, as the operator gives it to the pod.
const (
	// EnvDestination holds a Destination as JSON; absent: nothing leaves the process.
	EnvDestination = "HUGR_FRONT_TELEMETRY"
	// ServiceName is the front's service.name.
	ServiceName = "hugr-front"
	// TresorRole is the role tresor gives the front's ServiceAccount: it reads the destination's credential.
	TresorRole = "hugr-front"
)

// Destination is spec.telemetry and what reading its credential takes. It names a secret, never holds one.
type Destination struct {
	Endpoint string            `json:"endpoint"`
	Protocol string            `json:"protocol,omitempty"`
	Auth     string            `json:"auth,omitempty"`
	Resource map[string]string `json:"resource,omitempty"`
	// Tresor is tresor's host[:port], TokenFile the front's projected token for it
	Tresor    string `json:"tresor,omitempty"`
	TokenFile string `json:"tokenFile,omitempty"`
	// CAFile is the platform's CA bundle; "" the system's roots
	CAFile string `json:"caFile,omitempty"`
}

// ParseDestination of the environment's value ("" none).
func ParseDestination(value string) (*Destination, error) {
	if value == "" {
		return nil, nil
	}
	var d Destination
	if err := json.Unmarshal([]byte(value), &d); err != nil || d.Endpoint == "" {
		return nil, fmt.Errorf("%s is not a telemetry destination", EnvDestination)
	}
	return &d, nil
}

// Start the export to the destination until ctx ends: the auditor the front reports to. The CA bundle and the
// credential are read again when they change, and a setup that failed is tried again, without a restart.
func (d *Destination) Start(ctx context.Context, instance string, bridge Bridge, log *slog.Logger) (*audit.Auditor,
	<-chan struct{}) {
	a := audit.NewFor(logr.FromSlogHandler(log.Handler()), d.credential, "hugr.front.telemetry", "the front's")
	a.Produce(bridge)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = a.Start(ctx)
	}()
	go func() {
		started := false
		for {
			if cfg, err := d.config(instance); err != nil {
				log.Info("the telemetry's destination is not set up", "reason", "the CA bundle is not read")
			} else if a.Configure(ctx, cfg) == nil && !started {
				started = true // said once there is somewhere to say it
				a.Emit(ctx, audit.Event{Kind: "front.start", Actor: audit.Front})
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(15 * time.Second):
			}
		}
	}()
	return a, done
}

func (d *Destination) config(instance string) (*audit.Config, error) {
	res := map[string]string{}
	for k, v := range d.Resource {
		res[k] = v
	}
	res["service.name"] = ServiceName
	if instance != "" {
		res["service.instance.id"] = instance
	}
	cfg := &audit.Config{Endpoint: d.Endpoint, Protocol: d.Protocol, Auth: d.Auth, Resource: res, Traces: true}
	if d.CAFile != "" {
		ca, err := os.ReadFile(d.CAFile)
		if err != nil {
			return nil, err
		}
		cfg.CA = ca
	}
	return cfg, nil
}

// credential reads the headers the destination's secret gives, with the front's own token.
func (d *Destination) credential(ctx context.Context, secret string) (map[string]string, error) {
	if d.TokenFile == "" {
		return nil, errors.New("the operator is not told tresor's audience (HUGR_TRESOR_AUDIENCE): the front has no token")
	}
	var roots *x509.CertPool
	if d.CAFile != "" {
		pem, err := os.ReadFile(d.CAFile)
		if err != nil {
			return nil, errors.New("the platform's CA bundle is not read")
		}
		if roots = x509.NewCertPool(); !roots.AppendCertsFromPEM(pem) {
			return nil, errors.New("the platform's CA bundle holds no certificate")
		}
	}
	s, err := tresor.New("https://"+d.Tresor, d.TokenFile, roots).Secret(ctx, secret)
	switch {
	case errors.Is(err, tresor.ErrNotGranted):
		return nil, fmt.Errorf("the secret %q is not granted to role:%s in tresor", secret, TresorRole)
	case errors.Is(err, tresor.ErrNotFound):
		return nil, fmt.Errorf("no secret %q in tresor that role:%s may see", secret, TresorRole)
	case errors.Is(err, tresor.ErrUnauthenticated):
		return nil, errors.New("tresor refused the front's token")
	case err != nil:
		return nil, err
	}
	return tresor.HTTPHeaders(s)
}

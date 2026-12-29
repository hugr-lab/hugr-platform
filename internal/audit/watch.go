package audit

import (
	"context"
	"errors"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/hugr-lab/hugr-platform/api/v1alpha1"
)

// ServiceName is the orchestrator's service.name.
const ServiceName = "hugr-orchestrator"

// ConfigOf is the destination a platform names (nil: none), with its CA bundle's PEM. The resource holds the
// orchestrator's own attributes, which spec.telemetry.resourceAttributes adds to and never replaces.
func ConfigOf(platform *v1alpha1.HugrPlatform, instance string, ca []byte) *Config {
	t := platform.Spec.Telemetry
	if t == nil || t.Endpoint == "" {
		return nil
	}
	res := map[string]string{}
	for k, v := range t.ResourceAttributes {
		res[k] = v
	}
	res["service.name"] = ServiceName
	if instance != "" {
		res["service.instance.id"] = instance
	}
	res["k8s.namespace.name"] = platform.Namespace
	res["hugr.platform"] = platform.Name
	return &Config{Endpoint: t.Endpoint, Protocol: t.Protocol, Auth: t.Auth, Resource: res, CA: ca}
}

// Watcher keeps a replica's auditor on the destination its platform names: a change of spec.telemetry or of the CA
// bundle replaces the exporter without a restart, and a setup that failed (tresor down, the secret not granted yet)
// is tried again.
type Watcher struct {
	Auditor  *Auditor
	Platform func(context.Context) (*v1alpha1.HugrPlatform, error)
	// Direct reads the CA bundle's ConfigMap from the API server (the manager caches no ConfigMaps)
	Direct   client.Reader
	Instance string
	Every    time.Duration
	Log      logr.Logger
}

// NeedLeaderElection: every replica sends records.
func (w *Watcher) NeedLeaderElection() bool { return false }

// Start looks at the platform every period until ctx ends.
func (w *Watcher) Start(ctx context.Context) error {
	every := w.Every
	if every <= 0 {
		every = 15 * time.Second
	}
	for {
		w.once(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(every):
		}
	}
}

func (w *Watcher) once(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	platform, err := w.Platform(ctx)
	if err != nil {
		// no platform yet, more than one, or a read that failed: the destination stays as it is (none at the start)
		w.Log.V(1).Info("the platform not read: the audit's destination stays as it is", "reason", err.Error())
		return
	}
	var ca []byte
	if platform.Spec.Telemetry != nil && platform.Spec.CABundle != nil {
		ref := platform.Spec.CABundle.ConfigMapRef
		var cm corev1.ConfigMap
		err := w.Direct.Get(ctx, types.NamespacedName{Namespace: platform.Namespace, Name: ref.Name}, &cm)
		switch {
		case apierrors.IsNotFound(err) || err == nil && cm.Data[ref.Key] == "":
			// the operator writes it as it starts, maybe after this first look: with the system's roots instead, a
			// destination behind the platform's own CA would refuse every record until the next one
			w.Auditor.NotReady(errors.New("the platform's CA bundle is not written yet"))
			return
		case err != nil:
			w.Log.V(1).Info("the CA bundle not read: the destination stays as it is", "reason", err.Error())
			return
		default:
			ca = []byte(cm.Data[ref.Key])
		}
	}
	_ = w.Auditor.Configure(ctx, ConfigOf(platform, w.Instance, ca))
}

// StatusWriter keeps status.telemetry: the leader's export state, written when it changes (spec 022).
type StatusWriter struct {
	Auditor  *Auditor
	Platform func(context.Context) (*v1alpha1.HugrPlatform, error)
	Client   client.Client
	Every    time.Duration
	Log      logr.Logger
}

// NeedLeaderElection: one writer.
func (s *StatusWriter) NeedLeaderElection() bool { return true }

// Start writes the state every period until ctx ends.
func (s *StatusWriter) Start(ctx context.Context) error {
	every := s.Every
	if every <= 0 {
		every = 30 * time.Second
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(every):
		}
		s.Write(ctx)
	}
}

// Write puts the state into the platform's status when it differs; a platform without telemetry has none.
func (s *StatusWriter) Write(ctx context.Context) {
	platform, err := s.Platform(ctx)
	if err != nil {
		return
	}
	var want *v1alpha1.TelemetryStatus
	if platform.Spec.Telemetry != nil {
		st := s.Auditor.State()
		want = &v1alpha1.TelemetryStatus{Healthy: st.Healthy, LastError: st.LastError, Dropped: st.Dropped}
	}
	have := platform.Status.Telemetry
	if (have == nil && want == nil) || (have != nil && want != nil && *have == *want) {
		return
	}
	patch := client.MergeFrom(platform.DeepCopy())
	platform.Status.Telemetry = want
	if err := s.Client.Status().Patch(ctx, platform, patch); err != nil {
		s.Log.V(1).Info("status.telemetry not written", "reason", err.Error())
	}
}

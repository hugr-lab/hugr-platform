// The hugr platform's operator (spec 001): it keeps each node group's objects, answers a node's entry and records its
// heartbeat. Every replica answers HTTP (the node API, the webhook, the probes); the leader reconciles.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"go.opentelemetry.io/otel"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/certwatcher"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	"github.com/hugr-lab/hugr-platform/api/v1alpha1"
	"github.com/hugr-lab/hugr-platform/internal/audit"
	"github.com/hugr-lab/hugr-platform/internal/build"
	"github.com/hugr-lab/hugr-platform/internal/console"
	"github.com/hugr-lab/hugr-platform/internal/controller"
	"github.com/hugr-lab/hugr-platform/internal/extstore"
	"github.com/hugr-lab/hugr-platform/internal/front/fleet"
	"github.com/hugr-lab/hugr-platform/internal/front/watch"
	"github.com/hugr-lab/hugr-platform/internal/nodeapi"
	"github.com/hugr-lab/hugr-platform/internal/notices"
	"github.com/hugr-lab/hugr-platform/internal/storeop"
	"github.com/hugr-lab/hugr-platform/internal/tresor"
	"github.com/hugr-lab/hugr-platform/internal/trustbundle"
	groupwebhook "github.com/hugr-lab/hugr-platform/internal/webhook"
	webconsole "github.com/hugr-lab/hugr-platform/web/console"
)

func main() {
	var (
		namespace       string
		orchestratorURL string
		nodeAPIAddr     string
		certDir         string
		metricsAddr     string
		probeAddr       string
		leaderElect     bool
		webhooks        bool
		frontImage      string
		frontPull       string
		consoleAddr     string
		consoleCertDir  string
		consolePlatform string
		groupIssuer     string
		groupCertTTL    string
		caBundle        string
		caBundleRoots   string
		caBundleExtra   string
		tresorToken     string
		serviceAccount  string
		storePath       string
	)
	flag.StringVar(&namespace, "namespace", os.Getenv("POD_NAMESPACE"), "the namespace the operator serves")
	flag.StringVar(&orchestratorURL, "orchestrator-url", "", "the operator's in-cluster https URL the nodes reach (HUGR_ORCHESTRATOR)")
	flag.StringVar(&nodeAPIAddr, "node-api-address", ":8443", "where the node API listens (https)")
	flag.StringVar(&certDir, "cert-dir", "/etc/hugr-platform/tls", "the serving certificate (tls.crt, tls.key) of the node API and the webhook")
	flag.StringVar(&metricsAddr, "metrics-address", ":8080", "where the metrics listen, https behind TokenReview + SubjectAccessReview (0 = off)")
	flag.StringVar(&probeAddr, "health-probe-address", ":8081", "where /healthz and /readyz listen")
	flag.BoolVar(&leaderElect, "leader-elect", true, "elect a leader to reconcile")
	flag.BoolVar(&webhooks, "webhooks", true, "serve the validating webhook")
	flag.StringVar(&frontImage, "front-image", os.Getenv("HUGR_FRONT_IMAGE"), "the image the front runs: the operator's own (spec 002)")
	flag.StringVar(&frontPull, "front-image-pull-policy", os.Getenv("HUGR_FRONT_IMAGE_PULL_POLICY"), "the front's image pull policy")
	flag.StringVar(&consoleAddr, "console-address", ":8444", "where the web console listens (https, spec 003)")
	flag.StringVar(&consoleCertDir, "console-cert-dir", "/etc/hugr-console/tls", "the console's public certificate (tls.crt, tls.key); none: no console")
	flag.StringVar(&consolePlatform, "console-platform", "", "the HugrPlatform the console serves (empty: the only one of the namespace)")
	flag.StringVar(&groupIssuer, "console-group-issuer", "", "spec 006: the cert-manager Issuer of the namespace that "+
		"issues the doors' certificate of a group the console makes, through the csi-driver (empty: the console makes no group)")
	flag.StringVar(&groupCertTTL, "console-group-certificate-duration", "", "the duration of that certificate (empty: the csi-driver's)")
	flag.StringVar(&caBundle, "ca-bundle", "", "spec 005: the ConfigMap (key ca.crt) the operator writes the platform's CA bundle "+
		"into - the image's public roots, the issuer of its serving certificate, the extra CAs (empty: none written)")
	flag.StringVar(&caBundleRoots, "ca-bundle-roots", "/etc/ssl/certs/ca-certificates.crt", "the public roots the CA bundle starts from")
	flag.StringVar(&caBundleExtra, "ca-bundle-extra", "", "more CAs for the bundle: ConfigMaps of the namespace, name/key[,name/key...]")
	flag.StringVar(&tresorToken, "tresor-token-file", "/var/run/secrets/hugr-platform/tresor/token",
		"spec 022: the operator's projected ServiceAccount token for tresor (the cluster issuer's audience there), the bearer "+
			"it reads the secrets granted to its role with")
	flag.StringVar(&storePath, "extension-store", "/var/lib/hugr-platform/store",
		"spec 021: where the extension store's volume is mounted, read-write (the nodes mount it read-only)")
	flag.StringVar(&serviceAccount, "service-account", envOr("POD_SERVICE_ACCOUNT", "hugr-platform"),
		"the operator's ServiceAccount: its own writes through the API are recorded where it makes them, not as resource.change")
	opts := zap.Options{}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	logger := ctrl.Log.WithName("hugr-platform")

	if namespace == "" || orchestratorURL == "" {
		logger.Error(errors.New("--namespace and --orchestrator-url are required"), "not starting")
		os.Exit(2)
	}

	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(v1alpha1.AddToScheme(scheme))

	options := ctrl.Options{
		Scheme: scheme,
		Cache:  cache.Options{DefaultNamespaces: map[string]cache.Config{namespace: {}}},
		// the metrics say how the fleet is reconciled: https, and only for a caller allowed to get /metrics
		Metrics: metricsserver.Options{BindAddress: metricsAddr, SecureServing: true,
			FilterProvider: filters.WithAuthenticationAndAuthorization},
		HealthProbeBindAddress:  probeAddr,
		LeaderElection:          leaderElect,
		LeaderElectionID:        "hugr-platform-operator",
		LeaderElectionNamespace: namespace,
	}
	if webhooks {
		options.WebhookServer = webhook.NewServer(webhook.Options{Port: 9443, CertDir: certDir})
	}
	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), options)
	if err != nil {
		logger.Error(err, "no manager")
		os.Exit(1)
	}

	clientset, err := kubernetes.NewForConfig(mgr.GetConfig())
	if err != nil {
		logger.Error(err, "no clientset")
		os.Exit(1)
	}
	if frontImage == "" {
		// the front runs the operator's own image (spec 002 Q1): read from this pod, so an install that renames the
		// image (kustomize, a Managed Application) needs nothing more
		frontImage, frontPull = ownImage(clientset, namespace)
	}
	settings := build.Settings{OrchestratorURL: orchestratorURL, FrontImage: frontImage,
		FrontImagePullPolicy: corev1.PullPolicy(frontPull), TresorAudience: os.Getenv("HUGR_TRESOR_AUDIENCE")}

	// spec 022: the orchestrator's audit - every replica numbers and sends its own records, the destination read from
	// the platform (spec.telemetry), its credential from tresor with the operator's role
	platforms := console.PlatformFinder{Reader: mgr.GetClient(), Namespace: namespace, Name: consolePlatform}
	roots := &console.Roots{Platform: platforms.Find, Direct: mgr.GetAPIReader()}
	auditor := audit.New(logger.WithName("audit"), tresorCredentials(platforms.Find, roots.Pool, tresorToken))
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
		// the SDK's own errors name the endpoint and may quote its answer: only the fixed sentence is logged
		logger.WithName("audit").V(1).Info("telemetry", "reason", audit.Sanitize(err))
	}))
	var leader atomic.Bool
	go func() {
		<-mgr.Elected()
		leader.Store(true)
	}()
	for _, g := range controller.FleetGauges(mgr.GetClient(), namespace, leader.Load, time.Now) {
		auditor.Observe(g)
	}
	// spec 021: the extension store - every replica answers the nodes' ensures, the leader keeps it
	store := &storeop.Service{Store: &extstore.Store{Root: storePath}, Reader: mgr.GetClient(),
		Tresor: func(ctx context.Context, p *v1alpha1.HugrPlatform) (*tresor.Client, error) {
			pool, err := roots.Pool(ctx)
			if err != nil {
				return nil, errors.New("the platform's CA bundle is not read")
			}
			return tresor.New("https://"+p.Spec.Tresor.Host, tresorToken, pool), nil
		}, Roots: roots.Pool, Audit: auditor}
	for _, g := range store.Gauges(leader.Load) {
		auditor.Observe(g)
	}
	if err := (&storeop.Reconciler{Client: mgr.GetClient(), Service: store}).SetupWithManager(mgr); err != nil {
		logger.Error(err, "no extension store controller")
		os.Exit(1)
	}
	auditor.Observe(audit.Gauge{Name: "hugr.autoscale.decisions", Description: "the autoscaler's decisions",
		Counter: true, Read: func(context.Context) []audit.Point {
			return []audit.Point{{Value: auditor.Records("autoscale", audit.Done)}}
		}})
	for _, runnable := range []manager.Runnable{auditor,
		&audit.Watcher{Auditor: auditor, Platform: platforms.Find, Direct: mgr.GetAPIReader(),
			Instance: os.Getenv("POD_NAME"), Log: logger.WithName("audit")},
		&audit.StatusWriter{Auditor: auditor, Platform: platforms.Find, Client: mgr.GetClient(),
			Log: logger.WithName("audit")}} {
		if err := mgr.Add(runnable); err != nil {
			logger.Error(err, "no audit")
			os.Exit(1)
		}
	}

	reconciler := &controller.GroupReconciler{Client: mgr.GetClient(), Direct: mgr.GetAPIReader(), Scheme: mgr.GetScheme(),
		Settings: settings, Audit: auditor}
	if err := reconciler.SetupWithManager(mgr); err != nil {
		logger.Error(err, "no group controller")
		os.Exit(1)
	}
	if err := (&controller.FrontReconciler{Client: mgr.GetClient(), Scheme: mgr.GetScheme(), Settings: settings}).
		SetupWithManager(mgr); err != nil {
		logger.Error(err, "no front controller")
		os.Exit(1)
	}
	if err := (&controller.UpgradeReconciler{Client: mgr.GetClient(), Audit: auditor}).SetupWithManager(mgr); err != nil {
		logger.Error(err, "no upgrade controller")
		os.Exit(1)
	}
	if webhooks {
		operator := "system:serviceaccount:" + namespace + ":" + serviceAccount
		recorder := groupwebhook.NewRecorder(mgr.GetScheme(), auditor, operator)
		if err := (&groupwebhook.GroupValidator{Reader: mgr.GetAPIReader(), Recorder: recorder}).
			SetupWithManager(mgr); err != nil {
			logger.Error(err, "no webhook")
			os.Exit(1)
		}
		mgr.GetWebhookServer().Register(groupwebhook.AuditPath, &webhook.Admission{Handler: recorder})
	}

	// spec 023: the nodes' policy-write notices, relayed by every replica through a ConfigMap per platform
	relay := &notices.Relay{Reader: mgr.GetAPIReader(), Writer: mgr.GetClient(), Namespace: namespace,
		Log: logger.WithName("policy-notices")}
	if err := mgr.Add(&notices.Watch{Relay: relay, Clientset: clientset}); err != nil {
		logger.Error(err, "no policy notices")
		os.Exit(1)
	}
	for _, g := range relay.Gauges() {
		auditor.Observe(g)
	}
	api := &nodeapi.Server{
		Auth: &nodeapi.Authenticator{Reviewer: nodeapi.KubeReviewer{Client: clientset}, Reader: mgr.GetClient(),
			Direct: mgr.GetAPIReader(), Namespace: namespace},
		Leases:  mgr.GetClient(),
		Direct:  mgr.GetAPIReader(),
		Log:     logger.WithName("node-api"),
		Audit:   auditor,
		Store:   store,
		Notices: relay,
	}
	door := &nodeAPI{addr: nodeAPIAddr, certDir: certDir, handler: api.Handler()}
	if err := mgr.Add(door); err != nil {
		logger.Error(err, "no node API")
		os.Exit(1)
	}

	// spec 005: the platform's CA bundle, the leader's to write
	if caBundle != "" {
		extra, err := trustbundle.ParseSources(caBundleExtra)
		if err != nil {
			logger.Error(err, "--ca-bundle-extra")
			os.Exit(1)
		}
		if err := mgr.Add(&trustbundle.Writer{Reader: mgr.GetAPIReader(), Writer: mgr.GetClient(), Namespace: namespace,
			Name: caBundle, Key: "ca.crt", RootsFile: caBundleRoots, InternalCAFile: filepath.Join(certDir, "ca.crt"),
			Extra: extra, Log: logger.WithName("ca-bundle")}); err != nil {
			logger.Error(err, "no CA bundle writer")
			os.Exit(1)
		}
	}

	// the console (spec 003): every replica serves it when its certificate is mounted
	pool := &console.Pool{Namespace: namespace, Roots: roots.Pool}
	nodes := fleet.New()
	web, err := webconsole.New(func() string {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if p, err := platforms.Find(ctx); err == nil {
			return p.Spec.IdP.Issuer
		}
		return ""
	}, nil)
	if err != nil {
		logger.Error(err, "no web console")
		os.Exit(1)
	}
	if !web.Built() {
		logger.Info("the web console is not built into this binary: its page says how to build it")
	}
	consoleDoor := &console.Door{
		Addr:    consoleAddr,
		CertDir: consoleCertDir,
		Server: &console.Server{Platform: platforms.Find, Reader: mgr.GetClient(),
			Groups: console.ApplyWriter{Client: mgr.GetClient()}, NewGroupTLS: console.GroupTLS(groupIssuer, groupCertTTL),
			Fleet: nodes, Nodes: pool, Web: web,
			Kube: console.KubeClient{Clientset: clientset, Namespace: namespace},
			Mounts: []*console.Mount{console.TresorMount(platforms.Find, roots.Pool),
				console.KistaMount(platforms.Find, roots.Pool)},
			Quack: quackMount(console.QuackMount(console.FrontQuackUpstream(platforms.Find), roots.Pool), logger),
			Log:   logger.WithName("console"), Audit: auditor, Store: store.Store, Applier: mgr.GetClient(),
			// spec 030: the internal CA, the issuer of the operator's serving certificate - what the trust bundle reads
			InternalCAFile: filepath.Join(certDir, "ca.crt")},
		Pool:  pool,
		Watch: watch.New(clientset, namespace, nodes, 15*time.Second).Run,
	}
	// the console waits for its certificate, and stops nothing else: not a readiness check of the operator's
	if err := mgr.Add(consoleDoor); err != nil {
		logger.Error(err, "no console")
		os.Exit(1)
	}
	if !consoleDoor.Configured() {
		logger.Info("the console has no certificate yet: it serves once the Secret hugr-console is mounted",
			"dir", consoleCertDir)
	}

	utilruntime.Must(mgr.AddHealthzCheck("healthz", healthz.Ping))
	// ready once what a node calls answers: a node that finds no orchestrator stops, so a replica is not ready before
	utilruntime.Must(mgr.AddReadyzCheck("node-api", door.Ready))
	if webhooks {
		utilruntime.Must(mgr.AddReadyzCheck("webhook", mgr.GetWebhookServer().StartedChecker()))
	}
	logger.Info("starting", "namespace", namespace)
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		logger.Error(err, "stopped")
		os.Exit(1)
	}
}

// nodeAPI serves the node API over TLS on every replica, its certificate re-read when it rotates.
type nodeAPI struct {
	addr      string
	certDir   string
	handler   http.Handler
	listening atomic.Bool
}

// Ready says whether the node API listens.
func (n *nodeAPI) Ready(*http.Request) error {
	if !n.listening.Load() {
		return errors.New("the node API does not listen yet")
	}
	return nil
}

var _ manager.LeaderElectionRunnable = &nodeAPI{}

func (n *nodeAPI) NeedLeaderElection() bool {
	return false
}

func (n *nodeAPI) Start(ctx context.Context) error {
	watcher, err := certwatcher.New(filepath.Join(n.certDir, "tls.crt"), filepath.Join(n.certDir, "tls.key"))
	if err != nil {
		return err
	}
	go func() {
		_ = watcher.Start(ctx)
	}()
	server := &http.Server{
		Addr:              n.addr,
		Handler:           n.handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: watcher.GetCertificate},
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	listener, err := net.Listen("tcp", n.addr)
	if err != nil {
		return err
	}
	n.listening.Store(true)
	defer n.listening.Store(false)
	if err := server.ServeTLS(listener, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// ownImage is the image and pull policy of this pod's operator container (empty when it cannot be read: the front's
// condition then says so).
func ownImage(clientset kubernetes.Interface, namespace string) (string, string) {
	name := os.Getenv("POD_NAME")
	if name == "" {
		return "", ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pod, err := clientset.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return "", ""
	}
	for _, c := range pod.Spec.Containers {
		if c.Name == "operator" {
			return c.Image, string(c.ImagePullPolicy)
		}
	}
	return "", ""
}

// tresorCredentials reads the headers a tresor secret of type http gives (spec 022's destination; spec 021's sources),
// as the operator: its projected token, tresor at the platform's spec.tresor.host, verified by the platform's CA
// bundle. A refusal says what to do, naming the secret and never a value.
func tresorCredentials(platform func(context.Context) (*v1alpha1.HugrPlatform, error),
	pool func(context.Context) (*x509.CertPool, error), tokenFile string) audit.Credentials {
	return func(ctx context.Context, secret string) (map[string]string, error) {
		p, err := platform(ctx)
		if err != nil {
			return nil, errors.New("the platform is not read")
		}
		roots, err := pool(ctx)
		if err != nil {
			return nil, errors.New("the platform's CA bundle is not read")
		}
		s, err := tresor.New("https://"+p.Spec.Tresor.Host, tokenFile, roots).Secret(ctx, secret)
		switch {
		case errors.Is(err, tresor.ErrNotGranted):
			return nil, fmt.Errorf("the secret %q is not granted to role:%s in tresor", secret,
				p.Spec.Operator.EffectiveTresorRole())
		case errors.Is(err, tresor.ErrNotFound):
			return nil, fmt.Errorf("no secret %q in tresor that role:%s may see", secret,
				p.Spec.Operator.EffectiveTresorRole())
		case err != nil:
			return nil, err
		}
		return tresor.HTTPHeaders(s)
	}
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

// quackMount logs the door's failed forwards: a front unreachable, or its certificate not naming hugr-front.<ns>.svc
func quackMount(m *console.Mount, log logr.Logger) *console.Mount {
	m.Log = log.WithName("console").WithName("quack")
	return m
}

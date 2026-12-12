//go:build envtest

package envtest

import (
	"context"
	"testing"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/hugr-lab/hugr-platform/internal/notices"
)

// spec 023 through a real API server: a node's report on one replica wakes a long poll on another, through the
// ConfigMap and the second replica's watch
func TestPolicyNoticesAcrossReplicas(t *testing.T) {
	env := &envtest.Environment{}
	config, err := env.Start()
	if err != nil {
		t.Fatalf("envtest: %v (run through make test-envtest: it fetches the API server)", err)
	}
	t.Cleanup(func() { _ = env.Stop() })
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	c, err := client.New(config, client.Options{Scheme: scheme})
	must(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	must(t, c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}))
	replica := func() *notices.Relay {
		clientset, err := kubernetes.NewForConfig(config)
		must(t, err)
		r := &notices.Relay{Reader: c, Writer: c, Namespace: ns, Log: logr.Discard()}
		go func() { _ = (&notices.Watch{Relay: r, Clientset: clientset}).Start(ctx) }()
		return r
	}
	a, b := replica(), replica()
	first, _ := b.Wait(ctx, "hugr", nil)
	if first != (notices.Notice{Seq: 0, Version: -1}) {
		t.Fatalf("before any notice: %+v", first)
	}
	got := make(chan notices.Notice, 1)
	go func() {
		wait, stop := context.WithTimeout(ctx, 20*time.Second)
		defer stop()
		n, _ := b.Wait(wait, "hugr", &first.Seq)
		got <- n
	}()
	time.Sleep(200 * time.Millisecond)
	start := time.Now()
	a.Report("hugr", 77)
	select {
	case n := <-got:
		if n != (notices.Notice{Seq: 1, Version: 77}) {
			t.Errorf("replica b answered %+v, want {1 77}", n)
		}
		t.Logf("replica a's report reached replica b's poll in %v", time.Since(start))
	case <-time.After(15 * time.Second):
		t.Fatal("replica b's poll was not woken by replica a's report")
	}
	// and back: b's report reaches a poll on a, counting on from a's sequence
	go func() {
		wait, stop := context.WithTimeout(ctx, 20*time.Second)
		defer stop()
		after := int64(1)
		n, _ := a.Wait(wait, "hugr", &after)
		got <- n
	}()
	time.Sleep(200 * time.Millisecond)
	b.Report("hugr", 78)
	select {
	case n := <-got:
		if n != (notices.Notice{Seq: 2, Version: 78}) {
			t.Errorf("replica a answered %+v, want {2 78}", n)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("replica a's poll was not woken by replica b's report")
	}
}

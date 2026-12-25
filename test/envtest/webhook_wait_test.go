//go:build envtest

package envtest

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"

	"github.com/hugr-lab/hugr-platform/api/v1alpha1"
	"github.com/hugr-lab/hugr-platform/internal/initjob"
)

// the first groups wait for the webhook's CA: against a real API server, the dry run is held while the registration
// names a CA that did not sign the webhook's certificate, passes once it names the right one, and makes nothing
func TestTheWebhookIsWaitedFor(t *testing.T) {
	c := start(t)
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	try := initjob.DryRunGroup(c.client, ns, platform().Name)
	wait := func(limit time.Duration) error {
		limited, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		return initjob.RunWebhook(limited, try, 100*time.Millisecond, log)
	}
	must(t, wait(20*time.Second))

	var list admissionregistrationv1.ValidatingWebhookConfigurationList
	must(t, c.client.List(ctx, &list))
	cas := map[string][][]byte{}
	set := func(ca func(name string, i int) []byte) {
		for n := range list.Items {
			w := &list.Items[n]
			for i := range w.Webhooks {
				w.Webhooks[i].ClientConfig.CABundle = ca(w.Name, i)
			}
			must(t, c.client.Update(ctx, w))
		}
	}
	for _, w := range list.Items {
		for _, h := range w.Webhooks {
			cas[w.Name] = append(cas[w.Name], h.ClientConfig.CABundle)
		}
	}
	set(func(string, int) []byte { return nil }) // as the chart leaves it, before cert-manager's cainjector
	eventually(t, 10*time.Second, "the API server does not trust the webhook", func() bool {
		err := try(ctx)
		return err != nil && strings.Contains(err.Error(), "failed calling webhook")
	})
	if err := wait(2 * time.Second); err == nil {
		t.Fatal("the wait ended while the API server does not trust the webhook")
	}
	set(func(name string, i int) []byte { return cas[name][i] })
	must(t, wait(20*time.Second))

	var groups v1alpha1.HugrNodeGroupList
	must(t, c.client.List(ctx, &groups))
	if len(groups.Items) != 0 {
		t.Errorf("the dry run made %d groups", len(groups.Items))
	}
}

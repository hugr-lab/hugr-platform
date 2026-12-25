package initjob

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/hugr-lab/hugr-platform/api/v1alpha1"
)

// GroupWebhook is the operator's validating webhook of a node group, by its name in the registration
const GroupWebhook = "vhugrnodegroup.platform.hugr.io"

// RunWebhook is the webhook phase: it waits until the operator's webhook judges a node group. Helm creates the first
// groups once the operator is ready, and cert-manager may write the webhook's CA into its registration only after that:
// until then the API server refuses every group (x509: certificate signed by unknown authority) and the install fails.
// `try` asks for a group in a dry run: nothing is made. The webhook's own refusal is its answer.
func RunWebhook(ctx context.Context, try func(context.Context) error, every time.Duration, log *slog.Logger) error {
	last := ""
	for {
		err := try(ctx)
		if err == nil || strings.Contains(err.Error(), fmt.Sprintf("admission webhook %q denied the request", GroupWebhook)) {
			log.Info("the operator's webhook judges a node group")
			return nil
		}
		if ctx.Err() == nil && err.Error() != last {
			last = err.Error()
			log.Info("waiting for the operator's webhook", "answer", last)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("hugr-init: the operator's webhook judges no node group - is cert-manager's cainjector "+
				"running? The last answer: %s", last)
		case <-time.After(every):
		}
	}
}

// ProbeGroup is a group no one asked for, whole enough for the CRD's schema: only ever created in a dry run
func ProbeGroup(namespace, platform string) *v1alpha1.HugrNodeGroup {
	return &v1alpha1.HugrNodeGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "hugr-webhook-probe", Namespace: namespace},
		Spec: v1alpha1.HugrNodeGroupSpec{Platform: platform, Size: "probe",
			Identity: v1alpha1.WorkloadIdentity{ClientID: "probe"},
			TLS:      v1alpha1.TLSSpec{SecretRef: &v1alpha1.SecretRef{Name: "hugr-node-probe"}}},
	}
}

// DryRunGroup asks the API server for the group in a dry run
func DryRunGroup(c client.Client, namespace, platform string) func(context.Context) error {
	return func(ctx context.Context) error {
		return c.Create(ctx, ProbeGroup(namespace, platform), client.DryRunAll)
	}
}

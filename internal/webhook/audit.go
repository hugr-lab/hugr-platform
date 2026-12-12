package webhook

import (
	"context"

	admissionv1 "k8s.io/api/admission/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/hugr-lab/hugr-platform/api/v1alpha1"
	"github.com/hugr-lab/hugr-platform/internal/audit"
)

// AuditPath is where the recording webhook listens: changes nothing judges, recorded only (spec 022).
const AuditPath = "/audit-platform-hugr-io-v1alpha1"

// The recording webhook: a HugrPlatform created, changed or deleted, and a HugrNodeGroup deleted, through the API.
// It only records, so failurePolicy is ignore: while the operator is down nothing is recorded, and nothing is refused
// for it. A group's create and update are recorded by its validating webhook, which keeps failurePolicy fail.
//
// +kubebuilder:webhook:path=/audit-platform-hugr-io-v1alpha1,mutating=false,failurePolicy=ignore,sideEffects=NoneOnDryRun,groups=platform.hugr.io,resources=hugrplatforms,verbs=create;update;delete,versions=v1alpha1,name=ahugrplatform.platform.hugr.io,admissionReviewVersions=v1
// +kubebuilder:webhook:path=/audit-platform-hugr-io-v1alpha1,mutating=false,failurePolicy=ignore,sideEffects=NoneOnDryRun,groups=platform.hugr.io,resources=hugrnodegroups,verbs=delete,versions=v1alpha1,name=ahugrnodegroup.platform.hugr.io,admissionReviewVersions=v1

// Recorder records the changes made through the Kubernetes API, with the API server's user (spec 022).
type Recorder struct {
	Audit *audit.Auditor
	// Operator is the operator's own user (system:serviceaccount:<ns>:<sa>): its writes - the console's, the
	// autoscaler's - are recorded where they are made, as group.* and autoscale, never twice.
	Operator string
	Decoder  admission.Decoder
}

// NewRecorder is a recorder decoding the platform's kinds.
func NewRecorder(scheme *runtime.Scheme, a *audit.Auditor, operator string) *Recorder {
	return &Recorder{Audit: a, Operator: operator, Decoder: admission.NewDecoder(scheme)}
}

// Handle records the change and allows it, always.
func (r *Recorder) Handle(ctx context.Context, req admission.Request) admission.Response {
	var old, new any
	switch req.Kind.Kind {
	case "HugrPlatform":
		old, new = r.decode(req, &v1alpha1.HugrPlatform{}, &v1alpha1.HugrPlatform{})
	case "HugrNodeGroup":
		old, new = r.decode(req, &v1alpha1.HugrNodeGroup{}, &v1alpha1.HugrNodeGroup{})
	default:
		return admission.Allowed("")
	}
	r.Record(ctx, req, old, new, nil)
	return admission.Allowed("")
}

// decode the request's objects into their specs (nil where the operation has none)
func (r *Recorder) decode(req admission.Request, oldObj, newObj runtime.Object) (any, any) {
	var old, new any
	if len(req.OldObject.Raw) > 0 && r.Decoder.DecodeRaw(req.OldObject, oldObj) == nil {
		old = specOf(oldObj)
	}
	if len(req.Object.Raw) > 0 && r.Decoder.DecodeRaw(req.Object, newObj) == nil {
		new = specOf(newObj)
	}
	return old, new
}

func specOf(obj runtime.Object) any {
	switch o := obj.(type) {
	case *v1alpha1.HugrPlatform:
		if o.DeletionTimestamp != nil {
			return nil
		}
		return o.Spec
	case *v1alpha1.HugrNodeGroup:
		if o.DeletionTimestamp != nil {
			return nil
		}
		return o.Spec
	}
	return nil
}

// Record a change of the request's resource as resource.change, with what changed in its spec: refused when the
// validation refused it (err). A dry run, the operator's own write and an update that changes no spec field are not
// recorded.
func (r *Recorder) Record(ctx context.Context, req admission.Request, old, new any, err error) {
	if r == nil || r.Audit == nil {
		return
	}
	if req.DryRun != nil && *req.DryRun {
		return
	}
	if r.Operator != "" && req.UserInfo.Username == r.Operator {
		return
	}
	change := audit.Diff(old, new)
	if req.Operation == admissionv1.Update && len(change) == 0 {
		return
	}
	e := audit.Event{Kind: "resource.change", Actor: audit.Kubernetes, Subject: req.UserInfo.Username,
		Via: audit.ViaAPI, Resource: req.Kind.Kind + "/" + req.Name, Change: change,
		Attrs: []audit.Attr{audit.String("hugr.operation", string(req.Operation))}}
	if req.Kind.Kind == "HugrNodeGroup" {
		e.Group = req.Name
	}
	if err != nil {
		e.Outcome, e.ReasonCode, e.Reason = audit.Refused, "webhook", "the validating webhook refused the change"
	}
	r.Audit.Emit(ctx, e)
}

// requestOf the context the typed validator was called with (the zero request when it carries none: a test's call).
func requestOf(ctx context.Context) admission.Request {
	req, err := admission.RequestFromContext(ctx)
	if err != nil {
		return admission.Request{}
	}
	return req
}

var _ admission.Handler = &Recorder{}

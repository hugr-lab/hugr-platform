package webhook

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/go-logr/logr"
	admissionv1 "k8s.io/api/admission/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/hugr-lab/hugr-platform/api/v1alpha1"
	"github.com/hugr-lab/hugr-platform/internal/audit"
)

const operatorUser = "system:serviceaccount:hugr:hugr-platform"

func recorder(t *testing.T) (*Recorder, *[]audit.Event) {
	t.Helper()
	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)
	a := audit.New(logr.Discard(), nil)
	var events []audit.Event
	a.Tap(func(e audit.Event, _ uint64) { events = append(events, e) })
	return NewRecorder(scheme, a, operatorUser), &events
}

func raw(t *testing.T, obj any) runtime.RawExtension {
	t.Helper()
	data, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	return runtime.RawExtension{Raw: data}
}

func request(kind, name, user string, op admissionv1.Operation) admission.Request {
	return admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
		Kind: metav1.GroupVersionKind{Group: "platform.hugr.io", Version: "v1alpha1", Kind: kind}, Name: name,
		Namespace: "hugr", Operation: op, UserInfo: authenticationv1.UserInfo{Username: user}}}
}

// spec 022: a HugrPlatform change and a group's delete are recorded with the API server's user, and always allowed
func TestRecorderRecordsAndAllows(t *testing.T) {
	r, events := recorder(t)
	before := &v1alpha1.HugrPlatform{TypeMeta: metav1.TypeMeta{APIVersion: "platform.hugr.io/v1alpha1", Kind: "HugrPlatform"},
		ObjectMeta: metav1.ObjectMeta{Name: "hugr", Namespace: "hugr"},
		Spec:       v1alpha1.HugrPlatformSpec{Plan: v1alpha1.PlanSpec{MaxNodes: 4}}}
	after := before.DeepCopy()
	after.Spec.Plan.MaxNodes = 8
	req := request("HugrPlatform", "hugr", "alice@corp", admissionv1.Update)
	req.OldObject, req.Object = raw(t, before), raw(t, after)
	if resp := r.Handle(context.Background(), req); !resp.Allowed {
		t.Fatal("the recording webhook refused a change")
	}
	if len(*events) != 1 {
		t.Fatalf("one record: %+v", *events)
	}
	e := (*events)[0]
	if e.Kind != "resource.change" || e.Actor != audit.Kubernetes || e.Subject != "alice@corp" || e.Via != audit.ViaAPI ||
		e.Resource != "HugrPlatform/hugr" || len(e.Change) != 1 || e.Change[0].Field != "plan.maxNodes" {
		t.Errorf("the record: %+v", e)
	}

	group := &v1alpha1.HugrNodeGroup{TypeMeta: metav1.TypeMeta{APIVersion: "platform.hugr.io/v1alpha1", Kind: "HugrNodeGroup"},
		ObjectMeta: metav1.ObjectMeta{Name: "etl", Namespace: "hugr"}, Spec: v1alpha1.HugrNodeGroupSpec{Replicas: 2}}
	del := request("HugrNodeGroup", "etl", "bob@corp", admissionv1.Delete)
	del.OldObject = raw(t, group)
	if resp := r.Handle(context.Background(), del); !resp.Allowed {
		t.Fatal("a delete refused")
	}
	if e := (*events)[1]; e.Subject != "bob@corp" || e.Group != "etl" || e.Change[0].New != nil {
		t.Errorf("a delete: %+v", e)
	}

	// the operator's own write, a dry run, and an update that changes no spec field: no record
	own := request("HugrPlatform", "hugr", operatorUser, admissionv1.Update)
	own.OldObject, own.Object = raw(t, before), raw(t, after)
	dry := request("HugrPlatform", "hugr", "alice@corp", admissionv1.Update)
	yes := true
	dry.DryRun, dry.OldObject, dry.Object = &yes, raw(t, before), raw(t, after)
	same := request("HugrPlatform", "hugr", "alice@corp", admissionv1.Update)
	same.OldObject, same.Object = raw(t, before), raw(t, before)
	for _, req := range []admission.Request{own, dry, same} {
		if resp := r.Handle(context.Background(), req); !resp.Allowed {
			t.Fatal("refused")
		}
	}
	if len(*events) != 2 {
		t.Errorf("recorded what is not a person's change: %+v", (*events)[2:])
	}
}

// the group's validation records its verdict with the user, and judges as before
func TestValidatorRecordsTheChange(t *testing.T) {
	v := validator(t)
	r, events := recorder(t)
	v.Recorder = r
	ok := &v1alpha1.HugrNodeGroup{ObjectMeta: metav1.ObjectMeta{Name: "etl", Namespace: "hugr"},
		Spec: v1alpha1.HugrNodeGroupSpec{Platform: "hugr", Replicas: 1, Size: "large",
			TLS: v1alpha1.TLSSpec{SecretRef: &v1alpha1.SecretRef{Name: "hugr-node-etl"}}}}
	ctx := admission.NewContextWithRequest(context.Background(), request("HugrNodeGroup", "etl", "carol@corp",
		admissionv1.Create))
	if _, err := v.ValidateCreate(ctx, ok); err != nil {
		t.Fatalf("a group within the plan: %v", err)
	}
	past := ok.DeepCopy()
	past.Spec.Replicas = 100
	if _, err := v.ValidateCreate(ctx, past); err == nil {
		t.Fatal("past the plan is refused, as before")
	}
	if len(*events) != 2 || (*events)[0].Subject != "carol@corp" || (*events)[0].Outcome != audit.Done ||
		(*events)[1].Outcome != audit.Refused || (*events)[1].Reason != "the validating webhook refused the change" {
		t.Errorf("the verdicts recorded with the user: %+v", *events)
	}
	// the operator's own write (the console's, the autoscaler's) is recorded where it is made
	own := admission.NewContextWithRequest(context.Background(), request("HugrNodeGroup", "etl", operatorUser,
		admissionv1.Update))
	grown := ok.DeepCopy()
	grown.Spec.Replicas = 2
	if _, err := v.ValidateUpdate(own, ok, grown); err != nil {
		t.Fatal(err)
	}
	if len(*events) != 2 {
		t.Errorf("the operator's write recorded twice: %+v", (*events)[2:])
	}
}

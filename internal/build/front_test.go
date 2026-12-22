package build

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/hugr-lab/hugr-platform/api/v1alpha1"
	"github.com/hugr-lab/hugr-platform/internal/front/report"
)

func TestFrontObjects(t *testing.T) {
	platform := &v1alpha1.HugrPlatform{}
	platform.Name, platform.Namespace = "hugr", "hugr"
	platform.Spec.Front = &v1alpha1.FrontSpec{FlightPort: 443, QuackPort: 8443}
	if _, err := FrontDeployment(platform, Settings{FrontImage: "img"}); err == nil ||
		!strings.Contains(err.Error(), "CA bundle") {
		t.Errorf("a front without a CA bundle to verify the nodes by: %v", err)
	}
	platform.Spec.CABundle = &v1alpha1.CABundleSpec{ConfigMapRef: v1alpha1.ConfigMapKeyRef{Name: "hugr-ca", Key: "ca.crt"}}
	if _, err := FrontDeployment(platform, Settings{}); err == nil {
		t.Error("a front without an image")
	}
	d, err := FrontDeployment(platform, Settings{FrontImage: "img"})
	if err != nil {
		t.Fatal(err)
	}
	if v := d.Spec.Template.Spec.Volumes; v[0].Secret.SecretName != "hugr-front" || v[1].ConfigMap.Name != "hugr-ca" ||
		v[1].ConfigMap.Items[0].Path != FrontCAFileName {
		t.Errorf("the certificate and the platform's CA bundle: %+v", v)
	}
	if c := d.Spec.Template.Spec.Containers[0]; c.Ports[0].ContainerPort != FlightPort || c.Ports[1].ContainerPort != QuackPort {
		t.Errorf("in the pod the doors listen on the nodes' ports: %+v", c.Ports)
	}
	if *d.Spec.Replicas != 2 || *d.Spec.Template.Spec.TerminationGracePeriodSeconds != FrontDrain+FrontUnready+5 {
		t.Errorf("replicas %d, grace %d", *d.Spec.Replicas, *d.Spec.Template.Spec.TerminationGracePeriodSeconds)
	}
	platform.Spec.Front.CABundle = &v1alpha1.CABundleSpec{ConfigMapRef: v1alpha1.ConfigMapKeyRef{Name: "nodes-ca", Key: "x"}}
	if ca, _ := FrontCABundle(platform); ca.ConfigMapRef.Name != "nodes-ca" {
		t.Error("the front's own bundle wins over the platform's")
	}
	s := FrontService(platform)
	if s.Spec.Type != "ClusterIP" || s.Spec.Ports[0].Port != 443 || s.Spec.Ports[1].Port != 8443 ||
		s.Spec.Ports[0].TargetPort.StrVal != "flight" {
		t.Errorf("the Service maps spec.front's ports onto the pod's: %+v", s.Spec)
	}
	for _, p := range s.Spec.Ports {
		if p.Name == "internal" {
			t.Error("the internal port is in the clients' Service")
		}
	}
}

// TestFrontTelemetry: the platform's destination reaches the front with a token of its own for tresor, never a secret.
func TestFrontTelemetry(t *testing.T) {
	platform := &v1alpha1.HugrPlatform{}
	platform.Name, platform.Namespace = "hugr", "ns"
	platform.Spec.Front = &v1alpha1.FrontSpec{}
	platform.Spec.Tresor.Host = "tresor.ns.svc:8443"
	platform.Spec.CABundle = &v1alpha1.CABundleSpec{ConfigMapRef: v1alpha1.ConfigMapKeyRef{Name: "hugr-ca", Key: "ca.crt"}}
	settings := Settings{FrontImage: "img", TresorAudience: "duckdb-secrets"}
	given := func() (*report.Destination, corev1.PodSpec) {
		t.Helper()
		d, err := FrontDeployment(platform, settings)
		if err != nil {
			t.Fatal(err)
		}
		pod := d.Spec.Template.Spec
		for _, e := range pod.Containers[0].Env {
			if e.Name == report.EnvDestination {
				got, err := report.ParseDestination(e.Value)
				if err != nil {
					t.Fatal(err)
				}
				return got, pod
			}
		}
		return nil, pod
	}
	if d, pod := given(); d != nil || len(pod.Volumes) != 2 {
		t.Errorf("no telemetry: %+v, %d volumes", d, len(pod.Volumes))
	}
	platform.Spec.Telemetry = &v1alpha1.TelemetrySpec{Endpoint: "https://otel:4318", Protocol: "grpc",
		ResourceAttributes: map[string]string{"env": "prod"}}
	d, pod := given()
	if d == nil || d.Endpoint != "https://otel:4318" || d.Protocol != "grpc" || d.Resource["env"] != "prod" ||
		d.Resource["k8s.namespace.name"] != "ns" || d.Resource["hugr.platform"] != "hugr" ||
		d.CAFile != FrontCADir+"/"+FrontCAFileName || d.TokenFile != "" || len(pod.Volumes) != 2 {
		t.Errorf("without a credential: %+v, %d volumes", d, len(pod.Volumes))
	}
	platform.Spec.Telemetry.Auth = "otel"
	platform.Spec.Front.CABundle = &v1alpha1.CABundleSpec{ConfigMapRef: v1alpha1.ConfigMapKeyRef{Name: "nodes", Key: "ca"}}
	d, pod = given()
	if d.Auth != "otel" || d.Tresor != "tresor.ns.svc:8443" || d.TokenFile != FrontTresorDir+"/token" ||
		d.CAFile != FrontPlatformCADir+"/"+FrontCAFileName || len(pod.Volumes) != 4 ||
		len(pod.Containers[0].VolumeMounts) != 4 {
		t.Fatalf("with a credential and two bundles: %+v, %d volumes", d, len(pod.Volumes))
	}
	if token := pod.Volumes[3].Projected.Sources[0].ServiceAccountToken; token.Audience != "duckdb-secrets" {
		t.Errorf("the token's audience: %+v", token)
	}
	settings.TresorAudience = ""
	if d, _ = given(); d == nil || d.TokenFile != "" {
		t.Errorf("no audience: the front is still applied, with no token: %+v", d)
	}
}

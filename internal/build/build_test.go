package build

import (
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	"github.com/hugr-lab/hugr-platform/api/v1alpha1"

	appsv1 "k8s.io/api/apps/v1"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// fixtureExt is the store as a group's pods load from it: a set, and the discovery document's one key
var fixtureExt = Extensions{Set: "v2.0.1-20261212000000-a1b2c3",
	Keys: []string{"sha256:5f5729b0e3d3e7b99f2b4f905f71a1137e02aeba9d43d95f75d446e35ac97b4d"}}

// Fixture is the platform and group of the tests: a large size with a spill volume, a CA bundle, the quack door.
func Fixture() (*v1alpha1.HugrPlatform, *v1alpha1.HugrNodeGroup) {
	platform := &v1alpha1.HugrPlatform{
		ObjectMeta: metav1.ObjectMeta{Name: "hugr", Namespace: "hugr"},
		Spec: v1alpha1.HugrPlatformSpec{
			Node:       v1alpha1.NodeSpec{Image: "ghcr.io/hugr-lab/hugr-node:v0.1.0"},
			IdP:        v1alpha1.IdPSpec{Issuer: "https://login.example/t/v2.0"},
			Tresor:     v1alpha1.TresorSpec{Host: "tresor.example:443", Scope: "api://tresor/.default"},
			Repository: v1alpha1.RepositorySpec{Prefix: "https://kista.example/t/prod"},
			Extensions: v1alpha1.ExtensionsSpec{Storage: v1alpha1.ExtensionStorageSpec{Claim: "hugr-extensions"},
				Sources: []v1alpha1.ExtensionSourceSpec{{Name: "core"},
					{Name: "kista", URL: "https://kista.example/t/prod", Auth: "kista-token"}}},
			CABundle: &v1alpha1.CABundleSpec{ConfigMapRef: v1alpha1.ConfigMapKeyRef{Name: "hugr-ca", Key: "ca.crt"}},
			Sizes: map[string]v1alpha1.SizeSpec{"large": {
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("16"), corev1.ResourceMemory: resource.MustParse("128Gi")},
					Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("128Gi")}},
				Scheduling: v1alpha1.SchedulingSpec{NodeSelector: map[string]string{"agentpool": "e16ds"}},
				Temp:       v1alpha1.TempSpec{Medium: "local", Size: resource.MustParse("600Gi")},
			}},
			Plan: v1alpha1.PlanSpec{MaxNodes: 12, Sizes: []string{"large"}},
		},
	}
	group := &v1alpha1.HugrNodeGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "etl", Namespace: "hugr"},
		Spec: v1alpha1.HugrNodeGroupSpec{
			Platform: "hugr", Replicas: 3, Size: "large",
			Identity:    v1alpha1.WorkloadIdentity{ClientID: "etl-app"},
			Doors:       v1alpha1.DoorsSpec{Quack: true},
			TLS:         v1alpha1.TLSSpec{SecretRef: &v1alpha1.SecretRef{Name: "hugr-node-etl-tls"}},
			RestartedAt: "2026-10-18T12:00:00Z",
		},
	}
	return platform, group
}

func golden(t *testing.T, name string, obj interface{}) {
	t.Helper()
	got, err := yaml.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("testdata", name+".golden.yaml")
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test ./internal/build -update)", err)
	}
	if string(got) != string(want) {
		t.Errorf("%s differs from %s:\n%s", name, path, got)
	}
}

// TestGroupObjects: a group's expansion, golden - the engine's numbers from the Downward API (divisor 1), the spill
// volume, the two projected tokens, restartedAt in the pod template, the doors' certificate.
func TestGroupObjects(t *testing.T) {
	platform, group := Fixture()
	deployment, err := Deployment(platform, group, Settings{OrchestratorURL: "https://hugr-platform.hugr.svc:8443"}, fixtureExt)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "serviceaccount", ServiceAccount(group))
	golden(t, "deployment", deployment)
	golden(t, "service", Service(platform, group))
	golden(t, "pdb", PodDisruptionBudget(group))
	golden(t, "networkpolicy", NetworkPolicy(platform, group))
	// spec 037: with the front's TDS port the nodes have that door too
	platform.Spec.Front = &v1alpha1.FrontSpec{TDSPort: 11433}
	if deployment, err = Deployment(platform, group, Settings{OrchestratorURL: "https://hugr-platform.hugr.svc:8443"}, fixtureExt); err != nil {
		t.Fatal(err)
	}
	golden(t, "deployment-tds", deployment)
	golden(t, "service-tds", Service(platform, group))
	golden(t, "networkpolicy-tds", NetworkPolicy(platform, group))
}

// TestDoorsCertificateByCSI: a group whose doors' certificate the csi-driver issues mounts no Secret; the driver is
// asked for the group's Service names (the operator's, never the editor's), the files are the node's group's, and the
// issuer, its kind and the duration are passed as written.
func TestDoorsCertificateByCSI(t *testing.T) {
	platform, group := Fixture()
	group.Spec.TLS = v1alpha1.TLSSpec{CSI: &v1alpha1.CSICertificate{
		IssuerRef: v1alpha1.IssuerRef{Name: "hugr-internal", Kind: "ClusterIssuer"}, Duration: "720h"}}
	deployment, err := Deployment(platform, group, Settings{}, fixtureExt)
	if err != nil {
		t.Fatal(err)
	}
	var tls *corev1.Volume
	for i, v := range deployment.Spec.Template.Spec.Volumes {
		if v.Secret != nil {
			t.Errorf("the pod mounts the Secret %q", v.Secret.SecretName)
		}
		if v.Name == "tls" {
			tls = &deployment.Spec.Template.Spec.Volumes[i]
		}
	}
	if tls == nil || tls.CSI == nil {
		t.Fatalf("no csi volume for the doors: %+v", tls)
	}
	if tls.CSI.Driver != CSIDriver || tls.CSI.ReadOnly == nil || !*tls.CSI.ReadOnly {
		t.Errorf("driver %q, read-only %v", tls.CSI.Driver, tls.CSI.ReadOnly)
	}
	want := map[string]string{
		"csi.cert-manager.io/issuer-name": "hugr-internal",
		"csi.cert-manager.io/issuer-kind": "ClusterIssuer",
		"csi.cert-manager.io/dns-names":   "hugr-node-etl.hugr.svc,hugr-node-etl.hugr.svc.cluster.local",
		"csi.cert-manager.io/fs-group":    "10001",
		"csi.cert-manager.io/duration":    "720h",
	}
	for k, v := range want {
		if got := tls.CSI.VolumeAttributes[k]; got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if len(tls.CSI.VolumeAttributes) != len(want) {
		t.Errorf("attributes %v, want exactly %v", tls.CSI.VolumeAttributes, want)
	}
	// neither form, or both: no Deployment
	group.Spec.TLS = v1alpha1.TLSSpec{}
	if _, err := Deployment(platform, group, Settings{}, fixtureExt); err == nil {
		t.Error("a group with no doors' certificate is expanded")
	}
	group.Spec.TLS = v1alpha1.TLSSpec{SecretRef: &v1alpha1.SecretRef{Name: "hugr-node-etl-tls"},
		CSI: &v1alpha1.CSICertificate{IssuerRef: v1alpha1.IssuerRef{Name: "hugr-internal"}}}
	if _, err := Deployment(platform, group, Settings{}, fixtureExt); err == nil {
		t.Error("a group with two doors' certificates is expanded")
	}
}

func TestDeploymentRefusesAnUnknownSize(t *testing.T) {
	platform, group := Fixture()
	group.Spec.Size = "huge"
	if _, err := Deployment(platform, group, Settings{}, fixtureExt); err == nil {
		t.Error("a size the platform does not list is expanded")
	}
}

func TestRestartedAtRollsThePods(t *testing.T) {
	platform, group := Fixture()
	before, _ := Deployment(platform, group, Settings{}, fixtureExt)
	group.Spec.RestartedAt = "2026-10-19T08:00:00Z"
	after, _ := Deployment(platform, group, Settings{}, fixtureExt)
	if before.Spec.Template.Annotations[AnnotationRestart] == after.Spec.Template.Annotations[AnnotationRestart] {
		t.Error("a new restartedAt leaves the pod template as it was: nothing would roll")
	}
	group.Spec.RestartedAt = ""
	none, _ := Deployment(platform, group, Settings{}, fixtureExt)
	if _, ok := none.Spec.Template.Annotations[AnnotationRestart]; ok {
		t.Error("an empty restartedAt is written into the template")
	}
}

func TestDocument(t *testing.T) {
	platform, group := Fixture()
	doc := Document(platform, group, "hugr-node-etl-7f9c-x2k8p", platform.EffectiveHeartbeatSeconds())
	if err := doc.Validate(); err != nil {
		t.Fatalf("the document the operator builds is one the node refuses: %v", err)
	}
	golden(t, "document", doc)
	group.Spec.ResourceGroup = "etl-prod"
	if got := Document(platform, group, "p", 15).NodeGroup; got != "etl-prod" {
		t.Errorf("node_group = %q, want the group's resource group", got)
	}
	// spec 033: the sessions' audience, said only by a platform that names one (the golden document has none)
	platform.Spec.Tresor.SessionAudience = "nodes-api"
	if got := Document(platform, group, "p", 15).Tresor.SessionAudience; got != "nodes-api" {
		t.Errorf("tresor.session_audience = %q, want the platform's", got)
	}
	// the interval is the pod's own (its template's), the platform's only for a pod without one
	platform.Spec.Heartbeat.IntervalSeconds = 2
	if got := HeartbeatSeconds(platform, map[string]string{AnnotationHeartbeat: "15"}); got != 15 {
		t.Errorf("interval = %d, want the pod's 15", got)
	}
	if got := HeartbeatSeconds(platform, nil); got != 2 {
		t.Errorf("interval = %d, want the platform's 2", got)
	}
	before, _ := Deployment(platform, group, Settings{}, fixtureExt)
	platform.Spec.Heartbeat.IntervalSeconds = 30
	after, _ := Deployment(platform, group, Settings{}, fixtureExt)
	if before.Spec.Template.Annotations[AnnotationHeartbeat] == after.Spec.Template.Annotations[AnnotationHeartbeat] {
		t.Error("a new interval leaves the pod template as it was: pods would beat at one interval, judged at another")
	}
}

// TestFirstPolicy: the console's client and audience always, the platform's groups' resource groups once each, the
// IdP's URL by default (spec 005, hugr-node spec 015)
func TestFirstPolicy(t *testing.T) {
	platform, group := Fixture()
	if policy, err := FirstPolicy(platform, nil); policy != nil || err != nil {
		t.Fatalf("a platform without a first policy: %v, %v", policy, err)
	}
	platform.Spec.FirstPolicy = &v1alpha1.FirstPolicySpec{
		Issuer: v1alpha1.FirstPolicyIssuer{Name: "corp", Audiences: []string{"api://hugr-tools", "api://hugr"},
			RolesClaim: "roles"},
		Clients: []v1alpha1.FirstPolicyClient{{Name: "dbeaver", ClientID: "dbeaver-app",
			Flows: []v1alpha1.ClientFlow{"authcode", "device"}}},
		Services: []v1alpha1.FirstPolicyService{{Name: "mcp", Namespace: "agents", ServiceAccount: "mcp-server",
			ActFor: []string{"analysts", "engineers"}, Group: "bi-prod"}},
		Administrators: "hugr-admins",
		DefaultGroup:   "etl",
	}
	platform.Spec.ClusterIssuer = &v1alpha1.ClusterIssuerSpec{URL: "https://kubernetes.default.svc.cluster.local", Private: true}
	if _, err := FirstPolicy(platform, nil); err == nil {
		t.Error("a first policy without the console is built")
	}
	platform.Spec.Console = &v1alpha1.ConsoleSpec{ClientID: "console-app",
		Audiences: v1alpha1.ConsoleAudiences{Nodes: "api://hugr", Tresor: "api://tresor"}}
	bi := *group
	bi.Name, bi.Spec.ResourceGroup = "bi", "bi-prod"
	twin := *group
	twin.Name, twin.Spec.ResourceGroup = "etl-twin", "etl" // the same resource group as etl's
	foreign := *group
	foreign.Name, foreign.Spec.Platform = "other", "another-platform"
	policy, err := FirstPolicy(platform, []v1alpha1.HugrNodeGroup{bi, *group, twin, foreign})
	if err != nil {
		t.Fatal(err)
	}
	doc := Document(platform, group, "hugr-node-etl-7f9c-x2k8p", platform.EffectiveHeartbeatSeconds())
	doc.FirstPolicy = policy
	if err := doc.Validate(); err != nil {
		t.Fatalf("the first policy the operator builds is one the node refuses: %v", err)
	}
	golden(t, "document-first-policy", doc)
	platform.Spec.FirstPolicy.DefaultGroup = "missing"
	if _, err := FirstPolicy(platform, []v1alpha1.HugrNodeGroup{*group}); err == nil {
		t.Error("a default group no group serves is built")
	}
}

// TestClusterIssuerMount: only a private cluster issuer puts the API server's token and the cluster's CA into the pods,
// where acl reads them (spec 031, duckdb-acl spec 225)
func TestClusterIssuerMount(t *testing.T) {
	for name, c := range map[string]struct {
		issuer *v1alpha1.ClusterIssuerSpec
		want   bool
	}{
		"none":    {nil, false},
		"public":  {&v1alpha1.ClusterIssuerSpec{URL: "https://oidc.example/x"}, false},
		"private": {&v1alpha1.ClusterIssuerSpec{URL: "https://kubernetes.default.svc", Private: true}, true},
	} {
		platform, group := Fixture()
		platform.Spec.ClusterIssuer = c.issuer
		deployment, err := Deployment(platform, group, Settings{}, fixtureExt)
		if err != nil {
			t.Fatal(err)
		}
		pod := deployment.Spec.Template.Spec
		if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
			t.Errorf("%s: the pod automounts a token", name)
		}
		var volume *corev1.Volume
		for i := range pod.Volumes {
			if pod.Volumes[i].Name == "cluster" {
				volume = &pod.Volumes[i]
			}
		}
		mounted := slices.ContainsFunc(pod.Containers[0].VolumeMounts, func(m corev1.VolumeMount) bool {
			return m.Name == "cluster" && m.MountPath == ClusterDir && m.ReadOnly
		})
		if (volume != nil) != c.want || mounted != c.want {
			t.Errorf("%s: volume %v, mounted %v, want %v", name, volume != nil, mounted, c.want)
		}
		if volume != nil {
			sources := volume.Projected.Sources
			if len(sources) != 2 || sources[0].ServiceAccountToken.Audience != "" || sources[0].ServiceAccountToken.Path != "token" ||
				sources[1].ConfigMap.Name != "kube-root-ca.crt" || sources[1].ConfigMap.Items[0].Path != "ca.crt" {
				t.Errorf("%s: the projection is %+v", name, sources)
			}
		}
	}
}

func TestCheckSize(t *testing.T) {
	platform, _ := Fixture()
	if err := CheckSize(platform, "large"); err != nil {
		t.Errorf("a complete size: %v", err)
	}
	bare := platform.Spec.Sizes["large"]
	bare.Resources.Requests = nil
	platform.Spec.Sizes["bare"] = bare
	if err := CheckSize(platform, "bare"); err == nil {
		t.Error("a size without a CPU request: the node would get HUGR_POD_CPU 0")
	}
}

// spec 021: a node pod loads from the store - its group's set read-only by subPath, the discovery ConfigMap whole and
// read-only, both named in its template - and needs nothing else for its extensions: no credential, no repository
func TestStoreMounts(t *testing.T) {
	platform, group := Fixture()
	d, err := Deployment(platform, group, Settings{}, fixtureExt)
	if err != nil {
		t.Fatal(err)
	}
	pod := d.Spec.Template
	mounts := map[string]corev1.VolumeMount{}
	for _, m := range pod.Spec.Containers[0].VolumeMounts {
		mounts[m.Name] = m
	}
	if m := mounts["extensions"]; m.MountPath != ExtensionsDir || m.SubPath != "sets/"+fixtureExt.Set || !m.ReadOnly {
		t.Errorf("the set: %+v", m)
	}
	if m := mounts["repository"]; m.MountPath != RepositoryDir || m.SubPath != "" || !m.ReadOnly {
		t.Errorf("the discovery folder: %+v", m)
	}
	for _, v := range pod.Spec.Volumes {
		switch v.Name {
		case "extensions":
			if v.PersistentVolumeClaim == nil || v.PersistentVolumeClaim.ClaimName != "hugr-extensions" ||
				!v.PersistentVolumeClaim.ReadOnly {
				t.Errorf("the store's claim: %+v", v)
			}
		case "repository":
			if v.ConfigMap == nil || v.ConfigMap.Name != DiscoveryConfigMap ||
				v.ConfigMap.Items[0].Path != ".well-known/"+DiscoveryKey {
				t.Errorf("the discovery ConfigMap: %+v", v)
			}
		}
	}
	if pod.Annotations[AnnotationExtensionSet] != fixtureExt.Set ||
		pod.Annotations[AnnotationExtensionKeys] != fixtureExt.Keys[0] {
		t.Errorf("the template names the set and the keys: %v", pod.Annotations)
	}
	for _, e := range pod.Spec.Containers[0].Env {
		if strings.Contains(e.Name, "REPOSITOR") && e.Name != "HUGR_REPOSITORY_DIR" || strings.Contains(e.Value, "kista") {
			t.Errorf("an extension source reaches the pod: %s=%s", e.Name, e.Value)
		}
	}
	// a key added is a template change: the groups roll
	rotated := fixtureExt
	rotated.Keys = append(append([]string{}, fixtureExt.Keys...), "sha256:"+strings.Repeat("b", 64))
	next, _ := Deployment(platform, group, Settings{}, rotated)
	if next.Spec.Template.Annotations[AnnotationExtensionKeys] == pod.Annotations[AnnotationExtensionKeys] {
		t.Error("a new key leaves the template as it was")
	}
	for name, ext := range map[string]Extensions{"no set": {Keys: fixtureExt.Keys}, "no key": {Set: "s"}} {
		if _, err := Deployment(platform, group, Settings{}, ext); err == nil {
			t.Errorf("%s: a Deployment is made", name)
		}
	}
	platform.Spec.Extensions.Storage.Claim = ""
	if _, err := Deployment(platform, group, Settings{}, fixtureExt); err == nil {
		t.Error("no store claim: a Deployment is made")
	}
}

// spec 027: a size's threads reach the node as HUGR_POD_THREADS, beside HUGR_POD_CPU; without them the node has none
// (its CPU decides)
func TestSizeThreads(t *testing.T) {
	envOf := func(d *appsv1.Deployment) map[string]string {
		out := map[string]string{}
		for _, c := range d.Spec.Template.Spec.Containers {
			if c.Name != NodeName {
				continue
			}
			for _, e := range c.Env {
				out[e.Name] = e.Value
			}
		}
		return out
	}
	platform, group := Fixture()
	d, err := Deployment(platform, group, Settings{}, fixtureExt)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := envOf(d)["HUGR_POD_THREADS"]; ok {
		t.Error("a size without threads hands the node a thread count")
	}
	size := platform.Spec.Sizes[group.Spec.Size]
	threads := int32(4)
	size.Threads = &threads
	platform.Spec.Sizes[group.Spec.Size] = size
	d, err = Deployment(platform, group, Settings{}, fixtureExt)
	if err != nil {
		t.Fatal(err)
	}
	if got := envOf(d)["HUGR_POD_THREADS"]; got != "4" {
		t.Errorf("HUGR_POD_THREADS: %q, want 4", got)
	}
}

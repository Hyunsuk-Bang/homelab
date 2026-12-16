package edge

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	caasv1alpha1 "github.com/hbang/caas/api/v1alpha1"
)

var cfg = Config{GatewayNamespace: "edge", GatewayName: "edge"}

func TestCovers(t *testing.T) {
	for _, tc := range []struct {
		grant, host string
		want        bool
	}{
		{"bpfsimulator.com", "bpfsimulator.com", true},
		{"bpfsimulator.com", "www.bpfsimulator.com", false},
		{"*.example.com", "app.example.com", true},
		{"*.example.com", "a.b.example.com", true},
		{"*.example.com", "*.app.example.com", true},
		{"*.example.com", "*.example.com", true},
		{"*.example.com", "example.com", false},
		{"*.example.com", "badexample.com", false},
		{"app.example.com", "*.example.com", false},
	} {
		if got := covers(tc.grant, tc.host); got != tc.want {
			t.Errorf("covers(%q, %q) = %v, want %v", tc.grant, tc.host, got, tc.want)
		}
	}
}

func tenantCluster(name string, age time.Duration, hosts ...string) caasv1alpha1.TenantCluster {
	tc := caasv1alpha1.TenantCluster{ObjectMeta: metav1.ObjectMeta{
		Name: name, Namespace: "default",
		CreationTimestamp: metav1.NewTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(-age)),
	}}
	if hosts != nil {
		ing := &caasv1alpha1.IngressSpec{}
		for _, h := range hosts {
			ing.Hostnames = append(ing.Hostnames, caasv1alpha1.Hostname(h))
		}
		tc.Spec.Ingress = ing
	}
	return tc
}

func TestResolveGrantsOlderWins(t *testing.T) {
	older := tenantCluster("old", 48*time.Hour, "shared.example.com", "*.example.com")
	newer := tenantCluster("new", time.Hour, "shared.example.com", "app.example.com")
	none := tenantCluster("plain", 72*time.Hour)
	gone := tenantCluster("gone", 96*time.Hour, "app.example.com")
	gone.DeletionTimestamp = &metav1.Time{Time: time.Now()}

	owned, lost := ResolveGrants([]caasv1alpha1.TenantCluster{newer, none, gone, older})
	oldKey := types.NamespacedName{Namespace: "default", Name: "old"}
	newKey := types.NamespacedName{Namespace: "default", Name: "new"}

	if got := strings.Join(owned[oldKey], ","); got != "shared.example.com,*.example.com" {
		t.Errorf("old owns %q", got)
	}
	// app.example.com isn't a conflict with *.example.com, and the deleting cluster doesn't hold it.
	if got := strings.Join(owned[newKey], ","); got != "app.example.com" {
		t.Errorf("new owns %q", got)
	}
	if got := strings.Join(lost[newKey], ","); got != "shared.example.com" {
		t.Errorf("new lost %q", got)
	}
}

func route(ns, name string, hosts []string, backends ...BackendRef) Route {
	return Route{Namespace: ns, Name: name, Generation: 3, Hostnames: hosts,
		Rules: []Rule{{Backends: backends}}}
}

func lbService(ip string, ready bool, ports ...int32) Service {
	return Service{Type: corev1.ServiceTypeLoadBalancer, LoadBalancerIPs: []string{ip}, Ports: ports, Ready: ready}
}

func baseTenant() Tenant {
	return Tenant{
		Name: "hbang", ControlNamespace: "default", Namespace: "hbang",
		Grants:    []string{"bpfsimulator.com", "*.hbang-k8s.com"},
		Reachable: true,
		Services: map[types.NamespacedName]Service{
			{Namespace: "bpf-simulator", Name: "bpf-simulator"}: lbService("10.100.0.200", true, 8080),
		},
	}
}

func objectsByKind(p Plan) map[string][]*unstructured.Unstructured {
	out := map[string][]*unstructured.Unstructured{}
	for _, o := range p.Objects {
		kind := o.GetKind()
		out[kind] = append(out[kind], o)
	}
	return out
}

func TestBuildPublishesGrantedRoute(t *testing.T) {
	tn := baseTenant()
	tn.Routes = []Route{route("bpf-simulator", "web", []string{"bpfsimulator.com"},
		BackendRef{Kind: "Service", Name: "bpf-simulator", Port: 8080})}
	plan := Build(cfg, tn)

	res := plan.Routes[0]
	if !res.Accepted || !res.ResolvedRefs || !res.Published {
		t.Fatalf("route not published: %+v", res)
	}
	objs := objectsByKind(plan)
	if len(objs["HTTPRoute"]) != 1 || len(objs["Service"]) != 1 || len(objs["EndpointSlice"]) != 1 {
		t.Fatalf("want 1 route, 1 service, 1 slice; got %v", plan.Objects)
	}

	hr := objs["HTTPRoute"][0]
	if hr.GetNamespace() != "hbang" || hr.GetName() != "edge-bpf-simulator-web" {
		t.Errorf("route at %s/%s", hr.GetNamespace(), hr.GetName())
	}
	parent, _, _ := unstructured.NestedSlice(hr.Object, "spec", "parentRefs")
	if p := parent[0].(map[string]any); p["namespace"] != "edge" || p["name"] != "edge" {
		t.Errorf("parentRef %v", p)
	}
	rules, _, _ := unstructured.NestedSlice(hr.Object, "spec", "rules")
	ref := rules[0].(map[string]any)["backendRefs"].([]any)[0].(map[string]any)
	if ref["name"] != "edge-bpf-simulator-bpf-simulator-8080" || ref["port"] != int64(8080) {
		t.Errorf("backendRef %v", ref)
	}

	slice := objs["EndpointSlice"][0]
	if slice.GetLabels()["kubernetes.io/service-name"] != objs["Service"][0].GetName() {
		t.Error("EndpointSlice not linked to its Service")
	}
	if slice.GetLabels()["endpointslice.kubernetes.io/managed-by"] != EndpointSliceManager {
		t.Error("EndpointSlice must carry our managed-by so the EndpointSlice controller leaves it alone")
	}
	eps, _, _ := unstructured.NestedSlice(slice.Object, "endpoints")
	ep := eps[0].(map[string]any)
	if ep["addresses"].([]any)[0] != "10.100.0.200" || ep["conditions"].(map[string]any)["ready"] != true {
		t.Errorf("endpoint %v", ep)
	}
	if _, hasSelector, _ := unstructured.NestedFieldNoCopy(objs["Service"][0].Object, "spec", "selector"); hasSelector {
		t.Error("backend Service must have no selector")
	}
}

func TestBuildHostnames(t *testing.T) {
	backend := BackendRef{Kind: "Service", Name: "bpf-simulator", Port: 8080}
	for _, tc := range []struct {
		name      string
		hosts     []string
		accepted  bool
		published []string
		msg       string
	}{
		{"not granted", []string{"evil.example.org"}, false, nil, "not granted"},
		{"no hostnames", nil, false, nil, "spec.hostnames"},
		{"wildcard grant", []string{"api.hbang-k8s.com"}, true, []string{"api.hbang-k8s.com"}, ""},
		{"partly granted", []string{"bpfsimulator.com", "evil.example.org"}, true, []string{"bpfsimulator.com"}, "evil.example.org"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tn := baseTenant()
			tn.Routes = []Route{route("bpf-simulator", "web", tc.hosts, backend)}
			res := Build(cfg, tn).Routes[0]
			if res.Accepted != tc.accepted || res.Published != tc.accepted {
				t.Fatalf("accepted=%v published=%v: %+v", res.Accepted, res.Published, res)
			}
			if strings.Join(res.Hostnames, ",") != strings.Join(tc.published, ",") {
				t.Errorf("published hostnames %v", res.Hostnames)
			}
			if !strings.Contains(res.AcceptedMessage, tc.msg) {
				t.Errorf("message %q should mention %q", res.AcceptedMessage, tc.msg)
			}
			if !tc.accepted && res.AcceptedReason != ReasonNotAllowedByListeners {
				t.Errorf("reason %q", res.AcceptedReason)
			}
		})
	}
}

func TestBuildBackendProblems(t *testing.T) {
	for _, tc := range []struct {
		name   string
		svc    *Service
		ref    BackendRef
		reason string
	}{
		{"missing service", nil, BackendRef{Kind: "Service", Name: "nope", Port: 80}, ReasonBackendNotFound},
		{"cluster ip", &Service{Type: corev1.ServiceTypeClusterIP, Ports: []int32{80}}, BackendRef{Kind: "Service", Name: "app", Port: 80}, ReasonUnsupportedBackend},
		{"no lb ip yet", &Service{Type: corev1.ServiceTypeLoadBalancer, Ports: []int32{80}}, BackendRef{Kind: "Service", Name: "app", Port: 80}, ReasonUnsupportedBackend},
		{"wrong port", ptr(lbService("10.100.0.201", true, 80)), BackendRef{Kind: "Service", Name: "app", Port: 81}, ReasonBackendNotFound},
		{"other namespace", ptr(lbService("10.100.0.201", true, 80)), BackendRef{Kind: "Service", Namespace: "other", Name: "app", Port: 80}, ReasonRefNotPermitted},
		{"not a service", nil, BackendRef{Group: "example.com", Kind: "Bucket", Name: "app", Port: 80}, ReasonInvalidKind},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tn := baseTenant()
			if tc.svc != nil {
				tn.Services[types.NamespacedName{Namespace: "web", Name: "app"}] = *tc.svc
			}
			tn.Routes = []Route{route("web", "app", []string{"app.hbang-k8s.com"}, tc.ref)}
			plan := Build(cfg, tn)
			res := plan.Routes[0]
			if res.ResolvedRefs || res.ResolvedReason != tc.reason || res.ResolvedMessage == "" {
				t.Errorf("want ResolvedRefs=False/%s with a message, got %+v", tc.reason, res)
			}
			if res.Published || len(plan.Objects) != 0 {
				t.Errorf("nothing should be published, got %d objects", len(plan.Objects))
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

func TestBuildReadiness(t *testing.T) {
	for _, tc := range []struct {
		name      string
		podsReady bool
		reachable bool
		want      bool
	}{
		{"ready", true, true, true},
		{"no ready pods", false, true, false},
		{"tenant unreachable", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tn := baseTenant()
			tn.Reachable = tc.reachable
			tn.Services[types.NamespacedName{Namespace: "bpf-simulator", Name: "bpf-simulator"}] = lbService("10.100.0.200", tc.podsReady, 8080)
			tn.Routes = []Route{route("bpf-simulator", "web", []string{"bpfsimulator.com"},
				BackendRef{Kind: "Service", Name: "bpf-simulator", Port: 8080})}
			slice := objectsByKind(Build(cfg, tn))["EndpointSlice"][0]
			eps, _, _ := unstructured.NestedSlice(slice.Object, "endpoints")
			if got := eps[0].(map[string]any)["conditions"].(map[string]any)["ready"]; got != tc.want {
				t.Errorf("ready = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestBuildSharesBackendsAndReportsIgnoredFields(t *testing.T) {
	tn := baseTenant()
	backend := BackendRef{Kind: "Service", Name: "bpf-simulator", Port: 8080}
	r1 := route("bpf-simulator", "a", []string{"bpfsimulator.com"}, backend)
	r2 := route("bpf-simulator", "b", []string{"www.hbang-k8s.com"}, backend)
	r2.Rules[0].Ignored = []string{"filters"}
	tn.Routes = []Route{r2, r1}
	plan := Build(cfg, tn)

	objs := objectsByKind(plan)
	if len(objs["HTTPRoute"]) != 2 || len(objs["Service"]) != 1 || len(objs["EndpointSlice"]) != 1 {
		t.Fatalf("two routes to one backend should share it: %d routes, %d services, %d slices",
			len(objs["HTTPRoute"]), len(objs["Service"]), len(objs["EndpointSlice"]))
	}
	if plan.Routes[0].Name != "a" {
		t.Error("routes should come out sorted")
	}
	if b := plan.Routes[1]; !b.Published || !strings.Contains(b.ResolvedMessage, "filters") {
		t.Errorf("ignored filters should be reported, not block publishing: %+v", b)
	}
}

func TestParseRouteAndAttachment(t *testing.T) {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "gateway.networking.k8s.io/v1",
		"kind":       "HTTPRoute",
		"metadata":   map[string]any{"name": "web", "namespace": "bpf-simulator", "generation": int64(2)},
		"spec": map[string]any{
			"parentRefs": []any{map[string]any{"name": "edge", "namespace": "caas-edge"}},
			"hostnames":  []any{"bpfsimulator.com"},
			"rules": []any{map[string]any{
				"matches":     []any{map[string]any{"path": map[string]any{"type": "PathPrefix", "value": "/"}}},
				"filters":     []any{map[string]any{"type": "RequestHeaderModifier"}},
				"backendRefs": []any{map[string]any{"name": "bpf-simulator", "port": int64(8080), "weight": int64(5)}},
			}},
		},
	}}
	if !AttachedToEdge(u) {
		t.Fatal("route with parentRef caas-edge/edge should be attached")
	}
	r := ParseRoute(u)
	if r.Generation != 2 || len(r.Rules) != 1 || len(r.Rules[0].Matches) != 1 {
		t.Fatalf("parsed %+v", r)
	}
	b := r.Rules[0].Backends[0]
	if b.Kind != "Service" || b.Name != "bpf-simulator" || b.Port != 8080 || b.Weight == nil || *b.Weight != 5 {
		t.Errorf("backend %+v", b)
	}
	if strings.Join(r.Rules[0].Ignored, ",") != "filters" {
		t.Errorf("ignored %v", r.Rules[0].Ignored)
	}

	// A parentRef without a namespace means the route's own namespace.
	other := u.DeepCopy()
	_ = unstructured.SetNestedSlice(other.Object, []any{map[string]any{"name": "edge"}}, "spec", "parentRefs")
	if AttachedToEdge(other) {
		t.Error("edge in the route's own namespace is not the caas edge Gateway")
	}
	other.SetNamespace(GatewayNamespace)
	if !AttachedToEdge(other) {
		t.Error("a route in caas-edge may omit the parentRef namespace")
	}
}

func TestSetRouteStatusKeepsOthersAndIsIdempotent(t *testing.T) {
	u := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "web", "namespace": "app"},
		"status": map[string]any{"parents": []any{map[string]any{
			"controllerName": "io.cilium/gateway-controller",
			"parentRef":      map[string]any{"name": "other"},
			"conditions":     []any{},
		}}},
	}}
	res := RouteResult{Generation: 4, Accepted: true, AcceptedReason: ReasonAccepted, ResolvedRefs: true, ResolvedReason: ReasonResolvedRefs}
	if !SetRouteStatus(u, res) {
		t.Fatal("first write should change the status")
	}
	parents, _, _ := unstructured.NestedSlice(u.Object, "status", "parents")
	if len(parents) != 2 {
		t.Fatalf("want the other controller's entry kept plus ours, got %d", len(parents))
	}
	if SetRouteStatus(u, res) {
		t.Error("writing the same result twice must report no change (or the watch loops)")
	}
	res.Accepted, res.AcceptedReason = false, ReasonNotAllowedByListeners
	if !SetRouteStatus(u, res) {
		t.Error("a new result should change the status")
	}
	if !ClearRouteStatus(u) {
		t.Error("clear should remove our entry")
	}
	parents, _, _ = unstructured.NestedSlice(u.Object, "status", "parents")
	if len(parents) != 1 || parents[0].(map[string]any)["controllerName"] != "io.cilium/gateway-controller" {
		t.Errorf("only the other controller's entry should remain: %v", parents)
	}
}

func TestGatewayStatusIsIdempotent(t *testing.T) {
	gw := TenantObjects()[2]
	if !SetGatewayStatus(gw, 2) {
		t.Fatal("first write should change the status")
	}
	if SetGatewayStatus(gw, 2) {
		t.Error("same status twice must report no change")
	}
	if !SetGatewayStatus(gw, 3) {
		t.Error("a new attached-route count should change the status")
	}
}

func TestTenantCRDs(t *testing.T) {
	crds, err := TenantCRDs()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range crds {
		names = append(names, c.GetName())
		if c.GetKind() != "CustomResourceDefinition" {
			t.Errorf("%s is a %s", c.GetName(), c.GetKind())
		}
	}
	want := "gatewayclasses.gateway.networking.k8s.io,gateways.gateway.networking.k8s.io,httproutes.gateway.networking.k8s.io"
	if strings.Join(names, ",") != want {
		t.Errorf("CRDs %v", names)
	}
}

func TestObjectName(t *testing.T) {
	if got := objectName("edge", "bpf-simulator", "web.v2"); got != "edge-bpf-simulator-web-v2" {
		t.Errorf("got %q", got)
	}
	long := objectName("edge", strings.Repeat("a", 40), strings.Repeat("b", 40))
	if len(long) > 63 || long != objectName("edge", strings.Repeat("a", 40), strings.Repeat("b", 40)) {
		t.Errorf("long names must fit 63 chars and be stable: %q", long)
	}
	if long == objectName("edge", strings.Repeat("a", 40), strings.Repeat("b", 39)+"c") {
		t.Error("different long names must stay different")
	}
}

func TestParseGatewayRef(t *testing.T) {
	if _, on, err := ParseGatewayRef(""); on || err != nil {
		t.Error("empty disables the edge")
	}
	if c, on, err := ParseGatewayRef("edge/edge"); !on || err != nil || c.GatewayNamespace != "edge" || c.GatewayName != "edge" {
		t.Errorf("got %+v %v %v", c, on, err)
	}
	for _, bad := range []string{"edge", "/edge", "edge/", "a/b/c"} {
		if _, _, err := ParseGatewayRef(bad); err == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
}

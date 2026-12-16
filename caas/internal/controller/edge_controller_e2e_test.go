package controller

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	caasv1alpha1 "github.com/hbang/caas/api/v1alpha1"
	"github.com/hbang/caas/internal/edge"
)

// TestEdgeEndToEnd runs the edge controller between two real API servers: one plays the
// management cluster (caas + Gateway API CRDs), the other a tenant (empty). It checks what the
// unit tests can't: that the objects and statuses the edge writes pass the real schemas, and
// that tenant changes flow through the watches.
func TestEdgeEndToEnd(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("needs envtest binaries (KUBEBUILDER_ASSETS)")
	}
	if os.Getenv("EDGE_E2E_LOGS") != "" {
		ctrl.SetLogger(zap.New(zap.WriteTo(os.Stderr), zap.UseDevMode(true)))
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mgmtEnv := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "config", "crd", "bases"), filepath.Join("..", "edge", "crds")},
		ErrorIfCRDPathMissing: true,
	}
	mgmtCfg, err := mgmtEnv.Start()
	must(t, err)
	defer func() { _ = mgmtEnv.Stop() }()
	tenantEnv := &envtest.Environment{}
	tenantCfg, err := tenantEnv.Start()
	must(t, err)
	defer func() { _ = tenantEnv.Stop() }()

	scheme := runtime.NewScheme()
	must(t, clientgoscheme.AddToScheme(scheme))
	must(t, caasv1alpha1.AddToScheme(scheme))
	mc, err := client.New(mgmtCfg, client.Options{Scheme: scheme})
	must(t, err)
	tcl, err := client.New(tenantCfg, client.Options{Scheme: scheme})
	must(t, err)

	mgr, err := ctrl.NewManager(mgmtCfg, ctrl.Options{
		Scheme: scheme, Metrics: metricsserver.Options{BindAddress: "0"}, HealthProbeBindAddress: "0",
	})
	must(t, err)
	r := &EdgeReconciler{
		Client: mgr.GetClient(), Scheme: scheme,
		Config:   edge.Config{GatewayNamespace: "edge", GatewayName: "edge"},
		Registry: &edge.Registry{Scheme: scheme},
	}
	must(t, r.SetupWithManager(mgr))
	go func() { _ = mgr.Start(ctx) }()

	// Management side: what the TenantCluster reconciler would have made.
	must(t, mc.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "cluster-hbang", Labels: map[string]string{
		caasv1alpha1.LabelCluster: "hbang", caasv1alpha1.LabelControlNamespace: "default",
	}}}))
	must(t, mc.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "hbang-kubeconfig", Namespace: "cluster-hbang"},
		Data:       map[string][]byte{"value": kubeconfigFor(t, tenantCfg)},
	}))
	tc := &caasv1alpha1.TenantCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "hbang", Namespace: "default"},
		Spec: caasv1alpha1.TenantClusterSpec{
			KubernetesVersion: "v1.34.3",
			ControlPlane:      caasv1alpha1.ControlPlaneSpec{Replicas: 1},
			Workers:           []caasv1alpha1.WorkerPool{{Name: "w", SourceNode: "lab01", TemplateID: 106, Replicas: 1, Cores: 2, MemoryMiB: 4096, DiskGiB: 40}},
			Ingress:           &caasv1alpha1.IngressSpec{Hostnames: []caasv1alpha1.Hostname{"bpfsimulator.com", "*.hbang-k8s.com"}},
		},
	}
	must(t, mc.Create(ctx, tc))

	// Tenant side: a LoadBalancer Service with one ready endpoint.
	must(t, tcl.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "app"}}))
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "app"},
		Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer, Selector: map[string]string{"app": "web"},
			Ports: []corev1.ServicePort{{Port: 8080}}},
	}
	must(t, tcl.Create(ctx, svc))
	svc.Status.LoadBalancer.Ingress = []corev1.LoadBalancerIngress{{IP: "10.100.0.200"}}
	must(t, tcl.Status().Update(ctx, svc))
	ready := true
	must(t, tcl.Create(ctx, &discoveryv1.EndpointSlice{
		ObjectMeta:  metav1.ObjectMeta{Name: "web-1", Namespace: "app", Labels: map[string]string{discoveryv1.LabelServiceName: "web"}},
		AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints:   []discoveryv1.Endpoint{{Addresses: []string{"10.244.0.5"}, Conditions: discoveryv1.EndpointConditions{Ready: &ready}}},
		Ports:       []discoveryv1.EndpointPort{{Port: ptrTo(int32(8080))}},
	}))

	// The edge installs the Gateway API CRDs and its Gateway into the tenant; an app route
	// can be created once they exist.
	webRoute := httpRoute("app", "web", []any{"bpfsimulator.com"}, "web")
	eventually(t, "create the tenant HTTPRoute (needs the CRDs the edge installs)", func() error {
		return tcl.Create(ctx, webRoute.DeepCopy())
	})
	gw := &unstructured.Unstructured{}
	gw.SetGroupVersionKind(edge.GVKGateway)
	eventually(t, "tenant Gateway caas-edge/edge exists", func() error {
		return tcl.Get(ctx, types.NamespacedName{Namespace: edge.GatewayNamespace, Name: edge.GatewayName}, gw)
	})

	// Published on the management side, pointing at the live LoadBalancer IP.
	eventually(t, "management HTTPRoute published", func() error {
		pub := &unstructured.Unstructured{}
		pub.SetGroupVersionKind(edge.GVKHTTPRoute)
		if err := mc.Get(ctx, types.NamespacedName{Namespace: "cluster-hbang", Name: "edge-app-web"}, pub); err != nil {
			return err
		}
		hosts, _, _ := unstructured.NestedStringSlice(pub.Object, "spec", "hostnames")
		if len(hosts) != 1 || hosts[0] != "bpfsimulator.com" {
			return fmt.Errorf("hostnames %v", hosts)
		}
		return nil
	})
	sliceIs := func(ip string, wantReady bool) func() error {
		return func() error {
			s := &discoveryv1.EndpointSlice{}
			if err := mc.Get(ctx, types.NamespacedName{Namespace: "cluster-hbang", Name: "edge-app-web-8080"}, s); err != nil {
				return err
			}
			if len(s.Endpoints) != 1 || s.Endpoints[0].Addresses[0] != ip ||
				s.Endpoints[0].Conditions.Ready == nil || *s.Endpoints[0].Conditions.Ready != wantReady {
				return fmt.Errorf("endpoints %+v", s.Endpoints)
			}
			return nil
		}
	}
	eventually(t, "EndpointSlice holds the LB IP, ready", sliceIs("10.100.0.200", true))

	// Status went back to the tenant route, and onto the TenantCluster.
	eventually(t, "tenant route Accepted", routeCondition(ctx, tcl, "app", "web", "Accepted", metav1.ConditionTrue))
	eventually(t, "TenantCluster EdgeReady", func() error {
		got := &caasv1alpha1.TenantCluster{}
		if err := mc.Get(ctx, client.ObjectKeyFromObject(tc), got); err != nil {
			return err
		}
		c := meta.FindStatusCondition(got.Status.Conditions, caasv1alpha1.ConditionEdgeReady)
		if c == nil || c.Status != metav1.ConditionTrue || got.Status.Edge == nil || len(got.Status.Edge.Routes) != 1 || !got.Status.Edge.Routes[0].Published {
			return fmt.Errorf("condition %+v, edge %+v", c, got.Status.Edge)
		}
		return nil
	})

	// The tenant changes things; the edge follows through its watches.
	must(t, tcl.Get(ctx, client.ObjectKeyFromObject(svc), svc))
	svc.Status.LoadBalancer.Ingress = []corev1.LoadBalancerIngress{{IP: "10.100.0.201"}}
	must(t, tcl.Status().Update(ctx, svc))
	eventually(t, "EndpointSlice follows the new LB IP", sliceIs("10.100.0.201", true))

	slice := &discoveryv1.EndpointSlice{}
	must(t, tcl.Get(ctx, types.NamespacedName{Namespace: "app", Name: "web-1"}, slice))
	notReady := false
	slice.Endpoints[0].Conditions.Ready = &notReady
	must(t, tcl.Update(ctx, slice))
	eventually(t, "EndpointSlice not ready when no pod is", sliceIs("10.100.0.201", false))

	// A hostname that isn't granted is refused in the route's status and never published.
	must(t, tcl.Create(ctx, httpRoute("app", "evil", []any{"evil.example.org"}, "web")))
	eventually(t, "ungranted route refused", routeCondition(ctx, tcl, "app", "evil", "Accepted", metav1.ConditionFalse))
	pub := &unstructured.Unstructured{}
	pub.SetGroupVersionKind(edge.GVKHTTPRoute)
	if err := mc.Get(ctx, types.NamespacedName{Namespace: "cluster-hbang", Name: "edge-app-evil"}, pub); err == nil {
		t.Error("an ungranted route must not be published")
	}

	// Opting out removes everything from the management side.
	must(t, mc.Get(ctx, client.ObjectKeyFromObject(tc), tc))
	tc.Spec.Ingress = nil
	must(t, mc.Update(ctx, tc))
	eventually(t, "published objects pruned", func() error {
		svcs := &corev1.ServiceList{}
		if err := mc.List(ctx, svcs, client.InNamespace("cluster-hbang"), client.MatchingLabels{edge.LabelManagedBy: edge.ManagedBy}); err != nil {
			return err
		}
		if len(svcs.Items) != 0 {
			return fmt.Errorf("%d edge Services left", len(svcs.Items))
		}
		return nil
	})
}

func httpRoute(ns, name string, hosts []any, backend string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": name, "namespace": ns},
		"spec": map[string]any{
			"parentRefs": []any{map[string]any{"name": edge.GatewayName, "namespace": edge.GatewayNamespace}},
			"hostnames":  hosts,
			"rules":      []any{map[string]any{"backendRefs": []any{map[string]any{"name": backend, "port": int64(8080)}}}},
		},
	}}
	u.SetGroupVersionKind(edge.GVKHTTPRoute)
	return u
}

func routeCondition(ctx context.Context, c client.Client, ns, name, condType string, want metav1.ConditionStatus) func() error {
	return func() error {
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(edge.GVKHTTPRoute)
		if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, u); err != nil {
			return err
		}
		parents, _, _ := unstructured.NestedSlice(u.Object, "status", "parents")
		for _, p := range parents {
			m := p.(map[string]any)
			if m["controllerName"] != edge.ControllerName {
				continue
			}
			conds, _ := m["conditions"].([]any)
			for _, raw := range conds {
				cm := raw.(map[string]any)
				if cm["type"] == condType && cm["status"] == string(want) {
					return nil
				}
			}
			return fmt.Errorf("conditions %v", conds)
		}
		return fmt.Errorf("no caas edge status yet")
	}
}

// kubeconfigFor turns an envtest rest.Config into kubeconfig bytes, like the CAPI Secret holds.
func kubeconfigFor(t *testing.T, cfg *rest.Config) []byte {
	kc := clientcmdapi.NewConfig()
	kc.Clusters["tenant"] = &clientcmdapi.Cluster{Server: cfg.Host, CertificateAuthorityData: cfg.CAData}
	kc.AuthInfos["tenant"] = &clientcmdapi.AuthInfo{ClientCertificateData: cfg.CertData, ClientKeyData: cfg.KeyData, Token: cfg.BearerToken}
	kc.Contexts["tenant"] = &clientcmdapi.Context{Cluster: "tenant", AuthInfo: "tenant"}
	kc.CurrentContext = "tenant"
	data, err := clientcmd.Write(*kc)
	must(t, err)
	return data
}

func eventually(t *testing.T, what string, f func() error) {
	t.Helper()
	var last error
	err := wait.PollUntilContextTimeout(context.Background(), 250*time.Millisecond, 45*time.Second, true,
		func(context.Context) (bool, error) {
			last = f()
			return last == nil, nil
		})
	if err != nil {
		t.Fatalf("%s: %v (last: %v)", what, err, last)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func ptrTo[T any](v T) *T { return &v }

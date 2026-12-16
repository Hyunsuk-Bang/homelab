package controller

import (
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"

	caasv1alpha1 "github.com/hbang/caas/api/v1alpha1"
	"github.com/hbang/caas/internal/edge"
	"github.com/hbang/caas/internal/render"
)

const (
	// edgeResync re-checks every tenant periodically to repair drift nobody announced.
	edgeResync = 5 * time.Minute
	// edgeRetry is the wait after a tenant problem (unreachable, not provisioned yet, ...).
	edgeRetry = 30 * time.Second
	// tenantTimeout bounds each round of calls to a tenant API server.
	tenantTimeout = 20 * time.Second
)

var gvkCRD = schema.GroupVersionKind{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition"}

// EdgeReconciler publishes tenant HTTPRoutes on the management cluster's edge Gateway (see
// internal/edge). It reconciles TenantClusters that have spec.ingress, separately from the
// TenantCluster reconciler, and only writes its own condition (EdgeReady) and status.edge.
type EdgeReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Config   edge.Config
	Registry *edge.Registry

	controller controller.Controller
}

// +kubebuilder:rbac:groups=gateway.networking.k8s.io,resources=httproutes,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=discovery.k8s.io,resources=endpointslices,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=namespaces,verbs=get;list;watch;patch

func (r *EdgeReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	tc := &caasv1alpha1.TenantCluster{}
	if err := r.Get(ctx, req.NamespacedName, tc); err != nil {
		if apierrors.IsNotFound(err) {
			r.Registry.Stop(req.NamespacedName) // its namespace, and our objects in it, are going too
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	ns := render.ClusterNamespace(tc)

	if tc.Spec.Ingress == nil || !tc.DeletionTimestamp.IsZero() {
		if err := r.disable(ctx, tc, ns); err != nil {
			return conflictRetry(err)
		}
		return ctrl.Result{}, nil
	}

	// The tenant's admin kubeconfig, written by Kamaji/CAPI once the control plane is up.
	sec := &corev1.Secret{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: ns, Name: tc.Name + "-kubeconfig"}, sec); err != nil || len(sec.Data["value"]) == 0 {
		if err != nil && !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		return r.retry(ctx, tc, "WaitingForControlPlane", "The tenant has no kubeconfig yet; the edge connects once the control plane is up.")
	}
	conn, fresh, err := r.Registry.Get(req.NamespacedName, sec.Data["value"], sec.ResourceVersion)
	if err != nil {
		return r.retry(ctx, tc, "TenantConnectFailed", err.Error())
	}

	tctx, cancel := context.WithTimeout(ctx, tenantTimeout)
	defer cancel()
	if err := conn.Reachable(tctx); err != nil {
		// Keep the published routes but stop sending traffic: the edge answers 503 at once
		// instead of every request timing out against a dead tenant.
		if perr := r.markUnready(ctx, tc, ns); perr != nil {
			log.Error(perr, "marking edge endpoints not ready")
		}
		return r.retry(ctx, tc, "TenantUnreachable", fmt.Sprintf("The tenant API server didn't answer (%v); its published routes are marked not ready.", err))
	}

	if err := r.ensureTenant(tctx, conn); err != nil {
		return r.retry(ctx, tc, "TenantSetupFailed", err.Error())
	}
	if fresh || !conn.Watching {
		if err := r.watchTenant(conn, req.NamespacedName); err != nil {
			return ctrl.Result{}, err
		}
		conn.Watching = true
	}

	// Which hostnames this tenant owns, after conflicts with other tenants.
	all := &caasv1alpha1.TenantClusterList{}
	if err := r.List(ctx, all); err != nil {
		return ctrl.Result{}, err
	}
	owned, lost := edge.ResolveGrants(all.Items)

	routes, state, err := r.readTenant(tctx, conn, tc, ns, owned[req.NamespacedName])
	if err != nil {
		return r.retry(ctx, tc, "TenantReadFailed", err.Error())
	}
	plan := edge.Build(r.Config, state)

	// Management side: label the namespace for the edge Gateway, apply, prune.
	if err := r.labelNamespace(ctx, ns, true); err != nil {
		return ctrl.Result{}, err
	}
	desired := map[string]bool{}
	for _, o := range plan.Objects {
		if err := r.Patch(ctx, o, client.Apply, client.FieldOwner(edge.FieldOwner), client.ForceOwnership); err != nil {
			return ctrl.Result{}, fmt.Errorf("apply %s %s: %w", o.GetKind(), o.GetName(), err)
		}
		desired[o.GetKind()+"/"+o.GetName()] = true
	}
	if err := r.prune(ctx, tc, ns, desired); err != nil {
		return ctrl.Result{}, err
	}

	// Tenant side: route, Gateway and GatewayClass status.
	if err := r.writeTenantStatus(tctx, conn, routes, plan); err != nil {
		return conflictRetry(err)
	}

	cond, reason, msg := edgeSummary(plan, lost[req.NamespacedName])
	if err := r.setEdgeStatus(ctx, tc, plan.Routes, cond, reason, msg); err != nil {
		return conflictRetry(err)
	}
	return ctrl.Result{RequeueAfter: edgeResync}, nil
}

// retry records why the edge is waiting on a tenant, logs it, and tries again after edgeRetry.
// A failed status write is returned as the error instead (controller-runtime ignores the
// delay when there is an error).
func (r *EdgeReconciler) retry(ctx context.Context, tc *caasv1alpha1.TenantCluster, reason, msg string) (ctrl.Result, error) {
	logf.FromContext(ctx).Info("edge waiting on tenant", "reason", reason, "message", msg)
	if err := r.setEdgeStatus(ctx, tc, nil, metav1.ConditionFalse, reason, msg); err != nil {
		return conflictRetry(err)
	}
	return ctrl.Result{RequeueAfter: edgeRetry}, nil
}

// conflictRetry turns an optimistic-lock conflict (another writer updated the object first) into
// a quick, quiet retry; other errors go back to controller-runtime as errors.
func conflictRetry(err error) (ctrl.Result, error) {
	if apierrors.IsConflict(err) {
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	return ctrl.Result{}, err
}

// ensureTenant installs what apps attach routes to: the Gateway API CRDs if missing (never
// upgraded: a tenant may run newer ones), then the caas-edge namespace, GatewayClass, Gateway.
func (r *EdgeReconciler) ensureTenant(ctx context.Context, conn *edge.TenantConn) error {
	crds, err := edge.TenantCRDs()
	if err != nil {
		return err
	}
	c := conn.Cluster.GetClient()
	for _, crd := range crds {
		existing := &unstructured.Unstructured{}
		existing.SetGroupVersionKind(gvkCRD)
		err := conn.Cluster.GetAPIReader().Get(ctx, types.NamespacedName{Name: crd.GetName()}, existing)
		switch {
		case apierrors.IsNotFound(err):
			if err := c.Create(ctx, crd, client.FieldOwner(edge.FieldOwner)); err != nil && !apierrors.IsAlreadyExists(err) {
				return fmt.Errorf("install CRD %s in the tenant: %w", crd.GetName(), err)
			}
		case err != nil:
			return fmt.Errorf("read CRD %s in the tenant: %w", crd.GetName(), err)
		}
	}
	for _, o := range edge.TenantObjects() {
		if err := c.Patch(ctx, o, client.Apply, client.FieldOwner(edge.FieldOwner), client.ForceOwnership); err != nil {
			return fmt.Errorf("apply %s %s in the tenant: %w", o.GetKind(), o.GetName(), err)
		}
	}
	return nil
}

// watchTenant makes tenant HTTPRoute, Service and EndpointSlice changes reconcile the
// TenantCluster. Sources added to a running controller start at once; an HTTPRoute watch
// added before its CRD exists keeps retrying until it does.
func (r *EdgeReconciler) watchTenant(conn *edge.TenantConn, key types.NamespacedName) error {
	toCluster := handler.EnqueueRequestsFromMapFunc(func(context.Context, client.Object) []reconcile.Request {
		return []reconcile.Request{{NamespacedName: key}}
	})
	route := &unstructured.Unstructured{}
	route.SetGroupVersionKind(edge.GVKHTTPRoute)
	cache := conn.Cluster.GetCache()
	for _, src := range []source.Source{
		// Spec changes only: our own status writes must not loop back.
		source.Kind[client.Object](cache, route, toCluster, predicate.GenerationChangedPredicate{}),
		// LoadBalancer IPs live in Service status, readiness in EndpointSlices: all events.
		source.Kind[client.Object](cache, &corev1.Service{}, toCluster),
		source.Kind[client.Object](cache, &discoveryv1.EndpointSlice{}, toCluster),
	} {
		if err := r.controller.Watch(src); err != nil {
			return err
		}
	}
	return nil
}

// readTenant lists the routes attached to the caas edge Gateway and the Services they use.
func (r *EdgeReconciler) readTenant(ctx context.Context, conn *edge.TenantConn, tc *caasv1alpha1.TenantCluster, ns string, grants []string) ([]unstructured.Unstructured, edge.Tenant, error) {
	c := conn.Cluster.GetClient()
	state := edge.Tenant{
		Name: tc.Name, ControlNamespace: tc.Namespace, Namespace: ns,
		Grants: grants, Services: map[types.NamespacedName]edge.Service{}, Reachable: true,
	}

	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(edge.GVKHTTPRoute.GroupVersion().WithKind("HTTPRouteList"))
	if err := c.List(ctx, list); err != nil {
		return nil, state, fmt.Errorf("list tenant HTTPRoutes: %w", err)
	}
	var attached []unstructured.Unstructured
	for _, u := range list.Items {
		if !edge.AttachedToEdge(&u) {
			continue
		}
		attached = append(attached, u)
		route := edge.ParseRoute(&u)
		state.Routes = append(state.Routes, route)
		for _, rule := range route.Rules {
			for _, b := range rule.Backends {
				key := types.NamespacedName{Namespace: route.Namespace, Name: b.Name}
				if b.Namespace != "" && b.Namespace != route.Namespace {
					continue
				}
				if _, done := state.Services[key]; done {
					continue
				}
				svc, ok, err := readService(ctx, c, key)
				if err != nil {
					return nil, state, err
				}
				if ok {
					state.Services[key] = svc
				}
			}
		}
	}
	return attached, state, nil
}

func readService(ctx context.Context, c client.Client, key types.NamespacedName) (edge.Service, bool, error) {
	svc := &corev1.Service{}
	if err := c.Get(ctx, key, svc); err != nil {
		if apierrors.IsNotFound(err) {
			return edge.Service{}, false, nil
		}
		return edge.Service{}, false, fmt.Errorf("read tenant Service %s: %w", key, err)
	}
	out := edge.Service{Type: svc.Spec.Type}
	for _, p := range svc.Spec.Ports {
		out.Ports = append(out.Ports, p.Port)
	}
	for _, in := range svc.Status.LoadBalancer.Ingress {
		if in.IP != "" {
			out.LoadBalancerIPs = append(out.LoadBalancerIPs, in.IP)
		}
	}
	slices := &discoveryv1.EndpointSliceList{}
	if err := c.List(ctx, slices, client.InNamespace(key.Namespace),
		client.MatchingLabels{discoveryv1.LabelServiceName: key.Name}); err != nil {
		return edge.Service{}, false, fmt.Errorf("read tenant endpoints for %s: %w", key, err)
	}
	for _, s := range slices.Items {
		for _, ep := range s.Endpoints {
			// A nil ready condition means ready (EndpointSlice API).
			if ep.Conditions.Ready == nil || *ep.Conditions.Ready {
				out.Ready = true
			}
		}
	}
	return out, true, nil
}

// writeTenantStatus records each route's result, then the Gateway and GatewayClass status.
func (r *EdgeReconciler) writeTenantStatus(ctx context.Context, conn *edge.TenantConn, routes []unstructured.Unstructured, plan edge.Plan) error {
	c := conn.Cluster.GetClient()
	results := map[string]edge.RouteResult{}
	for _, res := range plan.Routes {
		results[res.Namespace+"/"+res.Name] = res
	}
	for i := range routes {
		u := routes[i].DeepCopy() // never mutate the cache's copy
		res, ok := results[u.GetNamespace()+"/"+u.GetName()]
		if !ok || !edge.SetRouteStatus(u, res) {
			continue
		}
		if err := c.Status().Update(ctx, u); err != nil {
			return fmt.Errorf("update status of tenant HTTPRoute %s/%s: %w", u.GetNamespace(), u.GetName(), err)
		}
	}

	gw := &unstructured.Unstructured{}
	gw.SetGroupVersionKind(edge.GVKGateway)
	if err := c.Get(ctx, types.NamespacedName{Namespace: edge.GatewayNamespace, Name: edge.GatewayName}, gw); err != nil {
		return fmt.Errorf("read tenant Gateway: %w", err)
	}
	gw = gw.DeepCopy()
	if edge.SetGatewayStatus(gw, len(routes)) {
		if err := c.Status().Update(ctx, gw); err != nil {
			return fmt.Errorf("update tenant Gateway status: %w", err)
		}
	}

	class := &unstructured.Unstructured{}
	class.SetGroupVersionKind(edge.GVKGatewayClass)
	if err := c.Get(ctx, types.NamespacedName{Name: edge.GatewayClassName}, class); err != nil {
		return fmt.Errorf("read tenant GatewayClass: %w", err)
	}
	class = class.DeepCopy()
	if edge.SetConditions(class, edge.GatewayClassConditions()) {
		if err := c.Status().Update(ctx, class); err != nil {
			return fmt.Errorf("update tenant GatewayClass status: %w", err)
		}
	}
	return nil
}

// edgeSummary turns a plan into the EdgeReady condition.
func edgeSummary(plan edge.Plan, lost []string) (metav1.ConditionStatus, string, string) {
	var unpublished []string
	published := 0
	for _, r := range plan.Routes {
		if r.Published {
			published++
		} else {
			unpublished = append(unpublished, r.Namespace+"/"+r.Name)
		}
	}
	switch {
	case len(lost) > 0:
		return metav1.ConditionFalse, "HostnameConflict", fmt.Sprintf(
			"Granted to an older TenantCluster, so not published here: %s.", strings.Join(lost, ", "))
	case len(unpublished) > 0:
		return metav1.ConditionFalse, "RoutesNotPublished", fmt.Sprintf(
			"Not published: %s. See status.edge.routes, or the routes' status in the tenant.", strings.Join(unpublished, ", "))
	case len(plan.Routes) == 0:
		return metav1.ConditionTrue, "NoRoutes", fmt.Sprintf(
			"No HTTPRoutes are attached to %s/%s in the tenant yet.", edge.GatewayNamespace, edge.GatewayName)
	}
	return metav1.ConditionTrue, "Published", fmt.Sprintf("%d route(s) published on the edge.", published)
}

// setEdgeStatus writes status.edge and the EdgeReady condition, only when they changed. The
// optimistic lock keeps it from overwriting a concurrent update by the TenantCluster
// reconciler (both write the conditions list).
func (r *EdgeReconciler) setEdgeStatus(ctx context.Context, tc *caasv1alpha1.TenantCluster, routes []edge.RouteResult, status metav1.ConditionStatus, reason, msg string) error {
	base := tc.DeepCopy()
	if routes != nil || tc.Status.Edge == nil {
		es := &caasv1alpha1.EdgeStatus{}
		for _, res := range routes {
			es.Routes = append(es.Routes, caasv1alpha1.EdgeRoute{
				Namespace: res.Namespace, Name: res.Name, Hostnames: res.Hostnames,
				Published: res.Published, Message: res.Summary(),
			})
		}
		tc.Status.Edge = es
	}
	meta.SetStatusCondition(&tc.Status.Conditions, metav1.Condition{
		Type: caasv1alpha1.ConditionEdgeReady, Status: status, Reason: reason, Message: msg,
		ObservedGeneration: tc.Generation,
	})
	if equality.Semantic.DeepEqual(base.Status, tc.Status) {
		return nil
	}
	return r.Status().Patch(ctx, tc, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
}

// disable removes everything the edge made for a tenant that dropped spec.ingress or is being
// deleted, and closes the connection.
func (r *EdgeReconciler) disable(ctx context.Context, tc *caasv1alpha1.TenantCluster, ns string) error {
	key := types.NamespacedName{Namespace: tc.Namespace, Name: tc.Name}
	r.Registry.Stop(key)
	if err := r.prune(ctx, tc, ns, nil); err != nil {
		return err
	}
	if !tc.DeletionTimestamp.IsZero() {
		return nil // the namespace goes with the cluster
	}
	if err := r.labelNamespace(ctx, ns, false); err != nil {
		return err
	}
	if tc.Status.Edge == nil && meta.FindStatusCondition(tc.Status.Conditions, caasv1alpha1.ConditionEdgeReady) == nil {
		return nil
	}
	base := tc.DeepCopy()
	tc.Status.Edge = nil
	meta.RemoveStatusCondition(&tc.Status.Conditions, caasv1alpha1.ConditionEdgeReady)
	return r.Status().Patch(ctx, tc, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
}

func edgeLabels(tc *caasv1alpha1.TenantCluster) client.MatchingLabels {
	return client.MatchingLabels{
		edge.LabelManagedBy:                ManagedByEdge,
		caasv1alpha1.LabelCluster:          tc.Name,
		caasv1alpha1.LabelControlNamespace: tc.Namespace,
	}
}

// ManagedByEdge is edge.ManagedBy, named here for the label selectors.
const ManagedByEdge = edge.ManagedBy

// prune deletes this tenant's edge objects in ns that aren't in desired ("Kind/name").
func (r *EdgeReconciler) prune(ctx context.Context, tc *caasv1alpha1.TenantCluster, ns string, desired map[string]bool) error {
	routes := &unstructured.UnstructuredList{}
	routes.SetGroupVersionKind(edge.GVKHTTPRoute.GroupVersion().WithKind("HTTPRouteList"))
	lists := []struct {
		kind string
		list client.ObjectList
	}{
		{"HTTPRoute", routes},
		{"Service", &corev1.ServiceList{}},
		{"EndpointSlice", &discoveryv1.EndpointSliceList{}},
	}
	for _, l := range lists {
		if err := r.List(ctx, l.list, client.InNamespace(ns), edgeLabels(tc)); err != nil {
			if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
				continue
			}
			return err
		}
		items, err := meta.ExtractList(l.list)
		if err != nil {
			return err
		}
		for _, item := range items {
			o, ok := item.(client.Object)
			if !ok || desired[l.kind+"/"+o.GetName()] {
				continue
			}
			if err := r.Delete(ctx, o); err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("delete stale %s %s: %w", l.kind, o.GetName(), err)
			}
		}
	}
	return nil
}

// markUnready flips every published endpoint of a tenant to not ready.
func (r *EdgeReconciler) markUnready(ctx context.Context, tc *caasv1alpha1.TenantCluster, ns string) error {
	slices := &discoveryv1.EndpointSliceList{}
	if err := r.List(ctx, slices, client.InNamespace(ns), edgeLabels(tc)); err != nil {
		return err
	}
	no := false
	for i := range slices.Items {
		s := &slices.Items[i]
		base := s.DeepCopy()
		changed := false
		for j := range s.Endpoints {
			if s.Endpoints[j].Conditions.Ready == nil || *s.Endpoints[j].Conditions.Ready {
				s.Endpoints[j].Conditions.Ready = &no
				changed = true
			}
		}
		if changed {
			if err := r.Patch(ctx, s, client.MergeFrom(base), client.FieldOwner(edge.FieldOwner)); err != nil {
				return err
			}
		}
	}
	return nil
}

// labelNamespace sets (or removes) the label the management edge Gateway selects namespaces by.
func (r *EdgeReconciler) labelNamespace(ctx context.Context, ns string, on bool) error {
	n := &corev1.Namespace{}
	if err := r.Get(ctx, types.NamespacedName{Name: ns}, n); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return err
	}
	if (n.Labels[edge.LabelRoutesAllowed] == "true") == on {
		return nil
	}
	value := `null`
	if on {
		value = `"true"`
	}
	patch := fmt.Sprintf(`{"metadata":{"labels":{%q:%s}}}`, edge.LabelRoutesAllowed, value)
	return r.Patch(ctx, n, client.RawPatch(types.MergePatchType, []byte(patch)))
}

// edgeObjectToCluster maps a management-side edge object back to its TenantCluster.
func edgeObjectToCluster(_ context.Context, o client.Object) []reconcile.Request {
	l := o.GetLabels()
	if l[edge.LabelManagedBy] != ManagedByEdge || l[caasv1alpha1.LabelCluster] == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{
		Namespace: l[caasv1alpha1.LabelControlNamespace], Name: l[caasv1alpha1.LabelCluster],
	}}}
}

// kubeconfigToCluster maps a tenant's kubeconfig Secret (in its per-cluster namespace) to the
// TenantCluster, through the namespace's ownership labels.
func (r *EdgeReconciler) kubeconfigToCluster(ctx context.Context, o client.Object) []reconcile.Request {
	if !strings.HasSuffix(o.GetName(), "-kubeconfig") {
		return nil
	}
	n := &corev1.Namespace{}
	if err := r.Get(ctx, types.NamespacedName{Name: o.GetNamespace()}, n); err != nil {
		return nil
	}
	name, controlNS := n.Labels[caasv1alpha1.LabelCluster], n.Labels[caasv1alpha1.LabelControlNamespace]
	if name == "" || o.GetName() != name+"-kubeconfig" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: controlNS, Name: name}}}
}

func (r *EdgeReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := mgr.Add(r.Registry); err != nil {
		return err
	}
	managed := builder.WithPredicates(predicate.NewPredicateFuncs(func(o client.Object) bool {
		return o.GetLabels()[edge.LabelManagedBy] == ManagedByEdge
	}))
	route := &unstructured.Unstructured{}
	route.SetGroupVersionKind(edge.GVKHTTPRoute)
	c, err := ctrl.NewControllerManagedBy(mgr).
		For(&caasv1alpha1.TenantCluster{}).
		// Repair our own objects if someone edits or deletes them.
		Watches(route, handler.EnqueueRequestsFromMapFunc(edgeObjectToCluster), managed).
		Watches(&corev1.Service{}, handler.EnqueueRequestsFromMapFunc(edgeObjectToCluster), managed).
		Watches(&discoveryv1.EndpointSlice{}, handler.EnqueueRequestsFromMapFunc(edgeObjectToCluster), managed).
		// Connect as soon as a tenant's kubeconfig appears (or reconnect when it rotates).
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(r.kubeconfigToCluster)).
		Named("edge").
		Build(r)
	if err != nil {
		return err
	}
	r.controller = c
	return nil
}

/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"

	caasv1alpha1 "github.com/hbang/caas/api/v1alpha1"
	"github.com/hbang/caas/internal/allocator"
	"github.com/hbang/caas/internal/render"
)

const (
	finalizer  = "caas.hbang.io/finalizer"
	fieldOwner = client.FieldOwner("caas")
)

type TenantClusterReconciler struct {
	client.Client
	Scheme  *runtime.Scheme
	Proxmox render.ProxmoxConfig
	Network allocator.Config
	// APIReader (uncached) so allocation never misses a just-created network.
	APIReader client.Reader
}

// +kubebuilder:rbac:groups=caas.hbang.io,resources=tenantclusters,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=caas.hbang.io,resources=tenantclusters/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=caas.hbang.io,resources=tenantclusters/finalizers,verbs=update
// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=clusters;machinedeployments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=proxmoxclusters;proxmoxmachinetemplates,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=controlplane.cluster.x-k8s.io,resources=kamajicontrolplanes,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=bootstrap.cluster.x-k8s.io,resources=kubeadmconfigtemplates,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=addons.cluster.x-k8s.io,resources=helmchartproxies;helmreleaseproxies;clusterresourcesets,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=secrets;configmaps,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=namespaces,verbs=get;list;watch;create;delete

func (r *TenantClusterReconciler) Reconcile(ctx context.Context, req ctrl.Request) (result ctrl.Result, reterr error) {

	tc := &caasv1alpha1.TenantCluster{}
	if err := r.Get(ctx, req.NamespacedName, tc); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !tc.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, tc)
	}

	// Non-optimistic merge patch so back-to-back reconciles don't conflict.
	base := tc.DeepCopy()
	defer func() {
		if err := r.Status().Patch(ctx, tc, client.MergeFrom(base)); err != nil && reterr == nil {
			reterr = err
		}
	}()

	if controllerutil.AddFinalizer(tc, finalizer) {
		if err := r.Update(ctx, tc); err != nil {
			return ctrl.Result{}, err
		}
	}

	tcn, err := r.ensureNetwork(ctx, tc)
	if err != nil {
		r.setCond(tc, caasv1alpha1.ConditionVLANAllocated, metav1.ConditionFalse, "AllocationFailed", err.Error())
		tc.Status.Phase = caasv1alpha1.PhaseFailed
		return ctrl.Result{RequeueAfter: time.Minute}, nil
	}
	net := tcn.Spec
	tc.Status.NetworkRef = tcn.Name
	tc.Status.Allocation = allocationOf(net)
	r.setCond(tc, caasv1alpha1.ConditionVLANAllocated, metav1.ConditionTrue, "Allocated",
		fmt.Sprintf("VLAN %d, node subnet %s (TenantClusterNetwork %s)", net.VLAN, net.NodeSubnet, tcn.Name))

	if err := r.adoptLegacyNamespace(ctx, tc); err != nil {
		return ctrl.Result{}, err
	}
	nsName := render.ClusterNamespace(tc)
	if err := r.ensureNamespace(ctx, tc, nsName); err != nil {
		r.setCond(tc, caasv1alpha1.ConditionReady, metav1.ConditionFalse, "NamespaceError", err.Error())
		tc.Status.Phase = caasv1alpha1.PhaseFailed
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}
	tc.Status.Namespace = nsName

	netReady := r.mirrorNetwork(tc, tcn)

	// Kamaji only assigns the endpoint once the owning Cluster exists, so the Cluster
	// must not be gated on the endpoint.
	kcp := render.ControlPlane(tc)
	bundle := []*unstructured.Unstructured{kcp, render.Cluster(tc, net), render.CredentialsSecret(tc, r.Proxmox)}
	for _, o := range append(bundle, render.Base(tc)...) {
		if err := r.apply(ctx, tc, o); err != nil {
			return ctrl.Result{}, fmt.Errorf("apply %s/%s: %w", o.GetKind(), o.GetName(), err)
		}
	}

	host, found, _ := unstructured.NestedString(kcp.Object, "spec", "controlPlaneEndpoint", "host")
	port, _, _ := unstructured.NestedInt64(kcp.Object, "spec", "controlPlaneEndpoint", "port")
	if !found || host == "" || port == 0 {
		r.setCond(tc, caasv1alpha1.ConditionControlPlaneReady, metav1.ConditionFalse, "AwaitingEndpoint",
			"waiting for Kamaji to assign a control-plane endpoint")
		tc.Status.Phase = caasv1alpha1.PhaseProvisioning
		return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
	}
	tc.Status.ControlPlaneEndpoint = fmt.Sprintf("%s:%d", host, port)

	// Worker VMs would boot onto a VLAN that does not exist yet.
	if !netReady {
		tc.Status.Phase = caasv1alpha1.PhaseProvisioning
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}

	infra := []*unstructured.Unstructured{render.InfraCluster(tc, net, host, port)}
	infra = append(infra, render.Workers(tc, net)...)
	for _, o := range infra {
		if err := r.apply(ctx, tc, o); err != nil {
			return ctrl.Result{}, fmt.Errorf("apply %s/%s: %w", o.GetKind(), o.GetName(), err)
		}
	}

	cpReady, _, _ := unstructured.NestedBool(kcp.Object, "status", "ready")
	r.setCond(tc, caasv1alpha1.ConditionControlPlaneReady, boolToStatus(cpReady), "Kamaji",
		fmt.Sprintf("control plane endpoint %s", tc.Status.ControlPlaneEndpoint))

	desired, ready := r.workerCounts(ctx, tc)
	tc.Status.ObservedWorkers = caasv1alpha1.ObservedWorkers{Desired: desired, Ready: ready}
	workersReady := desired > 0 && ready == desired
	r.setCond(tc, caasv1alpha1.ConditionWorkersReady, boolToStatus(workersReady), "Workers",
		fmt.Sprintf("%d/%d ready", ready, desired))

	cniReady := r.reconcileCNI(ctx, tc, net, host, port, cpReady)
	r.reconcileLoadBalancer(ctx, tc, net, cniReady)
	r.reconcileMetrics(ctx, tc, net, cniReady)

	allReady := netReady && cpReady && workersReady && cniReady
	r.setCond(tc, caasv1alpha1.ConditionReady, boolToStatus(allReady), "Reconciled", "")
	tc.Status.KubeconfigSecretRef = tc.Name + "-kubeconfig"
	if allReady {
		tc.Status.Phase = caasv1alpha1.PhaseReady
	} else {
		tc.Status.Phase = caasv1alpha1.PhaseProvisioning
	}

	return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
}

func (r *TenantClusterReconciler) reconcileCNI(ctx context.Context, tc *caasv1alpha1.TenantCluster, net caasv1alpha1.TenantClusterNetworkSpec, apiHost string, apiPort int64, cpReady bool) bool {
	if tc.Spec.CNI.Type == "none" {
		r.setCond(tc, caasv1alpha1.ConditionCNIReady, metav1.ConditionTrue, "None", "no CNI requested")
		return true
	}
	if !cpReady {
		r.setCond(tc, caasv1alpha1.ConditionCNIReady, metav1.ConditionFalse, "AwaitingControlPlane",
			"waiting for the tenant control plane to be reachable")
		return false
	}
	if err := r.apply(ctx, tc, render.CNI(tc, net, apiHost, apiPort)); err != nil {
		r.setCond(tc, caasv1alpha1.ConditionCNIReady, metav1.ConditionFalse, "ApplyFailed", err.Error())
		return false
	}

	return r.mirrorRelease(ctx, tc, caasv1alpha1.ConditionCNIReady, render.CNIName(tc), "Cilium")
}

// reconcileMetrics installs metrics-server + the kubelet serving-cert approver on Konnectivity
// clusters once Cilium is up, and mirrors metrics-server's release into MetricsReady.
func (r *TenantClusterReconciler) reconcileMetrics(ctx context.Context, tc *caasv1alpha1.TenantCluster, net caasv1alpha1.TenantClusterNetworkSpec, cniReady bool) {
	objs := render.MetricsAddons(tc, net)
	if objs == nil {
		meta.RemoveStatusCondition(&tc.Status.Conditions, caasv1alpha1.ConditionMetricsReady)
		return
	}
	if !cniReady {
		r.setCond(tc, caasv1alpha1.ConditionMetricsReady, metav1.ConditionFalse, "AwaitingCNI", "waiting for Cilium")
		return
	}
	for _, o := range objs {
		if err := r.apply(ctx, tc, o); err != nil {
			r.setCond(tc, caasv1alpha1.ConditionMetricsReady, metav1.ConditionFalse, "ApplyFailed",
				fmt.Sprintf("apply %s/%s: %v", o.GetKind(), o.GetName(), err))
			return
		}
	}
	r.mirrorRelease(ctx, tc, caasv1alpha1.ConditionMetricsReady, render.MetricsServerName(tc), "metrics-server")
}

// mirrorRelease copies the Ready state of the HelmReleaseProxy CAAPH created for the named
// HelmChartProxy into condType, and returns it.
func (r *TenantClusterReconciler) mirrorRelease(ctx context.Context, tc *caasv1alpha1.TenantCluster, condType, hcpName, what string) bool {
	hrps := &unstructured.UnstructuredList{}
	hrps.SetAPIVersion(render.HelmReleaseProxyAPIVersion)
	hrps.SetKind("HelmReleaseProxyList")
	if err := r.List(ctx, hrps, client.InNamespace(render.ClusterNamespace(tc)),
		client.MatchingLabels{render.HelmChartProxyNameLabel: hcpName}); err != nil {
		r.setCond(tc, condType, metav1.ConditionFalse, "ListFailed", err.Error())
		return false
	}
	if len(hrps.Items) == 0 {
		r.setCond(tc, condType, metav1.ConditionFalse, "AwaitingRelease",
			fmt.Sprintf("waiting for CAAPH to create the %s HelmReleaseProxy", what))
		return false
	}
	ready, msg := proxyReady(&hrps.Items[0], what)
	reason := "Installing"
	if ready {
		reason = "Installed"
	}
	r.setCond(tc, condType, boolToStatus(ready), reason, msg)
	return ready
}

// reconcileLoadBalancer hands the network's LB range to Cilium via a ClusterResourceSet once
// Cilium is installed (its CRDs must exist in the tenant). It reports, but never gates Ready.
func (r *TenantClusterReconciler) reconcileLoadBalancer(ctx context.Context, tc *caasv1alpha1.TenantCluster, net caasv1alpha1.TenantClusterNetworkSpec, cniReady bool) {
	cond := func(s metav1.ConditionStatus, reason, msg string) {
		r.setCond(tc, caasv1alpha1.ConditionLoadBalancerReady, s, reason, msg)
	}
	objs := render.LoadBalancer(tc, net)
	switch {
	case objs == nil && net.LoadBalancerRange == nil:
		cond(metav1.ConditionFalse, "Disabled", "the network has no loadBalancerRange")
		return
	case objs == nil:
		cond(metav1.ConditionFalse, "Disabled", "LoadBalancer IPs need Cilium")
		return
	case !cniReady:
		cond(metav1.ConditionFalse, "AwaitingCNI", "waiting for Cilium before applying the LB IP pool")
		return
	}
	for _, o := range objs {
		if err := r.apply(ctx, tc, o); err != nil {
			cond(metav1.ConditionFalse, "ApplyFailed", fmt.Sprintf("apply %s/%s: %v", o.GetKind(), o.GetName(), err))
			return
		}
	}
	lbRange := allocator.RangeString(net.LoadBalancerRange)
	crs := objs[len(objs)-1]
	conds, _, _ := unstructured.NestedSlice(crs.Object, "status", "conditions")
	for _, c := range conds {
		cm, _ := c.(map[string]any)
		if cm["type"] != "ResourcesApplied" {
			continue
		}
		if cm["status"] == string(metav1.ConditionTrue) {
			cond(metav1.ConditionTrue, "Applied", "LoadBalancer IPs "+lbRange)
		} else {
			msg, _ := cm["message"].(string)
			cond(metav1.ConditionFalse, "Applying", orDefault(msg, "ClusterResourceSet not applied yet"))
		}
		return
	}
	cond(metav1.ConditionFalse, "Applying", "waiting for the ClusterResourceSet to apply "+lbRange)
}

func proxyReady(hrp *unstructured.Unstructured, what string) (bool, string) {
	release, _, _ := unstructured.NestedString(hrp.Object, "status", "status")
	conds, _, _ := unstructured.NestedSlice(hrp.Object, "status", "conditions")
	for _, c := range conds {
		cm, _ := c.(map[string]any)
		if cm["type"] != "Ready" {
			continue
		}
		msg, _ := cm["message"].(string)
		if msg == "" {
			msg = fmt.Sprintf("%s release %s", what, orDefault(release, "pending"))
		}
		return cm["status"] == string(metav1.ConditionTrue), msg
	}
	return false, fmt.Sprintf("%s release %s", what, orDefault(release, "pending"))
}

// reconcileDelete order: orphan CAAPH proxies → Cluster (VMs go while capmox's creds Secret
// still exists) → namespace → TenantClusterNetwork (its finalizer removes the UniFi network).
func (r *TenantClusterReconciler) reconcileDelete(ctx context.Context, tc *caasv1alpha1.TenantCluster) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(tc, finalizer) {
		return ctrl.Result{}, nil
	}
	tc.Status.Phase = caasv1alpha1.PhaseDeleting
	if err := r.adoptLegacyNamespace(ctx, tc); err != nil {
		return ctrl.Result{}, err
	}
	nsName := render.ClusterNamespace(tc)

	if err := r.orphanHelmProxies(ctx, nsName); err != nil {
		return ctrl.Result{}, err
	}

	cl := &unstructured.Unstructured{}
	cl.SetAPIVersion("cluster.x-k8s.io/v1beta1")
	cl.SetKind("Cluster")
	switch err := r.Get(ctx, types.NamespacedName{Namespace: nsName, Name: tc.Name}, cl); {
	case err == nil:
		if cl.GetDeletionTimestamp() == nil {
			if e := r.Delete(ctx, cl, client.PropagationPolicy(metav1.DeletePropagationForeground)); e != nil && !apierrors.IsNotFound(e) {
				return ctrl.Result{}, e
			}
		}
		_ = r.updateStatus(ctx, tc)
		return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
	case !apierrors.IsNotFound(err):
		return ctrl.Result{}, err
	}

	ns := &corev1.Namespace{}
	switch err := r.Get(ctx, types.NamespacedName{Name: nsName}, ns); {
	case err == nil && r.ownsNamespace(ns, tc):
		if ns.DeletionTimestamp == nil {
			if e := r.Delete(ctx, ns); e != nil && !apierrors.IsNotFound(e) {
				return ctrl.Result{}, e
			}
		}
		_ = r.updateStatus(ctx, tc)
		return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
	case err == nil:
		// Not ours (the cluster failed before creating its namespace, e.g. on a name clash):
		// never delete it, and don't wait for it either, or the delete would hang forever.
	case !apierrors.IsNotFound(err):
		return ctrl.Result{}, err
	}

	if gone, err := r.deleteNetwork(ctx, tc); err != nil {
		return ctrl.Result{}, err
	} else if !gone {
		_ = r.updateStatus(ctx, tc)
		return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
	}
	controllerutil.RemoveFinalizer(tc, finalizer)
	return ctrl.Result{}, r.Update(ctx, tc)
}

// orphanHelmProxies deletes CAAPH proxies and strips their finalizers: CAAPH retries a failed
// Helm uninstall forever while the Cluster exists, which would wedge the namespace.
func (r *TenantClusterReconciler) orphanHelmProxies(ctx context.Context, ns string) error {
	for _, kind := range []string{"HelmChartProxy", "HelmReleaseProxy"} {
		list := &unstructured.UnstructuredList{}
		list.SetAPIVersion(render.HelmChartProxyAPIVersion)
		list.SetKind(kind + "List")
		if err := r.List(ctx, list, client.InNamespace(ns)); err != nil {
			if meta.IsNoMatchError(err) {
				return nil
			}
			return fmt.Errorf("list %s: %w", kind, err)
		}
		for i := range list.Items {
			// Delete first: CAAPH won't re-add a finalizer to an object being deleted.
			o := &list.Items[i]
			if err := r.Delete(ctx, o); err != nil && !apierrors.IsNotFound(err) {
				return fmt.Errorf("delete %s/%s: %w", kind, o.GetName(), err)
			}
			if len(o.GetFinalizers()) > 0 {
				patch := client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"finalizers":null}}`))
				if err := r.Patch(ctx, o, patch); err != nil && !apierrors.IsNotFound(err) {
					return fmt.Errorf("strip finalizers %s/%s: %w", kind, o.GetName(), err)
				}
			}
		}
	}
	return nil
}

// No ownerRef: ownerRefs can't cross namespaces; cleanup deletes the per-cluster namespace.
func (r *TenantClusterReconciler) apply(ctx context.Context, _ *caasv1alpha1.TenantCluster, o *unstructured.Unstructured) error {
	return r.Patch(ctx, o, client.Apply, fieldOwner, client.ForceOwnership)
}

// ensureNamespace never adopts a namespace without our ownership labels.
func (r *TenantClusterReconciler) ensureNamespace(ctx context.Context, tc *caasv1alpha1.TenantCluster, name string) error {
	ns := &corev1.Namespace{}
	err := r.Get(ctx, types.NamespacedName{Name: name}, ns)
	switch {
	case apierrors.IsNotFound(err):
		ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name: name,
			Labels: map[string]string{
				caasv1alpha1.LabelCluster:          tc.Name,
				caasv1alpha1.LabelControlNamespace: tc.Namespace,
				"app.kubernetes.io/managed-by":     "caas",
			},
		}}
		return r.Create(ctx, ns)
	case err != nil:
		return err
	}
	if !r.ownsNamespace(ns, tc) {
		return fmt.Errorf("namespace %q already exists and is not owned by this cluster", name)
	}
	return nil
}

// adoptLegacyNamespace keeps clusters created before the "cluster-" prefix in their namespace
// (named after the cluster) when status.namespace is empty, e.g. after the TenantCluster was
// re-created from Git. It only adopts a namespace carrying this cluster's ownership labels;
// otherwise render.ClusterNamespace picks "cluster-<name>".
func (r *TenantClusterReconciler) adoptLegacyNamespace(ctx context.Context, tc *caasv1alpha1.TenantCluster) error {
	if tc.Status.Namespace != "" {
		return nil
	}
	ns := &corev1.Namespace{}
	switch err := r.Get(ctx, types.NamespacedName{Name: tc.Name}, ns); {
	case err == nil:
		if r.ownsNamespace(ns, tc) {
			tc.Status.Namespace = tc.Name
		}
		return nil
	case apierrors.IsNotFound(err):
		return nil
	default:
		return err
	}
}

func (r *TenantClusterReconciler) ownsNamespace(ns *corev1.Namespace, tc *caasv1alpha1.TenantCluster) bool {
	return ns.Labels[caasv1alpha1.LabelCluster] == tc.Name &&
		ns.Labels[caasv1alpha1.LabelControlNamespace] == tc.Namespace
}

func (r *TenantClusterReconciler) workerCounts(ctx context.Context, tc *caasv1alpha1.TenantCluster) (desired, ready int32) {
	for _, p := range tc.Spec.Workers {
		md := &unstructured.Unstructured{}
		md.SetAPIVersion("cluster.x-k8s.io/v1beta1")
		md.SetKind("MachineDeployment")
		name := fmt.Sprintf("%s-worker-%s", tc.Name, p.Name)
		if err := r.Get(ctx, types.NamespacedName{Namespace: render.ClusterNamespace(tc), Name: name}, md); err != nil {
			desired += p.Replicas
			continue
		}
		d, _, _ := unstructured.NestedInt64(md.Object, "spec", "replicas")
		rd, _, _ := unstructured.NestedInt64(md.Object, "status", "readyReplicas")
		desired += int32(d)
		ready += int32(rd)
	}
	return desired, ready
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func (r *TenantClusterReconciler) setCond(tc *caasv1alpha1.TenantCluster, t string, s metav1.ConditionStatus, reason, msg string) {
	meta.SetStatusCondition(&tc.Status.Conditions, metav1.Condition{
		Type:               t,
		Status:             s,
		Reason:             reason,
		Message:            msg,
		ObservedGeneration: tc.Generation,
	})
}

func (r *TenantClusterReconciler) updateStatus(ctx context.Context, tc *caasv1alpha1.TenantCluster) error {
	return r.Status().Update(ctx, tc)
}

func boolToStatus(b bool) metav1.ConditionStatus {
	if b {
		return metav1.ConditionTrue
	}
	return metav1.ConditionFalse
}

func (r *TenantClusterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&caasv1alpha1.TenantCluster{}).
		// A namespaced object can't own a cluster-scoped one, so map events via clusterRef.
		Watches(&caasv1alpha1.TenantClusterNetwork{}, handler.EnqueueRequestsFromMapFunc(networkToCluster)).
		WithOptions(controller.Options{MaxConcurrentReconciles: 1}). // serialize allocation
		Named("tenantcluster").
		Complete(r)
}

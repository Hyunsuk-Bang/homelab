/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License").
*/

package controller

import (
	"context"
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	caasv1alpha1 "github.com/hbang/caas/api/v1alpha1"
	"github.com/hbang/caas/internal/allocator"
	"github.com/hbang/caas/internal/network"
)

const (
	networkFinalizer = "caas.hbang.io/network"
	// Periodic re-converge repairs drift made directly on UniFi.
	networkResync = 5 * time.Minute
)

// TenantClusterNetworkReconciler is the only component that talks to the network controller.
type TenantClusterNetworkReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Provider network.Provider
}

// +kubebuilder:rbac:groups=caas.hbang.io,resources=tenantclusternetworks,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=caas.hbang.io,resources=tenantclusternetworks/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=caas.hbang.io,resources=tenantclusternetworks/finalizers,verbs=update

func (r *TenantClusterNetworkReconciler) Reconcile(ctx context.Context, req ctrl.Request) (result ctrl.Result, reterr error) {
	tcn := &caasv1alpha1.TenantClusterNetwork{}
	if err := r.Get(ctx, req.NamespacedName, tcn); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !tcn.DeletionTimestamp.IsZero() {
		if !controllerutil.ContainsFinalizer(tcn, networkFinalizer) {
			return ctrl.Result{}, nil
		}
		// A conflicting network was never provisioned; deleting its VLAN would hit the winner's.
		if !meta.IsStatusConditionTrue(tcn.Status.Conditions, caasv1alpha1.NetworkConditionConflict) {
			if err := r.Provider.DeleteNetwork(ctx, providerSpec(tcn)); err != nil {
				base := tcn.DeepCopy()
				tcn.Status.Phase = caasv1alpha1.NetworkPhaseDeleting
				setNetCond(tcn, caasv1alpha1.NetworkConditionReady, metav1.ConditionFalse, "DeleteFailed", err.Error())
				_ = r.Status().Patch(ctx, tcn, client.MergeFrom(base))
				return ctrl.Result{RequeueAfter: 15 * time.Second}, nil
			}
		}
		controllerutil.RemoveFinalizer(tcn, networkFinalizer)
		return ctrl.Result{}, r.Update(ctx, tcn)
	}

	base := tcn.DeepCopy()
	defer func() {
		tcn.Status.ObservedGeneration = tcn.Generation
		if err := r.Status().Patch(ctx, tcn, client.MergeFrom(base)); err != nil && reterr == nil {
			reterr = err
		}
	}()

	if controllerutil.AddFinalizer(tcn, networkFinalizer) {
		if err := r.Update(ctx, tcn); err != nil {
			return ctrl.Result{}, err
		}
		base = tcn.DeepCopy()
	}

	if err := allocator.ValidateSpec(tcn.Spec); err != nil {
		tcn.Status.Phase = caasv1alpha1.NetworkPhaseFailed
		setNetCond(tcn, caasv1alpha1.NetworkConditionReady, metav1.ConditionFalse, "InvalidSpec", err.Error())
		return ctrl.Result{}, nil
	}

	// The older network wins, so a duplicate never disturbs a running tenant.
	conflict, err := r.findConflict(ctx, tcn)
	if err != nil {
		return ctrl.Result{}, err
	}
	if conflict != "" {
		tcn.Status.Phase = caasv1alpha1.NetworkPhaseFailed
		setNetCond(tcn, caasv1alpha1.NetworkConditionConflict, metav1.ConditionTrue, "Conflict", conflict)
		setNetCond(tcn, caasv1alpha1.NetworkConditionReady, metav1.ConditionFalse, "Conflict", conflict)
		return ctrl.Result{RequeueAfter: time.Minute}, nil
	}
	setNetCond(tcn, caasv1alpha1.NetworkConditionConflict, metav1.ConditionFalse, "Unique", "")

	st, err := r.Provider.EnsureNetwork(ctx, providerSpec(tcn))
	tcn.Status.Provider = r.Provider.Name()
	if err != nil {
		tcn.Status.Phase = caasv1alpha1.NetworkPhasePending
		setNetCond(tcn, caasv1alpha1.NetworkConditionReady, metav1.ConditionFalse, "EnsureFailed", err.Error())
		logf.FromContext(ctx).Error(err, "ensure network failed", "vlan", tcn.Spec.VLAN)
		return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
	}
	tcn.Status.ResourceRefs = st.ResourceRefs
	if st.Ready {
		tcn.Status.Phase = caasv1alpha1.NetworkPhaseReady
	} else {
		tcn.Status.Phase = caasv1alpha1.NetworkPhasePending
	}
	setNetCond(tcn, caasv1alpha1.NetworkConditionReady, boolToStatus(st.Ready), r.Provider.Name(), st.Message)
	return ctrl.Result{RequeueAfter: networkResync}, nil
}

func (r *TenantClusterNetworkReconciler) findConflict(ctx context.Context, tcn *caasv1alpha1.TenantClusterNetwork) (string, error) {
	var list caasv1alpha1.TenantClusterNetworkList
	if err := r.List(ctx, &list); err != nil {
		return "", err
	}
	for i := range list.Items {
		o := &list.Items[i]
		if o.Name == tcn.Name || !olderThan(o, tcn) {
			continue
		}
		if why := allocator.Conflict(tcn.Spec, o.Spec); why != "" {
			return fmt.Sprintf("%s already claimed by TenantClusterNetwork %q", why, o.Name), nil
		}
	}
	return "", nil
}

func olderThan(a, b *caasv1alpha1.TenantClusterNetwork) bool {
	if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
		return a.CreationTimestamp.Before(&b.CreationTimestamp)
	}
	return a.Name < b.Name
}

func providerRef(tcn *caasv1alpha1.TenantClusterNetwork) network.Ref {
	return network.Ref{
		ClusterID: tcn.Spec.ClusterRef.Namespace + "/" + tcn.Spec.ClusterRef.Name,
		VLAN:      tcn.Spec.VLAN,
	}
}

func providerSpec(tcn *caasv1alpha1.TenantClusterNetwork) network.Spec {
	iso := network.Isolation{AllowInternet: tcn.Spec.Isolation.AllowInternet}
	for _, t := range tcn.Spec.Isolation.AllowInternal {
		iso.AllowInternal = append(iso.AllowInternal, network.Target{
			CIDR: t.CIDR, Protocol: network.Protocol(orDefault(t.Protocol, "any")), Ports: t.Ports,
		})
	}
	return network.Spec{
		Ref:               providerRef(tcn),
		Name:              tcn.Spec.ClusterRef.Name,
		Subnet:            tcn.Spec.NodeSubnet,
		Gateway:           tcn.Spec.Gateway,
		ManagedRange:      allocator.HostRangeString(tcn.Spec.HostRange),
		LoadBalancerRange: allocator.RangeString(tcn.Spec.LoadBalancerRange),
		Isolation:         iso,
	}
}

func setNetCond(tcn *caasv1alpha1.TenantClusterNetwork, t string, s metav1.ConditionStatus, reason, msg string) {
	meta.SetStatusCondition(&tcn.Status.Conditions, metav1.Condition{
		Type: t, Status: s, Reason: reason, Message: msg, ObservedGeneration: tcn.Generation,
	})
}

func (r *TenantClusterNetworkReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&caasv1alpha1.TenantClusterNetwork{}).
		Named("tenantclusternetwork").
		Complete(r)
}

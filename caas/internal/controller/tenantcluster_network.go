/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License").
*/

package controller

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	caasv1alpha1 "github.com/hbang/caas/api/v1alpha1"
	"github.com/hbang/caas/internal/allocator"
)

func networkName(tc *caasv1alpha1.TenantCluster) string { return tc.Name }

// ensureNetwork returns the cluster's network, generating it on first use. Allocation is
// race-free because reconciles are serialized and existing networks are read uncached.
func (r *TenantClusterReconciler) ensureNetwork(ctx context.Context, tc *caasv1alpha1.TenantCluster) (*caasv1alpha1.TenantClusterNetwork, error) {
	tcn := &caasv1alpha1.TenantClusterNetwork{}
	err := r.reader().Get(ctx, types.NamespacedName{Name: networkName(tc)}, tcn)
	switch {
	case err == nil:
		if !ownsNetwork(tcn, tc) {
			return nil, fmt.Errorf("TenantClusterNetwork %q already exists and belongs to %s/%s",
				tcn.Name, tcn.Spec.ClusterRef.Namespace, tcn.Spec.ClusterRef.Name)
		}
		return tcn, nil
	case !apierrors.IsNotFound(err):
		return nil, err
	}

	var list caasv1alpha1.TenantClusterNetworkList
	if err := r.reader().List(ctx, &list); err != nil {
		return nil, err
	}
	ref := caasv1alpha1.ClusterReference{Namespace: tc.Namespace, Name: tc.Name}
	var spec caasv1alpha1.TenantClusterNetworkSpec
	if tc.Status.Allocation.VLAN != 0 {
		spec, err = allocator.FromLegacy(r.Network, ref, tc.Status.Allocation)
	} else {
		spec, err = allocator.Allocate(r.Network, ref, tc.Spec.Network, list.Items)
	}
	if err != nil {
		return nil, err
	}

	tcn = &caasv1alpha1.TenantClusterNetwork{
		ObjectMeta: metav1.ObjectMeta{
			Name: networkName(tc),
			Labels: map[string]string{
				caasv1alpha1.LabelCluster:          tc.Name,
				caasv1alpha1.LabelControlNamespace: tc.Namespace,
				"app.kubernetes.io/managed-by":     "caas",
			},
		},
		Spec: spec,
	}
	if err := r.Create(ctx, tcn); err != nil {
		return nil, fmt.Errorf("create TenantClusterNetwork: %w", err)
	}
	logf.FromContext(ctx).Info("generated network", "network", tcn.Name, "vlan", spec.VLAN, "subnet", spec.NodeSubnet)
	return tcn, nil
}

func (r *TenantClusterReconciler) mirrorNetwork(tc *caasv1alpha1.TenantCluster, tcn *caasv1alpha1.TenantClusterNetwork) bool {
	c := meta.FindStatusCondition(tcn.Status.Conditions, caasv1alpha1.NetworkConditionReady)
	if c == nil {
		r.setCond(tc, caasv1alpha1.ConditionNetworkReady, metav1.ConditionFalse, "Pending",
			fmt.Sprintf("waiting for TenantClusterNetwork %s to be realized", tcn.Name))
		return false
	}
	r.setCond(tc, caasv1alpha1.ConditionNetworkReady, c.Status, c.Reason, c.Message)
	return c.Status == metav1.ConditionTrue
}

// deleteNetwork reports whether the network is gone; one owned by another cluster counts as gone.
func (r *TenantClusterReconciler) deleteNetwork(ctx context.Context, tc *caasv1alpha1.TenantCluster) (bool, error) {
	tcn := &caasv1alpha1.TenantClusterNetwork{}
	if err := r.Get(ctx, types.NamespacedName{Name: networkName(tc)}, tcn); err != nil {
		return apierrors.IsNotFound(err), client.IgnoreNotFound(err)
	}
	if !ownsNetwork(tcn, tc) {
		return true, nil
	}
	if tcn.DeletionTimestamp.IsZero() {
		if err := r.Delete(ctx, tcn); err != nil && !apierrors.IsNotFound(err) {
			return false, err
		}
	}
	if c := meta.FindStatusCondition(tcn.Status.Conditions, caasv1alpha1.NetworkConditionReady); c != nil && c.Reason == "DeleteFailed" {
		r.setCond(tc, caasv1alpha1.ConditionNetworkReady, metav1.ConditionFalse, "DeleteFailed", c.Message)
	}
	return false, nil
}

func ownsNetwork(tcn *caasv1alpha1.TenantClusterNetwork, tc *caasv1alpha1.TenantCluster) bool {
	return tcn.Spec.ClusterRef.Namespace == tc.Namespace && tcn.Spec.ClusterRef.Name == tc.Name
}

func allocationOf(s caasv1alpha1.TenantClusterNetworkSpec) caasv1alpha1.Allocation {
	return caasv1alpha1.Allocation{
		VLAN:              s.VLAN,
		NodeSubnet:        s.NodeSubnet,
		Gateway:           s.Gateway,
		HostRange:         allocator.HostRangeString(s.HostRange),
		LoadBalancerRange: allocator.RangeString(s.LoadBalancerRange),
		PodCIDR:           s.Pods,
		ServiceCIDR:       s.Services,
	}
}

func networkToCluster(_ context.Context, o client.Object) []reconcile.Request {
	tcn, ok := o.(*caasv1alpha1.TenantClusterNetwork)
	if !ok || tcn.Spec.ClusterRef.Name == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{
		Namespace: tcn.Spec.ClusterRef.Namespace, Name: tcn.Spec.ClusterRef.Name,
	}}}
}

func (r *TenantClusterReconciler) reader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

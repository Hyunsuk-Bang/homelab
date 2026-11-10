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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	caasv1alpha1 "github.com/hbang/caas/api/v1alpha1"
)

// envtest has no CAPI/Kamaji CRDs, so reconcile errors after the network is generated.
var _ = Describe("TenantCluster Controller", func() {
	ctx := context.Background()
	key := types.NamespacedName{Name: "envtest-cluster", Namespace: "default"}

	BeforeEach(func() {
		tc := &caasv1alpha1.TenantCluster{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec: caasv1alpha1.TenantClusterSpec{
				KubernetesVersion: "v1.34.3",
				ControlPlane:      caasv1alpha1.ControlPlaneSpec{Replicas: 1},
				Workers:           []caasv1alpha1.WorkerPool{{Name: "lab01", SourceNode: "lab01", TemplateID: 106, Replicas: 1}},
			},
		}
		Expect(k8sClient.Create(ctx, tc)).To(Succeed())
	})

	AfterEach(func() {
		tc := &caasv1alpha1.TenantCluster{}
		Expect(k8sClient.Get(ctx, key, tc)).To(Succeed())
		tc.Finalizers = nil
		Expect(k8sClient.Update(ctx, tc)).To(Succeed())
		Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, tc))).To(Succeed())
		tcn := &caasv1alpha1.TenantClusterNetwork{}
		if k8sClient.Get(ctx, types.NamespacedName{Name: key.Name}, tcn) == nil {
			Expect(k8sClient.Delete(ctx, tcn)).To(Succeed())
		}
	})

	It("generates an immutable TenantClusterNetwork and mirrors it into status", func() {
		r := &TenantClusterReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Network: testNetCfgGinkgo()}
		_, _ = r.Reconcile(ctx, reconcile.Request{NamespacedName: key})

		tcn := &caasv1alpha1.TenantClusterNetwork{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: key.Name}, tcn)).To(Succeed())
		Expect(tcn.Spec.VLAN).To(Equal(30))
		Expect(tcn.Spec.NodeSubnet).To(Equal("10.100.0.0/24"))
		Expect(tcn.Spec.ClusterRef).To(Equal(caasv1alpha1.ClusterReference{Namespace: key.Namespace, Name: key.Name}))

		tc := &caasv1alpha1.TenantCluster{}
		Expect(k8sClient.Get(ctx, key, tc)).To(Succeed())
		Expect(tc.Status.NetworkRef).To(Equal(key.Name))
		Expect(tc.Status.Allocation.VLAN).To(Equal(30))
		Expect(tc.Status.Allocation.HostRange).To(Equal("10.100.0.10-10.100.0.199"))
		Expect(tc.Status.Allocation.LoadBalancerRange).To(Equal("10.100.0.200-10.100.0.250"))

		By("rejecting a VLAN change (CEL immutability)")
		tcn.Spec.VLAN = 31
		err := k8sClient.Update(ctx, tcn)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("vlan is immutable"))
	})
})

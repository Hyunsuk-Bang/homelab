package controller

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	caasv1alpha1 "github.com/hbang/caas/api/v1alpha1"
	"github.com/hbang/caas/internal/render"
)

func TestAdoptLegacyNamespace(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	owned := func(name string) map[string]string {
		return map[string]string{caasv1alpha1.LabelCluster: name, caasv1alpha1.LabelControlNamespace: "default"}
	}
	for _, tc := range []struct {
		name   string
		status string
		ns     *corev1.Namespace
		want   string
	}{
		{"new cluster gets the prefix", "", nil, "cluster-app"},
		{"recorded namespace wins", "app", nil, "app"},
		{"lost status re-adopts its own pre-prefix namespace", "",
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "app", Labels: owned("app")}}, "app"},
		{"someone else's namespace with the same name is not adopted", "",
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "app"}}, "cluster-app"},
		{"another cluster's namespace is not adopted", "",
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "app", Labels: owned("other")}}, "cluster-app"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			objs := []client.Object{}
			if tc.ns != nil {
				objs = append(objs, tc.ns)
			}
			r := &TenantClusterReconciler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()}
			cluster := &caasv1alpha1.TenantCluster{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default"}}
			cluster.Status.Namespace = tc.status
			if err := r.adoptLegacyNamespace(context.Background(), cluster); err != nil {
				t.Fatal(err)
			}
			if got := render.ClusterNamespace(cluster); got != tc.want {
				t.Errorf("namespace %q, want %q", got, tc.want)
			}
		})
	}
}

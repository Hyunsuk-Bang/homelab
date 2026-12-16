package edge

import (
	"bytes"
	"embed"
	"fmt"
	"io"
	"io/fs"
	"sort"

	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
)

//go:embed crds/*.yaml
var crdFS embed.FS

// TenantCRDs returns the Gateway API CRDs the edge needs in a tenant (see crds/README.md).
func TenantCRDs() ([]*unstructured.Unstructured, error) {
	files, err := fs.Glob(crdFS, "crds/*.yaml")
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var out []*unstructured.Unstructured
	for _, f := range files {
		data, err := crdFS.ReadFile(f)
		if err != nil {
			return nil, err
		}
		dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(data), 4096)
		for {
			obj := map[string]any{}
			if err := dec.Decode(&obj); err == io.EOF {
				break
			} else if err != nil {
				return nil, fmt.Errorf("%s: %w", f, err)
			}
			if len(obj) == 0 {
				continue
			}
			out = append(out, &unstructured.Unstructured{Object: obj})
		}
	}
	return out, nil
}

// TenantObjects returns what apps in a tenant attach their HTTPRoutes to: the caas-edge
// namespace, GatewayClass and Gateway. Nothing in the tenant serves this Gateway; the edge
// controller implements it from the management cluster.
func TenantObjects() []*unstructured.Unstructured {
	ns := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Namespace",
		"metadata":   map[string]any{"name": GatewayNamespace, "labels": map[string]any{LabelManagedBy: ManagedBy}},
	}}
	class := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": GatewayClassName, "labels": map[string]any{LabelManagedBy: ManagedBy}},
		"spec": map[string]any{
			"controllerName": ControllerName,
			"description":    "Publishes HTTPRoutes on the caas edge (granted hostnames only)", // the API allows at most 64 characters
		},
	}}
	class.SetGroupVersionKind(GVKGatewayClass)
	gw := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{
			"name":      GatewayName,
			"namespace": GatewayNamespace,
			"labels":    map[string]any{LabelManagedBy: ManagedBy},
		},
		"spec": map[string]any{
			"gatewayClassName": GatewayClassName,
			"listeners": []any{map[string]any{
				"name":          "http",
				"protocol":      "HTTP",
				"port":          int64(80),
				"allowedRoutes": map[string]any{"namespaces": map[string]any{"from": "All"}},
			}},
		},
	}}
	gw.SetGroupVersionKind(GVKGateway)
	return []*unstructured.Unstructured{ns, class, gw}
}

// GatewayClassConditions are the conditions the edge sets on its GatewayClass.
func GatewayClassConditions() []metav1.Condition {
	return []metav1.Condition{{
		Type: "Accepted", Status: metav1.ConditionTrue, Reason: "Accepted",
		Message: "Handled by the caas edge controller on the management cluster.",
	}}
}

// SetGatewayStatus writes the tenant Gateway's conditions and its listener status (with the
// number of attached routes), keeping transition times. Returns false when unchanged.
func SetGatewayStatus(u *unstructured.Unstructured, attached int) bool {
	changed := SetConditions(u, []metav1.Condition{
		{Type: "Accepted", Status: metav1.ConditionTrue, Reason: "Accepted"},
		{Type: "Programmed", Status: metav1.ConditionTrue, Reason: "Programmed",
			Message: "Routes are published on the management cluster's edge Gateway."},
	})

	listeners, _, _ := unstructured.NestedSlice(u.Object, "status", "listeners")
	var conds []metav1.Condition
	if len(listeners) == 1 {
		if m, ok := listeners[0].(map[string]any); ok {
			conds = conditionsFrom(m["conditions"])
		}
	}
	for _, c := range []metav1.Condition{
		{Type: "Accepted", Status: metav1.ConditionTrue, Reason: "Accepted"},
		{Type: "Programmed", Status: metav1.ConditionTrue, Reason: "Programmed"},
		{Type: "ResolvedRefs", Status: metav1.ConditionTrue, Reason: "ResolvedRefs"},
	} {
		c.ObservedGeneration = u.GetGeneration()
		meta.SetStatusCondition(&conds, c)
	}
	want := []any{map[string]any{
		"name":           "http",
		"attachedRoutes": int64(attached),
		"supportedKinds": []any{map[string]any{"group": gatewayGroup, "kind": "HTTPRoute"}},
		"conditions":     conditionsTo(conds),
	}}
	if !equalJSON(listeners, want) {
		_ = unstructured.SetNestedSlice(u.Object, want, "status", "listeners")
		changed = true
	}
	return changed
}

func equalJSON(a, b []any) bool {
	return equality.Semantic.DeepEqual(runtime.DeepCopyJSONValue(a), runtime.DeepCopyJSONValue(b))
}

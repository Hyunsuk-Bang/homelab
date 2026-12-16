package edge

import (
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

// parentRef is the tenant Gateway as it appears in route status.
func parentRef() map[string]any {
	return map[string]any{
		"group":     gatewayGroup,
		"kind":      "Gateway",
		"namespace": GatewayNamespace,
		"name":      GatewayName,
	}
}

// SetRouteStatus writes res into the tenant HTTPRoute's status.parents entry for the caas edge
// Gateway, keeping entries other controllers own. It returns false when nothing changed, so
// callers can skip the write (and the watch event it would cause).
func SetRouteStatus(u *unstructured.Unstructured, res RouteResult) bool {
	parents, _, _ := unstructured.NestedSlice(u.Object, "status", "parents")
	before := runtime.DeepCopyJSONValue(parents)

	idx := -1
	var conds []metav1.Condition
	for i, p := range parents {
		m, ok := p.(map[string]any)
		if !ok || m["controllerName"] != ControllerName {
			continue
		}
		idx = i
		conds = conditionsFrom(m["conditions"])
		break
	}

	set := func(t string, ok bool, reason, msg string) {
		status := metav1.ConditionFalse
		if ok {
			status = metav1.ConditionTrue
		}
		meta.SetStatusCondition(&conds, metav1.Condition{
			Type: t, Status: status, Reason: reason, Message: msg, ObservedGeneration: res.Generation,
		})
	}
	set("Accepted", res.Accepted, res.AcceptedReason, res.AcceptedMessage)
	set("ResolvedRefs", res.ResolvedRefs, res.ResolvedReason, res.ResolvedMessage)

	entry := map[string]any{
		"parentRef":      parentRef(),
		"controllerName": ControllerName,
		"conditions":     conditionsTo(conds),
	}
	if idx >= 0 {
		parents[idx] = entry
	} else {
		parents = append(parents, entry)
	}
	if equality.Semantic.DeepEqual(before, runtime.DeepCopyJSONValue(parents)) {
		return false
	}
	_ = unstructured.SetNestedSlice(u.Object, parents, "status", "parents")
	return true
}

// ClearRouteStatus removes the caas edge entry from a route's status (used when a tenant stops
// using the edge). It returns false when there was nothing to remove.
func ClearRouteStatus(u *unstructured.Unstructured) bool {
	parents, _, _ := unstructured.NestedSlice(u.Object, "status", "parents")
	kept := parents[:0:0]
	for _, p := range parents {
		if m, ok := p.(map[string]any); ok && m["controllerName"] == ControllerName {
			continue
		}
		kept = append(kept, p)
	}
	if len(kept) == len(parents) {
		return false
	}
	_ = unstructured.SetNestedSlice(u.Object, kept, "status", "parents")
	return true
}

// SetConditions replaces conditions at status.conditions of a GatewayClass or Gateway, keeping
// lastTransitionTime for conditions whose status didn't change. Returns false when unchanged.
func SetConditions(u *unstructured.Unstructured, want []metav1.Condition) bool {
	raw, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	before := runtime.DeepCopyJSONValue(raw)
	conds := conditionsFrom(raw)
	for _, c := range want {
		c.ObservedGeneration = u.GetGeneration()
		meta.SetStatusCondition(&conds, c)
	}
	after := conditionsTo(conds)
	if equality.Semantic.DeepEqual(before, runtime.DeepCopyJSONValue(after)) {
		return false
	}
	_ = unstructured.SetNestedSlice(u.Object, after, "status", "conditions")
	return true
}

func conditionsFrom(raw any) []metav1.Condition {
	list, _ := raw.([]any)
	out := make([]metav1.Condition, 0, len(list))
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		var c metav1.Condition
		if runtime.DefaultUnstructuredConverter.FromUnstructured(m, &c) == nil {
			out = append(out, c)
		}
	}
	return out
}

func conditionsTo(conds []metav1.Condition) []any {
	out := make([]any, 0, len(conds))
	for i := range conds {
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&conds[i])
		if err == nil {
			out = append(out, m)
		}
	}
	return out
}

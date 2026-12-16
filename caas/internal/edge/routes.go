package edge

import (
	"sort"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Route is the part of a tenant HTTPRoute the edge acts on.
type Route struct {
	Namespace  string
	Name       string
	Generation int64
	Hostnames  []string
	Rules      []Rule
}

// Rule is one HTTPRoute rule. Matches are copied to the published route verbatim.
type Rule struct {
	Matches []any
	// Ignored names rule fields the edge doesn't carry over (filters, timeouts, ...).
	Ignored  []string
	Backends []BackendRef
}

// BackendRef is one rule backend as written in the tenant.
type BackendRef struct {
	Group     string
	Kind      string
	Namespace string // empty means the route's namespace
	Name      string
	Port      int32 // 0 when unset
	Weight    *int64
}

// ruleFieldsCarried are the HTTPRouteRule fields the edge publishes; anything else is reported
// as ignored rather than silently dropped.
var ruleFieldsCarried = map[string]bool{"matches": true, "backendRefs": true, "name": true}

// AttachedToEdge reports whether the HTTPRoute lists the tenant's caas edge Gateway as a parent.
func AttachedToEdge(u *unstructured.Unstructured) bool {
	parents, _, _ := unstructured.NestedSlice(u.Object, "spec", "parentRefs")
	for _, p := range parents {
		m, ok := p.(map[string]any)
		if !ok {
			continue
		}
		group, _ := m["group"].(string)
		kind, _ := m["kind"].(string)
		name, _ := m["name"].(string)
		ns, _ := m["namespace"].(string)
		if ns == "" {
			ns = u.GetNamespace()
		}
		if (group == "" || group == gatewayGroup) && (kind == "" || kind == "Gateway") &&
			name == GatewayName && ns == GatewayNamespace {
			return true
		}
	}
	return false
}

// ParseRoute reads an HTTPRoute.
func ParseRoute(u *unstructured.Unstructured) Route {
	r := Route{Namespace: u.GetNamespace(), Name: u.GetName(), Generation: u.GetGeneration()}
	r.Hostnames, _, _ = unstructured.NestedStringSlice(u.Object, "spec", "hostnames")
	rules, _, _ := unstructured.NestedSlice(u.Object, "spec", "rules")
	for _, raw := range rules {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		var rule Rule
		if matches, ok := m["matches"].([]any); ok {
			rule.Matches = matches
		}
		for field := range m {
			if !ruleFieldsCarried[field] {
				rule.Ignored = append(rule.Ignored, field)
			}
		}
		sort.Strings(rule.Ignored)
		refs, _ := m["backendRefs"].([]any)
		for _, rawRef := range refs {
			ref, ok := rawRef.(map[string]any)
			if !ok {
				continue
			}
			b := BackendRef{Kind: "Service"}
			if v, ok := ref["group"].(string); ok {
				b.Group = v
			}
			if v, ok := ref["kind"].(string); ok {
				b.Kind = v
			}
			b.Namespace, _ = ref["namespace"].(string)
			b.Name, _ = ref["name"].(string)
			if v, ok := asInt64(ref["port"]); ok {
				b.Port = int32(v)
			}
			if v, ok := asInt64(ref["weight"]); ok {
				b.Weight = &v
			}
			if _, hasFilters := ref["filters"]; hasFilters {
				rule.Ignored = append(rule.Ignored, "backendRefs[].filters")
			}
			rule.Backends = append(rule.Backends, b)
		}
		r.Rules = append(r.Rules, rule)
	}
	return r
}

// asInt64 reads a JSON number from an unstructured object, which may arrive as int64 or float64.
func asInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case int32:
		return int64(n), true
	case int:
		return int64(n), true
	case float64:
		return int64(n), true
	}
	return 0, false
}

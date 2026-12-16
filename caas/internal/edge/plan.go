package edge

import (
	"fmt"
	"net"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	caasv1alpha1 "github.com/hbang/caas/api/v1alpha1"
)

// Service is what the edge needs to know about a tenant Service a route points at.
type Service struct {
	Type            corev1.ServiceType
	LoadBalancerIPs []string
	Ports           []int32
	// Ready is true when at least one of the Service's endpoints is ready.
	Ready bool
}

// Tenant is one tenant's state as read from its API server.
type Tenant struct {
	// Name, ControlNamespace and Namespace identify the TenantCluster and its management
	// namespace (where published objects go).
	Name             string
	ControlNamespace string
	Namespace        string
	// Grants are the hostnames this tenant owns (after ResolveGrants).
	Grants []string
	Routes []Route
	// Services is keyed by the Service's tenant namespace/name.
	Services map[types.NamespacedName]Service
	// Reachable is false when the tenant API server didn't answer; endpoints are then marked
	// not ready so the edge fails fast instead of timing out.
	Reachable bool
}

// Plan is the desired management-cluster state for one tenant, plus a result per route.
type Plan struct {
	// Objects are HTTPRoutes, Services and EndpointSlices, ready to server-side-apply.
	Objects []*unstructured.Unstructured
	Routes  []RouteResult
}

// RouteResult is what happened to one tenant HTTPRoute; it becomes the route's status in the
// tenant and an entry in the TenantCluster's status.edge.routes.
type RouteResult struct {
	Namespace  string
	Name       string
	Generation int64

	Accepted        bool
	AcceptedReason  string
	AcceptedMessage string

	ResolvedRefs    bool
	ResolvedReason  string
	ResolvedMessage string

	// Hostnames were granted and published; Published means the route reached the edge
	// Gateway with at least one usable backend.
	Hostnames []string
	Published bool
}

// Summary is a one-line explanation for status.edge.routes[].message.
func (r RouteResult) Summary() string {
	var parts []string
	if r.AcceptedMessage != "" {
		parts = append(parts, r.AcceptedMessage)
	}
	if r.ResolvedMessage != "" {
		parts = append(parts, r.ResolvedMessage)
	}
	return strings.Join(parts, " ")
}

// Gateway API condition reasons used on routes.
const (
	ReasonAccepted              = "Accepted"
	ReasonNotAllowedByListeners = "NotAllowedByListeners"
	ReasonResolvedRefs          = "ResolvedRefs"
	ReasonBackendNotFound       = "BackendNotFound"
	ReasonInvalidKind           = "InvalidKind"
	ReasonRefNotPermitted       = "RefNotPermitted"
	// ReasonUnsupportedBackend is caas-specific: the Service exists but the edge can't reach it
	// (not type LoadBalancer, or no LoadBalancer IP yet).
	ReasonUnsupportedBackend = "UnsupportedBackend"
)

type backendKey struct {
	svc  types.NamespacedName
	port int32
}

// Build computes the published objects and per-route results for one tenant.
func Build(cfg Config, t Tenant) Plan {
	routes := append([]Route(nil), t.Routes...)
	sort.Slice(routes, func(i, j int) bool {
		if routes[i].Namespace != routes[j].Namespace {
			return routes[i].Namespace < routes[j].Namespace
		}
		return routes[i].Name < routes[j].Name
	})

	var plan Plan
	backends := map[backendKey]string{} // → management Service name
	for _, r := range routes {
		res := RouteResult{Namespace: r.Namespace, Name: r.Name, Generation: r.Generation}

		// Hostnames: only granted ones are published; a route without hostnames would match
		// every name on the edge, so it is refused.
		ok, denied := granted(t.Grants, r.Hostnames)
		switch {
		case len(r.Hostnames) == 0:
			res.AcceptedReason = ReasonNotAllowedByListeners
			res.AcceptedMessage = "Set spec.hostnames: the caas edge only publishes hostnames granted to this cluster."
		case len(ok) == 0:
			res.AcceptedReason = ReasonNotAllowedByListeners
			res.AcceptedMessage = fmt.Sprintf("Hostnames not granted to this cluster: %s. Ask the platform admin to add them to the TenantCluster's spec.ingress.hostnames.", strings.Join(denied, ", "))
		default:
			res.Accepted = true
			res.AcceptedReason = ReasonAccepted
			if len(denied) > 0 {
				res.AcceptedMessage = fmt.Sprintf("Published %s; not granted to this cluster: %s.", strings.Join(ok, ", "), strings.Join(denied, ", "))
			}
			res.Hostnames = ok
		}

		// Backends: every ref must be a same-namespace LoadBalancer Service with the port.
		var rules []any
		var problems, ignored []string
		for _, rule := range r.Rules {
			for _, f := range rule.Ignored {
				ignored = appendUnique(ignored, f)
			}
			var refs []any
			for _, b := range rule.Backends {
				name, reason, msg := resolve(t, r.Namespace, b)
				if reason != "" {
					if res.ResolvedReason == "" {
						res.ResolvedReason = reason
					}
					problems = append(problems, msg)
					continue
				}
				key := backendKey{types.NamespacedName{Namespace: r.Namespace, Name: b.Name}, b.Port}
				if _, seen := backends[key]; !seen {
					backends[key] = name
				}
				ref := map[string]any{"name": name, "port": int64(b.Port)}
				if b.Weight != nil {
					ref["weight"] = *b.Weight
				}
				refs = append(refs, ref)
			}
			if len(refs) == 0 {
				continue
			}
			pub := map[string]any{"backendRefs": refs}
			if len(rule.Matches) > 0 {
				pub["matches"] = rule.Matches
			}
			rules = append(rules, pub)
		}
		if res.ResolvedReason == "" {
			res.ResolvedRefs = true
			res.ResolvedReason = ReasonResolvedRefs
		} else {
			res.ResolvedMessage = strings.Join(problems, " ")
		}
		if len(ignored) > 0 {
			res.ResolvedMessage = strings.TrimSpace(res.ResolvedMessage + " " +
				fmt.Sprintf("Not supported on the edge and ignored: %s.", strings.Join(ignored, ", ")))
		}
		if len(r.Rules) == 0 {
			res.ResolvedRefs = false
			res.ResolvedReason = ReasonBackendNotFound
			res.ResolvedMessage = "The route has no rules, so there is nothing to send traffic to."
		}

		if res.Accepted && len(rules) > 0 {
			res.Published = true
			plan.Objects = append(plan.Objects, publishedRoute(cfg, t, r, res.Hostnames, rules))
		}
		plan.Routes = append(plan.Routes, res)
	}

	keys := make([]backendKey, 0, len(backends))
	for k := range backends {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return backends[keys[i]] < backends[keys[j]] })
	for _, k := range keys {
		svc := t.Services[k.svc]
		name := backends[k]
		plan.Objects = append(plan.Objects,
			backendService(t, name, k.port),
			backendEndpoints(t, name, k.port, svc.LoadBalancerIPs, svc.Ready && t.Reachable))
	}
	return plan
}

// resolve checks one backendRef and returns the management Service name for it, or a Gateway
// API reason and a message saying how to fix it.
func resolve(t Tenant, routeNS string, b BackendRef) (name, reason, msg string) {
	if (b.Group != "" && b.Group != "core") || b.Kind != "Service" {
		return "", ReasonInvalidKind, fmt.Sprintf("Backend %s is a %s; the edge only supports Services.", b.Name, b.Kind)
	}
	if b.Namespace != "" && b.Namespace != routeNS {
		return "", ReasonRefNotPermitted, fmt.Sprintf("Backend %s/%s is in another namespace; the edge only supports Services in the route's namespace.", b.Namespace, b.Name)
	}
	svc, ok := t.Services[types.NamespacedName{Namespace: routeNS, Name: b.Name}]
	switch {
	case !ok:
		return "", ReasonBackendNotFound, fmt.Sprintf("Service %s not found.", b.Name)
	case b.Port == 0:
		return "", ReasonBackendNotFound, fmt.Sprintf("Backend %s has no port; set backendRefs[].port.", b.Name)
	case !hasPort(svc.Ports, b.Port):
		return "", ReasonBackendNotFound, fmt.Sprintf("Service %s has no port %d.", b.Name, b.Port)
	case svc.Type != corev1.ServiceTypeLoadBalancer:
		return "", ReasonUnsupportedBackend, fmt.Sprintf("Service %s is type %s; the edge reaches tenants through LoadBalancer IPs, so make it type LoadBalancer.", b.Name, svc.Type)
	case len(svc.LoadBalancerIPs) == 0:
		return "", ReasonUnsupportedBackend, fmt.Sprintf("Service %s has no LoadBalancer IP yet.", b.Name)
	}
	return objectName("edge", routeNS, b.Name, fmt.Sprint(b.Port)), "", ""
}

func hasPort(ports []int32, p int32) bool {
	for _, x := range ports {
		if x == p {
			return true
		}
	}
	return false
}

func appendUnique(list []string, s string) []string {
	for _, x := range list {
		if x == s {
			return list
		}
	}
	return append(list, s)
}

func labels(t Tenant) map[string]any {
	return map[string]any{
		LabelManagedBy:                     ManagedBy,
		caasv1alpha1.LabelCluster:          t.Name,
		caasv1alpha1.LabelControlNamespace: t.ControlNamespace,
	}
}

func publishedRoute(cfg Config, t Tenant, r Route, hostnames []string, rules []any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{
			"name":      objectName("edge", r.Namespace, r.Name),
			"namespace": t.Namespace,
			"labels":    labels(t),
			"annotations": map[string]any{
				"caas.hbang.io/edge-source": r.Namespace + "/" + r.Name,
			},
		},
		"spec": map[string]any{
			"parentRefs": []any{map[string]any{
				"group":     gatewayGroup,
				"kind":      "Gateway",
				"namespace": cfg.GatewayNamespace,
				"name":      cfg.GatewayName,
			}},
			"hostnames": toAny(hostnames),
			"rules":     rules,
		},
	}}
	u.SetGroupVersionKind(GVKHTTPRoute)
	return u
}

func backendService(t Tenant, name string, port int32) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Service",
		"metadata": map[string]any{
			"name":      name,
			"namespace": t.Namespace,
			"labels":    labels(t),
		},
		// No selector: the EndpointSlice below is the only source of endpoints.
		"spec": map[string]any{
			"ports": []any{map[string]any{"name": "http", "port": int64(port), "protocol": "TCP"}},
		},
	}}
	return u
}

func backendEndpoints(t Tenant, name string, port int32, ips []string, ready bool) *unstructured.Unstructured {
	addressType := "IPv4"
	endpoints := []any{} // required field: an empty list, never null
	for _, ip := range ips {
		parsed := net.ParseIP(ip)
		if parsed == nil {
			continue
		}
		if parsed.To4() == nil {
			addressType = "IPv6"
		}
		endpoints = append(endpoints, map[string]any{
			"addresses":  []any{ip},
			"conditions": map[string]any{"ready": ready},
		})
	}
	l := labels(t)
	l["kubernetes.io/service-name"] = name
	l["endpointslice.kubernetes.io/managed-by"] = EndpointSliceManager
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "discovery.k8s.io/v1",
		"kind":       "EndpointSlice",
		"metadata": map[string]any{
			"name":      name,
			"namespace": t.Namespace,
			"labels":    l,
		},
		"addressType": addressType,
		"ports":       []any{map[string]any{"name": "http", "port": int64(port), "protocol": "TCP"}},
		"endpoints":   endpoints,
	}}
	return u
}

func toAny(s []string) []any {
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}

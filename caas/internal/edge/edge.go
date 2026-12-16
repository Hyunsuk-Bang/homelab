// Package edge publishes tenant HTTPRoutes on the management cluster's edge Gateway.
//
// Inside a tenant, apps attach HTTPRoutes to the Gateway caas-edge/edge (GatewayClass
// caas-edge, implemented here). For every route whose hostnames the TenantCluster grants
// (spec.ingress.hostnames), the edge writes into the tenant's management namespace an HTTPRoute
// on the edge Gateway plus, per backend, a selectorless Service and an EndpointSlice holding the
// backend Service's live LoadBalancer IP. Results go back to the tenant as HTTPRoute status.
//
// This package is pure logic (Build, route status) plus the tenant connection Registry; the
// reconciler lives in internal/controller/edge_controller.go.
package edge

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	// GatewayClassName, GatewayNamespace and GatewayName are the tenant-side objects apps
	// attach their HTTPRoutes to. ControllerName is the GatewayClass controller (us).
	GatewayClassName = "caas-edge"
	GatewayNamespace = "caas-edge"
	GatewayName      = "edge"
	ControllerName   = "caas.hbang.io/edge"

	// FieldOwner is the server-side-apply field manager for everything the edge writes.
	FieldOwner = "caas-edge"

	// LabelManagedBy marks the management-cluster objects the edge owns (value ManagedBy);
	// stale ones are found and deleted by this label.
	LabelManagedBy = "app.kubernetes.io/managed-by"
	ManagedBy      = "caas-edge"

	// LabelRoutesAllowed marks namespaces whose HTTPRoutes the management edge Gateway accepts
	// (its allowedRoutes selector). The edge puts it on each tenant's management namespace.
	LabelRoutesAllowed = "caas.hbang.io/edge"

	// EndpointSliceManager is the managed-by value on the edge's EndpointSlices, so the
	// EndpointSlice controller leaves them alone. A label value can't contain '/', hence the
	// dotted form (Kubernetes' own is endpointslice-controller.k8s.io).
	EndpointSliceManager = "edge.caas.hbang.io"

	gatewayGroup = "gateway.networking.k8s.io"
)

// Gateway API kinds, used as unstructured objects so caas doesn't vendor the Go types (the same
// choice internal/render makes for Cluster API).
var (
	GVKHTTPRoute    = schema.GroupVersionKind{Group: gatewayGroup, Version: "v1", Kind: "HTTPRoute"}
	GVKGateway      = schema.GroupVersionKind{Group: gatewayGroup, Version: "v1", Kind: "Gateway"}
	GVKGatewayClass = schema.GroupVersionKind{Group: gatewayGroup, Version: "v1", Kind: "GatewayClass"}
)

// Config locates the management cluster's edge Gateway that published routes attach to.
type Config struct {
	GatewayNamespace string
	GatewayName      string
}

// ParseGatewayRef parses "namespace/name". An empty string means the edge is disabled.
func ParseGatewayRef(s string) (Config, bool, error) {
	if s == "" {
		return Config{}, false, nil
	}
	ns, name, ok := strings.Cut(s, "/")
	if !ok || ns == "" || name == "" || strings.Contains(name, "/") {
		return Config{}, false, fmt.Errorf("edge gateway %q: want namespace/name", s)
	}
	return Config{GatewayNamespace: ns, GatewayName: name}, true, nil
}

// objectName joins parts into a DNS-1035 label (valid as a Service name): lowercase, '.'
// replaced by '-', and, if longer than 63 characters, cut short with a hash of the whole name
// so distinct inputs stay distinct.
func objectName(parts ...string) string {
	n := strings.ToLower(strings.ReplaceAll(strings.Join(parts, "-"), ".", "-"))
	if len(n) <= 63 {
		return n
	}
	sum := sha256.Sum256([]byte(n))
	return strings.TrimRight(n[:52], "-") + "-" + hex.EncodeToString(sum[:])[:10]
}

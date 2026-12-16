package edge

import (
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/types"

	caasv1alpha1 "github.com/hbang/caas/api/v1alpha1"
)

// covers reports whether grant g allows hostname h. An exact grant allows only itself. A
// wildcard grant "*.example.com" allows any name ending in ".example.com" (the Gateway API's
// suffix rule), including deeper wildcards such as "*.app.example.com", but not "example.com".
func covers(g, h string) bool {
	if g == h {
		return true
	}
	if !strings.HasPrefix(g, "*.") {
		return false
	}
	suffix := g[1:] // ".example.com"
	return len(h) > len(suffix) && strings.HasSuffix(h, suffix)
}

// granted splits hostnames into those some grant covers and those none does.
func granted(grants, hostnames []string) (ok, denied []string) {
	for _, h := range hostnames {
		allowed := false
		for _, g := range grants {
			if covers(g, h) {
				allowed = true
				break
			}
		}
		if allowed {
			ok = append(ok, h)
		} else {
			denied = append(denied, h)
		}
	}
	return ok, denied
}

// ResolveGrants decides which hostnames each TenantCluster may publish. A hostname granted to
// more than one cluster belongs to the oldest (creation time, then namespace/name), the same
// rule TenantClusterNetwork uses for conflicts; the others list it in lost. Overlapping but
// different grants ("*.example.com" and "app.example.com") are not conflicts: the Gateway
// prefers the exact hostname, which is the point of granting it.
func ResolveGrants(tcs []caasv1alpha1.TenantCluster) (owned, lost map[types.NamespacedName][]string) {
	sorted := append([]caasv1alpha1.TenantCluster(nil), tcs...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
			return a.CreationTimestamp.Before(&b.CreationTimestamp)
		}
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		return a.Name < b.Name
	})

	owned = map[types.NamespacedName][]string{}
	lost = map[types.NamespacedName][]string{}
	taken := map[string]bool{}
	for _, tc := range sorted {
		if tc.Spec.Ingress == nil || !tc.DeletionTimestamp.IsZero() {
			continue
		}
		key := types.NamespacedName{Namespace: tc.Namespace, Name: tc.Name}
		for _, h := range tc.Spec.Ingress.Hostnames {
			name := string(h)
			if taken[name] {
				lost[key] = append(lost[key], name)
				continue
			}
			taken[name] = true
			owned[key] = append(owned[key], name)
		}
	}
	return owned, lost
}

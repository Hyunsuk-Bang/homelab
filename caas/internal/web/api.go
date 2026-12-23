package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"

	caasv1alpha1 "github.com/hbang/caas/api/v1alpha1"
)

// apiCluster is one TenantCluster as GET /api/clusters lists it, for tools (such as hl, the
// cluster switcher in ../../../hl) that need the list without parsing HTML. It holds status
// only: the kubeconfig itself stays behind its own URL, which the UI already serves.
type apiCluster struct {
	Name                 string     `json:"name"`
	Namespace            string     `json:"namespace"`
	Phase                string     `json:"phase,omitempty"`
	Ready                bool       `json:"ready"`
	Message              string     `json:"message,omitempty"`
	KubernetesVersion    string     `json:"kubernetesVersion"`
	ControlPlaneEndpoint string     `json:"controlPlaneEndpoint,omitempty"`
	Workers              apiWorkers `json:"workers"`
	VLAN                 int        `json:"vlan,omitempty"`
	ManagedBy            string     `json:"managedBy"` // "ui", or "gitops" for anything else
	Created              time.Time  `json:"created"`
	// Kubeconfig is the path of the kubeconfig download, or empty until the cluster has a
	// namespace (the Secret may still be missing; the download then answers 404).
	Kubeconfig string `json:"kubeconfig,omitempty"`
}

type apiWorkers struct {
	Desired int32 `json:"desired"`
	Ready   int32 `json:"ready"`
}

// handleAPIClusters serves GET /api/clusters: every TenantCluster, sorted by name.
func (s *Server) handleAPIClusters(w http.ResponseWriter, r *http.Request) {
	var list caasv1alpha1.TenantClusterList
	if err := s.Client.List(r.Context(), &list); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	out := make([]apiCluster, 0, len(list.Items))
	for _, tc := range list.Items {
		c := apiCluster{
			Name:                 tc.Name,
			Namespace:            tc.Namespace,
			Phase:                tc.Status.Phase,
			KubernetesVersion:    tc.Spec.KubernetesVersion,
			ControlPlaneEndpoint: tc.Status.ControlPlaneEndpoint,
			Workers:              apiWorkers{Desired: tc.Status.ObservedWorkers.Desired, Ready: tc.Status.ObservedWorkers.Ready},
			VLAN:                 tc.Status.Allocation.VLAN,
			ManagedBy:            "gitops",
			Created:              tc.CreationTimestamp.Time,
		}
		if managedByUI(tc) {
			c.ManagedBy = "ui"
		}
		if cond := meta.FindStatusCondition(tc.Status.Conditions, caasv1alpha1.ConditionReady); cond != nil {
			c.Ready = cond.Status == "True"
			if !c.Ready {
				c.Message = cond.Message
			}
		}
		if tc.Status.Namespace != "" {
			c.Kubeconfig = "/clusters/" + url.PathEscape(tc.Namespace) + "/" + url.PathEscape(tc.Name) + "/kubeconfig"
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, http.StatusOK, map[string]any{"clusters": out})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

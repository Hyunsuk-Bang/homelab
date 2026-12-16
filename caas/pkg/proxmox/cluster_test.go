package proxmox

import "testing"

func TestHasTag(t *testing.T) {
	r := ClusterResource{Tags: Tags{"a", "caas-k8s-v1.37.2", "b", "c"}}
	for tag, want := range map[string]bool{"caas-k8s-v1.37.2": true, "a": true, "c": true, "caas-k8s-v1.37": false, "caas-k8s-v1.37.2,": false, "": false} {
		if got := r.HasTag(tag); got != want {
			t.Errorf("HasTag(%q) = %v, want %v", tag, got, want)
		}
	}
}

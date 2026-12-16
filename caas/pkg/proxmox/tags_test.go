package proxmox

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestTagsUnmarshal(t *testing.T) {
	for in, want := range map[string]Tags{
		`""`:                          {},
		`"caas-k8s-v1.37.2"`:          {"caas-k8s-v1.37.2"},
		`"a;caas-k8s-v1.37.2, b c"`:   {"a", "caas-k8s-v1.37.2", "b", "c"},
		`";;caas-golden-k8s-v1.37.2"`: {"caas-golden-k8s-v1.37.2"},
	} {
		var got Tags
		if err := json.Unmarshal([]byte(in), &got); err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s = %q, want %q", in, got, want)
		}
	}
}

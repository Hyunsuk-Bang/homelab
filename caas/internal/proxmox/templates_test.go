package proxmox

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func fixture() []resource {
	return []resource{
		{Type: "node", Node: "lab01", Status: "online"},
		{Type: "node", Node: "lab02", Status: "online"},
		{Type: "node", Node: "lab03", Status: "offline"},
		{Type: "qemu", Node: "lab01", VMID: 113, Template: 1, Tags: "caas-k8s-v1.34.3"},
		{Type: "qemu", Node: "lab01", VMID: 106, Template: 1, Tags: "caas-k8s-v1.34.3"}, // older copy
		{Type: "qemu", Node: "lab02", VMID: 110, Template: 1, Tags: "caas-k8s-v1.34.3;other"},
		{Type: "qemu", Node: "lab02", VMID: 120, Template: 1, Tags: "caas-k8s-v1.35.0"},
		{Type: "qemu", Node: "lab03", VMID: 112, Template: 1, Tags: "caas-k8s-v1.34.3"},         // node offline
		{Type: "qemu", Node: "lab01", VMID: 9106, Template: 1, Tags: "caas-golden-k8s-v1.34.3"}, // golden
		{Type: "qemu", Node: "lab01", VMID: 109, Template: 0, Tags: "caas-k8s-v1.34.3"},         // not a template
		{Type: "qemu", Node: "lab01", VMID: 130, Template: 1, Tags: "caas-k8s-latest"},          // not a version
	}
}

func TestParse(t *testing.T) {
	got := parse(fixture())
	want := []Template{
		{Node: "lab01", VMID: 113, Version: "v1.34.3"},
		{Node: "lab02", VMID: 110, Version: "v1.34.3"},
		{Node: "lab02", VMID: 120, Version: "v1.35.0"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parse:\n got %+v\nwant %+v", got, want)
	}
	if v := Versions(got); !reflect.DeepEqual(v, []string{"v1.35.0", "v1.34.3"}) {
		t.Fatalf("Versions = %v", v)
	}
	if f := ForVersion(got, "v1.34.3"); len(f) != 2 || f[0].Node != "lab01" || f[1].Node != "lab02" {
		t.Fatalf("ForVersion = %+v", f)
	}
}

func TestClientTemplatesCachesAndAuths(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/api2/json/cluster/resources" || r.Header.Get("Authorization") != "PVEAPIToken=root@pam!CAPI=s3cret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": fixture()})
	}))
	defer srv.Close()

	c := New(Config{URL: srv.URL + "/api2/json", TokenID: "root@pam!CAPI", Secret: "s3cret"})
	for range 2 {
		ts, err := c.Templates(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(ts) != 3 {
			t.Fatalf("got %d templates", len(ts))
		}
	}
	if calls != 1 {
		t.Fatalf("expected cached second call, got %d requests", calls)
	}
}

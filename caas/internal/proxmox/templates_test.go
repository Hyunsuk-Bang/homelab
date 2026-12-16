package proxmox

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	pve "github.com/hbang/caas/pkg/proxmox"
)

const fixtureJSON = `[
	{"type":"node","node":"lab01","status":"online"},
	{"type":"node","node":"lab02","status":"online"},
	{"type":"node","node":"lab03","status":"offline"},
	{"type":"qemu","node":"lab01","vmid":113,"template":1,"tags":"caas-k8s-v1.34.3"},
	{"type":"qemu","node":"lab01","vmid":106,"template":1,"tags":"caas-k8s-v1.34.3"},
	{"type":"qemu","node":"lab02","vmid":110,"template":1,"tags":"caas-k8s-v1.34.3;other"},
	{"type":"qemu","node":"lab02","vmid":120,"template":1,"tags":"caas-k8s-v1.35.0"},
	{"type":"qemu","node":"lab03","vmid":112,"template":1,"tags":"caas-k8s-v1.34.3"},
	{"type":"qemu","node":"lab01","vmid":9106,"template":1,"tags":"caas-golden-k8s-v1.34.3"},
	{"type":"qemu","node":"lab01","vmid":109,"template":0,"tags":"caas-k8s-v1.34.3"},
	{"type":"qemu","node":"lab01","vmid":130,"template":1,"tags":"caas-k8s-latest"}
]`

func fixture(t *testing.T) pve.ClusterResources {
	t.Helper()
	var crs pve.ClusterResources
	if err := json.Unmarshal([]byte(fixtureJSON), &crs); err != nil {
		t.Fatal(err)
	}
	return crs
}

func TestParse(t *testing.T) {
	got := parse(fixture(t))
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
		_, _ = io.WriteString(w, `{"data":`+fixtureJSON+`}`)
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

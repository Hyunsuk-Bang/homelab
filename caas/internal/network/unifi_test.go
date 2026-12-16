/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License").
*/

package network

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const testSiteID = "88f7af54-98f8-306a-a1c7-c9349722b1f6"

type fakeUnifi struct {
	mu     sync.Mutex
	nets   map[string]*UnifiNetwork
	groups map[string]*fwGroup
	rules  map[string]*fwRule
	nextID int
	calls  []string
}

func newFake(nets ...UnifiNetwork) *fakeUnifi {
	f := &fakeUnifi{nets: map[string]*UnifiNetwork{}, groups: map[string]*fwGroup{}, rules: map[string]*fwRule{}}
	for i := range nets {
		n := nets[i]
		f.nets[n.ID] = &n
	}
	return f
}

func (f *fakeUnifi) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("X-API-KEY") != "k" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if legacyPath, ok := strings.CutPrefix(r.URL.Path, "/proxy/network/api/s/default/rest/"); ok {
		f.calls = append(f.calls, r.Method+" legacy/"+legacyPath)
		f.serveLegacy(w, r, legacyPath)
		return
	}
	const base = "/proxy/network/integration/v1"
	path := strings.TrimPrefix(r.URL.Path, base)
	f.calls = append(f.calls, r.Method+" "+path)
	netsPath := "/sites/" + testSiteID + "/networks"

	switch {
	case r.Method == http.MethodGet && path == "/sites":
		writePage(w, []unifiSite{{ID: testSiteID, InternalReference: "default", Name: "Default"}})
	case r.Method == http.MethodGet && path == netsPath:
		var list []UnifiNetwork
		for _, n := range f.nets {
			o := *n
			o.IPv4Config = nil
			list = append(list, o)
		}
		writePage(w, list)
	case r.Method == http.MethodPost && path == netsPath:
		var raw map[string]any
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &raw)
		for _, k := range []string{"cellularBackupEnabled", "mdnsForwardingEnabled", "internetAccessEnabled", "isolationEnabled"} {
			if _, ok := raw[k]; !ok {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprintf(w, `{"message":"%s must not be null"}`, k)
				return
			}
		}
		var req UnifiCreateRequest
		_ = json.Unmarshal(body, &req)
		f.nextID++
		n := fromReq(fmt.Sprintf("net-%d", f.nextID), req)
		f.nets[n.ID] = &n
		_ = json.NewEncoder(w).Encode(n)
	case strings.HasPrefix(path, netsPath+"/"):
		id := strings.TrimPrefix(path, netsPath+"/")
		n, ok := f.nets[id]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(n)
		case http.MethodPut:
			var req UnifiCreateRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			upd := fromReq(id, req)
			f.nets[id] = &upd
			_ = json.NewEncoder(w).Encode(upd)
		case http.MethodDelete:
			delete(f.nets, id)
			w.WriteHeader(http.StatusOK)
		}
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func fromReq(id string, req UnifiCreateRequest) UnifiNetwork {
	n := UnifiNetwork{
		ID: id, Name: req.Name, Management: req.Management, Enabled: req.Enabled, VLANID: req.VLANID,
		InternetAccessEnabled: req.InternetAccessEnabled, IsolationEnabled: req.IsolationEnabled,
		CellularBackupEnabled: req.CellularBackupEnabled, MDNSForwardingEnabled: req.MDNSForwardingEnabled,
		IPv4Config: req.IPv4Config,
	}
	n.Metadata.Origin = originUserDefined
	return n
}

func writePage[T any](w http.ResponseWriter, data []T) {
	_ = json.NewEncoder(w).Encode(page[T]{Offset: 0, Limit: pageLimit, Count: len(data), TotalCount: len(data), Data: data})
}

func testSpec() Spec {
	return Spec{
		Ref:       Ref{ClusterID: "ns/c1", VLAN: 30},
		Subnet:    "10.30.0.0/24",
		Gateway:   "10.30.0.1",
		Isolation: Isolation{AllowInternet: true},
	}
}

func client(t *testing.T, f *fakeUnifi, site string) *UnifiClient {
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return NewUnifi(UnifiConfig{URL: srv.URL, APIKey: "k", Site: site})
}

func TestEnsureNetworkCreateThenIdempotent(t *testing.T) {
	f := newFake()
	u := client(t, f, "default")
	ctx := context.Background()

	st, err := u.EnsureNetwork(ctx, testSpec())
	if err != nil {
		t.Fatal(err)
	}
	if st.ResourceRefs["networkId"] != "net-1" {
		t.Fatalf("networkId = %q", st.ResourceRefs["networkId"])
	}
	n := f.nets["net-1"]
	if n.Name != "caas-hbang-vlan-30" || n.VLANID != 30 || n.Management != "GATEWAY" ||
		n.IPv4Config.HostIPAddress != "10.30.0.1" || n.IPv4Config.PrefixLength != 24 || !n.InternetAccessEnabled {
		t.Fatalf("unexpected network: %+v", n)
	}

	f.calls = nil
	if _, err := u.EnsureNetwork(ctx, testSpec()); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "PUT") || strings.HasPrefix(c, "POST") || c == "GET /sites" {
			t.Fatalf("second reconcile should be read-only with cached site, got %v", f.calls)
		}
	}
}

func TestEnsureNetworkAdoptsLegacyAndUpdates(t *testing.T) {
	legacy := UnifiNetwork{ID: "old", Name: "caas-vlan-30", Management: "GATEWAY", Enabled: true, VLANID: 30,
		IPv4Config: &UnifiIpv4Config{HostIPAddress: "10.30.0.1", PrefixLength: 24}}
	legacy.Metadata.Origin = originUserDefined
	f := newFake(legacy)
	u := client(t, f, testSiteID)

	if _, err := u.EnsureNetwork(context.Background(), testSpec()); err != nil {
		t.Fatal(err)
	}
	if got := f.nets["old"].Name; got != "caas-hbang-vlan-30" {
		t.Fatalf("legacy network not renamed, name=%q", got)
	}
	if len(f.nets) != 1 {
		t.Fatalf("expected adoption, not a new network: %d networks", len(f.nets))
	}
}

func TestEnsureNetworkRefusesUnmanaged(t *testing.T) {
	other := UnifiNetwork{ID: "x", Name: "IoT", Management: "GATEWAY", VLANID: 30}
	other.Metadata.Origin = originUserDefined
	u := client(t, newFake(other), testSiteID)
	if _, err := u.EnsureNetwork(context.Background(), testSpec()); err == nil || !strings.Contains(err.Error(), "unmanaged") {
		t.Fatalf("expected unmanaged error, got %v", err)
	}
}

func TestDeleteNetwork(t *testing.T) {
	mine := UnifiNetwork{ID: "a", Name: "caas-hbang-vlan-30", VLANID: 30}
	mine.Metadata.Origin = originUserDefined
	theirs := UnifiNetwork{ID: "b", Name: "IoT", VLANID: 31}
	theirs.Metadata.Origin = originUserDefined
	f := newFake(mine, theirs)
	u := client(t, f, testSiteID)
	ctx := context.Background()

	if err := u.DeleteNetwork(ctx, Spec{Ref: Ref{VLAN: 30}}); err != nil {
		t.Fatal(err)
	}
	if err := u.DeleteNetwork(ctx, Spec{Ref: Ref{VLAN: 31}}); err != nil {
		t.Fatal(err)
	}
	if err := u.DeleteNetwork(ctx, Spec{Ref: Ref{VLAN: 30}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.nets["a"]; ok {
		t.Fatal("owned network not deleted")
	}
	if _, ok := f.nets["b"]; !ok {
		t.Fatal("unmanaged network was deleted")
	}
}

func TestSiteNotFound(t *testing.T) {
	u := client(t, newFake(), "nope")
	if _, err := u.EnsureNetwork(context.Background(), testSpec()); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected site not found, got %v", err)
	}
}

package unifi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func serve(t *testing.T, h http.HandlerFunc) *UnifiClient {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return New(srv.URL, "k")
}

func TestNotFound(t *testing.T) {
	uc := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-KEY") != "k" || r.URL.Path != IntegrationPath+"/sites/s1/networks/n1" {
			t.Errorf("request = %s %v", r.URL.Path, r.Header)
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"statusCode":404,"code":"api.err.NotFound","message":"Network not found","requestId":"r1"}`)
	})
	_, err := uc.Site("s1").Network("n1").Get(context.Background())
	if !IsNotFound(err) || !strings.Contains(err.Error(), "Network not found") {
		t.Fatalf("err = %v", err)
	}
}

func TestClassicErrors(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
	}{
		{http.StatusOK, `{"meta":{"rc":"error","msg":"api.err.FirewallGroupInUse"},"data":[]}`},
		{http.StatusBadRequest, `{"meta":{"rc":"error","msg":"api.err.FirewallGroupInUse"},"data":[]}`},
	} {
		uc := serve(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != ClassicPath+"default/rest/firewallgroup/g1" {
				t.Errorf("path = %s", r.URL.Path)
			}
			w.WriteHeader(c.status)
			_, _ = io.WriteString(w, c.body)
		})
		err := uc.Classic("default").FirewallGroup("g1").Delete(context.Background())
		if err == nil || !strings.Contains(err.Error(), "api.err.FirewallGroupInUse") {
			t.Errorf("HTTP %d: err = %v", c.status, err)
		}
	}
}

func TestCollect(t *testing.T) {
	uc := serve(t, func(w http.ResponseWriter, r *http.Request) {
		off, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		if off == 0 {
			_, _ = io.WriteString(w, `{"offset":0,"count":2,"totalCount":3,"data":[{"id":"a"},{"id":"b"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"offset":2,"count":1,"totalCount":3,"data":[{"id":"c"}]}`)
	})
	sites, err := Collect(context.Background(), uc.Sites)
	if err != nil || len(sites) != 3 || sites[2].ID != "c" {
		t.Fatalf("sites = %+v, err = %v", sites, err)
	}
}

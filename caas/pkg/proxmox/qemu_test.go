package proxmox

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestUpdateConfig(t *testing.T) {
	var gotMethod, gotPath, gotCT string
	var gotForm url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotCT = r.Method, r.URL.Path, r.Header.Get("Content-Type")
		body, _ := io.ReadAll(r.Body)
		gotForm, _ = url.ParseQuery(string(body))
		_, _ = io.WriteString(w, `{"data":null}`)
	}))
	defer srv.Close()

	on := true
	err := New(srv.URL+"/api2/json", "u@pam!t", "s").Node("pve1").Qemu("123").UpdateConfig(context.Background(), ConfigOptions{
		Cores:  4,
		Memory: 8192,
		Agent:  &on,
		Net0:   &NetDevice{Bridge: "vmbr0", Tag: 31, MACAddr: "BC:24:11:00:00:01"},
		Tags:   []string{"capi-pve", "cluster-a"},
		Delete: []string{"ide2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodPut || gotPath != "/api2/json/nodes/pve1/qemu/123/config" {
		t.Errorf("request = %s %s", gotMethod, gotPath)
	}
	if gotCT != "application/x-www-form-urlencoded" {
		t.Errorf("Content-Type = %q", gotCT)
	}
	want := map[string]string{
		"cores":  "4",
		"memory": "8192",
		"agent":  "1",
		"net0":   "model=virtio,macaddr=BC:24:11:00:00:01,bridge=vmbr0,tag=31",
		"tags":   "capi-pve;cluster-a",
		"delete": "ide2",
	}
	for k, v := range want {
		if got := gotForm.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if len(gotForm) != len(want) {
		t.Errorf("sent %d keys, want %d: %v", len(gotForm), len(want), gotForm)
	}
}

func TestConfigOptionsTags(t *testing.T) {
	if v := (ConfigOptions{}).values(); v.Has("tags") || v.Has("delete") {
		t.Errorf("nil Tags must leave tags alone, got %v", v)
	}
	v := ConfigOptions{Tags: []string{}, Delete: []string{"cicustom"}}.values()
	if v.Has("tags") || v.Get("delete") != "cicustom,tags" {
		t.Errorf("empty Tags must delete tags, got %v", v)
	}
}

func TestGetConfig(t *testing.T) {
	var gotMethod, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		_, _ = io.WriteString(w, `{"data":{"name":"w1","description":"capi-pve default/w1 uid=u\n","digest":"abc",`+
			`"tags":"a;b","template":1,"cores":4,"sockets":1,"memory":"8192","net0":"virtio=BC:24:11:00:00:01,bridge=vmbr0"}}`)
	}))
	defer srv.Close()

	c, err := New(srv.URL+"/api2/json", "u@pam!t", "s").Node("pve1").Qemu("123").GetConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodGet || gotPath != "/api2/json/nodes/pve1/qemu/123/config" {
		t.Errorf("request = %s %s", gotMethod, gotPath)
	}
	if c.Name != "w1" || c.Description != "capi-pve default/w1 uid=u\n" || c.Digest != "abc" ||
		len(c.Tags) != 2 || !bool(c.Template) || c.Cores != 4 || c.Sockets != 1 {
		t.Errorf("config = %+v", c)
	}
}

func TestNodeTasksActive(t *testing.T) {
	var gotQuery url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api2/json/nodes/pve1/tasks" {
			t.Errorf("path = %s", r.URL.Path)
		}
		gotQuery = r.URL.Query()

		_, _ = io.WriteString(w, `{"data":[`+
			`{"upid":"UPID:pve1:1:1:1:qmstop:123:root@pam:","type":"qmstop","id":"123","starttime":10},`+
			`{"upid":"UPID:pve1:2:2:2:qmstart:123:root@pam:","type":"qmstart","id":"123","starttime":5,"endtime":6,"status":"OK"}]}`)
	}))
	defer srv.Close()

	tasks, err := New(srv.URL+"/api2/json", "u@pam!t", "s").Node("pve1").Tasks(context.Background(), TaskFilter{VMID: 123, Active: true})
	if err != nil {
		t.Fatal(err)
	}
	if gotQuery.Get("vmid") != "123" || gotQuery.Get("source") != "active" {
		t.Errorf("query = %v", gotQuery)
	}
	if len(tasks) != 1 || tasks[0].Type != "qmstop" || !tasks[0].Running() {
		t.Fatalf("want only the running qmstop, got %+v", tasks)
	}
}

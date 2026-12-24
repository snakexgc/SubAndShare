package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"subandshare/internal/inbound"
	"subandshare/internal/panel"
)

// Use separate copies of the same fixture. Every panel has local inbound 1
// with the same port, remark and revision, but stores its changes separately.
func setupInboundPanels(t *testing.T, wrap func(string, http.Handler) http.Handler) (*server, config) {
	t.Helper()
	s := newSecurityServer(t)
	c, err := s.load()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b", "c"} {
		guid := "panel-" + name
		next := previewPanels()
		var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/nodes/") || strings.Contains(r.URL.Path, "/setting/apiTokens") {
				t.Error("unexpected request to a panel management endpoint")
				http.NotFound(w, r)
				return
			}
			if r.URL.Path == "/a/panel/api/server/status" {
				respond(w, 200, jsonObj{"success": true, "obj": jsonObj{"panelGuid": guid}})
				return
			}
			next.ServeHTTP(w, r)
		})
		if wrap != nil {
			h = wrap(name, h)
		}
		mock := httptest.NewServer(h)
		t.Cleanup(mock.Close)
		c.Machines = append(c.Machines, machine{ID: name, Name: name, GUID: guid,
			Config: panel.Config{URL: mock.URL + "/a", Token: "test-admin"}})
	}
	if err := s.save(c); err != nil {
		t.Fatal(err)
	}
	return s, c
}

func TestInboundActionsArePanelLocal(t *testing.T) {
	s, c := setupInboundPanels(t, nil)
	ctx := t.Context()
	run := func(action string, body jsonObj, wantOK bool) {
		t.Helper()
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.manage(ctx, &c, action, b); (err == nil) != wantOK {
			t.Fatalf("%s: %v", action, err)
		}
	}
	list := func(machineID string) []inbound.Summary {
		t.Helper()
		p, err := s.verifiedPanel(ctx, c, machineID)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := inbound.List(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	input := inbound.Input{Remark: "changed", Port: 8443, ShareAddr: "edge.example.com", Target: "origin.example.com"}
	run("inboundCreate", jsonObj{"target": "a", "input": input}, false)
	run("inboundCreate", jsonObj{"machineId": "b", "input": input}, true)
	run("inboundUpdate", jsonObj{"machineId": "a", "id": 1, "input": input}, true)
	run("inboundToggle", jsonObj{"machineId": "a", "id": 1, "enable": false}, true)
	run("inboundToggle", jsonObj{"machineId": "b", "id": 1}, false)
	run("inboundToggle", jsonObj{"id": 1, "enable": false}, false)
	a, b, other := list("a"), list("b"), list("c")
	if len(a) != 1 || len(b) != 2 || len(other) != 1 || a[0].Port != input.Port || a[0].Enable ||
		!b[0].Enable || b[0].Port != other[0].Port || b[1].NodeID != 0 || b[1].Port != input.Port {
		t.Fatal("create, update or toggle crossed panel boundaries")
	}
	c.Profiles[0].Edges = []linkEdge{{ID: "a-direct", MachineID: "a", InboundID: 1, ExitID: "a", OutboundTag: "direct"}}
	run("inboundDelete", jsonObj{"machineId": "a", "id": 1}, false)
	run("inboundDelete", jsonObj{"machineId": "b", "id": 1}, true)
	if a, b := list("a"), list("b"); len(a) != 1 || a[0].ID != 1 || len(b) != 1 || b[0].ID == 1 {
		t.Fatal("deletion protection should match both machine ID and local inbound ID")
	}
	c.Machines[0].GUID = "changed"
	run("inboundToggle", jsonObj{"machineId": "a", "id": 1, "enable": true}, false)
}

func TestInboundActionsRejectMirrors(t *testing.T) {
	var writes atomic.Int32
	s, c := setupInboundPanels(t, func(name string, next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "POST" {
				writes.Add(1)
			}
			if strings.HasSuffix(r.URL.Path, "/inbounds/get/1") || strings.HasSuffix(r.URL.Path, "/inbounds/list") {
				row := jsonObj{"id": 1, "nodeId": 6, "port": 443, "tag": "inbound-443", "protocol": "vless",
					"settings": jsonObj{}, "streamSettings": jsonObj{"network": "tcp", "security": "reality", "realitySettings": jsonObj{}}}
				var obj any = row
				if strings.HasSuffix(r.URL.Path, "/list") {
					obj = []jsonObj{row}
				}
				respond(w, 200, jsonObj{"success": true, "obj": obj})
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	req, _ := json.Marshal(jsonObj{"machineId": "a", "id": 1, "port": 443, "tag": "inbound-443", "protocol": "vless",
		"enable": true, "input": inbound.Input{Port: 443, ShareAddr: "edge.example.com", Target: "origin.example.com"}})
	for _, action := range []string{"inboundGet", "inboundUpdate", "inboundToggle", "inboundDelete", "inboundAdvanced"} {
		if _, err := s.manage(t.Context(), &c, action, req); err == nil {
			t.Fatal("accepted a remote mirror", action)
		}
	}
	p, err := s.verifiedPanel(t.Context(), c, "a")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := inbound.List(t.Context(), p)
	if err != nil || len(rows) != 1 || rows[0].Rotation == "" {
		t.Fatal("missing mirror fixture")
	}
	req, _ = json.Marshal(rotationRequest{Items: []rotationItem{{"a", 1, rows[0].Rotation}}})
	v, err := s.manage(t.Context(), &c, "inboundRotate", req)
	if err != nil || v.(rotationReport).Results[0].Status != "skipped" || writes.Load() != 0 {
		t.Fatal("mirror was not excluded")
	}
}

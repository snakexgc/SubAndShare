package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

type discoveryMachine struct {
	ID           string
	LocalCount   *int
	InboundError string
}

type discoverySnapshot struct {
	Machines []discoveryMachine
	Inbounds []localInbound
}

func TestDiscoverySaveAndRefresh(t *testing.T) {
	panels := previewPanels()
	var recovered atomic.Bool
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected panel write during discovery: %s", r.URL.Path)
		}
		switch r.URL.Path {
		case "/a/panel/api/inbounds/list":
			respond(w, 200, jsonObj{"success": true, "obj": []jsonObj{
				{"id": 1, "remark": "existing", "protocol": "vless", "port": 443, "enable": false,
					"settings": jsonObj{"clients": []jsonObj{{"id": "secret-uuid", "email": "secret-email"}}},
					"streamSettings": jsonObj{"network": "tcp", "security": "reality", "realitySettings": jsonObj{
						"privateKey": "secret-key", "target": "origin.example:443", "serverNames": []string{"one.example", "two.example"},
					}}},
				{"id": 2, "nodeId": 42, "remark": "foreign-mirror"},
			}})
		case "/b/panel/api/inbounds/list":
			if !recovered.Load() {
				http.Error(w, "secret-panel-error", 503)
				return
			}
			respond(w, 200, jsonObj{"success": true, "obj": []jsonObj{}})
		default:
			panels.ServeHTTP(w, r)
		}
	}))
	defer mock.Close()
	h := newSecurityServer(t).handler()
	cookie := adminCookie(t, h, "setup", testAdminPassword)
	call := func(action string, in, out any) {
		t.Helper()
		w := checkAPI(t, h, cookie, action, in, 200)
		for _, forbidden := range []string{"secret-", "foreign-mirror", `"settings"`, `"streamSettings"`} {
			if strings.Contains(w.Body.String(), forbidden) {
				t.Fatalf("%s exposed %s", action, forbidden)
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
	var firstID string
	for _, name := range []string{"a", "b"} {
		f := formMachine{Name: name, URL: mock.URL + "/" + name, Mode: "token", Token: "test-admin"}
		for _, action := range []string{"machineTest", "machineSave"} {
			var m discoveryMachine
			call(action, f, &m)
			if name == "a" {
				if m.LocalCount == nil || *m.LocalCount != 1 || m.InboundError != "" {
					t.Fatalf("%s should count only the local disabled inbound", action)
				}
				firstID = m.ID
			} else if m.LocalCount != nil || m.InboundError == "" {
				t.Fatalf("%s misreported an unavailable list as an empty list", action)
			}
		}
	}
	var before, after discoverySnapshot
	call("state", jsonObj{}, &before)
	if len(before.Machines) != 2 || before.Machines[1].LocalCount != nil || before.Machines[1].InboundError == "" ||
		len(before.Inbounds) != 1 {
		t.Fatal("one failed panel must not block discovery on other standalone panels")
	}
	r := before.Inbounds[0]
	if firstID == "" || r.MachineID != firstID || r.Remark != "existing" || r.Enable || r.Port != 443 || r.Clients != 1 || r.Security != "reality" {
		t.Fatal("standalone inbound summary lost its owner or display fields")
	}
	if r.Target != "origin.example:443" || r.SNI != "one.example, two.example" {
		t.Fatal("missing REALITY destination or server names in local details")
	}
	recovered.Store(true)
	call("state", jsonObj{}, &after)
	if len(after.Machines) != 2 || after.Machines[1].LocalCount == nil || *after.Machines[1].LocalCount != 0 || after.Machines[1].InboundError != "" {
		t.Fatal("refresh did not distinguish an empty panel from an unavailable one")
	}
}

func TestDiscoverySameIDsAcrossPanels(t *testing.T) {
	panels := previewPanels()
	var extra atomic.Bool
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if extra.Load() && r.URL.Path == "/b/panel/api/inbounds/list" {
			// This local inbound shares ID 3 with panel C.
			respond(w, 200, jsonObj{"success": true, "obj": []jsonObj{
				{"id": 72, "tag": "inbound-444", "protocol": "vless", "port": 444, "enable": true},
				{"id": 3, "tag": "extra", "protocol": "vless", "port": 8443, "enable": true},
			}})
			return
		}
		panels.ServeHTTP(w, r)
	}))

	extra.Store(true)
	raw, err := json.Marshal(s.state(t.Context(), *c))
	if err != nil {
		t.Fatal(err)
	}
	var snap discoverySnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Machines) != 3 || len(snap.Inbounds) != 4 {
		t.Fatal("missing local inbounds")
	}
	for i, want := range []int{1, 2, 1} {
		if n := snap.Machines[i].LocalCount; n == nil || *n != want {
			t.Errorf("panel %d should report %d local inbounds", i, want)
		}
	}
	ports := map[string]int{}
	for _, r := range snap.Inbounds {
		if r.ID != 3 {
			continue
		}
		ports[r.MachineID] = r.Port
	}
	if !maps.Equal(ports, map[string]int{ids[1]: 8443, ids[2]: 445}) {
		t.Fatal("local IDs collided between peers")
	}
}

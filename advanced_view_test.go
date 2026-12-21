package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"subandshare/internal/inbound"
)

func TestAdvancedView(t *testing.T) {
	var reads atomic.Int32
	s, _ := setupInboundPanels(t, func(name string, panels http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/server/getConfigJson") {
				t.Error("advanced view must not request the running server configuration")
			}
			if !strings.Contains(r.URL.Path, "/inbounds/get/") {
				panels.ServeHTTP(w, r)
				return
			}
			reads.Add(1)
			if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer test-admin" {
				t.Error("expected authenticated inbound read")
			}
			rec := httptest.NewRecorder()
			panels.ServeHTTP(rec, r)
			var env struct{ Obj jsonObj }
			if json.Unmarshal(rec.Body.Bytes(), &env) != nil || env.Obj == nil {
				http.NotFound(w, r)
				return
			}
			// The panels have matching inbound IDs but different saved keys.
			env.Obj["settings"] = jsonObj{
				"clients":    []jsonObj{{"id": "client-uuid", "email": "client-email"}},
				"decryption": "secret-dec", "encryption": "secret-enc-" + name,
				"testseed": []int{900, 500, 900, 256},
			}
			env.Obj["streamSettings"] = jsonObj{"network": "tcp", "security": "reality", "realitySettings": jsonObj{
				"privateKey": "secret-private", "mldsa65Seed": "secret-seed",
			}}
			env.Obj["clientStats"] = []jsonObj{{"email": "client-mail"}}
			respond(w, 200, jsonObj{"success": true, "obj": env.Obj})
		})
	})
	h := s.handler()
	cookie := adminCookie(t, h, "setup", testAdminPassword)
	f := jsonObj{"machineId": "a", "id": 1, "tag": "inbound-443", "port": 443, "protocol": "vless", "listen": ""}
	checkAPI(t, h, nil, "inboundAdvanced", f, 401)
	checkAPI(t, h, &http.Cookie{Name: "sas_session", Value: strings.Repeat("0", 64)}, "inboundAdvanced", f, 401)
	if reads.Load() != 0 {
		t.Fatal("unauthorized requests reached panel")
	}
	view := func(panel string) {
		t.Helper()
		before := reads.Load()
		w := checkAPI(t, h, cookie, "inboundAdvanced", f, 200)
		var data inbound.ConfigView
		if reads.Load() != before+1 || json.Unmarshal(w.Body.Bytes(), &data) != nil || data.Source != "panel" {
			t.Fatal("expected one saved inbound record from the panel")
		}
		var row jsonObj
		if json.Unmarshal([]byte(data.JSON), &row) != nil || len(row) != 7 || row["tag"] != f["tag"] ||
			row["listen"] != "" || row["protocol"] != f["protocol"] || row["port"] != float64(f["port"].(int)) {
			t.Fatal("expected only the advanced editor's connection fields and three sections")
		}
		for key, section := range map[string]string{"settings": data.Settings, "streamSettings": data.StreamSettings, "sniffing": data.Sniffing} {
			var wrapper map[string]jsonObj
			if json.Unmarshal([]byte(section), &wrapper) != nil || len(wrapper) != 1 || wrapper[key] == nil || row[key] == nil {
				t.Fatalf("missing %s section or invalid section wrapper", key)
			}
		}
		for _, term := range []string{"client-", "clients", "clientStats"} {
			if strings.Contains(w.Body.String(), term) {
				t.Fatal("advanced JSON must not include client records or statistics")
			}
		}
		for _, value := range []string{"secret-enc-" + panel, "secret-dec", "secret-private", "secret-seed"} {
			if !strings.Contains(data.JSON, value) || !strings.Contains(data.Settings+data.StreamSettings, value) {
				t.Fatal("full view lost a nested inbound field or read the wrong panel")
			}
		}
	}
	view("a")
	f["tag"] = "other-inbound"
	checkAPI(t, h, cookie, "inboundAdvanced", f, 400)
	f["machineId"], f["tag"] = "b", "inbound-443"
	view("b")
	f["machineId"] = "gone"
	checkAPI(t, h, cookie, "inboundAdvanced", f, 400)
	delete(f, "machineId")
	checkAPI(t, h, cookie, "inboundAdvanced", f, 400)
	f["machineId"] = "a"
	checkAPI(t, h, cookie, "inboundToggle", jsonObj{"machineId": "a", "id": 1, "enable": false}, 200)
	view("a")
	f["draft"] = inbound.Input{Port: 8443, Target: "new.example.org", ShareAddr: "edge.example.org"}
	draft := checkAPI(t, h, cookie, "inboundAdvanced", f, 200)
	if !strings.Contains(draft.Body.String(), "secret-enc-a") || !strings.Contains(draft.Body.String(), "new.example.org") {
		t.Fatal("preview lost the selected panel's keys or the requested changes")
	}
	delete(f, "draft")
	view("a")
}

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"subandshare/internal/inbound"
	"subandshare/internal/subscription"
)

func TestInboundWithUnchangedTagAppliesAndKeepsEnforcingQuota(t *testing.T) {
	mock := previewPanels()
	var failed atomic.Bool
	var edits, applies atomic.Int32
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/a/panel/api/inbounds/update/1" {
			edits.Add(1)
		}
		if edits.Load() != 0 && r.URL.Path == "/a/panel/api/xray/update" {
			applies.Add(1)
			if failed.Load() {
				http.Error(w, "reload unavailable", 503)
				return
			}
		}
		mock.ServeHTTP(w, r)
	}))
	applyGraph(t, s, c, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"}})
	addMember(t, s, c, "direct", true)
	h := s.handler()
	admin := adminCookie(t, h, "login", testAdminPassword)
	b := c.Users[0].Panels[c.Profiles[0].Edges[0].ID]
	failed.Store(true)
	response := checkAPI(t, h, admin, "inboundUpdate", jsonObj{
		"machineId": ids[0], "id": 1, "input": inbound.Input{Remark: "new", Port: 443, ShareAddr: "server1.example.com", Target: "new.example.com"},
	}, http.StatusBadRequest)
	var status struct{ Pending bool }
	if json.Unmarshal(response.Body.Bytes(), &status) != nil || !status.Pending || applies.Load() == 0 {
		t.Fatal("saved inbound did not report pending reload")
	}
	setCounter(t, s, *c, b, 901, 100)
	s.reconcile(t.Context())
	fresh := recoveryConfig(t, s)
	if !fresh.hasPending() || !fresh.Users[0].Capped {
		t.Fatal("pending reload prevented quota enforcement")
	}
	p, err := s.verifiedPanel(t.Context(), fresh, ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if v, err := subscription.Get(t.Context(), p, b.Record); err != nil || v.Enable {
		t.Fatal("entry still enabled while over quota", err)
	}
	n := applies.Load()
	failed.Store(false)
	if result := checkAPI(t, h, admin, "syncStatus", jsonObj{}, 200); strings.TrimSpace(result.Body.String()) != "true" || applies.Load() != n {
		t.Fatal("status check attempted a write")
	}
	s.reconcile(t.Context())
	if recoveryConfig(t, s).hasPending() || edits.Load() != 1 || applies.Load() != n+1 {
		t.Fatal("did not finish just the missing reload")
	}
}

func TestInboundUpdateRefreshesTransit(t *testing.T) {
	for _, scenario := range []string{"transient", "restart", "lost reply and watch failure"} {
		t.Run(scenario, func(t *testing.T) {
			mock := previewPanels()
			var edits, attempts, watchWrites atomic.Int32
			var offline atomic.Bool
			offline.Store(scenario == "restart")
			watch := scenario == "lost reply and watch failure"
			s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path := r.URL.Path
				switch {
				case path == "/b/panel/api/inbounds/update/2":
					edits.Add(1)
					// Model a panel that regenerates the native tag from the port.
					var body jsonObj
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						http.Error(w, err.Error(), 400)
						return
					}
					delete(body, "tag")
					raw, _ := json.Marshal(body)
					r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(raw)), int64(len(raw))
					if watch {
						mock.ServeHTTP(httptest.NewRecorder(), r)
						http.Error(w, "lost reply", 503)
						return
					}
				case watch && path == "/b/panel/api/realityWatch/status/2":
					spare := "old.example.org"
					if watchWrites.Load() > 0 {
						spare = "new.example.org"
					}
					respond(w, 200, jsonObj{"success": true, "obj": jsonObj{"auto": true, "spares": []string{spare}}})
					return
				case watch && path == "/b/panel/api/realityWatch/save/2":
					if watchWrites.Add(1) == 1 {
						http.Error(w, "watch unavailable", 503)
						return
					}
					var body struct {
						Auto   *bool
						Spares []string
					}
					if json.NewDecoder(r.Body).Decode(&body) != nil || body.Auto == nil || *body.Auto ||
						len(body.Spares) != 1 || body.Spares[0] != "new.example.org" {
						t.Error("watch retry did not preserve current spares and disable auto")
					}
					respond(w, 200, jsonObj{"success": true})
					return
				case edits.Load() == 0:
				case strings.HasPrefix(path, "/b/panel/api/clients/subLinks/"):
					// previewPanels normally advertises a fixed address and port.
					rec := httptest.NewRecorder()
					mock.ServeHTTP(rec, r)
					io.WriteString(w, strings.ReplaceAll(rec.Body.String(), "@server2.example.com:444?", "@transit.example.com:8443?"))
					return
				case path == "/a/panel/api/xray/update":
					if attempts.Add(1) == 1 && scenario == "transient" || offline.Load() {
						http.Error(w, "entry unavailable", 503)
						return
					}
				case path == "/c/panel/api/xray/update" || r.Method == "POST" && strings.Contains(path, "/clients/"):
					t.Errorf("unexpected mutation during transit refresh: %s", path)
				}
				mock.ServeHTTP(w, r)
			}))
			applyGraph(t, s, c, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[1], OutboundTag: "direct"}})
			addMember(t, s, c, "member", true)
			edge, before := c.Profiles[0].Edges[0], c.Users[0]
			setCounter(t, s, *c, before.Panels[edge.ID], 12, 34)
			h := s.handler()
			admin := adminCookie(t, h, "login", testAdminPassword)
			status := http.StatusOK
			if offline.Load() {
				status = http.StatusBadRequest
			}
			checkAPI(t, h, admin, "inboundUpdate", jsonObj{
				"machineId": ids[1], "id": 2,
				"input": inbound.Input{Remark: "changed", Port: 8443, ShareAddr: "transit.example.com", Target: "www.example.org"},
			}, status)
			if offline.Load() {
				pending := recoveryConfig(t, s)
				if !pending.LinksPending || pending.LinksError == "" || pending.PendingInbound == nil ||
					pending.PendingInbound.MachineID != ids[1] || pending.PendingInbound.ID != 2 {
					t.Fatal("missing durable inbound refresh")
				}
				offline.Store(false)
				s = newServer(s.vault)
				s.reconcile(t.Context())
			}
			after := recoveryConfig(t, s)
			if after.hasPending() || after.PendingInbound != nil || after.LinksError != "" || len(after.LinkMachines) != 0 {
				t.Fatal("inbound refresh still pending", after.LinksError)
			}
			if edits.Load() != 1 || watch && watchWrites.Load() != 2 || !watch && attempts.Load() < 2 {
				t.Fatalf("edits=%d watch saves=%d entry writes=%d", edits.Load(), watchWrites.Load(), attempts.Load())
			}
			if len(after.Users) != 1 || after.Users[0].ID != before.ID || after.Users[0].Key != before.Key {
				t.Fatal("inbound edit replaced the member or subscription key")
			}
			u := after.Users[0]
			for key, previous := range before.Panels {
				current := u.Panels[key]
				if current.UUID != previous.UUID || current.Record != previous.Record {
					t.Fatal("inbound edit changed a client identity")
				}
			}
			hop := u.Panels[edge.hop()]
			settings, _ := hop.Outbound["settings"].(map[string]any)
			if settings["address"] != "transit.example.com" || settings["port"] != float64(8443) || settings["id"] != hop.UUID {
				t.Fatal("saved relay did not follow the edited transit")
			}
			template := func(id string) string {
				t.Helper()
				p, err := s.verifiedPanel(t.Context(), after, id)
				if err != nil {
					t.Fatal(err)
				}
				var raw string
				if err := p.Do(t.Context(), "POST", "/xray/", jsonObj{}, &raw); err != nil {
					t.Fatal(err)
				}
				return raw
			}
			entry, exit := template(ids[0]), template(ids[1])
			if !strings.Contains(entry, `"address":"transit.example.com"`) || !strings.Contains(entry, `"port":8443`) ||
				!strings.Contains(entry, hop.UUID) || strings.Contains(entry, "server2.example.com") ||
				!strings.Contains(exit, `"inboundTag":["inbound-8443"]`) || strings.Contains(exit, "inbound-444") ||
				!strings.Contains(exit, hop.Record.Email) {
				t.Fatal("entry relay or exit rule still points to the previous transit")
			}
			view, err := s.portalSnapshot(t.Context(), after, u)
			if err != nil || len(view.Nodes) != 1 || !view.Nodes[0].Relay || view.Up != 24 || view.Down != 68 {
				t.Fatal("subscription or usage changed after editing transit", err)
			}
		})
	}
}

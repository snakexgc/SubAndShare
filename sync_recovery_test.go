package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"subandshare/internal/subscription"
)

func recoveryConfig(t *testing.T, s *server) config {
	t.Helper()
	c, err := s.load()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Lose the response after the panel has committed a change. Only the durable
// plan is available to a fresh server, with no browser or retry API involved.
func TestReconcileResumesUserChanges(t *testing.T) {
	for _, action := range []string{"register", "userSave", "userRotate", "userReset", "userDelete"} {
		t.Run(action, func(t *testing.T) {
			mock := previewPanels()
			var armed atomic.Bool
			var writes atomic.Int32
			s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "POST" && strings.Contains(r.URL.Path, "/clients/") {
					hit := action == "register" && strings.HasSuffix(r.URL.Path, "/add") ||
						action == "userReset" && strings.Contains(r.URL.Path, "/clients/resetTraffic/") ||
						action == "userDelete" && strings.HasSuffix(r.URL.Path, "/del")
					if strings.HasSuffix(r.URL.Path, "/update") {
						body, _ := io.ReadAll(r.Body)
						r.Body = io.NopCloser(bytes.NewReader(body))
						hit = action == "userSave" || action == "userRotate" && bytes.Contains(body, []byte(`"subId"`))
					}
					if hit {
						writes.Add(1)
						if armed.Swap(false) {
							mock.ServeHTTP(httptest.NewRecorder(), r)
							http.Error(w, "lost response", 503)
							return
						}
					}
				}
				mock.ServeHTTP(w, r)
			}))
			applyGraph(t, s, c, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"}})
			path := c.Profiles[0].Edges[0].ID
			armed.Store(action == "register")
			addMember(t, s, c, "recover", action != "register")
			if action != "register" {
				u := c.Users[0]
				setCounter(t, s, *c, u.Panels[path], 12, 34)
				armed.Store(true)
				policy := u.Desired
				policy.Enable = false // A pending disable must not be skipped by the quota monitor.
				userAction(t, s, c, action, jsonObj{"id": u.ID, "name": u.Name, "input": policy}, false)
			}
			before := c.Users[0]
			if armed.Load() || before.Pending == "" || len(c.Invites) != 0 {
				t.Fatal("missing durable operation or invitation still usable")
			}
			expected := before.Panels[path]
			if action == "userRotate" {
				if expected.NextRecord == nil || expected.NextUUID == "" {
					t.Fatal("lost planned rotation")
				}
				expected.Record, expected.UUID = *expected.NextRecord, expected.NextUUID
			}

			s = newServer(s.vault)
			s.reconcile(t.Context())
			after := recoveryConfig(t, s)
			if after.LinksPending || len(after.LinkMachines) != 0 || len(after.Invites) != 0 {
				t.Fatal("recovery did not finish or restored a consumed invitation")
			}
			if action != "userSave" && writes.Load() != 1 {
				t.Fatal("replayed a completed panel mutation")
			}
			p, err := s.verifiedPanel(t.Context(), after, ids[0])
			if err != nil {
				t.Fatal(err)
			}
			if action == "userDelete" {
				if clients, err := clientRows(t.Context(), p); err != nil || len(clients) != 0 {
					t.Fatal("native client survived deletion", err)
				}
				var template string
				if err := p.Do(t.Context(), "POST", "/xray/", jsonObj{}, &template); err != nil ||
					len(after.Users) != 0 || strings.Contains(template, expected.Record.Email) {
					t.Fatal("deleted client or obsolete route was retained", err)
				}
				return
			}
			if len(after.Users) != 1 {
				t.Fatal("lost or duplicated user")
			}
			u := after.Users[0]
			b := u.Panels[path]
			if u.ID != before.ID || u.Key != before.Key || u.Pending != "" || u.LastError != "" ||
				b.Creating || b.NextRecord != nil || b.NextUUID != "" || b.Record != expected.Record || b.UUID != expected.UUID {
				t.Fatal("recovery changed the assigned identity or did not finish")
			}
			var want counter
			if action != "register" && action != "userReset" {
				want = counter{12, 34}
			}
			v, err := subscription.Get(t.Context(), p, b.Record)
			if err != nil || v.UUID != b.UUID || v.Enable != (action != "userSave") ||
				v.Up != want.Up || v.Down != want.Down {
				t.Fatal("native client identity, active status or usage mismatch", err)
			}
		})
	}
}

func TestReconcileResumesOnlyPendingProfile(t *testing.T) {
	mock := previewPanels()
	var interrupt, watch atomic.Bool
	var unrelatedWrites atomic.Int32
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if watch.Load() && strings.HasPrefix(r.URL.Path, "/a/") && r.Method == "POST" && !strings.HasSuffix(r.URL.Path, "/xray/") {
			unrelatedWrites.Add(1)
		}
		if r.URL.Path == "/b/panel/api/xray/update" && interrupt.Swap(false) {
			http.Error(w, "interrupted", 503)
			return
		}
		mock.ServeHTTP(w, r)
	}))
	applyGraph(t, s, c, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"}})
	addMember(t, s, c, "unrelated", true)
	addMember(t, s, c, "affected", true)
	h := s.handler()
	admin := adminCookie(t, h, "login", testAdminPassword)
	id := createProfile(t, h, admin, "中转")
	u := c.Users[1]
	checkAPI(t, h, admin, "userSave", jsonObj{"id": u.ID, "name": u.Name, "input": u.Desired, "profileId": id}, 200)
	relay := linkEdge{MachineID: ids[1], InboundID: 2, ExitID: ids[2], OutboundTag: "alternate"}
	watch.Store(true)
	interrupt.Store(true)
	checkAPI(t, h, admin, "linksSave", jsonObj{"version": profileVersion(t, h, admin), "profileId": id, "edges": []linkEdge{relay}}, 400)
	before := recoveryConfig(t, s)
	if interrupt.Load() || !before.LinksPending || before.PendingProfile != id || before.Users[1].Pending == "" ||
		len(before.Users[1].Panels) != 2 {
		t.Fatal("profile synchronization was not retained")
	}

	s = newServer(s.vault)
	s.reconcile(t.Context())
	after := recoveryConfig(t, s)
	if after.LinksPending || after.PendingProfile != "" || after.LinksError != "" || len(after.LinkMachines) != 0 ||
		after.Users[1].Pending != "" || after.Users[1].LastError != "" {
		t.Fatal("profile still pending after panel recovery")
	}
	if unrelatedWrites.Load() != 0 || !reflect.DeepEqual(after.Users[0], before.Users[0]) {
		t.Fatal("restarted synchronization of an unrelated profile")
	}
	for key, b := range before.Users[1].Panels {
		if now := after.Users[1].Panels[key]; now.Record != b.Record || now.UUID != b.UUID {
			t.Fatal("entry or transit identity changed during retry")
		}
	}
	view, err := s.portalSnapshot(t.Context(), after, after.Users[1])
	if err != nil || view.Status != "active" || len(view.Nodes) != 1 || !view.Nodes[0].Relay || view.Link != after.subscriptionURL(u.Key) {
		t.Fatal("recovered profile did not restore the private relay", err)
	}
}

func TestReconcileResumesGlobalRotationWithoutRepeatingInboundWrite(t *testing.T) {
	mock := previewPanels()
	var interrupt atomic.Bool
	var writes atomic.Int32
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/inbounds/update/") {
			writes.Add(1)
		}
		if r.URL.Path == "/a/panel/api/clients/update" && interrupt.Swap(false) {
			http.Error(w, "interrupted", 503)
			return
		}
		mock.ServeHTTP(w, r)
	}))
	applyGraph(t, s, c, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"}})
	addMember(t, s, c, "rotate", true)
	h := s.handler()
	admin := adminCookie(t, h, "login", testAdminPassword)
	// The preview exposes client memberships only on the list endpoint.
	// Rotate B's unassigned listener and interrupt the global credential
	// update on A, where a user's live binding must still be rotated.
	row, ok := s.linkInventory(t.Context(), *c).machine(ids[1]).row(2)
	if !ok || row.Rotation == "" {
		t.Fatal("missing rotation fixture")
	}
	interrupt.Store(true)
	checkAPI(t, h, admin, "inboundRotate", rotationRequest{Items: []rotationItem{{ids[1], 2, row.Rotation}}}, 200)
	before := recoveryConfig(t, s)
	path := c.Profiles[0].Edges[0].ID
	b := before.Users[0].Panels[path]
	if writes.Load() != 1 || interrupt.Load() || !before.LinksPending || before.PendingProfile != "" || b.NextRecord == nil || b.NextUUID == "" {
		t.Fatal("missing global credential plan")
	}
	s = newServer(s.vault)
	s.reconcile(t.Context())
	after := recoveryConfig(t, s)
	u := after.Users[0]
	got := u.Panels[path]
	if writes.Load() != 1 || after.LinksPending || u.Pending != "" || u.Key != c.Users[0].Key ||
		got.Record != *b.NextRecord || got.UUID != b.NextUUID || got.NextRecord != nil {
		t.Fatal("recovery did not commit just the original rotation")
	}
}

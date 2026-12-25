package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"subandshare/internal/inbound"
	"subandshare/internal/subscription"
)

// Give each subscriber two independent credentials on the same listener.
// Only the second path needs the private transit on B.
func rotationPaths(t *testing.T, s *server, c *config, ids []string) (linkEdge, linkEdge) {
	t.Helper()
	applyGraph(t, s, c, []linkEdge{
		{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"},
		{MachineID: ids[0], InboundID: 1, ExitID: ids[1], OutboundTag: "alternate"},
	})
	return c.Profiles[0].Edges[0], c.Profiles[0].Edges[1]
}

func rotationItems(t *testing.T, s *server, c config, ids []string) []rotationItem {
	t.Helper()
	var items []rotationItem
	for _, id := range ids {
		p, err := s.verifiedPanel(t.Context(), c, id)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := inbound.List(t.Context(), p)
		if err != nil || len(rows) != 1 || !rows[0].CanRotate() {
			t.Fatal("expected one rotatable listener per panel", err)
		}
		items = append(items, rotationItem{MachineID: id, ID: rows[0].ID, Version: rows[0].Rotation})
	}
	return items
}

func checkRotationFeed(t *testing.T, s *server, key string, entries ...panelBinding) {
	t.Helper()
	rec := httptest.NewRecorder()
	s.handler().ServeHTTP(rec, httptest.NewRequest("GET", "/login?"+key, nil))
	links, _ := subscriptionEntries(t, rec)
	if len(links) != len(entries) {
		t.Fatalf("subscription returned %d usable links, want %d", len(links), len(entries))
	}
	for i, entry := range entries {
		u, err := url.Parse(links[i])
		if err != nil || u.User.Username() != entry.UUID {
			t.Fatalf("wrong credential on subscription path %d", i)
		}
	}
}

func rotationClient(t *testing.T, s *server, c config, b panelBinding) subscription.View {
	t.Helper()
	p, err := s.verifiedPanel(t.Context(), c, b.MachineID)
	if err != nil {
		t.Fatal(err)
	}
	v, err := subscription.Get(t.Context(), p, b.Record)
	if err != nil || v.UUID != b.UUID || !sameIDs(v.InboundIDs, b.IDs) {
		t.Fatal("native identity or attachment does not match the saved grant", err)
	}
	return v
}

func checkRotationRelay(t *testing.T, s *server, c config, u subscriber, e linkEdge) {
	t.Helper()
	exit, err := s.verifiedPanel(t.Context(), c, e.ExitID)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := inbound.List(t.Context(), exit)
	if err != nil || len(rows) != 1 || rows[0].ID != e.TransitID || rows[0].RealityPublicKey == "" {
		t.Fatal("missing rotated transit public key", err)
	}
	protocol, id, key := rotationEntryRoute(t, s, c, u.Panels[e.ID])
	if protocol != "vless" || id != u.Panels[e.hop()].UUID || key != rows[0].RealityPublicKey {
		t.Fatal("entry did not route to the subscriber's current private transit")
	}
}

func rotationEntryRoute(t *testing.T, s *server, c config, entry panelBinding) (protocol, id, publicKey string) {
	t.Helper()
	p, err := s.verifiedPanel(t.Context(), c, entry.MachineID)
	if err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := p.Do(t.Context(), "POST", "/xray/", jsonObj{}, &raw); err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		XraySetting struct {
			Outbounds []struct {
				Tag, Protocol  string
				Settings       struct{ ID string }
				StreamSettings struct {
					RealitySettings struct{ PublicKey string }
				}
			}
			Routing struct {
				Rules []struct {
					User        []string
					OutboundTag string
				}
			}
		}
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	for _, rule := range cfg.XraySetting.Routing.Rules {
		if slices.Contains(rule.User, entry.Record.Email) {
			for _, out := range cfg.XraySetting.Outbounds {
				if out.Tag == rule.OutboundTag {
					return out.Protocol, out.Settings.ID, out.StreamSettings.RealitySettings.PublicKey
				}
			}
			break
		}
	}
	return "", "", ""
}

func TestRotationRecoversOfflinePanelWithoutRekeyingOnlinePaths(t *testing.T) {
	mock := previewPanels()
	var offline atomic.Bool
	var aWrites, bWrites, cWrites, credentials atomic.Int32
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if offline.Load() && strings.HasPrefix(r.URL.Path, "/b/") {
			http.Error(w, "offline", 503)
			return
		}
		switch r.URL.Path {
		case "/a/panel/api/inbounds/update/1":
			aWrites.Add(1)
		case "/b/panel/api/inbounds/update/2":
			bWrites.Add(1)
		case "/c/panel/api/inbounds/update/3":
			cWrites.Add(1)
		case "/a/panel/api/clients/update", "/b/panel/api/clients/update":
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			if bytes.Contains(body, []byte(`"subId"`)) {
				credentials.Add(1)
			}
		}
		mock.ServeHTTP(w, r)
	}))
	local, relay := rotationPaths(t, s, c, ids)
	addMember(t, s, c, "offline", true)
	before := c.Users[0]
	setCounter(t, s, *c, before.Panels[local.ID], 12, 34)
	original := rotationItems(t, s, *c, ids)
	offline.Store(true)
	h := s.handler()
	admin := adminCookie(t, h, "login", testAdminPassword)
	batch := jsonObj{"items": []rotationItem{original[0], original[2]}, "offline": []string{ids[1]}, "batch": strings.Repeat("1", 32)}
	checkAPI(t, h, admin, "inboundRotate", batch, 200)
	pending := recoveryConfig(t, s)
	current := pending.Users[0].Panels[local.ID]
	if samePanels(*c, pending, before) || sameGrant(before, pending.Users[0]) {
		t.Fatal("an in-flight subscription read could expose pre-rotation credentials")
	}
	if !pending.hasPending() || aWrites.Load() != 1 || cWrites.Load() != 1 || bWrites.Load() != 0 ||
		current.UUID == before.Panels[local.ID].UUID || current.Record.SubID == before.Panels[local.ID].Record.SubID ||
		!rotationClient(t, s, pending, current).CanShare() {
		t.Fatal("offline transit prevented the available listener or local credential from rotating")
	}
	checkRotationFeed(t, s, before.Key, current)

	// Recovery has only the saved plan. The browser never requests a retry.
	offline.Store(false)
	s = newServer(s.vault)
	s.reconcile(t.Context())
	after := recoveryConfig(t, s)
	u := after.Users[0]
	if after.hasPending() || u.Key != before.Key || len(u.Panels) != 3 || u.Panels[local.ID].UUID != current.UUID {
		t.Fatal("rotation did not resume in place", after.LinksError)
	}
	versions := rotationItems(t, s, after, ids)
	for i, item := range versions {
		if item.Version == original[i].Version {
			t.Fatalf("listener %d was never rotated", i)
		}
	}
	for k, old := range before.Panels {
		now := u.Panels[k]
		if now.Record.Email != old.Record.Email || now.Record.SubID == old.Record.SubID || now.UUID == old.UUID ||
			now.NextRecord != nil || !rotationClient(t, s, after, now).CanShare() {
			t.Fatal("missed an entry or transit identity")
		}
	}
	checkRotationFeed(t, s, before.Key, u.Panels[local.ID], u.Panels[relay.ID])
	checkRotationRelay(t, s, after, u, relay)
	if view, err := s.portalSnapshot(t.Context(), after, u); err != nil || view.Up != 12 || view.Down != 34 {
		t.Fatal("rotation discarded billed traffic", err)
	}

	h = s.handler()
	admin = adminCookie(t, h, "login", testAdminPassword)
	for _, request := range []jsonObj{
		batch,
		{"batch": strings.Repeat("2", 32), "items": original},
	} {
		rec := sendAPI(h, admin, "inboundRotate", request)
		if rec.Code != 200 && rec.Code != 400 {
			t.Fatalf("unexpected replay response HTTP %d", rec.Code)
		}
		fresh := recoveryConfig(t, s)
		if fresh.hasPending() || !slices.Equal(versions, rotationItems(t, s, fresh, ids)) ||
			aWrites.Load() != 1 || bWrites.Load() != 1 || cWrites.Load() != 1 || credentials.Load() != 3 {
			t.Fatalf("replayed a rotation: inbound writes %d/%d/%d, identity writes %d",
				aWrites.Load(), bWrites.Load(), cWrites.Load(), credentials.Load())
		}
		for k, expected := range u.Panels {
			got := fresh.Users[0].Panels[k]
			if got.Record != expected.Record || got.UUID != expected.UUID {
				t.Fatal("old batch or stale revisions generated new credentials")
			}
		}
	}
}

func TestRotationIsolatesExhaustedTransitUntilReset(t *testing.T) {
	s, c, ids := setupPanels(t, previewPanels())
	local, relay := rotationPaths(t, s, c, ids)
	addMember(t, s, c, "limited", true)
	addMember(t, s, c, "healthy", true)
	first, second := c.Users[0], c.Users[1]
	hop := first.Panels[relay.hop()]
	// B's raw counters can exhaust its native grant even though the billed
	// entry traffic on A has not consumed the subscriber's quota.
	setCounter(t, s, *c, hop, rotationClient(t, s, *c, hop).Total+1, 0)
	h := s.handler()
	admin := adminCookie(t, h, "login", testAdminPassword)
	checkAPI(t, h, admin, "inboundRotate", jsonObj{
		"items": rotationItems(t, s, *c, ids), "batch": strings.Repeat("3", 32),
	}, 200)
	after := recoveryConfig(t, s)
	limited, healthy := after.Users[0], after.Users[1]
	if after.hasPending() || limited.Capped || rotationClient(t, s, after, limited.Panels[relay.ID]).Enable {
		t.Fatal("exhausted transit blocked global progress or left the entry open to default routing", after.LinksError)
	}
	for i, old := range []subscriber{first, second} {
		for k, prev := range old.Panels {
			now := after.Users[i].Panels[k]
			if now.UUID == prev.UUID || now.Record.SubID == prev.Record.SubID {
				t.Fatal("a dormant or unrelated credential was not rotated")
			}
			rotationClient(t, s, after, now)
		}
	}
	checkRotationFeed(t, s, first.Key, limited.Panels[local.ID])
	checkRotationFeed(t, s, second.Key, healthy.Panels[local.ID], healthy.Panels[relay.ID])
	checkRotationRelay(t, s, after, healthy, relay)

	checkAPI(t, h, admin, "userReset", jsonObj{"id": limited.ID}, 200)
	fresh := recoveryConfig(t, s)
	restored := fresh.Users[0]
	if fresh.hasPending() || !rotationClient(t, s, fresh, restored.Panels[relay.ID]).CanShare() ||
		!rotationClient(t, s, fresh, restored.Panels[relay.hop()]).CanShare() {
		t.Fatal("reset did not reactivate the private transit and entry")
	}
	checkRotationFeed(t, s, first.Key, restored.Panels[local.ID], restored.Panels[relay.ID])
	checkRotationRelay(t, s, fresh, restored, relay)
}

func TestRotationVerifiesCommittedTransitAfterLostReply(t *testing.T) {
	mock := previewPanels()
	var identityWrites, readsAfterLoss atomic.Int32
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/b/panel/api/clients/update" {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			if bytes.Contains(body, []byte(`"subId"`)) && identityWrites.Add(1) == 1 {
				mock.ServeHTTP(httptest.NewRecorder(), r)
				http.Error(w, "lost reply after commit", 503)
				return
			}
		}
		if identityWrites.Load() > 0 && strings.HasPrefix(r.URL.Path, "/b/panel/api/clients/get/subId/") {
			readsAfterLoss.Add(1)
		}
		mock.ServeHTTP(w, r)
	}))
	local, relay := rotationPaths(t, s, c, ids)
	addMember(t, s, c, "receipt", true)
	before := c.Users[0]
	h := s.handler()
	checkAPI(t, h, adminCookie(t, h, "login", testAdminPassword), "inboundRotate", jsonObj{
		"items": rotationItems(t, s, *c, ids), "batch": strings.Repeat("4", 32),
	}, 200)
	pending := recoveryConfig(t, s)
	hop := pending.Users[0].Panels[relay.hop()]
	if !pending.hasPending() || identityWrites.Load() != 1 || hop.NextRecord == nil || hop.NextUUID == "" ||
		hop.NextRecord.SubID == hop.Record.SubID || hop.NextUUID == hop.UUID {
		t.Fatal("lost reply did not preserve the planned transit identity")
	}
	// The panel already serves the new identity, while the entry stays closed.
	hop.Record, hop.UUID = *hop.NextRecord, hop.NextUUID
	if !rotationClient(t, s, pending, hop).CanShare() ||
		rotationClient(t, s, pending, pending.Users[0].Panels[relay.ID]).Enable {
		t.Fatal("unexpected panel state between transit commit and verification")
	}
	checkRotationFeed(t, s, before.Key, pending.Users[0].Panels[local.ID])
	readsAfterLoss.Store(0)
	s = newServer(s.vault)
	s.reconcile(t.Context())
	after := recoveryConfig(t, s)
	u := after.Users[0]
	got := u.Panels[relay.hop()]
	if after.hasPending() || readsAfterLoss.Load() == 0 || identityWrites.Load() != 1 ||
		got.Record != hop.Record || got.UUID != hop.UUID || got.NextRecord != nil || got.NextUUID != "" {
		t.Fatal("recovery did not verify and adopt the committed transit exactly once", after.LinksError)
	}
	checkRotationFeed(t, s, before.Key, u.Panels[local.ID], u.Panels[relay.ID])
	checkRotationRelay(t, s, after, u, relay)
}

func TestRotationRefusesSharedTransitMembership(t *testing.T) {
	mock := previewPanels()
	var protect atomic.Bool
	var writes atomic.Int32
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if protect.Load() && r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/b/panel/api/clients/") {
			writes.Add(1)
		}
		mock.ServeHTTP(w, r)
	}))
	local, relay := rotationPaths(t, s, c, ids)
	addMember(t, s, c, "shared", true)
	before := c.Users[0]
	hop := before.Panels[relay.hop()]
	p, err := s.verifiedPanel(t.Context(), *c, hop.MachineID)
	if err != nil {
		t.Fatal(err)
	}
	membership := func(action string) {
		t.Helper()
		if err := p.Do(t.Context(), "POST", "/clients/"+hop.Record.Email+"/"+action, jsonObj{"inboundIds": []int{92}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	membership("attach")
	protect.Store(true)
	h := s.handler()
	checkAPI(t, h, adminCookie(t, h, "login", testAdminPassword), "inboundRotate", jsonObj{
		"items": rotationItems(t, s, *c, ids), "batch": strings.Repeat("5", 32),
	}, 200)
	s = newServer(s.vault)
	s.reconcile(t.Context())
	pending := recoveryConfig(t, s)
	v, err := subscription.Get(t.Context(), p, hop.Record)
	if err != nil || !pending.hasPending() || writes.Load() != 0 || v.UUID != hop.UUID ||
		!sameIDs(v.InboundIDs, []int{relay.TransitID, 92}) {
		t.Fatal("rotation modified a transit client with a foreign membership", err)
	}
	if rotationClient(t, s, pending, pending.Users[0].Panels[relay.ID]).Enable {
		t.Fatal("entry opened while transit ownership was unresolved")
	}
	checkRotationFeed(t, s, before.Key, pending.Users[0].Panels[local.ID])

	// Only the native operator may remove the unexpected grant.
	protect.Store(false)
	membership("detach")
	s.reconcile(t.Context())
	after := recoveryConfig(t, s)
	u := after.Users[0]
	if after.hasPending() || u.Panels[relay.hop()].UUID == hop.UUID {
		t.Fatal("rotation did not resume after the native grant was corrected", after.LinksError)
	}
	checkRotationFeed(t, s, before.Key, u.Panels[local.ID], u.Panels[relay.ID])
	checkRotationRelay(t, s, after, u, relay)
}

func TestRotationKeepsCappedEntryOffDefaultRouteUntilDisabled(t *testing.T) {
	mock := previewPanels()
	var failStop atomic.Bool
	var email string
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failStop.Load() && r.URL.Path == "/a/panel/api/clients/update" && r.URL.Query().Get("email") == email {
			http.Error(w, "failed to disable relay entry", 503)
			return
		}
		mock.ServeHTTP(w, r)
	}))
	local, relay := rotationPaths(t, s, c, ids)
	addMember(t, s, c, "capped", true)
	u := c.Users[0]
	entry, transit := u.Panels[relay.ID], u.Panels[relay.hop()]
	email = entry.Record.Email
	// Only the direct path spent the quota. The relay entry's own native
	// counters permit traffic until the panel accepts the disable request.
	setCounter(t, s, *c, u.Panels[local.ID], u.Desired.Total, 0)
	failStop.Store(true)
	s.reconcile(t.Context())
	before := recoveryConfig(t, s)
	if !before.Users[0].Capped || !rotationClient(t, s, before, entry).CanShare() {
		t.Fatal("expected the global cap to precede native entry shutdown")
	}
	h := s.handler()
	checkAPI(t, h, adminCookie(t, h, "login", testAdminPassword), "inboundRotate", jsonObj{
		"items": rotationItems(t, s, before, ids), "batch": strings.Repeat("6", 32),
	}, 200)
	for range 2 {
		pending := recoveryConfig(t, s)
		if !pending.hasPending() || !rotationClient(t, s, pending, entry).CanShare() {
			t.Fatal("entry shutdown was not held pending")
		}
		protocol, id, _ := rotationEntryRoute(t, s, pending, entry)
		if protocol != "blackhole" && (protocol != "vless" || id != transit.UUID) {
			t.Fatal("live relay entry could fall through to the default outbound")
		}
		s = newServer(s.vault)
		s.reconcile(t.Context())
	}
	failStop.Store(false)
	s.reconcile(t.Context())
	after := recoveryConfig(t, s)
	got := after.Users[0].Panels[relay.ID]
	if after.hasPending() || !after.Users[0].Capped || got.UUID == entry.UUID ||
		rotationClient(t, s, after, got).Enable {
		t.Fatal("capped entry did not finish rotation disabled", after.LinksError)
	}
}

func TestRotationWaitsForAllOfflineThenIsolatesMonthlyRollover(t *testing.T) {
	mock := previewPanels()
	var a, b atomic.Bool
	var writes atomic.Int32
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (a.Load() && strings.HasPrefix(r.URL.Path, "/a/")) || (b.Load() && strings.HasPrefix(r.URL.Path, "/b/")) {
			http.Error(w, "offline", 503)
			return
		}
		if strings.Contains(r.URL.Path, "/inbounds/update/") {
			writes.Add(1)
		}
		mock.ServeHTTP(w, r)
	}))
	applyGraph(t, s, c, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"}})
	addMember(t, s, c, "independent", true)
	u := c.Users[0]
	edge := c.Profiles[0].Edges[0]
	original := u.Panels[edge.ID]
	setCounter(t, s, *c, original, 12, 20)
	a.Store(true)
	b.Store(true)
	h := s.handler()
	admin := adminCookie(t, h, "login", testAdminPassword)
	req := jsonObj{"offline": ids[:2], "batch": strings.Repeat("9", 32), "version": "initial"}
	checkAPI(t, h, admin, "inboundRotate", req, 200)
	pending := recoveryConfig(t, s)
	if !pending.hasPending() || writes.Load() != 0 {
		t.Fatal("did not defer offline discovery")
	}
	a.Store(false)
	s = newServer(s.vault)
	s.reconcile(t.Context())
	partial := recoveryConfig(t, s)
	now := partial.Users[0].Panels[edge.ID]
	if !partial.hasPending() || writes.Load() != 1 || now.UUID == original.UUID {
		t.Fatal("first online panel did not recover")
	}
	checkRotationFeed(t, s, u.Key, now)
	partial.Users[0].Month = "2001-01"
	if err := s.save(partial); err != nil {
		t.Fatal(err)
	}
	s.reconcile(t.Context())
	partial = recoveryConfig(t, s)
	if partial.Users[0].Month != monthNow() || rotationClient(t, s, partial, now).Up != 0 || !partial.hasPending() {
		t.Fatal("unrelated offline panel delayed monthly reset")
	}
	setCounter(t, s, partial, now, 30, 40)
	h = s.handler()
	admin = adminCookie(t, h, "login", testAdminPassword)
	checkAPI(t, h, admin, "userReset", jsonObj{"id": u.ID}, 200)
	if rotationClient(t, s, partial, now).Down != 0 {
		t.Fatal("manual reset did not run")
	}
	b.Store(false)
	s.reconcile(t.Context())
	checkAPI(t, h, admin, "inboundRotate", req, 200)
	// A different browser had the same all-offline preview open. Even
	// with a fresh batch ID, it must not trigger a second discovery.
	req["batch"] = strings.Repeat("8", 32)
	checkAPI(t, h, admin, "inboundRotate", req, 400)
	done := recoveryConfig(t, s)
	if done.hasPending() || writes.Load() != 2 || done.Users[0].Panels[edge.ID].UUID != now.UUID {
		t.Fatal("duplicate or unfinished discovery")
	}
}

func TestRotationPartialUsageAndLostInboundReceipt(t *testing.T) {
	mock := previewPanels()
	var offline, lose atomic.Bool
	var writes atomic.Int32
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if offline.Load() && strings.HasPrefix(r.URL.Path, "/b/") {
			http.Error(w, "offline", 503)
			return
		}
		if r.URL.Path == "/b/panel/api/inbounds/update/2" {
			writes.Add(1)
			if lose.Swap(false) {
				mock.ServeHTTP(httptest.NewRecorder(), r)
				offline.Store(true)
				http.Error(w, "lost", 503)
				return
			}
		}
		mock.ServeHTTP(w, r)
	}))
	applyGraph(t, s, c, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"}, {MachineID: ids[1], InboundID: 2, ExitID: ids[1], OutboundTag: "direct"}})
	addMember(t, s, c, "partial", true)
	u := c.Users[0]
	setCounter(t, s, *c, u.Panels[c.Profiles[0].Edges[1].ID], 20, 40)
	if v, err := s.portalSnapshot(t.Context(), *c, u); err != nil || v.Down != 40 {
		t.Fatal(err)
	}
	lose.Store(true)
	h := s.handler()
	admin := adminCookie(t, h, "login", testAdminPassword)
	batch := strings.Repeat("a", 32)
	checkAPI(t, h, admin, "inboundRotate", jsonObj{"batch": batch, "items": rotationItems(t, s, *c, ids[:2])}, 200)
	checkAPI(t, h, admin, "inboundRotateCheck", jsonObj{"batch": batch}, 200)
	s = newServer(s.vault)
	partial := recoveryConfig(t, s)
	view, err := s.portalSnapshot(t.Context(), partial, partial.Users[0])
	label, _ := url.Parse(usageNode(view))
	if err != nil || !view.UsagePending || view.Down != 40 || view.Up != 20 || len(view.Nodes) != 1 || !strings.Contains(label.Fragment, "待核对") {
		t.Fatalf("partial feed lost usage or failed to mark it provisional: %v", err)
	}
	offline.Store(false)
	s.reconcile(t.Context())
	done := recoveryConfig(t, s)
	view, err = s.portalSnapshot(t.Context(), done, done.Users[0])
	if err != nil || view.UsagePending || view.Down != 40 || view.Up != 20 || len(view.Nodes) != 2 || done.hasPending() || writes.Load() != 1 {
		t.Fatal("lost receipt triggered a repeated rotation or lost traffic")
	}
}

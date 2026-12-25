package main

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"subandshare/internal/subscription"
)

func applyGraph(t *testing.T, s *server, c *config, edges []linkEdge) {
	t.Helper()
	v := s.linkInventory(t.Context(), *c)
	raw, _ := json.Marshal(jsonObj{"version": v.Version, "profileId": defaultProfile, "edges": append([]linkEdge{}, edges...)})
	if _, err := s.manage(t.Context(), c, "linksSave", raw); err != nil {
		t.Fatal(err)
	}
	if len(c.RateChanges) != 0 {
		s.retryPending(t.Context())
		*c = recoveryConfig(t, s)
		if c.hasPending() {
			t.Fatal("rate change did not complete", c.LinksError)
		}
	}
}

func userAction(t *testing.T, s *server, c *config, action string, args jsonObj, want bool) {
	t.Helper()
	raw, _ := json.Marshal(args)
	if _, err := s.manage(t.Context(), c, action, raw); (err == nil) != want {
		t.Fatalf("%s: %v", action, err)
	}
	fresh, err := s.load()
	if err != nil {
		t.Fatal(err)
	}
	*c = fresh
}

func addMember(t *testing.T, s *server, c *config, name string, want bool) {
	t.Helper()
	status := http.StatusOK
	if !want {
		status = http.StatusAccepted
	}
	registerTestMember(t, s, c, name, userPolicy{Total: 1000, Monthly: true}, status)
}

func setCounter(t *testing.T, s *server, c config, b panelBinding, up, down int64) {
	t.Helper()
	p, err := s.verifiedPanel(t.Context(), c, b.MachineID)
	if err == nil {
		err = p.Do(t.Context(), "POST", "/clients/updateTraffic/"+b.Record.Email, jsonObj{"upload": up, "download": down}, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestLinksSeparateNodesAndPrivateTransit(t *testing.T) {
	s, c, ids := setupPanels(t, previewPanels())
	edges := []linkEdge{
		{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"},
		{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "alternate"},
		{MachineID: ids[0], InboundID: 1, ExitID: ids[1], OutboundTag: "direct"},
		{MachineID: ids[1], InboundID: 2, ExitID: ids[1], OutboundTag: "alternate"},
	}
	applyGraph(t, s, c, edges)
	addMember(t, s, c, "one", true)
	addMember(t, s, c, "two", true)
	e := c.Profiles[0].Edges[2]
	u, v := c.Users[0], c.Users[1]
	if len(u.Panels) != 5 || len(v.Panels) != 5 || u.Panels[e.hop()].Record == v.Panels[e.hop()].Record {
		t.Fatal("incorrect private transit bindings")
	}
	seen := map[string]bool{}
	for _, member := range c.Users {
		for _, b := range member.Panels {
			if b.UUID == "" || seen[b.UUID] {
				t.Fatal("UUID must be unique per path and user")
			}
			seen[b.UUID] = true
			p, err := s.verifiedPanel(t.Context(), *c, b.MachineID)
			if err != nil {
				t.Fatal(err)
			}
			actual, err := subscription.Get(t.Context(), p, b.Record)
			if err != nil || actual.UUID != b.UUID {
				t.Fatal("native UUID did not match", err)
			}
		}
		me, err := s.portalSnapshot(t.Context(), *c, member)
		if err != nil || len(me.Nodes) != 4 {
			t.Fatal("wrong graph projection", err)
		}
		for i, node := range me.Nodes {
			link, err := url.Parse(node.Link)
			if err != nil || link.User == nil || link.User.Username() != member.Panels[c.Profiles[0].Edges[i].ID].UUID || link.Query().Get("flow") != "xtls-rprx-vision" || node.Relay != (i == 2) {
				t.Fatal("wrong native credential or flow")
			}
		}
	}
	setCounter(t, s, *c, u.Panels[e.ID], 20, 30)
	setCounter(t, s, *c, u.Panels[e.hop()], 19, 29)
	setCounter(t, s, *c, u.Panels[c.Profiles[0].Edges[0].ID], 5, 10)
	me, err := s.portalSnapshot(t.Context(), *c, u)
	if err != nil || me.Up != 45 || me.Down != 70 {
		t.Fatal("incorrect cross-server charge", me, err)
	}
	priorBindings := maps.Clone(u.Panels)
	userAction(t, s, c, "userRotate", jsonObj{"id": u.ID}, true)
	next := c.Users[0]
	if next.Key == u.Key {
		t.Fatal("old subscription key remained")
	}
	for key, b := range next.Panels {
		prior := priorBindings[key]
		if b.UUID == prior.UUID || b.Record.SubID == prior.Record.SubID {
			t.Fatal("did not rotate private identity")
		}
	}
	for key, b := range c.Users[1].Panels {
		if b.UUID != v.Panels[key].UUID || b.Record != v.Panels[key].Record {
			t.Fatal("other user was rotated")
		}
	}
	me, err = s.portalSnapshot(t.Context(), *c, next)
	if err != nil || me.Up != 45 || me.Down != 70 {
		t.Fatal("rotation lost usage", err)
	}
	// A global rotation keeps the public subscription URLs so clients can
	// refresh them, but changes every entry and relay identity.
	before := map[string]map[string]string{}
	keys := map[string]string{}
	for i := range c.Users {
		u := &c.Users[i]
		keys[u.ID] = u.Key
		before[u.ID] = map[string]string{}
		for k, b := range u.Panels {
			before[u.ID][k] = b.UUID
		}
		planRotation(u, false)
	}
	if err := s.syncAllLinks(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	for _, u := range c.Users {
		if u.Key != keys[u.ID] {
			t.Fatal("global rotation changed refresh URL")
		}
		for k, b := range u.Panels {
			if before[u.ID][k] == b.UUID {
				t.Fatal("global rotation skipped a native UUID")
			}
		}
	}
	applyGraph(t, s, c, edges[3:])
	if len(c.Users[0].Panels) != 1 || c.Users[0].Carried != (counter{45, 70}) {
		t.Fatal("removed path did not preserve usage")
	}
}

func TestLinksRecoverLostCreateAndEnforceLimit(t *testing.T) {
	mock := previewPanels()
	var lost atomic.Bool
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/b/") && strings.HasSuffix(r.URL.Path, "/clients/add") && !lost.Swap(true) {
			mock.ServeHTTP(httptest.NewRecorder(), r)
			http.Error(w, "lost reply", 503)
			return
		}
		mock.ServeHTTP(w, r)
	}))
	applyGraph(t, s, c, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[1], OutboundTag: "direct"}})
	addMember(t, s, c, "retry", false)
	if len(c.Users) != 1 || c.Users[0].Pending == "" {
		t.Fatal("lost durable create")
	}
	u := c.Users[0]
	userAction(t, s, c, "userRetry", jsonObj{"id": u.ID}, true)
	e := c.Profiles[0].Edges[0]
	if c.Users[0].Panels[e.hop()].Record != u.Panels[e.hop()].Record {
		t.Fatal("retry changed transit identity")
	}
	u = c.Users[0]
	setCounter(t, s, *c, u.Panels[e.ID], 300, 201)
	s.reconcile(context.Background())
	fresh, err := s.load()
	if err != nil || !fresh.Users[0].Capped {
		t.Fatal("quota not enforced", err)
	}
	for _, b := range fresh.Users[0].Panels {
		p, err := s.verifiedPanel(t.Context(), fresh, b.MachineID)
		if err != nil {
			t.Fatal(err)
		}
		actual, err := subscription.Get(t.Context(), p, b.Record)
		if err != nil || actual.Enable {
			t.Fatal("active credential after cap", err)
		}
	}
	*c = fresh
	userAction(t, s, c, "userReset", jsonObj{"id": u.ID}, true)
	v, err := s.portalSnapshot(t.Context(), *c, c.Users[0])
	if err != nil || v.Status != "active" || v.Up != 0 || v.Down != 0 {
		t.Fatal("reset did not restore native clients", err)
	}
	u = c.Users[0]
	setCounter(t, s, *c, u.Panels[e.ID], 10, 11)
	setCounter(t, s, *c, u.Panels[e.hop()], 10, 11)
	c.Users[0].Month = "2000-01"
	if err := s.save(*c); err != nil {
		t.Fatal(err)
	}
	s.reconcile(t.Context())
	*c, err = s.load()
	if err != nil {
		t.Fatal(err)
	}
	v, err = s.portalSnapshot(t.Context(), *c, c.Users[0])
	if err != nil || v.Up != 0 || v.Down != 0 || c.Users[0].Month != monthNow() {
		t.Fatal("monthly rollover did not clear all path usage", err)
	}
}

func TestInvalidGraphTargets(t *testing.T) {
	s, c, ids := setupPanels(t, previewPanels())
	v := s.linkInventory(t.Context(), *c)
	for _, tag := range []string{"blocked", "nonexistent", "sas-link-foo"} {
		_, err := validateEdges(v, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[1], OutboundTag: tag}}, nil)
		if err == nil {
			t.Fatal("invalid outbound accepted")
		}
	}
	e := linkEdge{MachineID: ids[0], InboundID: 1, ExitID: ids[1], OutboundTag: "direct"}
	if _, err := validateEdges(v, []linkEdge{e, e}, nil); err == nil {
		t.Fatal("duplicate edge accepted")
	}
}

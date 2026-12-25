package main

import (
	"encoding/json"
	"math"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"subandshare/internal/subscription"
)

func TestRateEncodingAndRounding(t *testing.T) {
	for _, tc := range []struct {
		json string
		want multiplier
	}{{"0", freeRate}, {"0.01", 1}, {"0.5", 50}, {"1", 100}, {"1.25", 125}, {"100", 10000}} {
		var rate multiplier
		if err := json.Unmarshal([]byte(tc.json), &rate); err != nil || rate != tc.want {
			t.Fatal("rate", tc.json, rate, err)
		}
		if out, _ := json.Marshal(rate); string(out) != tc.json {
			t.Fatalf("rate round trip %q", out)
		}
	}
	for _, input := range []string{"null", "-1", "0.001", "100.01", "101", "1000", "false", "\"1\""} {
		var v linkEdge
		if json.Unmarshal([]byte(`{"multiplier":`+input+"}"), &v) == nil {
			t.Error("accepted", input)
		}
	}
	if (linkEdge{}).rate() != 100 || (linkEdge{MachineID: "a", ExitID: "b"}).rate() != 200 {
		t.Fatal("missing rate changed legacy grant")
	}
	if got, ok := (panelBinding{Multiplier: 50}).charge(counter{1, 1}); !ok || got != (counter{0, 1}) {
		t.Fatal("incorrect fractional accounting", got)
	}
	if _, ok := (panelBinding{Multiplier: 200}).charge(counter{math.MaxInt64, 0}); ok {
		t.Fatal("overflowed billed traffic was accepted")
	}
	if limit := (panelBinding{Multiplier: 1}).rawLimit(math.MaxInt64); limit != math.MaxInt64 {
		t.Fatal("raw quota overflow", limit)
	}
	if limit := (panelBinding{Multiplier: 150}).rawLimit(1000); limit != 667 {
		t.Fatal("native limit rounded down", limit)
	}
}

func TestRateChangePreservesUsageAndIdentities(t *testing.T) {
	s, c, ids := setupPanels(t, previewPanels())
	applyGraph(t, s, c, []linkEdge{
		{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"},
		{MachineID: ids[0], InboundID: 1, ExitID: ids[1], OutboundTag: "alternate"},
	})
	addMember(t, s, c, "meter", true)
	direct, relay := c.Profiles[0].Edges[0], c.Profiles[0].Edges[1]
	original := c.Users[0]
	set := func(key string, up, down int64) { t.Helper(); setCounter(t, s, *c, original.Panels[key], up, down) }
	set(direct.ID, 20, 30)
	set(relay.ID, 10, 40)
	set(relay.hop(), 60, 70)
	direct.Multiplier, relay.Multiplier = 50, 125
	applyGraph(t, s, c, []linkEdge{relay, direct})
	s = newServer(s.vault)
	*c = recoveryConfig(t, s)
	verify := func(up, down int64) {
		t.Helper()
		u := c.Users[0]
		me, err := s.portalSnapshot(t.Context(), *c, u)
		if err != nil || me.Up != up || me.Down != down || me.Remaining != 1000-up-down || me.Status != "active" || u.Key != original.Key {
			t.Fatalf("charged %d/%d, remaining %d, status %s: %v", me.Up, me.Down, me.Remaining, me.Status, err)
		}
		usage, err := s.currentUsage(t.Context(), *c, u)
		if err != nil || usage != (counter{up, down}) {
			t.Fatal("quota job disagrees", usage, err)
		}
		for key, b := range u.Panels {
			if b.UUID != original.Panels[key].UUID || b.Record != original.Panels[key].Record {
				t.Fatal("rate change rotated credential")
			}
		}
	}
	verify(40, 110)
	set(direct.ID, 60, 50)
	set(relay.ID, 50, 60)
	verify(110, 145)
	view, err := s.portalSnapshot(t.Context(), *c, c.Users[0])
	if err != nil || len(view.Nodes) != 2 || view.Nodes[0].Multiplier != 125 || view.Nodes[1].Multiplier != 50 {
		t.Fatal("wrong portal rates", err)
	}
	rec := httptest.NewRecorder()
	s.handler().ServeHTTP(rec, httptest.NewRequest("GET", "/login?"+original.Key, nil))
	if _, label := subscriptionEntries(t, rec); label != "剩余流量:745B · 已使用:255B · 总流量:1000B" ||
		!strings.Contains(rec.Header().Get("Subscription-Userinfo"), "upload=110; download=145; total=1000;") {
		t.Fatal("header and label disagree", label)
	}
	// Restore a normal rate and make the relay free. No retrospective discount.
	relay.Multiplier, direct.Multiplier = freeRate, 100
	applyGraph(t, s, c, []linkEdge{direct, relay})
	*c = recoveryConfig(t, s)
	set(relay.ID, 9000, 5000)
	set(relay.hop(), 9900, 5500)
	verify(110, 145)
	for _, key := range []string{relay.ID, relay.hop()} {
		b := c.Users[0].Panels[key]
		p, err := s.verifiedPanel(t.Context(), *c, b.MachineID)
		if err != nil {
			t.Fatal(err)
		}
		v, err := subscription.Get(t.Context(), p, b.Record)
		if err != nil || v.Total != 0 || !v.Enable {
			t.Fatal("free path still has a native cap", err)
		}
	}
	applyGraph(t, s, c, []linkEdge{direct})
	verify(110, 145)
	userAction(t, s, c, "userReset", jsonObj{"id": original.ID}, true)
	set(direct.ID, 3, 4)
	verify(3, 4)
	if c.Users[0].Panels[direct.ID].Checkpoint != nil {
		t.Fatal("reset retained a billing checkpoint")
	}
}

func TestDiscountedQuotaAndMonthlyRollover(t *testing.T) {
	s, c, ids := setupPanels(t, previewPanels())
	applyGraph(t, s, c, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct", Multiplier: 50}})
	addMember(t, s, c, "discount", true)
	u := c.Users[0]
	b := u.Panels[c.Profiles[0].Edges[0].ID]
	setCounter(t, s, *c, b, 1100, 100)
	s.reconcile(t.Context())
	*c = recoveryConfig(t, s)
	if view, err := s.portalSnapshot(t.Context(), *c, c.Users[0]); err != nil || view.Status != "active" || view.Remaining != 400 {
		t.Fatal("raw usage prematurely exhausted the discounted node", err)
	}
	setCounter(t, s, *c, b, 1800, 200)
	s.reconcile(t.Context())
	*c = recoveryConfig(t, s)
	if !c.Users[0].Capped {
		t.Fatal("rate-adjusted quota not enforced")
	}
	c.Users[0].Month = "2000-01"
	if err := s.save(*c); err != nil {
		t.Fatal(err)
	}
	s.reconcile(t.Context())
	*c = recoveryConfig(t, s)
	setCounter(t, s, *c, b, 18, 12)
	if view, err := s.portalSnapshot(t.Context(), *c, c.Users[0]); err != nil || view.Status != "active" || view.Remaining != 985 {
		t.Fatal("rate lost on monthly reset", err)
	}
}

func TestRateValidationRejectsInvalidSave(t *testing.T) {
	s, c, ids := setupPanels(t, previewPanels())
	applyGraph(t, s, c, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"}})
	addMember(t, s, c, "validation", true)
	before := slices.Clone(c.Profiles[0].Edges)
	h := s.handler()
	admin := adminCookie(t, h, "login", testAdminPassword)
	rec := checkAPI(t, h, admin, "linksSave", jsonObj{"version": profileVersion(t, h, admin), "profileId": defaultProfile, "edges": []jsonObj{{"machineId": ids[0], "inboundId": 1, "exitId": ids[0], "outboundTag": "direct", "multiplier": -0.25}}}, 400)
	if !strings.Contains(rec.Body.String(), "倍率") || !slices.Equal(before, recoveryConfig(t, s).Profiles[0].Edges) {
		t.Fatal("bad rate was accepted or failed without a validation message")
	}
}

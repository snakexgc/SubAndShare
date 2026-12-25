package main

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func subscriptionEntries(t *testing.T, rec *httptest.ResponseRecorder) ([]string, string) {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(rec.Body.String())
	if rec.Code != http.StatusOK || err != nil {
		t.Fatalf("subscription HTTP %d, decode error %v", rec.Code, err)
	}
	lines := strings.Split(string(raw), "\n")
	info, err := url.Parse(lines[0])
	if err != nil || len(lines) < 2 || info.Scheme != "vless" || info.Host != "usage.invalid:1" ||
		info.User.Username() != "00000000-0000-4000-8000-000000000000" ||
		!strings.HasPrefix(info.Fragment, "剩余流量:") || !strings.Contains(info.Fragment, " · 已使用:") ||
		!strings.Contains(info.Fragment, " · 总流量:") {
		t.Fatal("missing or incorrect traffic entry before the granted nodes")
	}
	return lines[1:], info.Fragment
}

func TestSubscriptionMonthlyQuotaLabel(t *testing.T) {
	s, c, ids := setupPanels(t, previewPanels())
	applyGraph(t, s, c, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"}})
	registerTestMember(t, s, c, "monthly", userPolicy{Total: 100 << 30, Monthly: true}, 200)
	u := c.Users[0]
	read := func(want string) {
		t.Helper()
		rec := httptest.NewRecorder()
		s.handler().ServeHTTP(rec, httptest.NewRequest("GET", "/login?"+u.Key, nil))
		if links, label := subscriptionEntries(t, rec); len(links) != 1 || label != want {
			t.Fatalf("got %d real nodes, label %q, want one and %q", len(links), label, want)
		}
	}
	setCounter(t, s, *c, u.Panels[c.Profiles[0].Edges[0].ID], 23<<30, (3<<30)/5)
	read("剩余流量:76.4G · 已使用:23.6G · 总流量:100G")
	c.Users[0].Month = "2000-01"
	if err := s.save(*c); err != nil {
		t.Fatal(err)
	}
	s.reconcile(t.Context())
	read("剩余流量:100G · 已使用:0G · 总流量:100G")
}

func TestTrafficSize(t *testing.T) {
	for n, want := range map[int64]string{
		0: "0G", 1: "1B", 1536: "1.5K", 10 << 20: "10M", 1 << 29: "0.5G", 1 << 40: "1024G",
	} {
		if got := trafficSize(n); got != want {
			t.Errorf("trafficSize(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestSubscriptionUsageAndOrderedNodes(t *testing.T) {
	s, c, ids := setupPanels(t, previewPanels())
	direct := linkEdge{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"}
	relay := linkEdge{MachineID: ids[0], InboundID: 1, ExitID: ids[1], OutboundTag: "direct"}
	applyGraph(t, s, c, []linkEdge{direct, relay})
	addMember(t, s, c, "first", true)
	registerTestMember(t, s, c, "second", userPolicy{}, 200)
	first, second := c.Users[0], c.Users[1]
	a, b := c.Profiles[0].Edges[0], c.Profiles[0].Edges[1]
	setCounter(t, s, *c, first.Panels[a.ID], 5, 10)
	setCounter(t, s, *c, first.Panels[b.ID], 20, 30)
	setCounter(t, s, *c, first.Panels[b.hop()], 35, 25)
	setCounter(t, s, *c, second.Panels[a.ID], 1<<30, 1<<29)
	relay.NodeName = "东京 #1"
	applyGraph(t, s, c, []linkEdge{relay, direct})
	request := func(u subscriber) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.handler().ServeHTTP(rec, httptest.NewRequest("GET", "/login?"+u.Key, nil))
		return rec
	}
	for i, want := range []string{"剩余流量:885B · 已使用:115B · 总流量:1000B", "剩余流量:不限 · 已使用:1.5G · 总流量:不限"} {
		u := c.Users[i]
		me, err := s.portalSnapshot(t.Context(), *c, u)
		if err != nil || len(me.Nodes) != 2 || me.Nodes[0].Name != relay.NodeName || !me.Nodes[0].Relay {
			t.Fatal("unexpected real nodes", err)
		}
		rec := request(u)
		links, label := subscriptionEntries(t, rec)
		if !slices.Equal(links, []string{me.Nodes[0].Link, me.Nodes[1].Link}) || label != want {
			t.Fatalf("incorrect grant or usage for subscriber %d, label %q", i, label)
		}
		if i == 0 && rec.Header().Get("Subscription-Userinfo") != "upload=45; download=70; total=1000; expire=0" {
			t.Fatal("changed quota header")
		}
	}
	applyGraph(t, s, c, []linkEdge{direct})
	if _, label := subscriptionEntries(t, request(first)); label != "剩余流量:885B · 已使用:115B · 总流量:1000B" {
		t.Fatal("lost usage from a retired relay")
	}
	setCounter(t, s, *c, first.Panels[a.ID], 900, 0)
	if rec := request(first); rec.Code != 404 || rec.Header().Get("Subscription-Userinfo") != "" {
		t.Fatal("exhausted subscriber received a feed")
	}
	applyGraph(t, s, c, nil)
	if rec := request(second); rec.Code != 404 || rec.Header().Get("Subscription-Userinfo") != "" {
		t.Fatal("empty profile received a traffic-only subscription")
	}
}

func TestSubscriptionLabelFollowsQuotaPeriod(t *testing.T) {
	s, c, ids := setupPanels(t, previewPanels())
	applyGraph(t, s, c, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"}})
	registerTestMember(t, s, c, "limited", userPolicy{Total: 4096}, 200)
	registerTestMember(t, s, c, "unlimited", userPolicy{}, 200)
	path := c.Profiles[0].Edges[0].ID
	for i, u := range c.Users {
		setCounter(t, s, *c, u.Panels[path], 512, 512)
		c.Users[i].Month = "2000-01"
	}
	if err := s.save(*c); err != nil {
		t.Fatal(err)
	}
	s.reconcile(t.Context())
	s = newServer(s.vault)
	read := func(u subscriber, want string) {
		t.Helper()
		rec := httptest.NewRecorder()
		s.handler().ServeHTTP(rec, httptest.NewRequest("GET", "/login?"+u.Key, nil))
		if _, label := subscriptionEntries(t, rec); label != want {
			t.Fatalf("traffic label %q, want %q", label, want)
		}
	}
	for i, u := range c.Users {
		setCounter(t, s, *c, u.Panels[path], 1024, 512)
		read(u, []string{"剩余流量:2.5K · 已使用:1.5K · 总流量:4K", "剩余流量:不限 · 已使用:1.5K · 总流量:不限"}[i])
	}
	fresh, err := s.load()
	if err != nil {
		t.Fatal(err)
	}
	u := fresh.Users[0]
	policy := u.Desired
	policy.Monthly = true
	userAction(t, s, &fresh, "userSave", jsonObj{"id": u.ID, "name": u.Name, "input": policy}, true)
	read(u, "剩余流量:2.5K · 已使用:1.5K · 总流量:4K")
	userAction(t, s, &fresh, "userReset", jsonObj{"id": u.ID}, true)
	setCounter(t, s, fresh, u.Panels[path], 256, 0)
	read(u, "剩余流量:3.8K · 已使用:256B · 总流量:4K")

	// A disabled monthly account keeps its quota counters across a rollover.
	policy.Enable = false
	userAction(t, s, &fresh, "userSave", jsonObj{"id": u.ID, "name": u.Name, "input": policy}, true)
	fresh.Users[0].Month = "2000-01"
	if err := s.save(fresh); err != nil {
		t.Fatal(err)
	}
	s.reconcile(t.Context())
	fresh, err = s.load()
	if err != nil || fresh.Users[0].Month != "2000-01" {
		t.Fatal("unexpected monthly reset of a disabled account", err)
	}
	policy.Enable = true
	userAction(t, s, &fresh, "userSave", jsonObj{"id": u.ID, "name": u.Name, "input": policy}, true)
	read(u, "剩余流量:3.8K · 已使用:256B · 总流量:4K")
	setCounter(t, s, fresh, u.Panels[path], 256, 256)
	read(u, "剩余流量:3.5K · 已使用:512B · 总流量:4K")
}

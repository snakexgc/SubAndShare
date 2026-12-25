package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"subandshare/internal/outbound"
)

func TestOutboundRenameFollowsLinksAcrossProfiles(t *testing.T) {
	mock := previewPanels()
	var mode atomic.Value
	var writes atomic.Int32
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if m := mode.Load(); m != nil && r.Method == "POST" && !strings.HasSuffix(r.URL.Path, "/xray/") {
			writes.Add(1)
			if r.URL.Path != "/b/panel/api/xray/update" {
				t.Errorf("rename wrote to an unrelated endpoint: %s", r.URL.Path)
			}
			switch m {
			case "reject":
				http.Error(w, "rejected", 503)
				return
			case "reload failed":
				mock.ServeHTTP(httptest.NewRecorder(), r)
				http.Error(w, "reload failed after save", 503)
				return
			}
		}
		mock.ServeHTTP(w, r)
	}))
	local := linkEdge{MachineID: ids[1], InboundID: 2, ExitID: ids[1], OutboundTag: "direct"}
	applyGraph(t, s, c, []linkEdge{
		{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"},
		{MachineID: ids[0], InboundID: 1, ExitID: ids[1], OutboundTag: "direct", NodeName: "中转"},
		local,
	})
	local.ID = "unused"
	c.Profiles = append(c.Profiles, linkProfile{ID: "other", Name: "未分配", Edges: []linkEdge{local}})
	if err := s.save(*c); err != nil {
		t.Fatal(err)
	}
	addMember(t, s, c, "rename", true)
	u := c.Users[0]
	relay := c.Profiles[0].Edges[1]
	setCounter(t, s, *c, u.Panels[relay.ID], 12, 34)
	before, err := s.load()
	if err != nil {
		t.Fatal(err)
	}
	mode.Store("normal")
	run := func(action string, args jsonObj) (any, error) {
		t.Helper()
		args["machineId"] = ids[1]
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		return s.manageOutbound(t.Context(), c, action, raw)
	}
	version := func() string {
		t.Helper()
		result, err := run("outboundList", jsonObj{})
		raw, _ := json.Marshal(result)
		var inventory struct{ Version string }
		if err != nil || json.Unmarshal(raw, &inventory) != nil || inventory.Version == "" {
			t.Fatal("cannot read outbound version", err)
		}
		return inventory.Version
	}
	save := func(version, old, next string) error {
		t.Helper()
		_, err := run("outboundSave", jsonObj{"version": version, "tag": old,
			"value": jsonObj{"tag": next, "protocol": "freedom", "settings": jsonObj{}}})
		return err
	}
	revision := version()
	for _, invalid := range []string{"api", "blocked", "sas-link-fake", "_bl_pool", "alternate"} {
		if save(revision, "direct", invalid) == nil {
			t.Errorf("renamed to reserved or duplicate tag %q", invalid)
		}
	}
	if _, err := run("outboundDelete", jsonObj{"version": revision, "tag": "direct"}); err == nil || writes.Load() != 0 {
		t.Fatal("a rejected edit changed the panel")
	}
	mode.Store("reject")
	if err := save(revision, "direct", "new"); err == nil || errors.Is(err, outbound.ErrApplyUnconfirmed) {
		t.Fatal("rejected write incorrectly considered persisted")
	}
	if saved, err := s.load(); err != nil || !reflect.DeepEqual(before, saved) || !reflect.DeepEqual(before, *c) {
		t.Fatal("rejected write changed local links", err)
	}
	mode.Store("normal")
	if err := save(revision, "direct", "new"); err != nil {
		t.Fatal(err)
	}
	if save(revision, "new", "stale") == nil || writes.Load() != 2 {
		t.Fatal("a stale rename changed the panel")
	}
	verify := func(want string) {
		t.Helper()
		fresh, err := s.load()
		if err != nil {
			t.Fatal(err)
		}
		before.Profiles[0].Edges[1].OutboundTag = want
		before.Profiles[0].Edges[2].OutboundTag = want
		before.Profiles[1].Edges[0].OutboundTag = want
		if !reflect.DeepEqual(fresh, before) || !reflect.DeepEqual(*c, before) {
			t.Fatal("rename changed path IDs, accounts, unrelated tags or did not update all profiles")
		}
		p, err := s.verifiedPanel(t.Context(), fresh, ids[1])
		if err != nil {
			t.Fatal(err)
		}
		var raw string
		var data struct {
			XraySetting struct {
				Routing struct {
					Rules []struct{ RuleTag, OutboundTag string }
				}
			}
		}
		if err := p.Do(t.Context(), "POST", "/xray/", jsonObj{}, &raw); err != nil || json.Unmarshal([]byte(raw), &data) != nil {
			t.Fatal("cannot read back native template", err)
		}
		rules := data.XraySetting.Routing.Rules
		if len(rules) != 2 || rules[0].RuleTag != ruleTag(relay, u) || rules[1].RuleTag != ruleTag(fresh.Profiles[0].Edges[2], u) ||
			rules[0].OutboundTag != want || rules[1].OutboundTag != want {
			t.Fatal("native routes did not follow the rename")
		}
		me, err := s.portalSnapshot(t.Context(), fresh, u)
		if err != nil || me.Status != "active" || me.Up != 24 || me.Down != 68 || len(me.Nodes) != 3 ||
			me.Nodes[1].Name != "中转" || !strings.HasSuffix(me.Nodes[2].Name, " · "+want) {
			t.Fatal("rename changed usage or did not preserve node display settings", err)
		}
	}
	verify("new")
	mode.Store("reload failed")
	if err := save(version(), "new", "newer"); !errors.Is(err, errSaved) || !errors.Is(err, outbound.ErrApplyUnconfirmed) || writes.Load() != 4 {
		t.Fatal("persisted rename should retry just the reload and keep a durable task on failure", err)
	}
	if !reflect.DeepEqual(c.PendingApply, []string{ids[1]}) {
		t.Fatal("reload was not queued on the renamed panel")
	}
	mode.Store("normal")
	s.retryPending(t.Context())
	*c = recoveryConfig(t, s)
	if c.hasPending() || writes.Load() != 5 {
		t.Fatal("did not finish the pending reload")
	}
	verify("newer")
}

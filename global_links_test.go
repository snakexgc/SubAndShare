package main

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

type globalTestInventory struct {
	Version     string
	GlobalLinks []linkEdge
	Profiles    []struct {
		ID    string
		Edges []struct {
			linkEdge
			NameOverride, RateOverride bool
		}
	}
}

func readGlobalInventory(t *testing.T, h http.Handler, admin *http.Cookie) globalTestInventory {
	t.Helper()
	var view globalTestInventory
	res := checkAPI(t, h, admin, "linksGet", jsonObj{}, 200)
	if err := json.Unmarshal(res.Body.Bytes(), &view); err != nil || view.Version == "" {
		t.Fatal("cannot read global inventory", err)
	}
	return view
}

func (view globalTestInventory) checkPath(t *testing.T, id string, path linkEdge, name string, rate multiplier, nameOverride, rateOverride bool) {
	t.Helper()
	for _, p := range view.Profiles {
		if p.ID == id {
			for _, edge := range p.Edges {
				if edge.equal(path) {
					if edge.NodeName != name || edge.rate() != rate || edge.NameOverride != nameOverride || edge.RateOverride != rateOverride {
						t.Fatalf("profile %s got %q, rate %d, overrides %t/%t", id, edge.NodeName, edge.rate(), edge.NameOverride, edge.RateOverride)
					}
					return
				}
			}
		}
	}
	t.Fatalf("profile %s is missing a path", id)
}

func TestGlobalLinksSelectiveOverridesAndBilling(t *testing.T) {
	mock := previewPanels()
	var requests atomic.Int32
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		mock.ServeHTTP(w, r)
	}))
	shared := linkEdge{MachineID: ids[0], InboundID: 1, ExitID: ids[1], OutboundTag: "direct"}
	other := shared
	other.ExitID = ids[2]
	applyGraph(t, s, c, []linkEdge{shared, other})
	h := s.handler()
	admin := adminCookie(t, h, "setup", testAdminPassword)
	save := func(id string, e linkEdge) {
		t.Helper()
		checkAPI(t, h, admin, "linksSave", jsonObj{"version": profileVersion(t, h, admin), "profileId": id, "edges": []linkEdge{e}}, 200)
	}
	first := createProfile(t, h, admin, "保留名称")
	second := createProfile(t, h, admin, "保留倍率")
	custom := shared
	custom.NodeName, custom.Multiplier = "自定义一", 125
	save(first, custom)
	custom.NodeName, custom.Multiplier = "自定义二", 150
	save(second, custom)
	for i, id := range []string{defaultProfile, first, second} {
		inv := issueTestInvite(t, h, admin, jsonObj{"profileId": id, "input": userPolicy{Total: 1000}})
		checkAPI(t, h, nil, "register", inv.signup([]string{"normal", "custom-name", "custom-rate"}[i]), 200)
	}
	before := recoveryConfig(t, s)
	for _, u := range before.Users {
		setCounter(t, s, before, u.Panels[before.edgesFor(u)[0].ID], 8, 12)
	}
	view := readGlobalInventory(t, h, admin)
	if len(view.GlobalLinks) != 2 || !slices.ContainsFunc(view.GlobalLinks, shared.equal) || !slices.ContainsFunc(view.GlobalLinks, other.equal) {
		t.Fatal("global inventory confused two exits using the same outbound tag or duplicated a shared path")
	}
	view.checkPath(t, defaultProfile, shared, "", 200, false, false)
	view.checkPath(t, first, shared, "自定义一", 125, true, true)
	view.checkPath(t, second, shared, "自定义二", 150, true, true)
	change := jsonObj{"machineId": ids[0], "inboundId": 1, "exitId": ids[1], "outboundTag": "direct",
		"nodeName": "统一名称", "multiplier": 0.5, "decisions": []jsonObj{
			{"profileId": first, "name": "keep", "rate": "overwrite"},
			{"profileId": second, "name": "overwrite", "rate": "keep"},
		}}
	req := jsonObj{"version": view.Version, "changes": []jsonObj{change}}
	checkAPI(t, h, memberLogin(t, h, nil, before.Users[0]), "linksGlobalSave", req, 401)
	requests.Store(0)
	res := checkAPI(t, h, admin, "linksGlobalSave", req, 200)
	if requests.Load() != 0 {
		t.Fatal("saving global details waited on remote panels")
	}
	var ack struct{ Pending bool }
	pending := recoveryConfig(t, s)
	if json.Unmarshal(res.Body.Bytes(), &ack) != nil || !ack.Pending || len(pending.RateChanges) != 2 {
		t.Fatal("expected just the two changed user rates to be scheduled")
	}
	// The saved plan must cover both profiles after a restart.
	s = newServer(s.vault)
	s.retryPending(t.Context())
	after := recoveryConfig(t, s)
	if after.hasPending() || len(after.Users) != 3 {
		t.Fatal("multi-profile sync did not finish", after.LinksError)
	}
	h = s.handler()
	admin = adminCookie(t, h, "login", testAdminPassword)
	view = readGlobalInventory(t, h, admin)
	view.checkPath(t, defaultProfile, shared, "统一名称", 50, false, false)
	view.checkPath(t, defaultProfile, other, "", 200, false, false)
	view.checkPath(t, first, shared, "自定义一", 50, true, false)
	view.checkPath(t, second, shared, "统一名称", 150, false, true)
	for i, u := range after.Users {
		prior := before.Users[i]
		if prior.Key != u.Key || len(prior.Panels) != len(u.Panels) || len(before.edgesFor(prior)) != len(after.edgesFor(u)) {
			t.Fatal("global edit changed a subscription grant")
		}
		for j, e := range after.edgesFor(u) {
			if e.ID != before.edgesFor(prior)[j].ID {
				t.Fatal("global edit reordered paths or changed path identities")
			}
		}
		for key, b := range u.Panels {
			if old := prior.Panels[key]; old.UUID != b.UUID || old.Record != b.Record {
				t.Fatal("global edit rotated native credentials")
			}
		}
		// Charge the first 8/12 bytes at the original rate and only the
		// additional 4/8 bytes at the new effective rate of each profile.
		setCounter(t, s, after, u.Panels[after.edgesFor(u)[0].ID], 12, 20)
		got, err := s.portalSnapshot(t.Context(), after, u)
		expected := []counter{{18, 28}, {12, 19}, {18, 30}}[i]
		if err != nil || got.Up != expected.Up || got.Down != expected.Down || len(got.Nodes) != len(after.edgesFor(u)) || got.Nodes[0].Name != after.edgesFor(u)[0].NodeName {
			t.Fatalf("unexpected usage or subscription in profile %s: %d/%d, %v", u.ProfileID, got.Up, got.Down, err)
		}
	}
	// A newly linked rule follows existing defaults. Later local edits
	// override only the changed field.
	third := createProfile(t, h, admin, "新规则")
	save(third, shared)
	readGlobalInventory(t, h, admin).checkPath(t, third, shared, "统一名称", 50, false, false)
	current := recoveryConfig(t, s)
	custom = current.profile(third).Edges[0]
	custom.NodeName = "新规则单独名称"
	save(third, custom)
	view = readGlobalInventory(t, h, admin)
	view.checkPath(t, third, shared, "新规则单独名称", 50, true, false)
	view.checkPath(t, defaultProfile, shared, "统一名称", 50, false, false)
}

func TestGlobalLinksKeepEqualValuesAndResumeFollowing(t *testing.T) {
	s, c, ids := setupPanels(t, previewPanels())
	e := linkEdge{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct", NodeName: "本地", Multiplier: 75}
	applyGraph(t, s, c, []linkEdge{e})
	h := s.handler()
	admin := adminCookie(t, h, "setup", testAdminPassword)
	global := func(fields jsonObj, status int) {
		t.Helper()
		fields["machineId"], fields["inboundId"], fields["exitId"], fields["outboundTag"] = e.MachineID, e.InboundID, e.ExitID, e.OutboundTag
		checkAPI(t, h, admin, "linksGlobalSave", jsonObj{"version": profileVersion(t, h, admin), "changes": []jsonObj{fields}}, status)
	}
	follow := func(field, name string, rate float64) {
		t.Helper()
		edge := jsonObj{"machineId": e.MachineID, "inboundId": e.InboundID, "exitId": e.ExitID, "outboundTag": e.OutboundTag, "nodeName": name, "multiplier": rate, field: true}
		checkAPI(t, h, admin, "linksSave", jsonObj{"version": profileVersion(t, h, admin), "profileId": defaultProfile, "edges": []jsonObj{edge}}, 200)
	}

	// A kept override can coincidentally equal today's global value.
	// Changing the default again must still require an explicit choice.
	global(jsonObj{"nodeName": "本地", "multiplier": 0.75, "decisions": []jsonObj{{"profileId": defaultProfile, "name": "keep", "rate": "keep"}}}, 200)
	readGlobalInventory(t, h, admin).checkPath(t, defaultProfile, e, "本地", 75, true, true)
	global(jsonObj{"nodeName": "统一二"}, 400)
	global(jsonObj{"nodeName": "统一二", "decisions": []jsonObj{{"profileId": defaultProfile, "name": "keep"}}}, 200)
	follow("followName", "统一二", 0.75)
	readGlobalInventory(t, h, admin).checkPath(t, defaultProfile, e, "统一二", 75, false, true)

	global(jsonObj{"nodeName": "统一三", "multiplier": 0.5, "decisions": []jsonObj{{"profileId": defaultProfile, "rate": "keep"}}}, 200)
	readGlobalInventory(t, h, admin).checkPath(t, defaultProfile, e, "统一三", 75, false, true)
	follow("followRate", "统一三", 0.5)
	readGlobalInventory(t, h, admin).checkPath(t, defaultProfile, e, "统一三", 50, false, false)
	global(jsonObj{"nodeName": "", "multiplier": 1}, 200)
	readGlobalInventory(t, h, admin).checkPath(t, defaultProfile, e, "", 100, false, false)
}

func TestGlobalLinksRejectIncompleteOrStaleBatch(t *testing.T) {
	s, c, ids := setupPanels(t, previewPanels())
	applyGraph(t, s, c, []linkEdge{
		{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"},
		{MachineID: ids[0], InboundID: 1, ExitID: ids[1], OutboundTag: "direct", NodeName: "只在此规则", Multiplier: 175},
	})
	h := s.handler()
	admin := adminCookie(t, h, "setup", testAdminPassword)
	before := recoveryConfig(t, s)
	version := profileVersion(t, h, admin)
	save := func(changes []jsonObj, status int) {
		t.Helper()
		checkAPI(t, h, admin, "linksGlobalSave", jsonObj{"version": version, "changes": changes}, status)
	}
	control := jsonObj{"machineId": ids[0], "inboundId": 1, "exitId": ids[0], "outboundTag": "direct", "nodeName": "新名称", "multiplier": 0}
	change := func(decisions ...jsonObj) jsonObj {
		return jsonObj{"machineId": ids[0], "inboundId": 1, "exitId": ids[1], "outboundTag": "direct", "nodeName": "全局", "multiplier": 0.75, "decisions": decisions}
	}
	keep := jsonObj{"profileId": defaultProfile, "name": "keep", "rate": "keep"}
	for _, bad := range []jsonObj{
		change(), change(jsonObj{"profileId": defaultProfile, "name": "keep"}),
		change(jsonObj{"profileId": defaultProfile, "name": "bad", "rate": "overwrite"}),
		change(keep, keep), change(keep, jsonObj{"profileId": "missing", "rate": "overwrite"}),
		control,
		{"machineId": ids[0], "inboundId": 1, "exitId": ids[2], "outboundTag": "direct", "nodeName": "missing"},
		{"machineId": ids[0], "inboundId": 1, "exitId": ids[1], "outboundTag": "direct", "nodeName": strings.Repeat("港", 65), "decisions": []jsonObj{{"profileId": defaultProfile, "name": "overwrite"}}},
	} {
		save([]jsonObj{control, bad}, 400)
		if !reflect.DeepEqual(before, recoveryConfig(t, s)) {
			t.Fatal("a rejected batch partially changed a profile or scheduled work")
		}
	}
	// Even if every exception is kept, the global default itself changed,
	// so an editor that opened before this commit is now stale.
	save([]jsonObj{change(keep)}, 200)
	kept := recoveryConfig(t, s)
	save([]jsonObj{control}, 400)
	if !reflect.DeepEqual(kept, recoveryConfig(t, s)) {
		t.Fatal("stale submission applied a change")
	}
	version = profileVersion(t, h, admin)
	another := change(keep)
	another["nodeName"] = "更新统一名称"
	save([]jsonObj{control, another}, 200)
	view := readGlobalInventory(t, h, admin)
	if !slices.ContainsFunc(view.GlobalLinks, func(e linkEdge) bool {
		return e.equal(before.Profiles[0].Edges[1]) && e.NodeName == "更新统一名称" && e.Multiplier == 75
	}) {
		t.Fatal("kept override replaced the global defaults in the inventory")
	}
	view.checkPath(t, defaultProfile, before.Profiles[0].Edges[0], "新名称", freeRate, false, false)
	view.checkPath(t, defaultProfile, before.Profiles[0].Edges[1], "只在此规则", 175, true, true)
}

func TestGlobalLinksFollowRenameAndRemoveUnusedDefaults(t *testing.T) {
	s, c, ids := setupPanels(t, newResetPanels())
	local := linkEdge{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"}
	relay, single := local, local
	relay.ExitID, single.ExitID = ids[1], ids[2]
	applyGraph(t, s, c, []linkEdge{local, relay})
	h := s.handler()
	admin := adminCookie(t, h, "setup", testAdminPassword)
	id := createProfile(t, h, admin, "即将删除")
	custom := relay
	custom.NodeName = "中转"
	save := func(profile string, edges ...linkEdge) {
		t.Helper()
		checkAPI(t, h, admin, "linksSave", jsonObj{"version": profileVersion(t, h, admin), "profileId": profile, "edges": edges}, 200)
	}
	save(id, custom, single)
	change := func(e linkEdge, name string) jsonObj {
		return jsonObj{"machineId": e.MachineID, "inboundId": e.InboundID, "exitId": e.ExitID, "outboundTag": e.OutboundTag, "nodeName": name}
	}
	shared := change(relay, "中转")
	shared["decisions"] = []jsonObj{{"profileId": id, "name": "keep"}}
	checkAPI(t, h, admin, "linksGlobalSave", jsonObj{"version": profileVersion(t, h, admin), "changes": []jsonObj{
		change(local, "本机"), shared, change(single, "独有"),
	}}, 200)

	// Rename only the exit on B. Keep A's identically named outbound and
	// the private name that happens to equal the shared value.
	res := checkAPI(t, h, admin, "outboundList", jsonObj{"machineId": ids[1]}, 200)
	var out struct{ Version string }
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	checkAPI(t, h, admin, "outboundSave", jsonObj{"version": out.Version, "machineId": ids[1], "tag": "direct",
		"value": jsonObj{"tag": "renamed", "protocol": "freedom", "settings": jsonObj{}}}, 200)
	relay.OutboundTag = "renamed"
	view := readGlobalInventory(t, h, admin)
	view.checkPath(t, defaultProfile, local, "本机", 100, false, false)
	view.checkPath(t, defaultProfile, relay, "中转", 200, false, false)
	view.checkPath(t, id, relay, "中转", 200, true, false)

	// The deleted profile owned one exclusive path and one exception.
	checkAPI(t, h, admin, "linksDelete", jsonObj{"version": view.Version, "profileId": id}, 200)
	fresh := recoveryConfig(t, s)
	if len(fresh.LinkDefaults) != 2 {
		t.Fatal("profile deletion kept a private path or lost a shared one")
	}
	for _, d := range fresh.LinkDefaults {
		if _, ok := d.Kept[id]; ok {
			t.Fatal("deleted profile still owns an exception")
		}
	}
	local.NodeName = "本机"
	save(defaultProfile, local)
	save(defaultProfile, local, relay)
	readGlobalInventory(t, h, admin).checkPath(t, defaultProfile, relay, "", 200, false, false)

	// Resetting B should remove only the defaults for routes involving B.
	checkAPI(t, h, admin, "linksGlobalSave", jsonObj{"version": profileVersion(t, h, admin), "changes": []jsonObj{change(relay, "新中转")}}, 200)
	res = checkAPI(t, h, admin, "machineResetPreview", jsonObj{"id": ids[1]}, 200)
	var preview struct{ Name, Version string }
	if err := json.Unmarshal(res.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	checkAPI(t, h, admin, "machineReset", jsonObj{"id": ids[1], "version": preview.Version, "confirmName": preview.Name}, 200)
	fresh = recoveryConfig(t, s)
	if len(fresh.LinkDefaults) != 1 || fresh.LinkDefaults[0].linkRoute != local.route() {
		t.Fatal("server reset did not prune exactly the affected defaults")
	}
	readGlobalInventory(t, h, admin).checkPath(t, defaultProfile, local, "本机", 100, false, false)
}

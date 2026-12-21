//go:build integration

package main

import (
	"encoding/json"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"testing"
)

// Read the native template independently of the management API. Neither the
// template nor the administrator token should ever appear in the test log.
func labXrayTemplate(t *testing.T, p *labPanel) jsonObj {
	t.Helper()
	var raw string
	var envelope jsonObj
	if err := p.api.Do(t.Context(), "POST", "/xray/", jsonObj{}, &raw); err != nil || json.Unmarshal([]byte(raw), &envelope) != nil {
		t.Fatal("cannot read the disposable panel's Xray template")
	}
	cfg, ok := envelope["xraySetting"].(jsonObj)
	if !ok || cfg["outbounds"] == nil || envelope["outboundTestUrl"] == nil {
		t.Fatal("incomplete Xray template")
	}
	return envelope
}

func checkLabOutbounds(t *testing.T, s *server, c *config, panels []*labPanel) {
	t.Helper()
	east, west := panels[0], panels[1]
	// Exercise the same management path with session authentication on the
	// east panel and an independently issued API token on the west panel.
	var token struct {
		ID    int
		Token string
	}
	if err := west.api.Do(t.Context(), "POST", "/setting/apiTokens/create", jsonObj{"name": "sas-outbound-lab", "scope": "admin"}, &token); err != nil || token.Token == "" || token.ID == 0 {
		t.Fatal("cannot issue disposable API token")
	}
	defer func() {
		if err := west.api.Do(t.Context(), "POST", "/setting/apiTokens/delete/"+strconv.Itoa(token.ID), jsonObj{"expectedScope": "admin"}, nil); err != nil {
			t.Error("cannot release disposable API token")
		}
	}()
	fixture := *c
	fixture.Machines = slices.Clone(c.Machines)
	for i, m := range fixture.Machines {
		if m.ID == west.machine.ID {
			cfg := &fixture.Machines[i].Config
			cfg.Username, cfg.Password, cfg.Token = "", "", token.Token
		}
	}

	type row struct {
		Tag, Protocol string
		Subscribed    bool
	}
	type inventory struct {
		Version string
		Rows    []row
	}
	list := func(p *labPanel) inventory {
		t.Helper()
		var data inventory
		labManage(t, s, &fixture, "outboundList", jsonObj{"machineId": p.machine.ID}, &data)
		if data.Version == "" || len(data.Rows) == 0 || slices.ContainsFunc(data.Rows, func(v row) bool { return v.Tag == "blocked" }) {
			t.Fatal("missing native outbound rows or revision")
		}
		return data
	}
	run := func(p *labPanel, action string, data jsonObj, target any) {
		t.Helper()
		data["machineId"], data["version"] = p.machine.ID, list(p).Version
		labManage(t, s, &fixture, action, data, target)
	}
	before := map[*labPanel]jsonObj{}
	initial := map[*labPanel]inventory{}
	for _, p := range panels {
		before[p] = labXrayTemplate(t, p)
		initial[p] = list(p)
	}
	checkLabSources(t, s, &fixture, west, east)

	const shared = "lab-shared"
	reject := jsonObj{"tag": shared, "protocol": "blackhole", "settings": jsonObj{}}
	direct := jsonObj{"tag": shared, "protocol": "freedom", "settings": jsonObj{}}
	run(east, "outboundSave", jsonObj{"value": reject}, nil)
	if !reflect.DeepEqual(before[west], labXrayTemplate(t, west)) {
		t.Fatal("east outbound creation changed west panel")
	}
	run(west, "outboundSave", jsonObj{"value": direct}, nil)
	reject["settings"] = jsonObj{"response": jsonObj{"type": "http"}}
	run(east, "outboundSave", jsonObj{"tag": shared, "value": reject}, nil)
	for _, p := range panels {
		var saved jsonObj
		run(p, "outboundGet", jsonObj{"tag": shared}, &saved)
		want := reject
		if p == west {
			want = direct
		}
		if !reflect.DeepEqual(saved, want) || len(list(p).Rows) != len(initial[p].Rows)+1 {
			t.Fatal("incorrect same-tag outbound or duplicate after edit")
		}
	}
	// A stale deletion must never remove a newly written outbound.
	stale, _ := json.Marshal(jsonObj{"machineId": east.machine.ID, "tag": shared, "version": initial[east].Version})
	if _, err := s.manage(t.Context(), &fixture, "outboundDelete", stale); err == nil {
		t.Fatal("stale outbound revision accepted")
	}
	run(east, "outboundReset", jsonObj{"tag": shared}, nil)
	// 3x-ui validates the configured HTTP test URL even in TCP mode. The
	// isolated network has no public DNS, so use a literal for this test.
	setTestURL := func(address string) {
		t.Helper()
		cfg, err := json.Marshal(labXrayTemplate(t, east)["xraySetting"])
		form := url.Values{"xraySetting": {string(cfg)}, "outboundTestUrl": {address}}
		if err != nil || east.api.Do(t.Context(), "POST", "/xray/update", form, nil) != nil {
			t.Fatal("cannot update the disposable panel's probe URL")
		}
	}
	setTestURL("https://198.51.100.42/test")
	// The isolated panel itself is a stable TCP listener. A TCP probe only
	// opens a socket, without authenticating or sending traffic upstream.
	const probeTag = "lab-tcp"
	probe := jsonObj{"tag": probeTag, "protocol": "socks", "settings": jsonObj{
		"servers": []jsonObj{{"address": "127.0.0.1", "port": 2053}},
	}}
	run(east, "outboundSave", jsonObj{"value": probe}, nil)
	for _, selection := range []jsonObj{{"tag": probeTag, "mode": "tcp"}, {"all": true, "mode": "tcp"}} {
		var results []struct {
			Tag, Mode string
			Success   bool
		}
		run(east, "outboundTest", selection, &results)
		if len(results) != 1 || results[0].Tag != probeTag || results[0].Mode != "tcp" || !results[0].Success {
			t.Fatal("native TCP probe did not return the saved proxy")
		}
	}
	run(east, "outboundDelete", jsonObj{"tag": probeTag}, nil)
	setTestURL(before[east]["outboundTestUrl"].(string))
	t.Log("verified single and batch TCP probes inside the disposable panel")
	batch := []jsonObj{
		{"tag": "lab-alpha", "protocol": "freedom", "settings": jsonObj{}},
		{"tag": "lab-beta", "protocol": "blackhole", "settings": jsonObj{}},
	}
	run(east, "outboundImport", jsonObj{"values": batch}, nil)
	run(east, "outboundMove", jsonObj{"tag": "lab-beta", "direction": "up"}, nil)
	var exported []jsonObj
	run(east, "outboundExport", jsonObj{}, &exported)
	count := len(initial[east].Rows)
	if len(exported) != count+3 || !reflect.DeepEqual(exported[count:], []jsonObj{reject, batch[1], batch[0]}) {
		t.Fatal("batch import, move or export did not preserve outbound order and settings")
	}
	changed := labXrayTemplate(t, east)
	cfg := changed["xraySetting"].(jsonObj)
	outbounds := cfg["outbounds"].([]any)
	original := before[east]["xraySetting"].(jsonObj)["outbounds"].([]any)
	if len(outbounds) != len(original)+3 || !reflect.DeepEqual(outbounds[:len(original)], original) {
		t.Fatal("native template lost hidden outbounds")
	}
	for i, r := range outbounds[len(original):] {
		if !reflect.DeepEqual(r, exported[count+i]) {
			t.Fatal("native outbound differs from export")
		}
	}
	cfg["outbounds"] = outbounds[:len(original)]
	if !reflect.DeepEqual(changed, before[east]) {
		t.Fatal("an unrelated template setting changed")
	}
	for _, tag := range []string{"lab-alpha", "lab-beta", shared} {
		run(east, "outboundDelete", jsonObj{"tag": tag}, nil)
	}
	if !slices.Contains(list(west).Rows, row{Tag: shared, Protocol: "freedom"}) {
		t.Fatal("east delete affected west outbound")
	}
	run(west, "outboundDelete", jsonObj{"tag": shared}, nil)
	for _, p := range panels {
		if !slices.Equal(initial[p].Rows, list(p).Rows) || !reflect.DeepEqual(before[p], labXrayTemplate(t, p)) {
			t.Fatal("native outbound template did not round-trip")
		}
	}
	checkLabListeners(t, panels)
	t.Log("verified password and token outbound management, same-tag isolation, stale write rejection, import, edit, ordering, export, reset and template restoration")
}

// A disabled source with a documentation address exercises the native form
// endpoints without fetching a subscription or relying on external DNS.
func checkLabSources(t *testing.T, s *server, c *config, target, other *labPanel) {
	t.Helper()
	type sources struct {
		Version string
		Items   []struct {
			ID                           int
			Enabled, Prepend             bool
			Remark, Host, TagPrefix, URL string
		}
	}
	list := func(p *labPanel) sources {
		t.Helper()
		var data sources
		labManage(t, s, c, "outboundSourceList", jsonObj{"machineId": p.machine.ID}, &data)
		if data.Version == "" {
			t.Fatal("missing subscription source revision")
		}
		return data
	}
	id := target.machine.ID
	before := list(target)
	if len(before.Items) != 0 {
		t.Fatal("expected an empty source list")
	}
	input := sourceInput{Remark: "lab", URL: "https://198.51.100.42/test", TagPrefix: "lab-", UpdateInterval: 600}
	labManage(t, s, c, "outboundSourceSave", jsonObj{"machineId": id, "version": before.Version, "input": input}, nil)
	added := list(target)
	if len(added.Items) != 1 || len(list(other).Items) != 0 || added.Version == before.Version {
		t.Fatal("source creation was not isolated")
	}
	entry := added.Items[0]
	if entry.ID == 0 || entry.Enabled || entry.URL != "" || entry.Host != "198.51.100.42" || entry.TagPrefix != "lab-" {
		t.Fatal("unexpected source fields")
	}
	input.URL, input.Remark, input.Prepend = "", "edited", true
	labManage(t, s, c, "outboundSourceSave", jsonObj{"machineId": id, "version": added.Version, "id": entry.ID, "input": input}, nil)
	edited := list(target)
	if len(edited.Items) != 1 || !edited.Items[0].Prepend || edited.Items[0].Remark != "edited" || edited.Items[0].Host != entry.Host || edited.Items[0].Enabled {
		t.Fatal("disabled source update not persisted")
	}
	labManage(t, s, c, "outboundSourceDelete", jsonObj{"machineId": id, "version": edited.Version, "id": entry.ID}, nil)
	if !reflect.DeepEqual(list(target), before) {
		t.Fatal("subscription source list not restored")
	}
	t.Log("verified disabled subscription source creation, isolated listing, edit and removal")
}

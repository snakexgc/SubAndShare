package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"subandshare/internal/inbound"
)

// Only B exposes a factory template and a source. Keep a remote mirror in its
// list even after every local listener has been removed.
type resetPanelsMock struct {
	mock             http.Handler
	factory          jsonObj
	writes, cWrites  atomic.Int32
	sourceDeletes    atomic.Int32
	sourceGone       atomic.Bool
	failSourceDelete atomic.Bool
	mirrorTouched    atomic.Bool
	hiddenInbound    atomic.Bool
}

func newResetPanels() *resetPanelsMock {
	return &resetPanelsMock{mock: previewPanels(), factory: jsonObj{
		"api":       jsonObj{"tag": "api"},
		"inbounds":  []jsonObj{{"tag": "api", "listen": "127.0.0.1", "port": 62789, "protocol": "tunnel"}},
		"outbounds": []jsonObj{{"tag": "direct", "protocol": "freedom", "settings": jsonObj{}}, {"tag": "blocked", "protocol": "blackhole"}},
		"routing":   jsonObj{"rules": []jsonObj{{"type": "field", "inboundTag": []string{"api"}, "outboundTag": "api"}}},
	}}
}

func (m *resetPanelsMock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if r.Method == "POST" && !strings.HasSuffix(path, "/xray/") {
		m.writes.Add(1)
		if strings.HasPrefix(path, "/c/") {
			m.cWrites.Add(1)
		}
	}
	if strings.HasPrefix(path, "/b/panel/api/inbounds/") && strings.HasSuffix(path, "/92") {
		m.mirrorTouched.Store(true)
		http.Error(w, "mirror", 403)
		return
	}
	reply := func(obj any) { respond(w, 200, jsonObj{"success": true, "obj": obj}) }
	switch r.Method + " " + path {
	case "POST /b/panel/api/xray/":
		rec := httptest.NewRecorder()
		m.mock.ServeHTTP(rec, r)
		var result struct{ Obj string }
		var data jsonObj
		if json.Unmarshal(rec.Body.Bytes(), &result) != nil || json.Unmarshal([]byte(result.Obj), &data) != nil {
			http.Error(w, "template", 500)
			return
		}
		query := httptest.NewRequest("GET", "/b/panel/api/inbounds/list", nil)
		query.Header = r.Header.Clone()
		rec = httptest.NewRecorder()
		m.mock.ServeHTTP(rec, query)
		var rows struct{ Obj []struct{ Tag string } }
		if json.Unmarshal(rec.Body.Bytes(), &rows) != nil {
			http.Error(w, "inbounds", 500)
			return
		}
		tags := []string{"mirror-secret"}
		for _, row := range rows.Obj {
			tags = append(tags, row.Tag)
		}
		if m.hiddenInbound.Load() {
			tags = append(tags, "foreign")
		}
		data["inboundTags"] = tags
		raw, _ := json.Marshal(data)
		reply(string(raw))
	case "GET /b/panel/api/xray/getDefaultJsonConfig":
		reply(m.factory)
	case "GET /b/panel/api/xray/outbound-subs":
		sources := []jsonObj{}
		if !m.sourceGone.Load() {
			sources = append(sources, jsonObj{"id": 19, "enabled": true, "url": "https://provider.example.com/?token=source-secret"})
		}
		reply(sources)
	case "POST /b/panel/api/xray/outbound-subs/19/del":
		m.sourceDeletes.Add(1)
		if m.failSourceDelete.Load() {
			http.Error(w, "source-secret", 503)
			return
		}
		m.sourceGone.Store(true)
		reply(nil)
	case "GET /b/panel/api/inbounds/list":
		rec := httptest.NewRecorder()
		m.mock.ServeHTTP(rec, r)
		var result struct{ Obj []jsonObj }
		if json.Unmarshal(rec.Body.Bytes(), &result) != nil {
			http.Error(w, "inbounds", 500)
			return
		}
		reply(append(result.Obj, jsonObj{"id": 92, "nodeId": 8, "tag": "mirror-secret", "up": 1000}))
	default:
		m.mock.ServeHTTP(w, r)
	}
}

func TestMachineResetScopeAndAuthorization(t *testing.T) {
	mock := newResetPanels()
	s, c, ids := setupPanels(t, mock)
	ctx := t.Context()
	local := linkEdge{MachineID: ids[1], InboundID: 2, ExitID: ids[1], OutboundTag: "alternate"}
	cross := linkEdge{MachineID: ids[0], InboundID: 1, ExitID: ids[1], OutboundTag: "direct"}
	keep := linkEdge{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"}
	applyGraph(t, s, c, []linkEdge{local, cross, keep})
	addMember(t, s, c, "affected", true)
	h := s.handler()
	admin := adminCookie(t, h, "login", testAdminPassword)
	user := memberLogin(t, h, nil, c.Users[0])
	profile := createProfile(t, h, admin, "unrelated")
	unused := createProfile(t, h, admin, "unused")
	for id, edge := range map[string]linkEdge{
		profile: {MachineID: ids[2], InboundID: 3, ExitID: ids[2], OutboundTag: "alternate"},
		unused:  {MachineID: ids[1], InboundID: 2, ExitID: ids[2], OutboundTag: "direct"},
	} {
		checkAPI(t, h, admin, "linksSave", jsonObj{"version": profileVersion(t, h, admin), "profileId": id, "edges": []linkEdge{edge}}, 200)
	}
	invite := issueTestInvite(t, h, admin, jsonObj{"profileId": profile, "input": userPolicy{Total: 1000, Enable: true}})
	checkAPI(t, h, nil, "register", invite.signup("unrelated"), 200)
	before := recoveryConfig(t, s)
	target := before.Machines[1]
	target.Traffic = &serverTraffic{Month: monthNow(), Used: counter{701, 902}, Inbounds: map[int]counter{2: {}}}
	before.Machines[1] = target
	if err := s.save(before); err != nil {
		t.Fatal(err)
	}
	paths := before.Profiles[0].Edges
	u := before.Users[0]
	setCounter(t, s, before, u.Panels[paths[0].ID], 3, 8)
	setCounter(t, s, before, u.Panels[paths[1].ID], 15, 45)
	setCounter(t, s, before, u.Panels[paths[1].hop()], 105, 255)
	setCounter(t, s, before, u.Panels[paths[2].ID], 5, 7)
	original := memberView(t, h, user)
	template := func(id string) string {
		t.Helper()
		p, err := s.verifiedPanel(ctx, before, id)
		var raw string
		var result struct{ XraySetting jsonObj }
		if err != nil || p.Do(ctx, "POST", "/xray/", jsonObj{}, &raw) != nil || json.Unmarshal([]byte(raw), &result) != nil {
			t.Fatal("cannot read disposable Xray template")
		}
		data, _ := json.Marshal(result.XraySetting)
		return string(data)
	}
	unrelated := template(ids[2])
	request := jsonObj{"id": target.ID}
	for _, action := range []string{"machineResetPreview", "machineReset"} {
		checkAPI(t, h, nil, action, request, 401)
		checkAPI(t, h, user, action, request, 401)
	}
	preview := func(count int) string {
		t.Helper()
		writes := mock.writes.Load()
		rec := checkAPI(t, h, admin, "machineResetPreview", request, 200)
		var data jsonObj
		if json.Unmarshal(rec.Body.Bytes(), &data) != nil || len(data) != 10 || data["name"] != target.Name {
			t.Fatal("unexpected preview shape")
		}
		for key, n := range map[string]int{"inbounds": count, "outbounds": 1, "routes": 2, "balancers": 0, "sources": 1, "profiles": 2, "links": 3, "users": 1} {
			if data[key] != float64(n) {
				t.Fatalf("incorrect preview count for %s, want %d", key, n)
			}
		}
		version, _ := data["version"].(string)
		if version == "" || writes != mock.writes.Load() || !reflect.DeepEqual(before, recoveryConfig(t, s)) {
			t.Fatal("preview changed the panel or local assignments")
		}
		for _, secret := range []string{"test-admin", "source-secret", "mirror-secret", "external-secret", target.Config.URL, u.Key, u.Panels[paths[0].ID].Record.Email} {
			if strings.Contains(rec.Body.String(), secret) {
				t.Fatal("preview disclosed private panel data")
			}
		}
		return version
	}
	// Closing the first preview leaves everything untouched. A separately
	// added, disabled inbound must invalidate that preview and be counted.
	version := preview(1)
	p, err := s.verifiedPanel(ctx, before, target.ID)
	if err != nil || p.Do(ctx, "POST", "/inbounds/add", jsonObj{
		"port": 24444, "enable": false, "protocol": "socks", "tag": "external-secret", "settings": jsonObj{},
	}, nil) != nil {
		t.Fatal("failed to add a panel-owned listener")
	}
	next := preview(2)
	if next == version {
		t.Fatal("added inbound did not invalidate preview")
	}
	writes := mock.writes.Load()
	reset := func(version, name string, status int) *httptest.ResponseRecorder {
		t.Helper()
		return checkAPI(t, h, admin, "machineReset", jsonObj{"id": target.ID, "version": version, "confirmName": name}, status)
	}
	reset(version, target.Name, 400)
	reset("", target.Name, 400)
	reset(next, target.Name+" ", 400)
	reset(next, "", 400)
	mock.hiddenInbound.Store(true)
	reset(next, target.Name, 400)
	mock.hiddenInbound.Store(false)
	if mock.writes.Load() != writes || !reflect.DeepEqual(before, recoveryConfig(t, s)) {
		t.Fatal("rejected confirmation modified the installation")
	}
	// A panel client can acquire a second, unmanaged membership between
	// preview and confirmation. Deleting it by email would revoke both.
	hop := u.Panels[paths[1].hop()]
	membership := func(action string) {
		t.Helper()
		if err := p.Do(ctx, "POST", "/clients/"+hop.Record.Email+"/"+action, jsonObj{"inboundIds": []int{92}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	membership("attach")
	writes = mock.writes.Load()
	reset(next, target.Name, 400)
	if mock.writes.Load() != writes || !reflect.DeepEqual(before, recoveryConfig(t, s)) {
		t.Fatal("reset bypassed a foreign grant on the transit identity")
	}
	membership("detach")
	mock.cWrites.Store(0)
	if rec := reset(next, target.Name, 200); strings.TrimSpace(rec.Body.String()) != "true" {
		t.Fatal("unexpected reset confirmation")
	}
	after := recoveryConfig(t, s)
	got, ok := after.machine(target.ID)
	if !ok || got.Config != target.Config || got.GUID != target.GUID || got.Name != target.Name ||
		got.Traffic == nil || got.Traffic.Used != target.Traffic.Used || len(got.Traffic.Inbounds) != 0 {
		t.Fatal("reset removed the connection or discarded monthly usage")
	}
	if after.hasPending() || len(after.Users) != 2 || !reflect.DeepEqual(after.Users[1], before.Users[1]) ||
		!reflect.DeepEqual(after.profile(profile), before.profile(profile)) || len(after.profile(unused).Edges) != 0 ||
		!slices.Equal(after.Profiles[0].Edges, paths[2:]) {
		t.Fatal("reset did not isolate profiles and users")
	}
	member := after.Users[0]
	if !reflect.DeepEqual(member.Account, u.Account) || member.Key != u.Key || len(member.Panels) != 1 ||
		!reflect.DeepEqual(member.Panels[paths[2].ID], u.Panels[paths[2].ID]) || member.Carried != (counter{33, 98}) {
		t.Fatal("unrelated grant, account, subscription key or carried charge changed")
	}
	view := memberView(t, h, user)
	if view.Link == "" || view.Link != original.Link || len(view.Nodes) != 1 || view.Up != original.Up || view.Down != original.Down {
		t.Fatal("remaining subscription no longer works or changed usage")
	}
	for i, n := range []int{1, 0, 1} {
		p, err := s.verifiedPanel(ctx, after, ids[i])
		if err != nil {
			t.Fatal(err)
		}
		if clients, err := clientRows(ctx, p); err != nil || len(clients) != n {
			t.Fatalf("unexpected native client count on panel %d", i)
		}
	}
	rows, err := inbound.List(ctx, p)
	if err != nil || len(rows) != 1 || rows[0].NodeID != 8 || mock.mirrorTouched.Load() || !mock.sourceGone.Load() || mock.sourceDeletes.Load() != 1 {
		t.Fatal("reset missed local resources, repeated deletion or touched a mirror")
	}
	factory, _ := json.Marshal(mock.factory)
	a := template(ids[0])
	if template(ids[1]) != string(factory) || strings.Contains(a, paths[1].ID) || !strings.Contains(a, paths[2].ID) ||
		!strings.Contains(a, "alternate") || mock.cWrites.Load() != 0 || template(ids[2]) != unrelated {
		t.Fatal("reset left obsolete routes or changed another panel's configuration")
	}
}

func TestMachineResetRequiresNewPreviewAfterPartialFailure(t *testing.T) {
	mock := newResetPanels()
	s, c, ids := setupPanels(t, mock)
	h := s.handler()
	admin := adminCookie(t, h, "setup", testAdminPassword)
	preview := func() jsonObj {
		t.Helper()
		rec := checkAPI(t, h, admin, "machineResetPreview", jsonObj{"id": ids[1]}, 200)
		var body jsonObj
		if json.Unmarshal(rec.Body.Bytes(), &body) != nil || body["version"] == nil {
			t.Fatal("missing reset revision")
		}
		return jsonObj{"id": ids[1], "version": body["version"], "confirmName": c.Machines[1].Name}
	}
	initial := preview()
	mock.failSourceDelete.Store(true)
	res := checkAPI(t, h, admin, "machineReset", initial, 400)
	if strings.Contains(res.Body.String(), "source-secret") || strings.Contains(res.Body.String(), `"pending":true`) ||
		mock.sourceDeletes.Load() != 1 || mock.sourceGone.Load() {
		t.Fatal("source deletion was repeated, exposed details or reported as pending")
	}
	// The listener was disabled before source deletion failed. A process
	// restart must never continue destructive operations on its own.
	writes := mock.writes.Load()
	mock.failSourceDelete.Store(false)
	s = newServer(s.vault)
	s.reconcile(t.Context())
	h = s.handler()
	admin = adminCookie(t, h, "login", testAdminPassword)
	checkAPI(t, h, admin, "machineReset", initial, 400)
	next := preview()
	if initial["version"] == next["version"] || mock.writes.Load() != writes {
		t.Fatal("old approval survived a partial reset")
	}
	checkAPI(t, h, admin, "machineReset", next, 200)
	if mock.sourceDeletes.Load() != 2 || !mock.sourceGone.Load() || mock.mirrorTouched.Load() {
		t.Fatal("new confirmation did not complete the remaining work exactly once")
	}
}

// A failure midway through removing a cross-server link must not schedule
// any bulk deletion, even after all the remaining grants are retired.
func TestMachineResetResumeGrantsOnly(t *testing.T) {
	mock := newResetPanels()
	var fail atomic.Bool
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() && r.URL.Path == "/b/panel/api/clients/del" {
			http.Error(w, "unavailable", 503)
			return
		}
		mock.ServeHTTP(w, r)
	}))
	applyGraph(t, s, c, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[1], OutboundTag: "direct"}})
	addMember(t, s, c, "resume", true)
	edge, u := c.Profiles[0].Edges[0], c.Users[0]
	setCounter(t, s, *c, u.Panels[edge.ID], 6, 10)
	h := s.handler()
	admin := adminCookie(t, h, "login", testAdminPassword)
	rec := checkAPI(t, h, admin, "machineResetPreview", jsonObj{"id": ids[1]}, 200)
	var preview jsonObj
	if json.Unmarshal(rec.Body.Bytes(), &preview) != nil || preview["version"] == nil {
		t.Fatal("missing preview")
	}
	fail.Store(true)
	checkAPI(t, h, admin, "machineReset", jsonObj{"id": ids[1], "version": preview["version"], "confirmName": c.Machines[1].Name}, 400)
	paused := recoveryConfig(t, s)
	if !paused.LinksPending || len(paused.DetachKeys[u.ID]) != 2 || len(paused.Users[0].Panels) != 1 ||
		paused.Users[0].Panels[edge.hop()].Closing == nil || paused.Users[0].Carried != (counter{12, 20}) {
		t.Fatal("missing checkpoint while retiring the transit identity")
	}
	fail.Store(false)
	s = newServer(s.vault)
	s.reconcile(t.Context())
	after := recoveryConfig(t, s)
	if after.hasPending() || len(after.DetachKeys) != 0 || len(after.Users[0].Panels) != 0 ||
		after.Users[0].Carried != (counter{12, 20}) || after.Users[0].Key != u.Key || mock.sourceDeletes.Load() != 0 {
		t.Fatal("recovery lost or duplicated charges or retried destructive work")
	}
	for _, id := range ids[:2] {
		p, err := s.verifiedPanel(t.Context(), after, id)
		if err != nil {
			t.Fatal(err)
		}
		if clients, err := clientRows(t.Context(), p); err != nil || len(clients) != 0 {
			t.Fatal("client survived retirement")
		}
		rows, err := inbound.List(t.Context(), p)
		if err != nil || !slices.ContainsFunc(rows, func(r inbound.Summary) bool { return r.NodeID == 0 && r.Enable }) {
			t.Fatal("background recovery disabled or removed listeners")
		}
	}
}

func TestMachineResetRejectsInconsistentBillingBeforeDetaching(t *testing.T) {
	mock := newResetPanels()
	s, c, ids := setupPanels(t, mock)
	applyGraph(t, s, c, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[1], OutboundTag: "direct"}})
	addMember(t, s, c, "billing", true)
	edge := c.Profiles[0].Edges[0]
	entry := c.Users[0].Panels[edge.ID]
	setCounter(t, s, *c, entry, 10, 11)
	edge.Multiplier = 50
	applyGraph(t, s, c, []linkEdge{edge})
	setCounter(t, s, *c, entry, 0, 0) // cleared directly on the entry panel
	before := recoveryConfig(t, s)
	h := s.handler()
	admin := adminCookie(t, h, "login", testAdminPassword)
	rec := checkAPI(t, h, admin, "machineResetPreview", jsonObj{"id": ids[1]}, 200)
	var preview jsonObj
	if json.Unmarshal(rec.Body.Bytes(), &preview) != nil || preview["version"] == nil {
		t.Fatal("missing preview")
	}
	writes := mock.writes.Load()
	rec = checkAPI(t, h, admin, "machineReset", jsonObj{"id": ids[1], "version": preview["version"], "confirmName": c.Machines[1].Name}, 400)
	if !strings.Contains(rec.Body.String(), "流量") || mock.writes.Load() != writes || !reflect.DeepEqual(before, recoveryConfig(t, s)) {
		t.Fatal("inconsistent usage did not stop reset before the first change")
	}
}

func TestMachineResetRetryApplyWithoutReplayingDeletes(t *testing.T) {
	mock := newResetPanels()
	var updates, deletes atomic.Int32
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/b/panel/api/xray/update":
			if updates.Add(1) <= 2 {
				mock.ServeHTTP(httptest.NewRecorder(), r)
				http.Error(w, "lost receipt", 503)
				return
			}
		case "/b/panel/api/inbounds/del/2":
			deletes.Add(1)
			http.Error(w, "unavailable", 503)
			return
		}
		mock.ServeHTTP(w, r)
	}))
	h := s.handler()
	admin := adminCookie(t, h, "setup", testAdminPassword)
	rec := checkAPI(t, h, admin, "machineResetPreview", jsonObj{"id": ids[1]}, 200)
	var preview jsonObj
	if json.Unmarshal(rec.Body.Bytes(), &preview) != nil || preview["version"] == nil {
		t.Fatal("missing preview")
	}
	checkAPI(t, h, admin, "machineReset", jsonObj{"id": ids[1], "version": preview["version"], "confirmName": c.Machines[1].Name}, 400)
	if !slices.Equal(recoveryConfig(t, s).PendingApply, []string{ids[1]}) || deletes.Load() != 1 || updates.Load() != 2 {
		t.Fatal("unconfirmed reload was lost after interrupted deletion")
	}
	s = newServer(s.vault)
	s.reconcile(t.Context())
	if recoveryConfig(t, s).hasPending() || updates.Load() != 3 || deletes.Load() != 1 || mock.sourceDeletes.Load() != 1 {
		t.Fatal("background work did not apply the current template exactly once")
	}
}

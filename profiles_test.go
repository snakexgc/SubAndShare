package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	bolt "go.etcd.io/bbolt"
)

func TestSingleGraphBecomesDefaultProfile(t *testing.T) {
	v := newSecurityServer(t).vault
	original := []byte(`{
		"Links":[{"id":"path","machineId":"a","inboundId":1,"exitId":"a","outboundTag":"direct"}],
		"Users":[{"ID":"old","Key":"same-link","Panels":{"path":{"MachineID":"a","IDs":[1],"UUID":"same-uuid"}}}]
	}`)
	sealed := v.cipher.Seal(nil, nil, original, storageKey)
	if err := v.db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists([]byte("sas"))
		if err != nil {
			return err
		}
		return b.Put(storageKey, sealed)
	}); err != nil {
		t.Fatal(err)
	}
	c, err := v.load()
	if err != nil || len(c.Profiles) != 1 || c.Profiles[0].ID != "default" || len(c.Profiles[0].Edges) != 1 || len(c.Users) != 1 {
		t.Fatal("failed to load the original graph", err)
	}
	u, e := c.Users[0], c.Profiles[0].Edges[0]
	if u.ProfileID != "default" || u.Key != "same-link" || u.Panels[e.ID].UUID != "same-uuid" {
		t.Fatal("upgrade changed a subscription or broke its native binding")
	}
	if err := v.save(c); err != nil {
		t.Fatal(err)
	}
	if saved, err := v.load(); err != nil || !reflect.DeepEqual(c, saved) {
		t.Fatal("profile did not survive the next save", err)
	}
}

func TestProfileSwitchRetriesCleanupOnFormerPanel(t *testing.T) {
	mock := previewPanels()
	var interrupt atomic.Bool
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/a/panel/api/xray/update" && interrupt.Swap(false) {
			http.Error(w, "interrupted", 503)
			return
		}
		mock.ServeHTTP(w, r)
	}))
	applyGraph(t, s, c, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"}})
	addMember(t, s, c, "switch", true)
	h := s.handler()
	admin := adminCookie(t, h, "login", testAdminPassword)
	id := createProfile(t, h, admin, "空规则")
	u := c.Users[0]
	old := u.Panels[c.Profiles[0].Edges[0].ID]
	setCounter(t, s, *c, old, 21, 45)
	interrupt.Store(true)
	checkAPI(t, h, admin, "userSave", jsonObj{"id": u.ID, "name": u.Name, "input": u.Desired, "profileId": id}, 400)
	// The user has no remaining bindings to identify the former panel.
	// After a restart, retry must still remove its obsolete routing rule.
	s = newServer(s.vault)
	saved, err := s.load()
	if err != nil || saved.Users[0].Pending == "" || len(saved.Users[0].Panels) != 0 {
		t.Fatal("lost pending switch", err)
	}
	userAction(t, s, &saved, "userRetry", jsonObj{"id": u.ID}, true)
	if len(saved.LinkMachines) != 0 || saved.Users[0].Pending != "" || saved.Users[0].Carried != (counter{21, 45}) {
		t.Fatal("retry left pending work or double-counted retired usage")
	}
	p, err := s.verifiedPanel(t.Context(), saved, ids[0])
	if err != nil {
		t.Fatal(err)
	}
	var template string
	if err := p.Do(t.Context(), "POST", "/xray/", jsonObj{}, &template); err != nil || strings.Contains(template, old.Record.Email) {
		t.Fatal("obsolete route left on former panel", err)
	}
}

func profileVersion(t *testing.T, h http.Handler, admin *http.Cookie) string {
	t.Helper()
	var data struct{ Version string }
	res := checkAPI(t, h, admin, "linksGet", jsonObj{}, 200)
	if json.Unmarshal(res.Body.Bytes(), &data) != nil || data.Version == "" {
		t.Fatal("missing link inventory version")
	}
	return data.Version
}

func createProfile(t *testing.T, h http.Handler, admin *http.Cookie, name string) string {
	t.Helper()
	var data struct{ ID string }
	res := checkAPI(t, h, admin, "linksCreate", jsonObj{"version": profileVersion(t, h, admin), "name": name}, 200)
	if json.Unmarshal(res.Body.Bytes(), &data) != nil || data.ID == "" || data.ID == "default" {
		t.Fatal("missing or reused profile ID")
	}
	return data.ID
}

func TestProfileEditsRequireCurrentVersion(t *testing.T) {
	h := newSecurityServer(t).handler()
	admin := adminCookie(t, h, "setup", testAdminPassword)
	id := createProfile(t, h, admin, "Premium")
	version := profileVersion(t, h, admin)
	for _, name := range []string{" ", "premium"} {
		checkAPI(t, h, admin, "linksCreate", jsonObj{"version": version, "name": name}, 400)
	}
	checkAPI(t, h, admin, "linksDelete", jsonObj{"version": version, "profileId": "default"}, 400)
	checkAPI(t, h, admin, "linksSave", jsonObj{"version": version, "profileId": "unknown", "edges": []linkEdge{}}, 400)

	// Two editors loading the same version must not silently overwrite each other.
	codes := make(chan int, 2)
	for _, name := range []string{"East", "West"} {
		go func() {
			codes <- sendAPI(h, admin, "linksRename", jsonObj{"version": version, "profileId": id, "name": name}).Code
		}()
	}
	got := []int{<-codes, <-codes}
	slices.Sort(got)
	if !slices.Equal(got, []int{200, 400}) {
		t.Fatalf("concurrent renames returned %v", got)
	}
	checkAPI(t, h, admin, "linksDelete", jsonObj{"version": version, "profileId": id}, 400)
	checkAPI(t, h, admin, "linksDelete", jsonObj{"version": profileVersion(t, h, admin), "profileId": id}, 200)
}

func TestProfilesIsolateNativeClientsAndSubscriptions(t *testing.T) {
	f := newMembers(t)
	h, admin := f.handler, f.manager
	first := memberLogin(t, h, nil, f.first)
	second := memberLogin(t, h, nil, f.second)
	baseline := memberView(t, h, first)
	for _, action := range []string{"linksCreate", "linksRename", "linksDelete"} {
		checkAPI(t, h, second, action, jsonObj{}, 401)
	}
	id := createProfile(t, h, admin, "中转")
	version := func() string { return profileVersion(t, h, admin) }
	relay := linkEdge{MachineID: f.hosts[1], InboundID: 2, ExitID: f.hosts[2], OutboundTag: "alternate"}
	checkAPI(t, h, admin, "linksSave", jsonObj{"version": version(), "profileId": id, "edges": []linkEdge{relay}}, 200)
	// Even unassigned profiles must protect their referenced panels and inbounds.
	checkAPI(t, h, admin, "machineDelete", jsonObj{"id": relay.ExitID}, 400)
	checkAPI(t, h, admin, "inboundToggle", jsonObj{"machineId": relay.MachineID, "id": relay.InboundID, "enable": false}, 400)
	assign := func(profile string, want int) {
		t.Helper()
		checkAPI(t, h, admin, "userSave", jsonObj{"id": f.second.ID, "name": f.second.Name, "profileId": profile, "input": f.second.Desired}, want)
	}
	c, err := f.load()
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range f.second.Panels {
		setCounter(t, f.server, c, b, 5, 3)
	}
	assign("unknown", 400)
	assign(id, 200)
	checkAPI(t, h, admin, "linksDelete", jsonObj{"version": version(), "profileId": id}, 400)

	// A partial profile update must not interrupt the other profile's reads.
	pending, err := f.load()
	if err != nil {
		t.Fatal(err)
	}
	pending.LinksPending, pending.PendingProfile = true, id
	if err := f.save(pending); err != nil {
		t.Fatal(err)
	}
	checkAPI(t, h, first, "member/me", jsonObj{}, 200)
	checkAPI(t, h, second, "member/me", jsonObj{}, 503)
	for i, code := range []int{200, 404} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/login?"+pending.Users[i].Key, nil))
		if rec.Code != code {
			t.Fatalf("subscription %d during profile update: HTTP %d, want %d", i, rec.Code, code)
		}
	}
	checkAPI(t, h, admin, "linksSync", jsonObj{}, 200)

	var state struct {
		Profiles []profileSummary
		Users    []struct {
			ProfileID string
			NodeCount int
			Grants    []inboundRef
		}
	}
	if err := json.Unmarshal(checkAPI(t, h, admin, "state", jsonObj{}, 200).Body.Bytes(), &state); err != nil || len(state.Users) != 2 || len(state.Profiles) != 2 {
		t.Fatal("invalid user list", err)
	}
	for i, profile := range []string{"default", id} {
		if !slices.ContainsFunc(state.Profiles, func(p profileSummary) bool { return p.ID == profile && p.UserCount == 1 && p.NodeCount == 1 }) {
			t.Fatalf("wrong profile assignment counts for %s", profile)
		}
		u := state.Users[i]
		if u.ProfileID != profile || u.NodeCount != 1 || !slices.Equal(u.Grants, []inboundRef{{f.hosts[i], i + 1}}) {
			t.Fatalf("wrong grants for profile %s", profile)
		}
	}
	c, err = f.load()
	if err != nil || len(c.Users) != 2 || len(c.Users[0].Panels) != 1 || len(c.Users[1].Panels) != 2 {
		t.Fatal("expected one direct and one relayed subscription", err)
	}
	for _, u := range c.Users {
		for _, b := range u.Panels {
			p, err := f.verifiedPanel(t.Context(), c, b.MachineID)
			if err != nil {
				t.Fatal(err)
			}
			clients, err := clientRows(t.Context(), p)
			if err != nil || len(clients) != 1 || clients[b.Record.Email].SubID != b.Record.SubID {
				t.Fatal("missing or extra native client", err)
			}
			var template string
			if err := p.Do(t.Context(), "POST", "/xray/", jsonObj{}, &template); err != nil || !strings.Contains(template, b.Record.Email) {
				t.Fatal("missing native routing rule", err)
			}
			if u.ID == f.second.ID {
				setCounter(t, f.server, c, b, 7, 11)
			}
		}
	}
	for i, cookie := range []*http.Cookie{first, second} {
		me := memberView(t, h, cookie)
		if len(me.Nodes) != 1 || me.Nodes[0].Relay != (i == 1) || !strings.Contains(me.Nodes[0].Link, []string{"@server1.example.com:", "@server2.example.com:"}[i]) {
			t.Fatal("member saw a node outside their profile")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/login?"+c.Users[i].Key, nil))
		raw, err := base64.StdEncoding.DecodeString(rec.Body.String())
		if rec.Code != 200 || err != nil || string(raw) != me.Nodes[0].Link {
			t.Fatal("public subscription does not match the authorized node")
		}
	}
	checkAPI(t, h, admin, "linksSave", jsonObj{"version": version(), "profileId": id, "edges": []linkEdge{}}, 200)
	// Carry the original direct path once and relay entry twice, ignoring the transit client.
	want := counter{5 + 2*7, 3 + 2*11}
	if me := memberView(t, h, second); me.Status != "empty" || me.Up != want.Up || me.Down != want.Down || len(me.Nodes) != 0 {
		t.Fatal("empty profile inherited nodes or lost double-charged usage")
	}
	assign("default", 200)
	checkAPI(t, h, admin, "linksDelete", jsonObj{"version": version(), "profileId": id}, 200)
	if me := memberView(t, h, second); me.Link != "https://sub.example.com/login?"+f.second.Key || me.Up != want.Up || me.Down != want.Down || len(me.Nodes) != 1 || me.Nodes[0].Relay {
		t.Fatal("profile reassignment changed the public key, lost usage or kept a stale grant")
	}
	if !reflect.DeepEqual(baseline, memberView(t, h, first)) {
		t.Fatal("editing another profile changed the default user's credentials or usage")
	}
}

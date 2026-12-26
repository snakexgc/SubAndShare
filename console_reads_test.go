package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

func TestConsolePreviewsDoNotHoldWriteLock(t *testing.T) {
	mock := newResetPanels()
	var active atomic.Pointer[server]
	var revoke atomic.Bool
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if current := active.Load(); current != nil {
			if !current.write.TryLock() {
				t.Error("read-only panel I/O held the global write lock")
			} else {
				current.write.Unlock()
			}
			if revoke.Swap(false) {
				current.auth.revoke(roleAdmin, "")
			}
		}
		mock.ServeHTTP(w, r)
	}))
	h := s.handler()
	admin := adminCookie(t, h, "setup", testAdminPassword)
	m := c.Machines[1]
	active.Store(s)
	checkAPI(t, h, admin, "machineTest", formMachine{ID: m.ID, Name: m.Name, URL: m.Config.URL, Mode: "token"}, 200)
	checkAPI(t, h, admin, "machineResetPreview", jsonObj{"id": ids[1]}, 200)
	ref := jsonObj{"machineId": ids[1], "id": 2, "tag": "inbound-444", "protocol": "vless", "port": 444}
	checkAPI(t, h, admin, "inboundGet", ref, 200)
	checkAPI(t, h, admin, "inboundAdvanced", ref, 200)
	revoke.Store(true)
	checkAPI(t, h, admin, "inboundAdvanced", ref, 401)
	if mock.writes.Load() != 0 {
		t.Fatal("preview unexpectedly changed a panel")
	}
}

func TestConsoleMetadataEditsStayLocal(t *testing.T) {
	mock := previewPanels()
	var calls atomic.Int32
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		mock.ServeHTTP(w, r)
	}))
	applyGraph(t, s, c, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"}})
	addMember(t, s, c, "reader", true)
	h := s.handler()
	admin := adminCookie(t, h, "login", testAdminPassword)
	state := func(detailsOnly bool) jsonObj {
		t.Helper()
		w := checkAPI(t, h, admin, "state", jsonObj{"detailsOnly": detailsOnly}, 200)
		var result jsonObj
		if json.Unmarshal(w.Body.Bytes(), &result) != nil || result["catalogVersion"] == nil {
			t.Fatal("missing state revision")
		}
		return result
	}
	previous := state(false)
	version := profileVersion(t, h, admin)
	calls.Store(0)
	checkAPI(t, h, nil, "state", jsonObj{"detailsOnly": true}, 401)
	checkAPI(t, h, admin, "linksCreate", jsonObj{"version": version, "name": "Extra"}, 200)
	saved := recoveryConfig(t, s)
	extra := saved.Profiles[1].ID
	checkAPI(t, h, admin, "linksRename", jsonObj{"version": version, "profileId": extra, "name": "Stale"}, 400)
	local := saved.localLinks().Version
	checkAPI(t, h, admin, "linksSave", jsonObj{"version": local, "profileId": defaultProfile, "edges": []linkEdge{}}, 400)
	checkAPI(t, h, admin, "linksRename", jsonObj{"version": local, "profileId": extra, "name": "New"}, 200)
	checkAPI(t, h, admin, "linksDelete", jsonObj{"version": recoveryConfig(t, s).localLinks().Version, "profileId": extra}, 200)
	checkAPI(t, h, admin, "publicURL", jsonObj{"url": "https://console.example.org"}, 200)
	checkAPI(t, h, admin, "accountRevoke", jsonObj{"id": c.Users[0].ID}, 200)
	checkAPI(t, h, admin, "inviteCreate", jsonObj{"userId": c.Users[0].ID}, 200)
	next := state(true)
	if next["detailsOnly"] != true || next["machines"] != nil || next["inbounds"] != nil ||
		next["catalogVersion"] != previous["catalogVersion"] || len(next["invites"].([]any)) != 1 {
		t.Fatal("metadata response invalidated the live inventory")
	}
	user := next["users"].([]any)[0].(jsonObj)
	if user["account"].(jsonObj)["status"] != "none" || user["link"] != "https://console.example.org/login?"+c.Users[0].Key || user["up"] != nil {
		t.Fatal("incorrect account partial update")
	}
	saved = recoveryConfig(t, s)
	saved.Users[0].Desired.Enable = false
	if err := s.save(saved); err != nil {
		t.Fatal(err)
	}
	if state(true)["catalogVersion"] == previous["catalogVersion"] || calls.Load() != 0 {
		t.Fatal("stale grant or unnecessary remote reads")
	}
}

func TestConsoleIndependentReadsRunConcurrently(t *testing.T) {
	mock := previewPanels()
	started := make(chan string, 12)
	var gate atomic.Pointer[chan struct{}]
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g := gate.Load(); g != nil && !strings.HasSuffix(r.URL.Path, "/server/status") {
			started <- r.URL.Path
			<-*g
		}
		mock.ServeHTTP(w, r)
	}))
	applyGraph(t, s, c, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"}})
	addMember(t, s, c, "reader", true)
	previous := s.linkInventory(t.Context(), *c)
	for _, action := range []string{"linksGet", "state"} {
		release := make(chan struct{})
		gate.Store(&release)
		done := make(chan struct{})
		var actual linkInventory
		go func() {
			defer close(done)
			if action == "linksGet" {
				actual = s.linkInventory(t.Context(), *c)
			} else {
				s.state(t.Context(), *c)
			}
		}()
		// All three inbound lists, plus three templates or one client list,
		// must start without waiting for the preceding response.
		want := 6
		if action == "state" {
			want = 4
		}
		seen := make(map[string]bool)
		timeout := time.After(3 * time.Second)
		for range want {
			select {
			case path := <-started:
				seen[path] = true
			case <-timeout:
				close(release)
				<-done
				t.Fatalf("%s serialized independent requests, started %d of %d", action, len(seen), want)
			}
		}
		close(release)
		<-done
		gate.Store(nil)
		if len(seen) != want {
			t.Fatalf("%s made duplicate requests", action)
		}
		if action == "linksGet" {
			if actual.Version != previous.Version {
				t.Fatal("parallel reads changed a stable inventory version")
			}
			for i, m := range actual.Machines {
				if m.ID != ids[i] || m.Snapshot == nil || m.Error != "" {
					t.Fatal("lost panel order or verified template")
				}
			}
			raw, err := json.Marshal(actual)
			if err != nil || strings.Contains(string(raw), "Snapshot") || strings.Contains(string(raw), "routing") {
				t.Fatal("template exposed through the inventory")
			}
		}
	}
}

func TestPortalSharesOnlyRequestScopedPanelReads(t *testing.T) {
	mock := previewPanels()
	var status, inboundList, clientReads, trafficReads atomic.Int32
	var changed atomic.Bool
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/server/status"):
			status.Add(1)
			if changed.Load() {
				respond(w, 200, jsonObj{"success": true, "obj": jsonObj{"panelGuid": "new-panel"}})
				return
			}
		case strings.HasSuffix(r.URL.Path, "/inbounds/list"):
			inboundList.Add(1)
		case strings.Contains(r.URL.Path, "/clients/get/subId/"):
			clientReads.Add(1)
		case strings.Contains(r.URL.Path, "/clients/traffic/"):
			trafficReads.Add(1)
		}
		mock.ServeHTTP(w, r)
	}))
	applyGraph(t, s, c, []linkEdge{
		{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"},
		{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "alternate"},
		{MachineID: ids[0], InboundID: 1, ExitID: ids[1], OutboundTag: "direct"},
	})
	addMember(t, s, c, "reader", true)
	status.Store(0)
	inboundList.Store(0)
	clientReads.Store(0)
	trafficReads.Store(0)
	v, links, err := s.aggregate(t.Context(), *c, c.Users[0])
	if err != nil || v.Status != "active" || len(links) != 3 || status.Load() != 2 || inboundList.Load() != 1 ||
		clientReads.Load() != 7 || trafficReads.Load() != 7 {
		t.Fatal("expected one GUID per panel, one inbound catalog, and independent per-grant checks", err)
	}
	changed.Store(true)
	if _, _, err = s.aggregate(t.Context(), *c, c.Users[0]); err == nil || status.Load() != 3 || clientReads.Load() != 7 {
		t.Fatal("stale panel accepted or contacted before GUID verification")
	}
}

func TestSyncStatusMatchesCommittedSnapshot(t *testing.T) {
	s := newSecurityServer(t)
	h := s.handler()
	admin := adminCookie(t, h, "setup", testAdminPassword)
	check := func(want string) {
		t.Helper()
		w := checkAPI(t, h, admin, "syncStatus", jsonObj{}, 200)
		if strings.TrimSpace(w.Body.String()) != want {
			t.Fatal("stale sync status")
		}
	}
	check("false")
	old := s.pending.Load()
	c := recoveryConfig(t, s)
	c.PendingApply = []string{"server"}
	if err := s.save(c); err != nil {
		t.Fatal(err)
	}
	s.cachePending(old.revision, config{})
	check("true")
	s.pending.Store(nil)
	check("true")
	if err := s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte("sas")).Put(storageKey, []byte("invalid"))
	}); err != nil {
		t.Fatal(err)
	}
	checkAPI(t, h, admin, "syncStatus", jsonObj{}, 500)
}

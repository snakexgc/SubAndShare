package main

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"subandshare/internal/panel"
	"subandshare/internal/subscription"
)

func awaitPollEvent(t *testing.T, done <-chan struct{}, event string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", event)
	}
}

func TestQuotaPollConcurrentRateSyncAndCancellation(t *testing.T) {
	mock := previewPanels()
	var armed, reading atomic.Bool
	var updates atomic.Int32
	readStarted, readCanceled := make(chan struct{}), make(chan struct{})
	updateStarted, resumeUpdate := make(chan struct{}), make(chan struct{})
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if armed.Load() && strings.HasSuffix(r.URL.Path, "/clients/list") && reading.CompareAndSwap(false, true) {
			close(readStarted)
			<-r.Context().Done()
			close(readCanceled)
			return
		}
		if armed.Load() && strings.HasSuffix(r.URL.Path, "/clients/update") && updates.Add(1) == 1 {
			close(updateStarted)
			select {
			case <-resumeUpdate:
			case <-r.Context().Done():
				return
			}
		}
		mock.ServeHTTP(w, r)
	}))
	applyGraph(t, s, c, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"}})
	addMember(t, s, c, "worker", true)
	h := s.handler()
	admin := adminCookie(t, h, "login", testAdminPassword)
	e := c.Profiles[0].Edges[0]
	e.Multiplier = 50
	req := jsonObj{"version": profileVersion(t, h, admin), "profileId": defaultProfile, "edges": []linkEdge{e}}
	armed.Store(true)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.monitor(ctx) }()
	defer func() {
		cancel()
		awaitPollEvent(t, done, "monitor shutdown")
	}()
	awaitPollEvent(t, readStarted, "background client list")
	checkAPI(t, h, admin, "linksSave", req, 200)
	awaitPollEvent(t, updateStarted, "rate sync during a stalled poll")

	// Another burst of notifications can queue one recheck while the
	// worker owns the write lock. It must not replay the completed plan.
	queued := 0
	for range 8 {
		select {
		case s.syncRequested <- struct{}{}:
			queued++
		default:
		}
	}
	close(resumeUpdate)
	deadline := time.Now().Add(5 * time.Second)
	for len(s.syncRequested) > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if queued != 1 || len(s.syncRequested) != 0 {
		t.Fatalf("queued %d wakeups, %d left", queued, len(s.syncRequested))
	}
	cancel()
	awaitPollEvent(t, done, "monitor shutdown")
	awaitPollEvent(t, readCanceled, "cancellation of the client list")
	after := recoveryConfig(t, s)
	if after.hasPending() || after.Users[0].Panels[e.ID].Multiplier != 50 || updates.Load() != 1 {
		t.Fatalf("pending %v, rate %d, writes %d", after.hasPending(), after.Users[0].Panels[e.ID].Multiplier, updates.Load())
	}
}

func TestQuotaPollDiscardsSupersededGrants(t *testing.T) {
	mock := previewPanels()
	var armed atomic.Bool
	var reads, updates atomic.Int32
	sampled, release := make(chan struct{}), make(chan struct{})
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if armed.Load() {
			switch {
			case strings.HasSuffix(r.URL.Path, "/clients/list"):
				rec := httptest.NewRecorder()
				mock.ServeHTTP(rec, r)
				close(sampled)
				select {
				case <-release:
					w.Write(rec.Body.Bytes())
				case <-r.Context().Done():
				}
				return
			case strings.Contains(r.URL.Path, "/clients/traffic/"):
				reads.Add(1)
			case strings.HasSuffix(r.URL.Path, "/clients/update"):
				updates.Add(1)
			}
		}
		mock.ServeHTTP(w, r)
	}))
	applyGraph(t, s, c, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"}})
	addMember(t, s, c, "changed", true)
	setCounter(t, s, *c, c.Users[0].Panels[c.Profiles[0].Edges[0].ID], 1000, 0)
	armed.Store(true)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.reconcile(ctx) }()
	defer func() {
		cancel()
		awaitPollEvent(t, done, "poll shutdown")
	}()
	awaitPollEvent(t, sampled, "sample of old grant")
	if !s.write.TryLock() {
		t.Fatal("poll held the write lock during a remote read")
	}
	c.Users[0].Desired.Total = 2000
	err := s.save(*c)
	s.write.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	close(release)
	awaitPollEvent(t, done, "poll completion")
	u := recoveryConfig(t, s).Users[0]
	if u.Capped || u.Desired.Total != 2000 || reads.Load() != 0 || updates.Load() != 0 {
		t.Fatal("stale sample acted on a superseded grant")
	}
}

func TestPollClientViewsExcludeUntrustedRecords(t *testing.T) {
	var rows []jsonObj
	row := func(name string) jsonObj {
		r := jsonObj{"email": name, "subId": "sub-" + name, "uuid": subscription.NewUUID(),
			"flow": "xtls-rprx-vision", "trafficReset": "never", "enable": true,
			"inboundIds": []int{1}, "totalGB": 1000, "expiryTime": 0,
			"traffic": jsonObj{"email": name, "subId": "sub-" + name, "enable": true, "total": 1000,
				"expiryTime": 0, "up": 34, "down": 56}}
		rows = append(rows, r)
		return r
	}
	row("good")
	native := row("native")
	native["traffic"].(jsonObj)["subId"] = ""
	native["traffic"].(jsonObj)["uuid"] = ""
	row("no-sub")["subId"] = ""
	row("no-email")["traffic"].(jsonObj)["email"] = ""
	row("shared-email")
	row("duplicate-email")["email"] = "shared-email"
	row("shared-sub")
	row("duplicate-sub")["subId"] = "sub-shared-sub"
	row("missing")["traffic"] = nil
	row("reset")["trafficReset"] = "monthly"
	row("attachment")["inboundIds"] = []int{}
	row("uuid")["uuid"] = ""
	row("no-expiry")["expiryTime"] = nil
	for field, value := range (jsonObj{
		"up": -1, "down": math.MaxInt64, "email": "other", "subId": "other", "enable": false,
		"uuid": "other", "total": 2, "expiryTime": 1234, "reset": 30,
	}) {
		row(field)["traffic"].(jsonObj)[field] = value
	}
	delete(row("missing-zero")["traffic"].(jsonObj), "down")
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		respond(w, http.StatusOK, jsonObj{"success": true, "obj": rows})
	}))
	defer mock.Close()
	p, err := panel.New(panel.Config{URL: mock.URL, Token: "test-admin"})
	if err != nil {
		t.Fatal(err)
	}
	views, err := pollClientViews(t.Context(), p)
	v := views[subscription.Record{Email: "good", SubID: "sub-good"}]
	if err != nil || len(views) != 2 || v.Up != 34 || v.Down != 56 || !v.Enable || v.Total != 1000 {
		t.Fatalf("unexpected client sample count %d or missing healthy record: %v", len(views), err)
	}
	q := quotaPanel{views: views}
	b := panelBinding{Record: subscription.Record{Email: "native", SubID: "sub-native"}, UUID: native["uuid"].(string), IDs: []int{1}}
	if v, ok := q.view(b); !ok || v.Up != 34 || v.Down != 56 {
		t.Fatal("3x-ui 3.12 list joins by email and leaves traffic subId and uuid blank")
	}
	b.UUID = subscription.NewUUID()
	if _, ok := q.view(b); ok {
		t.Fatal("traffic with a conflicting top-level UUID accepted")
	}
}

func TestQuotaPollBatchesAndRechecks(t *testing.T) {
	mock := previewPanels()
	var lists, individual, updates, requests atomic.Int32
	var mode atomic.Value
	mode.Store("")
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch {
		case strings.Contains(r.URL.Path, "/clients/traffic/"):
			individual.Add(1)
		case strings.HasSuffix(r.URL.Path, "/clients/update"):
			updates.Add(1)
		case strings.HasSuffix(r.URL.Path, "/clients/list"):
			lists.Add(1)
			if m := mode.Load().(string); m != "" {
				if m == "error" {
					http.Error(w, "list unavailable", 503)
					return
				}
				rec := httptest.NewRecorder()
				mock.ServeHTTP(rec, r)
				var reply struct{ Obj []jsonObj }
				if json.Unmarshal(rec.Body.Bytes(), &reply) != nil || len(reply.Obj) != 2 {
					t.Error("missing fixture clients")
					http.Error(w, "fixture", 500)
					return
				}
				for _, row := range reply.Obj {
					tr := row["traffic"].(jsonObj)
					if m == "native" {
						tr["subId"], tr["uuid"] = "", ""
					}
					if tr["up"] == float64(0) {
						continue
					}
					switch m {
					case "invalid":
						row["uuid"] = "foreign"
					case "stale-over":
						tr["up"] = 1001
					case "near":
						tr["up"] = 995
					}
				}
				respond(w, http.StatusOK, jsonObj{"success": true, "obj": reply.Obj})
				return
			}
		}
		mock.ServeHTTP(w, r)
	}))
	c.Machines = c.Machines[:1]
	applyGraph(t, s, c, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"}})
	addMember(t, s, c, "first", true)
	addMember(t, s, c, "second", true)
	b := c.Users[0].Panels[c.Profiles[0].Edges[0].ID]
	setCounter(t, s, *c, b, 100, 0)
	poll := func(scenario string, capped bool, wantReads, wantUpdates int32) {
		t.Helper()
		mode.Store(scenario)
		lists.Store(0)
		individual.Store(0)
		updates.Store(0)
		requests.Store(0)
		s.reconcile(t.Context())
		users := recoveryConfig(t, s).Users
		if users[0].Capped != capped || users[1].Capped || lists.Load() != 1 ||
			wantReads >= 0 && individual.Load() != wantReads || updates.Load() != wantUpdates {
			t.Fatalf("%q: capped %v/%v, lists %d, individual reads %d, updates %d", scenario,
				users[0].Capped, users[1].Capped, lists.Load(), individual.Load(), updates.Load())
		}
		if wantReads == 0 && requests.Load() != 3 {
			t.Fatalf("expected only status, client and inbound lists, got %d requests", requests.Load())
		}
	}
	poll("", false, 0, 0)
	poll("native", false, 0, 0)
	if s.lastUsage(b).Up != 100 {
		t.Fatal("lost observed entry counters")
	}
	poll("invalid", false, 1, 0)
	poll("error", false, 2, 0)
	poll("stale-over", false, 1, 0) // never stop on a batch observation alone
	setCounter(t, s, *c, b, 1000, 0)
	poll("near", true, -1, 1)
	poll("", true, 0, 0) // all stopped clients verified by the next list
	p, err := s.client(c.Machines[0])
	if err != nil || p.Do(t.Context(), "POST", "/clients/update?email="+b.Record.Email, jsonObj{"enable": true}, nil) != nil {
		t.Fatal("could not model a manually reactivated client")
	}
	poll("", true, -1, 1)
}

func TestQuotaPollOfflinePanelDoesNotHideExhaustion(t *testing.T) {
	mock := previewPanels()
	var offline atomic.Bool
	var checks atomic.Int32
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if offline.Load() && strings.HasPrefix(r.URL.Path, "/a/") {
			if !strings.HasSuffix(r.URL.Path, "/server/status") {
				t.Error("attempted to read an unverified panel")
			}
			checks.Add(1)
			http.Error(w, "offline", 503)
			return
		}
		mock.ServeHTTP(w, r)
	}))
	applyGraph(t, s, c, []linkEdge{
		{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"},
		{MachineID: ids[1], InboundID: 2, ExitID: ids[1], OutboundTag: "direct"},
	})
	addMember(t, s, c, "a", true)
	addMember(t, s, c, "b", true)
	offline.Store(true)
	s.reconcile(t.Context())
	if checks.Load() != 1 {
		t.Fatalf("offline panel checked %d times", checks.Load())
	}
	active := c.Users[0].Panels[c.Profiles[0].Edges[1].ID]
	setCounter(t, s, *c, active, 999, 1)
	s.reconcile(t.Context())
	after := recoveryConfig(t, s)
	if !after.Users[0].Capped || after.Users[1].Capped || rotationClient(t, s, after, active).Enable || after.Users[0].LastError == "" {
		t.Fatal("failed to enforce a confirmed overrun with an unreachable panel")
	}
	offline.Store(false)
	s.reconcile(t.Context())
	after = recoveryConfig(t, s)
	if after.Users[0].LastError != "" || rotationClient(t, s, after, after.Users[0].Panels[c.Profiles[0].Edges[0].ID]).Enable {
		t.Fatal("unreachable grant was not stopped after recovery")
	}
}

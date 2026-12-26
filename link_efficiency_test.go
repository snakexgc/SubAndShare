package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"subandshare/internal/outbound"
	"subandshare/internal/subscription"
)

func vaultRevision(t *testing.T, s *server) int {
	t.Helper()
	tx, err := s.db.Begin(false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	return tx.ID()
}

func TestDisplayNameLocalOnly(t *testing.T) {
	var calls atomic.Int32
	mock := previewPanels()
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		mock.ServeHTTP(w, r)
	}))
	applyGraph(t, s, c, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[1], OutboundTag: "direct"}})
	addMember(t, s, c, "one", true)
	addMember(t, s, c, "two", true)
	h := s.handler()
	admin := adminCookie(t, h, "login", testAdminPassword)
	checkAPI(t, h, admin, "accountRevoke", jsonObj{"id": c.Users[0].ID}, 200)
	inv := issueTestInvite(t, h, admin, jsonObj{"userId": c.Users[0].ID})
	before := recoveryConfig(t, s)
	u := before.Users[0]
	download := func() {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/login?"+u.Key, nil))
		if w.Code != 200 {
			t.Fatal("subscription unavailable", w.Code)
		}
	}
	download()
	calls.Store(0)
	rev := vaultRevision(t, s)
	args := jsonObj{"id": u.ID, "name": u.Name, "input": u.Desired}
	checkAPI(t, h, admin, "userSave", args, 200)
	checkAPI(t, h, nil, "inviteCheck", jsonObj{"token": inv.token}, 200)
	args["name"] = "TWO"
	checkAPI(t, h, admin, "userSave", args, 400)
	if vaultRevision(t, s) != rev {
		t.Fatal("no-op persisted a change")
	}
	args["name"] = "  renamed  "
	w := checkAPI(t, h, admin, "userSave", args, 200)
	if !strings.Contains(w.Body.String(), `"inviteRevoked":true`) {
		t.Fatal("stale binding invite")
	}
	after := recoveryConfig(t, s)
	before.Users[0].Name = "renamed"
	if calls.Load() != 0 || vaultRevision(t, s) != rev+1 || len(after.Invites) != 0 || !reflect.DeepEqual(before.Users, after.Users) {
		t.Fatal("name change touched a panel or another field", calls.Load())
	}
	download()
}

func TestManualSyncOnlyRepairsDrift(t *testing.T) {
	var writes, otherWrites, templates atomic.Int32
	var watch atomic.Bool
	var other string
	mock := previewPanels()
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if watch.Load() && r.Method == "POST" && !strings.HasSuffix(r.URL.Path, "/xray/") {
			writes.Add(1)
			if r.URL.Query().Get("email") == other {
				otherWrites.Add(1)
			}
			if strings.HasSuffix(r.URL.Path, "/xray/update") {
				templates.Add(1)
			}
		}
		mock.ServeHTTP(w, r)
	}))
	applyGraph(t, s, c, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"}})
	addMember(t, s, c, "one", true)
	addMember(t, s, c, "two", true)
	e := c.Profiles[0].Edges[0]
	b := c.Users[0].Panels[e.ID]
	other = c.Users[1].Panels[e.ID].Record.Email
	watch.Store(true)
	noChange := func() {
		t.Helper()
		rev := vaultRevision(t, s)
		writes.Store(0)
		userAction(t, s, c, "linksSync", jsonObj{}, true)
		if writes.Load() != 0 || vaultRevision(t, s) != rev || c.hasPending() {
			t.Fatal("unchanged sync performed writes", writes.Load())
		}
	}
	noChange()
	p, err := s.verifiedPanel(t.Context(), *c, b.MachineID)
	if err != nil {
		t.Fatal(err)
	}
	if err = p.Do(t.Context(), "POST", "/clients/update?email="+b.Record.Email, jsonObj{"enable": false}, nil); err != nil {
		t.Fatal(err)
	}
	writes.Store(0)
	userAction(t, s, c, "linksSync", jsonObj{}, true)
	v, err := subscription.Get(t.Context(), p, b.Record)
	if err != nil || !v.Enable || writes.Load() == 0 || otherWrites.Load() != 0 || c.hasPending() {
		t.Fatal("targeted repair failed", err)
	}
	noChange()
	if err = outbound.SyncLinks(t.Context(), p, nil); err != nil {
		t.Fatal(err)
	}
	templates.Store(0)
	userAction(t, s, c, "linksSync", jsonObj{}, true)
	if templates.Load() != 1 {
		t.Fatal("did not repair missing routes")
	}
	noChange()
	setCounter(t, s, *c, b, 1000, 0)
	userAction(t, s, c, "linksSync", jsonObj{}, true)
	v, err = subscription.Get(t.Context(), p, b.Record)
	if err != nil || v.Enable || !c.Users[0].Capped {
		t.Fatal("missed exhausted grant", err)
	}
	noChange()
}

func TestLinkQueueAndActivationRecovery(t *testing.T) {
	var armed atomic.Bool
	var enables atomic.Int32
	mock := previewPanels()
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if armed.Load() && strings.HasSuffix(r.URL.Path, "/clients/update") {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			if bytes.Contains(body, []byte(`"enable":true`)) && enables.Add(1) == 4 {
				http.Error(w, "interrupted", 503)
				return
			}
		}
		mock.ServeHTTP(w, r)
	}))
	h := s.handler()
	admin := adminCookie(t, h, "setup", testAdminPassword)
	*c = recoveryConfig(t, s)
	for i := range linkBatchSize {
		u := newSubscriber(portalAccount{}, fmt.Sprint("local", i), defaultProfile, userPolicy{Enable: true})
		u.Pending = ""
		c.Users = append(c.Users, u)
	}
	if err := s.save(*c); err != nil {
		t.Fatal(err)
	}
	rev := vaultRevision(t, s)
	checkAPI(t, h, admin, "linksSync", jsonObj{"background": true}, 200)
	if vaultRevision(t, s) != rev {
		t.Fatal("empty profile caused writes")
	}
	edges := []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"}, {MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "alternate"}}
	args := jsonObj{"background": true, "profileId": defaultProfile, "edges": edges, "version": s.linkInventory(t.Context(), *c).Version}
	accepted := checkAPI(t, h, admin, "linksSave", args, 202)
	if !strings.Contains(accepted.Body.String(), `"accepted":true`) {
		t.Fatal("missing acceptance")
	}
	select {
	case <-s.syncRequested:
	default:
		t.Fatal("worker not signalled")
	}
	progress := func() pendingSnapshot {
		t.Helper()
		w := checkAPI(t, h, admin, "syncStatus", jsonObj{"detailsOnly": true}, 200)
		var p pendingSnapshot
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if p := progress(); !p.Pending || p.Total != linkBatchSize || p.Staged != 0 || p.Completed != 0 {
		t.Fatal("initial progress", p)
	}
	armed.Store(true)
	s = newServer(s.vault)
	s.retryPending(t.Context())
	armed.Store(false)
	interrupted := recoveryConfig(t, s)
	if p := progress(); !p.Pending || p.Staged != linkBatchSize || p.Completed != 1 {
		t.Fatal("interrupted progress", p, interrupted.LinksError)
	}
	u := interrupted.Users[1]
	edge := interrupted.Profiles[0].Edges[0]
	if !interrupted.LinkStages["enabled:"+ruleTag(edge, u)] {
		t.Fatal("missing activation checkpoint")
	}
	b := u.Panels[edge.ID]
	p, err := s.verifiedPanel(t.Context(), interrupted, b.MachineID)
	if err != nil {
		t.Fatal(err)
	}
	if err = p.Do(t.Context(), "POST", "/clients/update?email="+b.Record.Email, jsonObj{"enable": false}, nil); err != nil {
		t.Fatal(err)
	}
	s = newServer(s.vault)
	s.retryPending(t.Context())
	after := recoveryConfig(t, s)
	if after.hasPending() || progress().Pending || len(after.LinkStages) != 0 {
		t.Fatal("failed to recover", after.LinksError)
	}
	for _, u := range after.Users {
		for _, b := range u.Panels {
			v, err := subscription.Get(t.Context(), p, b.Record)
			if err != nil || !v.Enable || b.UUID != v.UUID {
				t.Fatal("incomplete activation", err)
			}
		}
	}
	// Manual repair also supports the opt-in queue. A clean audit above
	// the threshold must still finish synchronously without an empty job.
	checkAPI(t, h, admin, "linksSync", jsonObj{"background": true}, 200)
	if err := outbound.SyncLinks(t.Context(), p, nil); err != nil {
		t.Fatal(err)
	}
	checkAPI(t, h, admin, "linksSync", jsonObj{"background": true}, 202)
	if got := progress(); !got.Pending || got.Total != linkBatchSize {
		t.Fatal("missing manual repair", got)
	}
	s.retryPending(t.Context())
	if progress().Pending {
		t.Fatal("manual repair did not finish")
	}
}

func TestManualSyncDormantRelayAndChangedTransit(t *testing.T) {
	s, c, ids := setupPanels(t, previewPanels())
	applyGraph(t, s, c, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[1], OutboundTag: "direct"}})
	old := c.Profiles[0].Edges[0].ID
	c.Profiles[0].Edges[0].TransitID = 999
	if err := s.save(*c); err != nil {
		t.Fatal(err)
	}
	userAction(t, s, c, "linksSync", jsonObj{}, true)
	e := c.Profiles[0].Edges[0]
	if e.TransitID != 2 || e.ID == old {
		t.Fatal("did not persist changed transit on empty profile")
	}
	u := newSubscriber(portalAccount{}, "inactive", defaultProfile, userPolicy{})
	c.Users = append(c.Users, u)
	if err := s.save(*c); err != nil {
		t.Fatal(err)
	}
	s.retryPending(t.Context())
	*c = recoveryConfig(t, s)
	if c.hasPending() || len(c.Users[0].Panels) != 2 || c.Users[0].Panels[e.hop()].Outbound != nil {
		t.Fatal("invalid dormant relay")
	}
	rev := vaultRevision(t, s)
	userAction(t, s, c, "linksSync", jsonObj{}, true)
	if vaultRevision(t, s) != rev {
		t.Fatal("unchanged dormant relay caused a full sync")
	}
}

func TestResetProgressScopedToActivePanel(t *testing.T) {
	mock := newResetPanels()
	var active atomic.Bool
	started, release := make(chan struct{}), make(chan struct{})
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/clients/traffic/") && active.CompareAndSwap(true, false) {
			close(started)
			<-release
		}
		mock.ServeHTTP(w, r)
	}))
	applyGraph(t, s, c, []linkEdge{{MachineID: ids[1], InboundID: 2, ExitID: ids[1], OutboundTag: "direct"}})
	addMember(t, s, c, "affected", true)
	h := s.handler()
	admin := adminCookie(t, h, "login", testAdminPassword)
	preview := checkAPI(t, h, admin, "machineResetPreview", jsonObj{"id": ids[1]}, 200)
	var plan struct{ Version string }
	if err := json.Unmarshal(preview.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	active.Store(true)
	done := make(chan int, 1)
	go func() {
		done <- sendAPI(h, admin, "machineReset", jsonObj{"id": ids[1], "version": plan.Version, "confirmName": c.Machines[1].Name}).Code
	}()
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	select {
	case <-started:
	case code := <-done:
		t.Fatal("unexpected early reset", code)
	case <-time.After(5 * time.Second):
		t.Fatal("no preflight")
	}
	query := func(id string) *resetProgress {
		t.Helper()
		var data struct{ Reset *resetProgress }
		w := checkAPI(t, h, admin, "syncStatus", jsonObj{"detailsOnly": true, "resetId": id}, 200)
		if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
			t.Fatal(err)
		}
		return data.Reset
	}
	if query(ids[0]) != nil {
		t.Fatal("progress attributed to wrong panel")
	}
	if p := query(ids[1]); p == nil || p.Total != 1 || p.Completed != 0 || p.Phase == "" {
		t.Fatal("missing reset progress", p)
	}
	unblock()
	if code := <-done; code != 200 || query(ids[1]) != nil {
		t.Fatal("reset progress not cleared", code)
	}
}

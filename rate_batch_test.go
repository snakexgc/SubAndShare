package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// v1.3.0 persisted rate-only changes as a full sync. An interrupted sync
// can leave native entries disabled, so it must finish the route phase.
func TestRateLegacyFullSyncResumesAfterInterruption(t *testing.T) {
	mock := previewPanels()
	var armed, resumed atomic.Bool
	var disabledAgain atomic.Int32
	var a, b string
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/clients/update") {
			email := r.URL.Query().Get("email")
			if armed.Load() && email == b {
				http.Error(w, "interrupted", 503)
				return
			}
			if resumed.Load() && email == a {
				body, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(bytes.NewReader(body))
				if bytes.Contains(body, []byte(`"enable":false`)) {
					disabledAgain.Add(1)
				}
			}
		}
		mock.ServeHTTP(w, r)
	}))
	applyGraph(t, s, c, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[1], OutboundTag: "direct"}})
	addMember(t, s, c, "legacy-one", true)
	addMember(t, s, c, "legacy-two", true)
	e := &c.Profiles[0].Edges[0]
	a, b = c.Users[0].Panels[e.ID].Record.Email, c.Users[1].Panels[e.ID].Record.Email
	e.NodeName, e.Multiplier = "改名后", 50
	c.LinksPending, c.PendingProfile = true, defaultProfile
	for i := range c.Users {
		c.Users[i].Pending = "链路同步"
		setCounter(t, s, *c, c.Users[i].Panels[e.ID], 5, 10)
	}
	if err := s.save(*c); err != nil {
		t.Fatal(err)
	}
	armed.Store(true)
	s = newServer(s.vault)
	s.retryPending(t.Context())
	partial := recoveryConfig(t, s)
	if !partial.LinkStages[c.Users[0].ID] || !partial.LinksPending {
		t.Fatal("no staging progress", partial.LinksError)
	}
	armed.Store(false)
	resumed.Store(true)
	s = newServer(s.vault)
	s.retryPending(t.Context())
	after := recoveryConfig(t, s)
	if after.hasPending() || len(after.LinkStages) != 0 || disabledAgain.Load() != 0 {
		t.Fatal("failed to resume fully staged user", after.LinksError)
	}
	for _, u := range after.Users {
		view, err := s.portalSnapshot(t.Context(), after, u)
		if err != nil || view.Status != "active" || view.Up != 10 || view.Down != 20 || len(view.Nodes) != 1 || view.Nodes[0].Name != e.NodeName || view.Nodes[0].Multiplier != 50 {
			t.Fatal("legacy sync lost a grant or charge", err)
		}
	}
}

func TestRateWorkerSavesDuringPanelOutage(t *testing.T) {
	mock := previewPanels()
	var offline atomic.Bool
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if offline.Load() && strings.HasPrefix(r.URL.Path, "/a/") {
			http.Error(w, "offline", 503)
			return
		}
		mock.ServeHTTP(w, r)
	}))
	applyGraph(t, s, c, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"}})
	addMember(t, s, c, "worker", true)
	h := s.handler()
	admin := adminCookie(t, h, "login", testAdminPassword)
	e := c.Profiles[0].Edges[0]
	e.Multiplier, e.NodeName = 125, "已保存"
	req := jsonObj{"version": profileVersion(t, h, admin), "profileId": defaultProfile, "edges": []linkEdge{e}}
	offline.Store(true)
	checkAPI(t, h, admin, "linksSave", req, 200)
	s.retryPending(t.Context())
	if pending := recoveryConfig(t, s); !pending.LinksPending || pending.LinksError == "" || pending.Users[0].Panels[e.ID].Checkpoint != nil {
		t.Fatal("offline task lost or used an unverified meter reading")
	}
	offline.Store(false)
	setCounter(t, s, *c, c.Users[0].Panels[e.ID], 12, 3)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.monitor(ctx) }()
	defer func() { cancel(); <-done }()
	wait := func(rate multiplier) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			curr := recoveryConfig(t, s)
			if !curr.hasPending() && curr.Users[0].Panels[e.ID].Multiplier == rate {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("worker failed to pick up the saved rate")
	}
	wait(125)
	updated := recoveryConfig(t, s)
	cp := updated.Users[0].Panels[e.ID].Checkpoint
	if cp == nil || cp.Raw != (counter{12, 3}) || cp.Charged != cp.Raw {
		t.Fatal("incorrect recovery boundary")
	}
	checkAPI(t, h, admin, "linksSave", req, 400)
	e.Multiplier = 50
	checkAPI(t, h, admin, "linksSave", jsonObj{"version": profileVersion(t, h, admin), "profileId": defaultProfile, "edges": []linkEdge{e}}, 200)
	wait(50)
}

func TestBatchNodeNamesAndRates(t *testing.T) {
	mock := previewPanels()
	var recording atomic.Bool
	var requests, updates, unexpected atomic.Int32
	allowed := map[string]bool{}
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if recording.Load() {
			requests.Add(1)
			if strings.HasSuffix(r.URL.Path, "/clients/update") {
				updates.Add(1)
				body, err := io.ReadAll(r.Body)
				r.Body = io.NopCloser(bytes.NewReader(body))
				var patch jsonObj
				if !allowed[r.URL.Query().Get("email")] || err != nil ||
					json.Unmarshal(body, &patch) != nil || len(patch) != 1 || patch["totalGB"] == nil {
					unexpected.Add(1)
				}
			} else if strings.HasSuffix(r.URL.Path, "/xray/update") ||
				r.Method == "POST" && strings.Contains(r.URL.Path, "/clients/") {
				unexpected.Add(1)
			}
		}
		mock.ServeHTTP(w, r)
	}))

	// Thirteen distinct direct and relayed paths across three panels.
	var edges []linkEdge
	for i, entry := range ids {
		for _, exit := range ids {
			for _, target := range []string{"direct", "alternate"} {
				edges = append(edges, linkEdge{MachineID: entry, InboundID: i + 1, ExitID: exit, OutboundTag: target})
			}
		}
	}
	applyGraph(t, s, c, edges[:13])
	addMember(t, s, c, "batch-one", true)
	addMember(t, s, c, "batch-two", true)
	edges = slices.Clone(c.Profiles[0].Edges)
	submitted := slices.Clone(edges)
	for i := range edges {
		e := &edges[i]
		e.NodeName = fmt.Sprintf("节点 %d", i+1)
		if i < 8 {
			e.Multiplier = 50
		}
		// The editor submits the path endpoints, not internal IDs.
		submitted[i] = *e
		submitted[i].ID, submitted[i].TransitID = "", 0
		for _, u := range c.Users {
			setCounter(t, s, *c, u.Panels[e.ID], 2, 4)
			if i < 8 {
				allowed[u.Panels[e.ID].Record.Email] = true
				if e.cross() {
					allowed[u.Panels[e.hop()].Record.Email] = true
				}
			}
		}
	}
	h := s.handler()
	admin := adminCookie(t, h, "login", testAdminPassword)
	req := jsonObj{"version": profileVersion(t, h, admin), "profileId": defaultProfile, "edges": submitted}
	recording.Store(true)
	rec := checkAPI(t, h, admin, "linksSave", req, 200)
	t.Logf("before response: %d panel requests, %d client updates, %d unrelated writes", requests.Load(), updates.Load(), unexpected.Load())
	var reply struct{ Pending bool }
	if json.Unmarshal(rec.Body.Bytes(), &reply) != nil || !reply.Pending || requests.Load() != 0 {
		t.Fatal("save did not acknowledge the batch before per-client synchronization")
	}
	confirmed := checkAPI(t, h, admin, "linksGet", jsonObj{"detailsOnly": true}, 200)
	var details linkInventory
	if json.Unmarshal(confirmed.Body.Bytes(), &details) != nil || !details.RatePending ||
		len(details.Profiles) != 1 || !slices.Equal(details.Profiles[0].Edges, edges) || requests.Load() != 0 {
		t.Fatal("read-only confirmation missed the saved details or required a remote panel")
	}
	pending := recoveryConfig(t, s)
	if !pending.LinksPending || !slices.Equal(pending.Profiles[0].Edges, edges) {
		t.Fatal("batch was not durably saved before acknowledging it")
	}
	s = newServer(s.vault)
	s.retryPending(t.Context())
	recording.Store(false)
	t.Logf("background: %d panel requests, %d client updates, %d unrelated writes", requests.Load(), updates.Load(), unexpected.Load())
	after := recoveryConfig(t, s)
	if after.hasPending() || !slices.Equal(after.Profiles[0].Edges, edges) || len(after.Users) != 2 {
		t.Fatal("batch did not resume after restart", after.LinksError)
	}
	if int(updates.Load()) != len(allowed) || unexpected.Load() != 0 {
		t.Fatal("expected just one native limit update for each affected entry and transit")
	}
	for i, u := range after.Users {
		prior := c.Users[i]
		if prior.ID != u.ID || prior.Key != u.Key || len(prior.Panels) != len(u.Panels) {
			t.Fatal("subscription changed")
		}
		for key, b := range u.Panels {
			old := prior.Panels[key]
			if b.Record != old.Record || b.UUID != old.UUID {
				t.Fatal("entry or transit credentials changed")
			}
		}
		// Four direct and nine relayed entries have 22x combined old usage.
		// Future usage is 8*0.5 + 2*1 + 3*2 = 12x across all entries.
		if usage, err := s.currentUsage(t.Context(), after, u); err != nil || usage != (counter{44, 88}) {
			t.Fatal("historical usage changed", usage, err)
		}
		for _, e := range edges {
			setCounter(t, s, after, u.Panels[e.ID], 6, 12)
		}
		view, err := s.portalSnapshot(t.Context(), after, u)
		if err != nil || view.Up != 92 || view.Down != 184 || len(view.Nodes) != len(edges) {
			t.Fatal("new rates or grant count incorrect", view.Up, view.Down, len(view.Nodes), err)
		}
		for j, node := range view.Nodes {
			if node.Name != edges[j].NodeName || node.Multiplier != edges[j].rate() {
				t.Fatalf("node %d has the wrong name or rate", j)
			}
		}
	}
}

func TestRateBatchRecoversLostUpdateReceipt(t *testing.T) {
	mock := previewPanels()
	var armed atomic.Bool
	var localWrites, relayWrites atomic.Int32
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if armed.Load() && strings.HasSuffix(r.URL.Path, "/clients/update") {
			if strings.HasPrefix(r.URL.Path, "/a/") {
				if localWrites.Add(1) == 1 {
					// Panel A accepted the new limit, but its response was lost.
					mock.ServeHTTP(httptest.NewRecorder(), r)
					http.Error(w, "lost receipt", 502)
					return
				}
			} else {
				relayWrites.Add(1)
			}
		}
		mock.ServeHTTP(w, r)
	}))
	applyGraph(t, s, c, []linkEdge{
		{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"},
		{MachineID: ids[1], InboundID: 2, ExitID: ids[2], OutboundTag: "direct"},
	})
	addMember(t, s, c, "lost-rate", true)
	local, relay := c.Profiles[0].Edges[0], c.Profiles[0].Edges[1]
	u := c.Users[0]
	setCounter(t, s, *c, u.Panels[local.ID], 10, 20)
	setCounter(t, s, *c, u.Panels[relay.ID], 5, 10)
	local.Multiplier, relay.Multiplier = 50, 50
	h := s.handler()
	admin := adminCookie(t, h, "login", testAdminPassword)
	checkAPI(t, h, admin, "linksSave", jsonObj{"version": profileVersion(t, h, admin),
		"profileId": defaultProfile, "edges": []linkEdge{local, relay}}, 200)
	select {
	case <-s.syncRequested:
	default:
		t.Fatal("save did not wake the background worker")
	}
	armed.Store(true)
	s.retryPending(t.Context())
	pending := recoveryConfig(t, s)
	b := pending.Users[0].Panels[local.ID]
	if localWrites.Load() != 1 || len(pending.RateChanges) != 1 || !pending.RateChanges[ruleTag(local, u)] ||
		b.Checkpoint == nil || b.Checkpoint.Raw != (counter{10, 20}) || b.Multiplier != 50 || relayWrites.Load() != 2 {
		t.Fatal("lost receipt discarded the rate boundary or stalled the independent relay", pending.LinksError)
	}
	checkRotationFeed(t, s, u.Key, u.Panels[relay.ID])

	// Bytes accumulated before the restart must use the new rate. Moving
	// the checkpoint to the retry time would incorrectly reprice them.
	setCounter(t, s, pending, b, 14, 30)
	s = newServer(s.vault)
	s.retryPending(t.Context())
	after := recoveryConfig(t, s)
	if after.hasPending() || localWrites.Load() != 1 || relayWrites.Load() != 2 {
		t.Fatal("retry missed the committed update or rewrote the successful relay", after.LinksError)
	}
	view, err := s.portalSnapshot(t.Context(), after, after.Users[0])
	if err != nil || len(view.Nodes) != 2 || view.Up != 22 || view.Down != 45 {
		t.Fatal("lost receipt changed billing or availability", view.Up, view.Down, err)
	}
}

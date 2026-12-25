package main

import (
	"math"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"subandshare/internal/inbound"
)

func TestServerTrafficPerInboundAndMonth(t *testing.T) {
	var usage *serverTraffic
	sample := func(month string, want counter, rows ...inbound.Summary) {
		t.Helper()
		next, ok := usage.sample(month, rows)
		if !ok || next == nil || next.Month != month || next.Used != want {
			t.Fatalf("month %s want %+v, got %+v (accepted %v)", month, want, next, ok)
		}
		usage = next
	}
	const june, july = "2026-06", "2026-07"
	a := inbound.Summary{ID: 1, Up: 100, Down: 500}
	b := inbound.Summary{ID: 2, Up: 200, Down: 300}
	mirror := inbound.Summary{ID: 1, NodeID: 4, Up: 99999}
	sample(june, counter{}, a, b, mirror)
	a.Up, a.Down, a.Remark = 110, 520, "renamed"
	b.Up, b.Down = 2, 3 // native reset without a timestamp
	sample(june, counter{12, 23}, b, a)
	b.Up, b.Down = 1, 10             // a reset with downloads already above their old value
	sample(june, counter{13, 33}, b) // removing A retains its accrued usage
	c := inbound.Summary{ID: 3, Up: 1, Down: 7}
	sample(june, counter{14, 40}, b, c)
	unchanged := usage
	sample(june, counter{14, 40}, c, b)
	if unchanged != usage {
		t.Fatal("identical samples should not rewrite storage")
	}
	for _, invalid := range [][]inbound.Summary{nil, {a, a}, {{ID: 1, Up: -1}}, {{ID: 10, Up: math.MaxInt64}}} {
		if got, ok := usage.sample(june, invalid); ok || got != unchanged {
			t.Fatal("invalid sample discarded the previous totals or counters")
		}
	}
	if usage.summary(july, nil) != nil {
		t.Fatal("offline server showed the previous month's traffic")
	}
	sample(july, counter{}, b, c)
	b.Down++
	sample(july, counter{0, 1}, b, c)
	sample(july, counter{0, 1}, []inbound.Summary{}...)
	sample(july, counter{1, 8}, c)
}

func TestServerTrafficBackgroundPollingAndEdits(t *testing.T) {
	var step atomic.Int64
	s, _ := setupInboundPanels(t, func(name string, next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				t.Errorf("unexpected panel write %s", r.URL.Path)
			}
			if r.URL.Path != "/a/panel/api/inbounds/list" {
				next.ServeHTTP(w, r)
				return
			}
			n := step.Load()
			if name == "b" && n == 2 || name == "c" && n == 0 {
				http.Error(w, "offline", 503)
				return
			}
			multiplier := int64(name[0]-'a') + 1
			respond(w, 200, jsonObj{"success": true, "obj": []jsonObj{
				{"id": 1, "up": 1000 + multiplier*n, "down": 4000 + 10*n, "enable": false, "lastTrafficResetTime": n * 1000},
				{"id": 2, "nodeId": 5, "up": 10000 * n, "down": 20000 * n},
			}})
		})
	})
	ctx := t.Context()
	load := func() config {
		t.Helper()
		c, err := s.load()
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	s.reconcile(ctx) // upgraded vault with no prior baselines or subscribers
	step.Store(1)
	s.reconcile(ctx)
	s = newServer(s.vault)
	step.Store(2)
	s.reconcile(ctx)
	c := load()
	for i, want := range []counter{{2, 20}, {2, 10}, {3, 10}} {
		if got := c.Machines[i].Traffic; got == nil || got.Used != want || len(got.Inbounds) != 1 {
			t.Fatalf("server %d monthly total or baseline wrong: %+v", i, got)
		}
	}
	machines := s.state(ctx, c)["machines"].([]jsonObj)
	stale := machines[1]["monthTraffic"].(jsonObj)
	if stale["stale"] != true || stale["total"] != int64(12) || stale["month"] != monthNow() {
		t.Fatal("failed read did not preserve the last available total", stale)
	}
	for i, m := range c.Machines {
		form := formMachine{ID: m.ID, Name: m.Name + "-renamed", URL: m.Config.URL, Mode: "token", Token: "replacement-token"}
		if _, err := s.saveMachine(ctx, &c, form, false); err != nil {
			t.Fatal(err)
		}
		if !m.Traffic.equal(load().Machines[i].Traffic) {
			t.Fatal("credential change lost the server's monthly total")
		}
	}
	step.Store(3)
	machines = s.state(ctx, c)["machines"].([]jsonObj)
	if got := machines[1]["monthTraffic"].(jsonObj); got["up"] != int64(6) || got["down"] != int64(30) || got["stale"] != false {
		t.Fatal("panel recovery did not include the missed interval", got)
	}
	if load().Machines[1].Traffic.Used != (counter{2, 10}) {
		t.Fatal("read-only state preview wrote to storage")
	}
	s.reconcile(ctx)
	if load().Machines[1].Traffic.Used != (counter{6, 30}) {
		t.Fatal("background collection required the server page or double counted the preview")
	}
}

func TestServerTrafficPollMergesWithConcurrentEdits(t *testing.T) {
	reading, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	s, before := setupInboundPanels(t, func(name string, next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if name == "a" && r.URL.Path == "/a/panel/api/inbounds/list" {
				close(reading)
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	})
	go func() {
		s.pollServerTraffic(t.Context(), before)
		close(done)
	}()
	select {
	case <-reading:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("poll did not start")
	}
	if !s.write.TryLock() {
		close(release)
		t.Fatal("panel I/O held the write lock")
	}
	edit, err := s.load()
	if err == nil {
		edit.PublicURL = "https://changed.example.org"
		edit.Machines[0].Name = "new name"
		edit.Machines[1].Config.Token = "replacement"
		edit.Machines[2].Traffic = &serverTraffic{Month: monthNow(), Used: counter{1, 2}}
		err = s.save(edit)
	}
	s.write.Unlock()
	close(release)
	<-done
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.load()
	if err != nil || c.PublicURL != edit.PublicURL || c.Machines[0].Name != "new name" || c.Machines[0].Traffic == nil ||
		c.Machines[1].Config.Token != "replacement" || c.Machines[1].Traffic != nil ||
		!c.Machines[2].Traffic.equal(edit.Machines[2].Traffic) {
		t.Fatal("sampling overwrote an admin edit or accepted a stale baseline", err)
	}
}

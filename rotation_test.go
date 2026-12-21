package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"subandshare/internal/inbound"
)

func TestRotateGroup(t *testing.T) {
	var offline, unconfirmed atomic.Bool
	var writes atomic.Int32
	s, c := setupInboundPanels(t, func(name string, next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if name == "b" && offline.Load() && strings.HasSuffix(r.URL.Path, "/server/status") {
				http.Error(w, "offline", 503)
				return
			}
			if strings.Contains(r.URL.Path, "/inbounds/update/") {
				writes.Add(1)
				if unconfirmed.Load() {
					http.Error(w, "transport failed", 502)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	})
	ctx := t.Context()
	versions := func() []rotationItem {
		t.Helper()
		var items []rotationItem
		for _, m := range c.Machines {
			p, err := s.client(m)
			if err != nil {
				t.Fatal(err)
			}
			rows, err := inbound.List(ctx, p)
			if err != nil || len(rows) != 1 {
				t.Fatal("cannot read fixture", err)
			}
			items = append(items, rotationItem{m.ID, rows[0].ID, rows[0].Rotation})
		}
		return items
	}
	run := func(action string, items []rotationItem) []rotationResult {
		t.Helper()
		raw, _ := json.Marshal(rotationRequest{Items: items})
		v, err := s.manage(ctx, &c, action, raw)
		if err != nil {
			t.Fatal(err)
		}
		encoded, _ := json.Marshal(v)
		if strings.Contains(string(encoded), "mock-") || strings.Contains(string(encoded), "test-") {
			t.Fatal("key material in report")
		}
		results := v.(rotationReport).Results
		if len(results) != len(items) {
			t.Fatal("incomplete report")
		}
		for i, item := range items {
			if item.MachineID != results[i].MachineID || item.ID != results[i].ID {
				t.Fatal("wrong result order or identity")
			}
		}
		return results
	}
	before := versions()
	offline.Store(true)
	v := run("inboundRotate", before)
	if v[0].Status != "ok" || v[1].Status != "failed" || v[2].Status != "ok" || writes.Load() != 2 {
		t.Fatalf("partial rotation: %+v", v)
	}
	mid := versions()
	if mid[0] == before[0] || mid[1] != before[1] || mid[2] == before[2] || mid[0].Version == mid[2].Version {
		t.Fatal("wrong rows changed or panels reused keys")
	}
	pending := run("inboundRotateCheck", mid)[1]
	if pending.Status != "pending" || pending.Expected != mid[1].Version {
		t.Fatal("offline verification must keep the expected version without offering another write")
	}
	offline.Store(false)
	v = run("inboundRotate", before)
	if v[0].Status != "skipped" || v[1].Status != "ok" || v[2].Status != "skipped" || writes.Load() != 3 {
		t.Fatal("stale replay overwrote new keys")
	}
	after := versions()
	if after[0] != mid[0] || after[1] == before[1] || after[2] != mid[2] {
		t.Fatal("wrong retry scope")
	}
	for _, item := range run("inboundRotateCheck", after) {
		if item.Status != "ok" {
			t.Fatal("recheck failed")
		}
	}
	if writes.Load() != 3 {
		t.Fatal("read-only check wrote to server")
	}
	for _, invalid := range []any{
		nil, jsonObj{}, jsonObj{"ids": []int{1}}, rotationRequest{Items: []rotationItem{after[0], after[0]}},
		rotationRequest{Items: []rotationItem{after[0], {"", 1, after[1].Version}}},
		rotationRequest{Items: []rotationItem{after[0], {"b", 0, after[1].Version}}},
		rotationRequest{Items: []rotationItem{after[0], {"b", 1, strings.Repeat("z", 64)}}},
	} {
		b, _ := json.Marshal(invalid)
		if _, err := s.manage(ctx, &c, "inboundRotate", b); err == nil {
			t.Fatal("accepted invalid rotation")
		}
	}
	if writes.Load() != 3 {
		t.Fatal("validation should precede all writes")
	}
	unconfirmed.Store(true)
	result := run("inboundRotate", after[:1])[0]
	if result.Status != "pending" || result.Expected == "" || writes.Load() != 4 {
		t.Fatal("uncertain writes must await verification")
	}
	check := run("inboundRotateCheck", []rotationItem{{"a", 1, result.Expected}})[0]
	if check.Status != "pending" || writes.Load() != 4 {
		t.Fatal("unknown result incorrectly retried")
	}
	if s.keyEpoch.Load()%2 != 0 {
		t.Fatal("subscription reads still paused")
	}
	s.keyEpoch.Add(1)
	rec := httptest.NewRecorder()
	s.handler().ServeHTTP(rec, httptest.NewRequest("GET", "/login?"+strings.Repeat("e", 48), nil))
	if rec.Code != 503 || rec.Header().Get("Retry-After") == "" {
		t.Fatal("subscriptions must pause while rotating")
	}
}

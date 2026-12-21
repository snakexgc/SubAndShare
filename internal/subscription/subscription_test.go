package subscription

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"subandshare/internal/panel"
)

// Keep the mock's JSON field names independent of our Go response structs.
var record = Record{Email: "sas_user", SubID: "S_123"}

const uuid = "01234567-89ab-4def-8123-456789abcdef"

type mock struct {
	t                      *testing.T
	present, dupe, pending bool
	client                 map[string]any
	externalLinks          []map[string]any
	ids                    []int
	up, down               int64
	trafficDisabled        bool
	writes                 []string
	fail                   string
	links                  []string
	onLinks                func()
}

func fixture(t *testing.T) *mock {
	return &mock{
		t: t, present: true,
		client: map[string]any{"email": record.Email, "subId": record.SubID, "enable": true, "uuid": uuid, "flow": visionFlow,
			"totalGB": 100, "expiryTime": 4102444800999},
		up: 4, down: 7, ids: []int{3, 1},
		links: []string{"vless://id@a.example:443#HK", "vless://id@b.example:443#JP"},
	}
}

func (m *mock) Do(ctx context.Context, method, path string, body, out any) error {
	transfer := func(value, target any) error {
		if target == nil {
			return nil
		}
		data, err := json.Marshal(value)
		if err != nil {
			return err
		}
		return json.Unmarshal(data, target)
	}
	if method == "POST" {
		m.writes = append(m.writes, path)
		if m.fail == path {
			return errors.New("write timeout")
		}
	}
	switch method + " " + path {
	case "GET /clients/get/subId/S_123":
		if !m.present || m.client["subId"] != record.SubID {
			return panel.ErrNotFound
		}
		result := []any{map[string]any{"client": m.client, "inboundIds": m.ids, "externalLinks": m.externalLinks}}
		if m.dupe {
			result = append(result, result[0])
		}
		return transfer(result, out)
	case "GET /clients/get?email=sas_user":
		if !m.present {
			return panel.ErrNotFound
		}
		return nil
	case "GET /clients/traffic/sas_user":
		return transfer(map[string]any{"email": m.client["email"], "subId": m.client["subId"],
			"enable": !m.trafficDisabled && m.client["enable"] == true, "total": m.client["totalGB"], "expiryTime": m.client["expiryTime"],
			"up": m.up, "down": m.down}, out)
	case "GET /clients/subLinks/S_123":
		if m.onLinks != nil {
			m.onLinks()
		}
		return transfer(m.links, out)
	case "POST /clients/add":
		var x struct {
			Client     map[string]any
			InboundIDs []int
		}
		if err := transfer(body, &x); err != nil {
			return err
		}
		m.present = true
		m.client = x.Client
		m.client["uuid"] = m.client["id"]
		delete(m.client, "id")
		m.ids = x.InboundIDs
	case "POST /clients/sas_user/attach", "POST /clients/sas_user/detach":
		var x struct{ InboundIDs []int }
		if err := transfer(body, &x); err != nil {
			return err
		}
		if strings.HasSuffix(path, "/attach") {
			m.ids = append(m.ids, x.InboundIDs...)
		} else {
			m.ids = slices.DeleteFunc(m.ids, func(id int) bool { return slices.Contains(x.InboundIDs, id) })
		}
	case "POST /clients/update?email=sas_user":
		return transfer(body, &m.client)
	case "POST /clients/del?email=sas_user":
		m.present = false
	case "POST /clients/resetTraffic/sas_user":
		m.up, m.down = 0, 0
	default:
		m.t.Fatalf("unexpected %s %s", method, path)
	}
	return transfer(map[string]bool{"nodePending": m.pending}, out)
}

func TestEnsureRetryUpdateDelete(t *testing.T) {
	ctx := t.Context()
	m := fixture(t)
	m.present = false
	m.pending = true
	x := Input{Total: 100 << 30, ExpiryTime: 4102444800999, Enable: true, InboundIDs: []int{1, 3}}
	if err := Ensure(ctx, m, record, x, uuid); !errors.Is(err, ErrPending) {
		t.Fatalf("pending %v", err)
	}
	m.pending = false
	x.Enable = false
	x.Total = 0
	x.ExpiryTime = 0
	x.InboundIDs = []int{5, 3}
	m.fail = "/clients/sas_user/attach"
	if err := Update(ctx, m, record, x); !errors.Is(err, ErrPartial) {
		t.Fatalf("partial %v", err)
	}
	if !slices.Equal(m.ids, []int{3}) || m.client["enable"] != false {
		t.Fatal("old access must have been revoked before granting new access")
	}
	m.fail = ""
	if err := Ensure(ctx, m, record, x, uuid); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(m.ids, []int{3, 5}) || slices.Index(m.writes[1:], "/clients/add") >= 0 {
		t.Fatal("retry duplicated a grant")
	}
	if err := Reset(ctx, m, record); err != nil || m.up != 0 || m.down != 0 {
		t.Fatalf("reset %v", err)
	}
	for range 2 {
		if err := Delete(ctx, m, record); err != nil {
			t.Fatal(err)
		}
	}
	if m.present || m.writes[len(m.writes)-1] != "/clients/del?email=sas_user" {
		t.Fatal("delete failed")
	}
}

func TestNoForeignMutations(t *testing.T) {
	for _, change := range []func(*mock){
		func(m *mock) { m.client["email"] = "other" },
		func(m *mock) { m.client["subId"] = "other" },
		func(m *mock) { m.dupe = true },
	} {
		m := fixture(t)
		change(m)
		ctx := t.Context()
		x := Input{InboundIDs: []int{1}}
		for _, err := range []error{Ensure(ctx, m, record, x, uuid), Update(ctx, m, record, x), Reset(ctx, m, record), Delete(ctx, m, record)} {
			if !errors.Is(err, ErrDenied) {
				t.Fatalf("unexpected result %v", err)
			}
		}
		if len(m.writes) > 0 {
			t.Fatal("foreign record modified")
		}
	}
}

func TestNativeCountersHaveNoSchedule(t *testing.T) {
	ctx := t.Context()
	m := fixture(t)
	m.present, m.pending = false, true
	x := Input{Total: 100, ExpiryTime: 4102444800999, Enable: true, InboundIDs: []int{1, 3}}
	check := func() {
		t.Helper()
		if m.client["trafficReset"] != "never" || m.client["enable"] != x.Enable ||
			m.client["expiryTime"] != float64(x.ExpiryTime) || m.client["flow"] != "xtls-rprx-vision" {
			t.Fatal("incorrect cycle, expiry or flow on native client")
		}
		for _, field := range []string{"trafficResetDay", "reset", "resetDay", "resetWeekday", "resetMax"} {
			if _, ok := m.client[field]; ok {
				t.Fatalf("unexpected native schedule field %s", field)
			}
		}
	}
	if err := Ensure(ctx, m, record, x, uuid); !errors.Is(err, ErrPending) {
		t.Fatal("expected pending create", err)
	}
	check()
	m.pending = false
	delete(m.client, "trafficReset")
	if err := Ensure(ctx, m, record, x, uuid); err != nil {
		t.Fatal(err)
	}
	check()
	if slices.Contains(m.writes[1:], "/clients/add") {
		t.Fatal("retry created a duplicate client")
	}
	for _, enabled := range []bool{false, true} {
		m.client["trafficReset"] = ""
		x.Enable = enabled
		if err := Update(ctx, m, record, x); err != nil {
			t.Fatal(err)
		}
		check()
	}
	v, links, err := PortalLinks(ctx, m, record, x)
	if err != nil || !v.CanShare() || v.Up != 4 || v.Down != 7 || !slices.Equal(links, m.links) {
		t.Fatal("client usage or links unavailable", err)
	}
	if slices.Contains(m.writes, "/clients/resetTraffic/sas_user") {
		t.Fatal("updating a client erased usage")
	}
}

func TestRejectNativeResetSchedules(t *testing.T) {
	ctx := t.Context()
	x := Input{Total: 100, ExpiryTime: 4102444800999, Enable: true, InboundIDs: []int{1, 3}}
	for _, cycle := range []string{"monthly", "weekly", "daily", "other"} {
		t.Run(cycle, func(t *testing.T) {
			m := fixture(t)
			m.client["trafficReset"], m.client["trafficResetDay"] = cycle, 1
			m.onLinks = func() { t.Fatal("fetched links under a conflicting reset schedule") }
			if _, err := Get(ctx, m, record); !errors.Is(err, ErrDenied) {
				t.Fatal("accepted counters from a panel with a local reset schedule")
			}
			if _, links, err := PortalLinks(ctx, m, record, x); !errors.Is(err, ErrDenied) || len(links) != 0 {
				t.Fatal("accepted an externally scheduled grant")
			}
			for _, err := range []error{Ensure(ctx, m, record, x, uuid), Update(ctx, m, record, x), Reset(ctx, m, record), Delete(ctx, m, record)} {
				if !errors.Is(err, ErrDenied) || len(m.writes) != 0 {
					t.Fatal("modified an externally scheduled client")
				}
			}
		})
	}
}

func TestPortalInactiveQuota(t *testing.T) {
	ctx := t.Context()
	for _, reason := range []string{"expired", "exhausted"} {
		t.Run(reason, func(t *testing.T) {
			m := fixture(t)
			x := Input{Total: 100, ExpiryTime: 4102444800999, Enable: true, InboundIDs: []int{1, 3}}
			if reason == "expired" {
				x.ExpiryTime = time.Now().Add(-time.Minute).UnixMilli()
				m.client["expiryTime"] = x.ExpiryTime
			} else {
				m.up = 93
			}
			m.onLinks = func() { t.Fatal("inactive users must not receive node credentials") }
			for _, state := range []struct{ client, traffic bool }{{true, true}, {true, false}, {false, false}} {
				m.client["enable"], m.trafficDisabled = state.client, !state.traffic
				v, links, err := PortalLinks(ctx, m, record, x)
				if err != nil || v.CanShare() || v.Enable != state.traffic || len(links) != 0 ||
					v.Expired() != (reason == "expired") || v.Exhausted() != (reason == "exhausted") ||
					v.Up != m.up || v.Down != m.down {
					t.Fatal("expected verified counters without subscription access", err)
				}
			}
			if len(m.writes) != 0 {
				t.Fatal("reading inactive counters modified client")
			}
		})
	}
}

func TestPortalRejectsUnverifiedGrant(t *testing.T) {
	for name, change := range map[string]func(*mock, *Input){
		"missing owner":          func(m *mock, _ *Input) { m.present = false },
		"manual stop":            func(m *mock, _ *Input) { m.client["enable"] = false },
		"traffic disabled early": func(m *mock, _ *Input) { m.trafficDisabled = true },
		"duplicate owner":        func(m *mock, _ *Input) { m.dupe = true },
		"foreign owner":          func(m *mock, _ *Input) { m.client["email"] = "other" },
		"device limit":           func(m *mock, _ *Input) { m.client["limitHwid"] = 1 },
		"external subscription":  func(m *mock, _ *Input) { m.externalLinks = []map[string]any{{"kind": "subscription", "enable": true}} },
		"external link": func(m *mock, _ *Input) {
			m.externalLinks = []map[string]any{{"kind": "link", "value": "vless://id@external.invalid:443"}}
		},
		"changed membership":    func(m *mock, _ *Input) { m.ids = []int{1, 3, 4} },
		"detached":              func(m *mock, _ *Input) { m.ids = nil },
		"unapproved inbound":    func(_ *mock, x *Input) { x.InboundIDs = []int{1} },
		"missing inbound":       func(_ *mock, x *Input) { x.InboundIDs = []int{1, 3, 4} },
		"duplicate inbound":     func(_ *mock, x *Input) { x.InboundIDs = []int{1, 1} },
		"changed expiry":        func(_ *mock, x *Input) { x.ExpiryTime-- },
		"changed quota":         func(_ *mock, x *Input) { x.Total++ },
		"disabled locally":      func(_ *mock, x *Input) { x.Enable = false },
		"disabled and depleted": func(m *mock, x *Input) { x.Enable = false; m.client["enable"] = false; m.up = 100 },
		"overflow":              func(m *mock, _ *Input) { m.up = math.MaxInt64 },
	} {
		t.Run(name, func(t *testing.T) {
			m := fixture(t)
			x := Input{Total: 100, ExpiryTime: 4102444800999, Enable: true, InboundIDs: []int{1, 3}}
			change(m, &x)
			m.onLinks = func() { t.Fatal("unverified grant fetched links") }
			v, links, err := PortalLinks(t.Context(), m, record, x)
			if err == nil || v.Up != 0 || v.Down != 0 || len(v.InboundIDs) != 0 || len(links) != 0 || len(m.writes) != 0 {
				t.Fatal("unverified grant returned data or mutated client")
			}
		})
	}
}

func TestPortalRechecksGrantDuringFetch(t *testing.T) {
	grant := Input{Total: 100, ExpiryTime: 4102444800999, Enable: true, InboundIDs: []int{1, 3}}
	for name, change := range map[string]func(*mock){
		"changed membership":          func(m *mock) { m.ids = []int{1, 4} },
		"quota still sufficient":      func(m *mock) { m.client["totalGB"] = 200 },
		"cycle changed":               func(m *mock) { m.client["trafficReset"], m.client["trafficResetDay"] = "monthly", 1 },
		"expiry still in future":      func(m *mock) { m.client["expiryTime"] = 4102444800000 },
		"external subscription added": func(m *mock) { m.externalLinks = []map[string]any{{}} },
		"account disabled":            func(m *mock) { m.client["enable"] = false },
		"ownership changed":           func(m *mock) { m.client["email"] = "other" },
		"duplicate owner":             func(m *mock) { m.dupe = true },
		"malformed link":              func(m *mock) { m.links[1] += "\nother://bad" },
		"foreign scheme":              func(m *mock) { m.links = []string{"javascript://bad"} },
		"unsupported protocol":        func(m *mock) { m.links = []string{"ss://id@b.example:443"} },
	} {
		t.Run(name, func(t *testing.T) {
			m := fixture(t)
			called := false
			m.onLinks = func() { called = true; change(m) }
			_, links, err := PortalLinks(t.Context(), m, record, grant)
			if !called || !errors.Is(err, ErrDenied) || len(links) != 0 {
				t.Fatal("expected denial during link generation")
			}
		})
	}

	t.Run("quota exhausted", func(t *testing.T) {
		m := fixture(t)
		m.onLinks = func() { m.down = 96 }
		v, links, err := PortalLinks(t.Context(), m, record, grant)
		if err != nil || !v.Exhausted() || v.Down != 96 || len(links) != 0 {
			t.Fatal("expected fresh counters and no links after quota exhaustion")
		}
	})

	t.Run("same grants and fresh traffic", func(t *testing.T) {
		m := fixture(t)
		m.onLinks = func() { m.ids = []int{1, 3}; m.up, m.down = 8, 19 }
		v, links, err := PortalLinks(t.Context(), m, record, grant)
		if err != nil || !slices.Equal(links, m.links) || v.Up != 8 || v.Down != 19 || !v.matchesGrant(grant) {
			t.Fatal("expected original link order and latest counters")
		}
	})

	t.Run("unlimited", func(t *testing.T) {
		m := fixture(t)
		m.client["totalGB"], m.client["expiryTime"] = 0, 0
		x := Input{Enable: true, InboundIDs: []int{1, 3}}
		v, links, err := PortalLinks(t.Context(), m, record, x)
		if err != nil || !v.CanShare() || !slices.Equal(links, m.links) {
			t.Fatal("unlimited grant rejected")
		}
	})
}

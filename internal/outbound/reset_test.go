package outbound

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

type resetTestPanel struct {
	templatePanel
	defaults     object
	loseReceipts int
	afterWrite   func()
	afterRead    func()
}

func (p *resetTestPanel) Do(ctx context.Context, method, path string, body, out any) error {
	switch method + " " + path {
	case "GET /xray/getDefaultJsonConfig":
		raw, _ := json.Marshal(p.defaults)
		return json.Unmarshal(raw, out)
	case "POST /xray/":
		err := p.templatePanel.Do(ctx, method, path, body, out)
		if p.afterRead != nil {
			p.afterRead()
		}
		return err
	case "POST /xray/update":
		if err := p.templatePanel.Do(ctx, method, path, body, out); err != nil {
			return err
		}
		if p.afterWrite != nil {
			p.afterWrite()
		}
		if p.writes <= p.loseReceipts {
			return errors.New("lost receipt")
		}
		return nil
	default:
		panic("unexpected reset request: " + method + " " + path)
	}
}

func resetFixture() *resetTestPanel {
	api := object{"type": "field", "inboundTag": []any{"api"}, "outboundTag": "api"}
	block := object{"type": "field", "ip": []any{"geoip:private"}, "outboundTag": "blocked"}
	direct := object{"tag": "direct", "protocol": "freedom", "settings": object{
		"finalRules": []any{object{"action": "block", "ip": []any{"geoip:private"}}, object{"action": "allow"}},
	}}
	blocked := object{"tag": "blocked", "protocol": "blackhole"}
	factory := object{
		"api":       object{"tag": "api", "services": []any{"StatsService"}},
		"inbounds":  []any{object{"tag": "api", "listen": "127.0.0.1", "port": 62789, "protocol": "tunnel"}},
		"outbounds": []any{direct, blocked},
		"routing":   object{"rules": []any{api, block}},
		"policy":    object{"system": object{"statsInboundUplink": true}},
		"stats":     object{},
	}
	s := fixtureTemplate()
	s.Template = object{
		"outbounds": []any{direct, blocked, object{"tag": "proxy", "protocol": "socks"}, object{"tag": "sas-link-orphan", "protocol": "vless"}},
		"routing": object{
			"rules": []any{api, block, block,
				object{"type": "field", "outboundTag": "proxy"},
				object{"ruleTag": "sas-link-orphan", "outboundTag": "sas-link-orphan"}},
			"balancers": []any{object{"tag": "pool"}},
		},
		"dns": object{"servers": []any{"private-resolver"}},
		"log": object{"access": "sensitive-path"},
	}
	return &resetTestPanel{templatePanel: templatePanel{s: s}, defaults: factory}
}

func TestInspectResetOnlyFingerprintsTemplate(t *testing.T) {
	p := resetFixture()
	inspect := func() ResetInfo {
		t.Helper()
		info, err := InspectReset(t.Context(), p)
		if err != nil || p.writes != 0 {
			t.Fatal("preview failed or wrote to the panel", err)
		}
		return info
	}
	first := inspect()
	if first.Version == "" || first.DefaultVersion == "" ||
		first.Outbounds != 2 || first.Routes != 3 || first.Balancers != 1 {
		t.Fatal("incorrect preview", first)
	}
	raw, _ := json.Marshal(first)
	if strings.Contains(string(raw), "private-resolver") || strings.Contains(string(raw), "sensitive-path") {
		t.Fatal("preview returned template contents")
	}
	p.s.Inbounds, p.s.Reverse, p.s.Subscriptions, p.s.TestURL = nil, nil, nil, "https://changed.example.org/"
	if inspect() != first {
		t.Fatal("generated panel state invalidated the template version")
	}
	p.s.Template["dns"] = object{"servers": []any{"new.example.org"}}
	if inspect().Version == first.Version {
		t.Fatal("user DNS modification ignored")
	}
	if err := ResetTemplate(t.Context(), p, first); !errors.Is(err, ErrResetChanged) || p.writes != 0 {
		t.Fatal("stale preview allowed reset", err)
	}
}

func TestResetInboundScopeIsPrivateAndOrderIndependent(t *testing.T) {
	p := resetFixture()
	empty, err := InspectReset(t.Context(), p)
	if err != nil || !empty.MatchesInbounds(nil) || !empty.MatchesInbounds([]string{}) {
		t.Fatal("empty and nil inventories should match", err)
	}
	p.s.Inbounds = []string{"private-z", "private-a", "private-a"}
	info, err := InspectReset(t.Context(), p)
	if err != nil || info == empty || info.Version != empty.Version {
		t.Fatal("inbound inventory should have a separate fingerprint", err)
	}
	tags := []string{"private-a", "private-z", "private-a"}
	if !info.MatchesInbounds(tags) || tags[1] != "private-z" || info.MatchesInbounds(tags[:2]) ||
		info.MatchesInbounds([]string{"private-a", "private-z", "private-z"}) {
		t.Fatal("matching changed the input or missed a duplicate")
	}
	raw, _ := json.Marshal(info)
	if strings.Contains(string(raw), "private-") || strings.Contains(string(raw), info.inboundVersion) {
		t.Fatal("preview exposed inbound inventory")
	}
	p.s.Inbounds = tags
	if err := ResetTemplate(t.Context(), p, info); err != nil || p.writes != 1 {
		t.Fatal("reordering inbound tags invalidated the preview", err)
	}
}

func TestResetTemplateRestoresNativeFactoryAndApplies(t *testing.T) {
	p := resetFixture()
	// Ordinary validation rejects these rows. A reset can safely remove them.
	p.s.Template["outbounds"] = append(p.s.list(), "malformed")
	p.s.Template["routing"] = object{"rules": "malformed"}
	p.s.Inbounds = []string{"existing"}
	before, err := InspectReset(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	p.s.TestURL = "https://test.example.org/new?keep=a+b"
	subs := p.s.Subscriptions
	p.loseReceipts, p.failReadback = 1, 1
	p.afterWrite = func() {
		if p.writes == 1 {
			p.s.TestURL = "https://admin.example.org/latest?keep=1&more=2"
		}
	}
	if err := ResetTemplate(t.Context(), p, before); err != nil || p.writes != 2 {
		t.Fatal("lost update receipt was not recovered", err, p.writes)
	}
	after, err := InspectReset(t.Context(), p)
	if err != nil || after.Version != before.DefaultVersion || after.Version != after.DefaultVersion ||
		after.Outbounds != 0 || after.Routes != 0 || after.Balancers != 0 ||
		!reflect.DeepEqual(subs, p.s.Subscriptions) || len(p.s.Inbounds) != 1 || p.s.Inbounds[0] != "existing" {
		t.Fatal("did not preserve factory defaults or panel-managed data", err)
	}
	if err := ResetTemplate(t.Context(), p, after); err != nil || p.writes != 3 {
		t.Fatal("already-default template did not apply other pending panel changes", err)
	}
}

func TestResetTemplateRejectsUnsafeOrUnconfirmedState(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*resetTestPanel)
		writes int
		want   error
	}{
		{"missing defaults", func(p *resetTestPanel) { p.defaults = nil }, 0, nil},
		{"missing API route", func(p *resetTestPanel) { delete(p.defaults, "routing") }, 0, nil},
		{"foreign default outbound", func(p *resetTestPanel) { p.defaults["outbounds"] = p.s.list() }, 0, nil},
		{"inbound added", func(p *resetTestPanel) { p.s.Inbounds = []string{"new"} }, 0, ErrResetChanged},
		{"default changed", func(p *resetTestPanel) { p.defaults["policy"] = object{} }, 0, ErrResetChanged},
		{"inbound added before retry", func(p *resetTestPanel) {
			p.loseReceipts = 1
			p.afterRead = func() {
				if p.writes == 1 {
					p.s.Inbounds = []string{"new"}
				}
			}
		}, 1, ErrResetChanged},
		{"default changed before retry", func(p *resetTestPanel) {
			p.loseReceipts = 1
			p.afterWrite = func() { p.defaults["stats"] = object{"changed": true} }
		}, 1, ErrResetChanged},
		{"ignored write", func(p *resetTestPanel) { p.ignoreUpdate = true }, 1, nil},
		{"lost confirmation twice", func(p *resetTestPanel) { p.loseReceipts = 2 }, 2, ErrApplyUnconfirmed},
		{"readback failed", func(p *resetTestPanel) { p.failReadback = 2 }, 1, nil},
		{"concurrent edit after lost receipt", func(p *resetTestPanel) {
			p.loseReceipts = 1
			p.afterWrite = func() { p.s.Template["dns"] = object{"tag": "changed"} }
		}, 1, ErrResetChanged},
		{"policy mismatch", func(p *resetTestPanel) {
			p.afterWrite = func() { delete(p.s.Template, "policy") }
		}, 1, ErrResetChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := resetFixture()
			info, err := InspectReset(t.Context(), p)
			if err != nil {
				t.Fatal(err)
			}
			tc.mutate(p)
			if tc.writes == 0 && tc.want == nil {
				if _, err := InspectReset(t.Context(), p); err == nil {
					t.Fatal("preview accepted unsafe factory defaults")
				}
			}
			err = ResetTemplate(t.Context(), p, info)
			if err == nil || tc.want != nil && !errors.Is(err, tc.want) || p.writes != tc.writes {
				t.Fatal("unexpected reset result", err, p.writes)
			}
		})
	}
}

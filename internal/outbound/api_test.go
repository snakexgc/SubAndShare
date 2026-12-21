package outbound

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Match 3x-ui's JSON string inside obj and its form-encoded update API.
type templatePanel struct {
	s                                     *snapshot
	reads, writes                         int
	ignoreUpdate, failReadback, failApply bool
	reset                                 string
	probes                                []url.Values
	emptyProbeResult                      bool
}

func (p *templatePanel) Do(_ context.Context, method, path string, body, out any) error {
	switch method + " " + path {
	case "POST /xray/":
		p.reads++
		if p.failReadback && p.writes > 0 {
			return errors.New("disconnected")
		}
		raw, err := json.Marshal(p.s)
		*out.(*string) = string(raw)
		return err
	case "GET /xray/getOutboundsTraffic":
		*out.(*[]traffic) = []traffic{{Tag: "provider", Up: 10, Down: 32}, {Tag: "unknown", Down: 1}}
		return nil
	case "POST /xray/resetOutboundsTraffic":
		p.reset = body.(url.Values).Get("tag")
		return nil
	case "POST /xray/testOutbounds":
		form := body.(url.Values)
		p.probes = append(p.probes, form)
		var batch []object
		if err := json.Unmarshal([]byte(form.Get("outbounds")), &batch); err != nil {
			return err
		}
		if !p.emptyProbeResult {
			*out.(*[]probe) = make([]probe, len(batch))
		}
		return nil
	case "POST /xray/update":
		p.writes++
		form := body.(url.Values)
		if len(form) != 2 || form.Get("outboundTestUrl") != p.s.TestURL {
			return errors.New("test URL lost")
		}
		if !p.ignoreUpdate {
			var next object
			d := json.NewDecoder(strings.NewReader(form.Get("xraySetting")))
			d.UseNumber()
			if err := d.Decode(&next); err != nil {
				return err
			}
			p.s.Template = next
		}
		if p.failApply {
			return errors.New("could not apply")
		}
		return nil
	default:
		return errors.New("unexpected API route")
	}
}

func TestOnlyEditableTemplateEntriesAreExported(t *testing.T) {
	p := &templatePanel{s: fixtureTemplate()}
	p.s.Subscriptions[0] = object{"tag": "provider", "protocol": "socks", "settings": object{
		"servers": []any{object{"address": "::1", "port": 1080, "users": []any{object{"pass": "secret-password"}}}},
	}}
	p.s.Template["other"] = "secret-template"
	q := request{MachineID: "east"}
	result, err := q.Run(t.Context(), p, "outboundList")
	if err != nil {
		t.Fatal(err)
	}
	view := result.(inventory)
	raw, _ := json.Marshal(view)
	if len(view.Rows) != 4 || strings.Contains(string(raw), "secret-") || strings.Contains(string(raw), "_bl_pool") {
		t.Fatal("list leaked configuration or returned unexpected entries")
	}
	row := view.Rows[3]
	if row.Tag != "provider" || !row.Subscribed || !row.Testable || row.Up != 10 || row.Down != 32 || !slices.Equal(row.Addresses, []string{"[::1]:1080"}) {
		t.Fatal("subscription origin, endpoint or traffic missing")
	}
	q.Version = view.Version
	exported, err := q.Run(t.Context(), p, "outboundExport")
	if err != nil || !reflect.DeepEqual(exported, p.s.visible()) {
		t.Fatal("export included generated entries or lost manual ones")
	}
	q.Subscribed, q.Tag = true, "provider"
	entry, err := q.Run(t.Context(), p, "outboundGet")
	if err != nil || tag(obj(entry)) != "provider" {
		t.Fatal("could not read subscribed entry")
	}
	q.Value = directEntry("new")
	q.Values = []object{q.Value}
	q.Direction = "up"
	for _, action := range []string{"outboundDelete", "outboundSave", "outboundMove", "outboundImport"} {
		if _, err := q.Run(t.Context(), p, action); err == nil {
			t.Errorf("accepted subscription write through %s", action)
		}
	}
	q.Subscribed = false
	if _, err := q.Run(t.Context(), p, "outboundDelete"); err == nil || p.writes != 0 {
		t.Fatal("bypassed subscription write protection")
	}
}

func TestOutboundAddresses(t *testing.T) {
	servers := []any{object{"address": "server.example", "port": 443}}
	for _, tc := range []struct {
		protocol string
		settings object
		want     []string
	}{
		{"vless", object{"address": "node.example", "port": 443, "vnext": servers}, []string{"node.example:443"}},
		{"vless", object{"vnext": servers}, nil},
		{"vmess", object{"vnext": servers}, []string{"server.example:443"}},
		{"trojan", object{"servers": servers}, []string{"server.example:443"}},
		{"dns", object{"rewriteAddress": "1.1.1.1", "rewritePort": 53}, []string{"1.1.1.1:53"}},
		{"dns", object{"address": "1.1.1.1", "port": 53}, nil},
	} {
		got := addresses(object{"protocol": tc.protocol, "settings": tc.settings})
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s endpoint projection = %v, want %v", tc.protocol, got, tc.want)
		}
	}
}

func TestStaleRequestsNeverWrite(t *testing.T) {
	p := &templatePanel{s: fixtureTemplate()}
	q := request{MachineID: "east", Version: p.s.version("west"), Tag: "beta"}
	if _, err := q.Run(t.Context(), p, "outboundDelete"); err == nil {
		t.Fatal("accepted a different server's version")
	}
	q.Version = p.s.version("east")
	p.s.Template["dns"] = object{"servers": []any{"localhost"}}
	if _, err := q.Run(t.Context(), p, "outboundDelete"); err == nil {
		t.Fatal("overwrote a concurrent DNS change")
	}
	q.Version = p.s.version("east")
	p.s.Subscriptions = append(p.s.Subscriptions, directEntry("another"))
	if _, err := q.Run(t.Context(), p, "outboundDelete"); err == nil {
		t.Fatal("missed a subscription update")
	}
	q.Version = p.s.version("east")
	q.Values = []object{directEntry("new"), directEntry("alpha")}
	if _, err := q.Run(t.Context(), p, "outboundImport"); err == nil || p.writes != 0 {
		t.Fatal("partially wrote a rejected batch")
	}
}

func TestSaveReadback(t *testing.T) {
	for _, tc := range []struct {
		name                                  string
		ignoreUpdate, failReadback, failApply bool
		want                                  string
	}{
		{"saved", false, false, false, ""},
		{"not saved", true, false, false, "不一致"},
		{"rejected", true, false, true, "未按预期"},
		{"readback unavailable", false, true, false, "无法核对"},
		{"saved but not applied", false, false, true, "模板已写入"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &templatePanel{s: fixtureTemplate(), ignoreUpdate: tc.ignoreUpdate, failReadback: tc.failReadback, failApply: tc.failApply}
			p.s.Template["large"] = json.Number("9007199254740993")
			q, err := Decode([]byte(`{"machineId":"east","value":{"tag":"new","protocol":"freedom","settings":{"limit":9007199254740995}}}`))
			if err != nil {
				t.Fatal(err)
			}
			q.Version = p.s.version(q.MachineID)
			_, err = q.Run(t.Context(), p, "outboundSave")
			if (tc.want == "" && err != nil) || (tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want))) {
				t.Fatalf("unexpected save status: %v", err)
			}
			if p.reads != 2 || p.writes != 1 {
				t.Fatal("an update must be followed by a read, never a blind retry")
			}
			if !tc.ignoreUpdate {
				want := fixtureTemplate()
				want.Template["large"] = json.Number("9007199254740993")
				want.Template["outbounds"] = append(want.list(), object{"tag": "new", "protocol": "freedom", "settings": object{"limit": json.Number("9007199254740995")}})
				if !reflect.DeepEqual(want, p.s) {
					t.Fatal("template fields, generated entries or large numbers changed")
				}
			}
		})
	}
}

func TestResetRequiresExplicitScope(t *testing.T) {
	p := &templatePanel{s: fixtureTemplate()}
	q := request{MachineID: "east", Version: p.s.version("east")}
	for _, tag := range []string{"-alltags-", "_bl_pool", "missing", ""} {
		q.Tag = tag
		if _, err := q.Run(t.Context(), p, "outboundReset"); err == nil {
			t.Errorf("invalid reset accepted for %q", tag)
		}
	}
	q.Tag = "beta"
	if _, err := q.Run(t.Context(), p, "outboundReset"); err != nil || p.reset != "beta" {
		t.Fatal("did not reset the selected tag")
	}
	q.All = true
	if _, err := q.Run(t.Context(), p, "outboundReset"); err == nil || p.reset != "beta" {
		t.Fatal("ambiguous reset scope")
	}
	q.Tag = ""
	if _, err := q.Run(t.Context(), p, "outboundReset"); err != nil || p.reset != "-alltags-" {
		t.Fatal("explicit reset-all failed")
	}
}

func TestProbeUsesSavedTargetsOnly(t *testing.T) {
	p := &templatePanel{s: fixtureTemplate()}
	for i := 0; i < 21; i++ {
		p.s.Subscriptions = append(p.s.Subscriptions, object{"tag": "sub-" + strconv.Itoa(i), "protocol": "socks"})
	}
	q := request{MachineID: "east", Version: p.s.version("east"), All: true, Mode: "tcp", Value: object{"tag": "injected", "protocol": "socks"}}
	result, err := q.Run(t.Context(), p, "outboundTest")
	if err != nil {
		t.Fatal(err)
	}
	got := result.([]probe)
	if len(got) != 21 || got[0].Tag != "sub-0" || got[20].Tag != "sub-20" || len(p.probes) != 2 {
		t.Fatal("lost probe metadata across batch boundary")
	}
	for i, form := range p.probes {
		var selected, all []object
		if json.Unmarshal([]byte(form.Get("outbounds")), &selected) != nil || json.Unmarshal([]byte(form.Get("allOutbounds")), &all) != nil ||
			form.Get("mode") != "tcp" || len(all) != 26 || len(selected) != []int{20, 1}[i] || strings.Contains(form.Encode(), "injected") {
			t.Fatal("unexpected test targets or missing outbound dependencies")
		}
	}
	for _, q := range []request{{Mode: "tcp", Tag: "alpha"}, {Mode: "unknown", All: true}, {Mode: "http", Tag: "sub-0", All: true}} {
		if _, err := p.s.test(t.Context(), p, q); err == nil || len(p.probes) != 2 {
			t.Fatal("invalid probe was sent")
		}
	}
	p.emptyProbeResult = true
	if _, err := p.s.test(t.Context(), p, request{Mode: "real", Tag: "sub-0", Subscribed: true}); err == nil || len(p.probes) != 3 {
		t.Fatal("missing single test result went unnoticed")
	}
}

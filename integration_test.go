//go:build integration

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"subandshare/internal/inbound"
	"subandshare/internal/panel"
	"subandshare/internal/subscription"
)

// Never log a decoded inbound, subscription URL, or error containing either.
func labManage(t *testing.T, s *server, c *config, action string, body, out any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("cannot encode %s parameters", action)
	}
	value, err := s.manage(t.Context(), c, action, raw)
	if err != nil {
		t.Fatalf("%s failed", action)
	}
	if out != nil {
		data, err := json.Marshal(value)
		if err != nil || json.Unmarshal(data, out) != nil {
			t.Fatalf("cannot decode %s response", action)
		}
	}
}

type labInbound struct {
	inbound.Summary
	TrafficReset string
	Settings     struct {
		Encryption, Decryption string
		Testseed               []int
		Clients                []struct{ ID, Email, SubID, Flow string }
	}
	Sniffing struct {
		Enabled, RouteOnly bool
		DestOverride       []string
	}
	StreamSettings struct {
		Network, Security string
		RealitySettings   struct {
			Target, PrivateKey, MLDSA65Seed            string
			ServerNames, ShortIDs                      []string
			LimitFallbackDownload, LimitFallbackUpload jsonObj
			Settings                                   struct{ PublicKey, MLDSA65Verify, Fingerprint, SpiderX string }
		}
	}
}

func checkLabRealityDefaults(t *testing.T, got labInbound) {
	t.Helper()
	s := got.Sniffing
	if !s.Enabled || !s.RouteOnly || !slices.Equal(s.DestOverride, []string{"http", "tls", "quic"}) {
		t.Fatal("expected route-only sniffing for exactly HTTP, TLS and QUIC")
	}
	// Decode as maps to distinguish explicit numeric zero from a missing
	// field, a null, or the string "0".
	r := got.StreamSettings.RealitySettings
	for direction, limits := range map[string]jsonObj{"download": r.LimitFallbackDownload, "upload": r.LimitFallbackUpload} {
		for _, key := range []string{"afterBytes", "burstBytesPerSec", "bytesPerSec"} {
			if limits[key] != float64(0) {
				t.Fatalf("expected explicit numeric zero for REALITY fallback %s %s", direction, key)
			}
		}
	}
}

func labAdvanced(t *testing.T, s *server, c config, machineID string, row labInbound, draft *inbound.Input) inbound.ConfigView {
	t.Helper()
	var result inbound.ConfigView
	labManage(t, s, &c, "inboundAdvanced", jsonObj{
		"machineId": machineID, "id": row.ID, "port": row.Port, "listen": row.Listen,
		"tag": row.Tag, "protocol": row.Protocol, "draft": draft,
	}, &result)
	return result
}

func readLabInbound(t *testing.T, p inbound.API, id int, want inbound.Input) labInbound {
	t.Helper()
	var got labInbound
	if err := p.Do(t.Context(), "GET", "/inbounds/get/"+strconv.Itoa(id), nil, &got); err != nil || got.ID != id {
		t.Fatalf("cannot read native inbound %d", id)
	}
	if got.NodeID != 0 || !got.Enable || got.Port != want.Port || got.ShareAddrStrategy != "custom" || got.ShareAddr != want.ShareAddr ||
		strings.TrimSpace(got.Remark) == "" || (want.Remark != "" && got.Remark != want.Remark) {
		t.Fatalf("incorrect address, port or remark on inbound %d", id)
	}
	if got.Total != 0 || got.ExpiryTime != 0 || got.TrafficReset != "never" {
		t.Fatalf("inbound %d should have unlimited traffic and lifetime", id)
	}
	checkLabRealityDefaults(t, got)
	stream := got.StreamSettings
	r := stream.RealitySettings
	if got.Protocol != "vless" || stream.Network != "tcp" || stream.Security != "reality" ||
		r.Target != want.Target || !slices.Equal(r.ServerNames, []string{want.SNI}) || r.Settings.Fingerprint != "chrome" {
		t.Fatalf("incorrect VLESS RAW REALITY transport on inbound %d", id)
	}
	const prefix = "mlkem768x25519plus.random."
	if !strings.HasPrefix(got.Settings.Encryption, prefix) || !strings.HasPrefix(got.Settings.Decryption, prefix) ||
		got.Settings.Encryption == got.Settings.Decryption || !slices.Equal(got.Settings.Testseed, []int{900, 500, 900, 256}) {
		t.Fatalf("incorrect ML-KEM mode or testseed on inbound %d", id)
	}
	if r.PrivateKey == "" || r.Settings.PublicKey == "" || r.MLDSA65Seed == "" || r.Settings.MLDSA65Verify == "" {
		t.Fatalf("missing X25519 or ML-DSA-65 keys on inbound %d", id)
	}
	if len(r.ShortIDs) != 8 || !regexp.MustCompile("^/[a-zA-Z0-9]{15}$").MatchString(r.Settings.SpiderX) {
		t.Fatalf("incorrect short ID count or spiderX format on inbound %d", id)
	}
	var seen [9]bool
	for _, sid := range r.ShortIDs {
		b, err := hex.DecodeString(sid)
		if err != nil || len(b) == 0 || len(b) > 8 || seen[len(b)] {
			t.Fatalf("expected one short ID of each length from 1 to 8 bytes on inbound %d", id)
		}
		seen[len(b)] = true
	}
	return got
}

func checkLabAdvanced(t *testing.T, s *server, c config, machineID string, row labInbound) {
	t.Helper()
	full := labAdvanced(t, s, c, machineID, row, nil)
	var actual labInbound
	if full.Source != "panel" || json.Unmarshal([]byte(full.JSON), &actual) != nil ||
		actual.Listen != row.Listen || actual.Tag != row.Tag || actual.Port != row.Port || actual.Protocol != row.Protocol ||
		actual.StreamSettings.RealitySettings.PrivateKey != row.StreamSettings.RealitySettings.PrivateKey ||
		actual.Settings.Encryption != row.Settings.Encryption || actual.Settings.Decryption != row.Settings.Decryption ||
		!slices.Equal(actual.Settings.Testseed, row.Settings.Testseed) || strings.Contains(full.JSON+full.Settings, `"clients"`) ||
		!strings.Contains(full.Settings, row.Settings.Encryption) || !strings.Contains(full.StreamSettings, row.StreamSettings.RealitySettings.PrivateKey) {
		t.Fatalf("wrong saved advanced inbound for record %d", row.ID)
	}
	checkLabRealityDefaults(t, actual)
	var sections labInbound
	if json.Unmarshal([]byte(full.Sniffing), &sections) != nil || json.Unmarshal([]byte(full.StreamSettings), &sections) != nil {
		t.Fatalf("invalid advanced Sniffing or Stream section for record %d", row.ID)
	}
	checkLabRealityDefaults(t, sections)
}

func checkIndependentLabKeys(t *testing.T, a, b labInbound) {
	t.Helper()
	ar, br := a.StreamSettings.RealitySettings, b.StreamSettings.RealitySettings
	if ar.PrivateKey == br.PrivateKey || ar.Settings.PublicKey == br.Settings.PublicKey ||
		ar.MLDSA65Seed == br.MLDSA65Seed || ar.Settings.MLDSA65Verify == br.Settings.MLDSA65Verify ||
		a.Settings.Decryption == b.Settings.Decryption || a.Settings.Encryption == b.Settings.Encryption ||
		ar.Settings.SpiderX == br.Settings.SpiderX {
		t.Fatal("expected independently generated VLESS and REALITY keys and spiderX")
	}
	// A one-byte ID can legitimately repeat. Check the longer IDs individually
	// so shuffling the old set cannot masquerade as regeneration.
	for _, sid := range ar.ShortIDs {
		if len(sid) >= 8 && slices.Contains(br.ShortIDs, sid) {
			t.Fatal("reused REALITY short IDs")
		}
	}
}

// A panel owns its local numeric ID, connection, sharing parameters and user
// records. The fixtures deliberately reuse the inbound ID and port.
type labPanel struct {
	machine machine
	api     *panel.Client
	input   inbound.Input
	row     labInbound
}

func (p *labPanel) ref() inboundRef {
	return inboundRef{MachineID: p.machine.ID, ID: p.row.ID}
}

func (p *labPanel) reload(t *testing.T) {
	t.Helper()
	rows, err := inbound.List(t.Context(), p.api)
	if err != nil || len(rows) != 1 || rows[0].NodeID != 0 || rows[0].ID <= 0 || (p.row.ID != 0 && rows[0].ID != p.row.ID) {
		t.Fatal("expected exactly one stable, local inbound on the panel")
	}
	p.row = readLabInbound(t, p.api, rows[0].ID, p.input)
}

func (p *labPanel) direct(u subscriber) panelBinding {
	for _, b := range u.Panels {
		if !b.Transit && !b.Double && b.MachineID == p.machine.ID {
			return b
		}
	}
	return panelBinding{}
}

func (p *labPanel) setUsage(t *testing.T, u subscriber, up, down int64) {
	t.Helper()
	rec := p.direct(u).Record
	if rec.Email == "" || p.api.Do(t.Context(), "POST", "/clients/updateTraffic/"+rec.Email, jsonObj{"upload": up, "download": down}, nil) != nil {
		t.Fatal("cannot set disposable client usage")
	}
}

// A 3x-ui link can have a different short ID each time it is fetched.
// Validate it against its native client, server parameters and public host.
func checkLabLinks(t *testing.T, user subscriber, links []string, panels []*labPanel) {
	t.Helper()
	want := make(map[string]*labPanel)
	for _, p := range panels {
		want[p.input.ShareAddr] = p
	}
	for _, line := range links {
		u, err := url.Parse(line)
		if err != nil || u.Scheme != "vless" || u.User.Username() == "" || u.Port() != "28441" || len(line) <= 4096 {
			t.Fatal("invalid or truncated VLESS link")
		}
		p := want[u.Hostname()]
		if p == nil {
			t.Fatal("duplicate or unexpected subscription address")
		}
		delete(want, u.Hostname())
		rec := p.direct(user).Record
		matched := false
		for _, client := range p.row.Settings.Clients {
			if client.Email == rec.Email && client.SubID == rec.SubID && client.ID == u.User.Username() && client.Flow == "xtls-rprx-vision" {
				matched = true
				break
			}
		}
		if !matched {
			t.Fatal("unexpected client identity in subscription")
		}
		r := p.row.StreamSettings.RealitySettings
		sum := sha256.Sum256([]byte(r.Settings.SpiderX + "|" + rec.SubID))
		q := u.Query()
		if q.Get("type") != "tcp" || q.Get("security") != "reality" || q.Get("fp") != "chrome" || q.Get("flow") != "xtls-rprx-vision" ||
			q.Get("sni") != r.ServerNames[0] || !slices.Contains(r.ShortIDs, q.Get("sid")) ||
			q.Get("pbk") != r.Settings.PublicKey || q.Get("pqv") != r.Settings.MLDSA65Verify ||
			q.Get("spx") != "/"+hex.EncodeToString(sum[:])[:15] || q.Get("encryption") != p.row.Settings.Encryption {
			t.Fatal("incorrect VLESS link parameters")
		}
	}
	if len(want) != 0 {
		t.Fatal("missing subscription address")
	}
}

type labAccount struct {
	name                    string
	panels                  []*labPanel
	total, up, down, expiry int64
	monthly                 bool
	key                     string
}

func (a *labAccount) save(t *testing.T, s *server, c *config) {
	t.Helper()
	registerTestMember(t, s, c, a.name, userPolicy{Total: a.total, Monthly: a.monthly, ExpiryTime: a.expiry}, 200)
	u := a.user(t, *c)
	a.key = u.Key
	if a.key == "" || u.Pending != "" || len(u.Panels) != len(c.edgesFor(u)) {
		t.Fatal("incorrect saved subscription or node count")
	}
}

func (a labAccount) user(t *testing.T, c config) subscriber {
	t.Helper()
	for _, u := range c.Users {
		if u.Account.Username == a.name {
			return u
		}
	}
	t.Fatal("missing disposable subscriber")
	return subscriber{}
}

func (a labAccount) verify(t *testing.T, s *server, c config) {
	t.Helper()
	u := a.user(t, c)
	if u.Key != a.key {
		t.Fatal("an operation changed the subscription URL")
	}
	rec := httptest.NewRecorder()
	s.handler().ServeHTTP(rec, httptest.NewRequest("GET", "/login?"+a.key, nil))
	entries, _ := subscriptionEntries(t, rec)
	want := fmt.Sprintf("upload=%d; download=%d; total=%d; expire=%d", a.up, a.down, a.total, a.expiry/1000)
	if rec.Header().Get("Subscription-Userinfo") != want {
		t.Fatalf("incorrect aggregate usage, quota or expiry for %s", a.name)
	}
	checkLabLinks(t, u, entries, a.panels)
	info, err := s.portalSnapshot(t.Context(), c, u)
	if err != nil || info.Status != "active" || info.Monthly != a.monthly || info.Remaining != a.total-a.up-a.down ||
		info.Up != a.up || info.Down != a.down || info.Link != "/login?"+a.key || len(info.Nodes) != len(a.panels) || info.ExpiryTime != a.expiry {
		t.Fatalf("incorrect portal grant, usage or subscription for %s", a.name)
	}
	var links []string
	for _, node := range info.Nodes {
		link, err := url.Parse(node.Link)
		if err != nil || !node.Enable || !slices.ContainsFunc(a.panels, func(p *labPanel) bool {
			return p.input.ShareAddr == link.Hostname() && strings.Contains(node.Name, p.row.Remark) && strings.Contains(node.Name, "direct") && node.Port == p.row.Port && node.MachineName == p.machine.Name
		}) {
			t.Fatal("portal link assigned to the wrong server or inbound")
		}
		links = append(links, node.Link)
	}
	checkLabLinks(t, u, links, a.panels)
}

func checkLabInventory(t *testing.T, s *server, c config, panels []*labPanel, accounts ...*labAccount) []jsonObj {
	t.Helper()
	var view struct {
		Machines []struct {
			ID         string
			LocalCount int
			Online     bool
		}
		Inbounds []localInbound
		Users    []struct {
			ID              string
			Grants          []inboundRef
			Up, Down, Total int64
			Monthly         bool
			Pending, Error  string
		}
	}
	data, err := json.Marshal(s.state(t.Context(), c))
	if err != nil || json.Unmarshal(data, &view) != nil || len(view.Machines) != len(panels) || len(view.Inbounds) != len(panels) || len(view.Users) != len(accounts) {
		t.Fatal("incorrect independent panel inventory")
	}
	var items []jsonObj
	for _, p := range panels {
		ready := false
		for _, m := range view.Machines {
			if m.ID == p.machine.ID && m.Online && m.LocalCount == 1 {
				ready = true
			}
		}
		i := slices.IndexFunc(view.Inbounds, func(r localInbound) bool { return r.MachineID == p.machine.ID && r.ID == p.row.ID })
		if !ready || i < 0 {
			t.Fatal("missing machine or local inbound")
		}
		r := view.Inbounds[i]
		if r.NodeID != 0 || r.Port != p.row.Port || r.ShareAddr != p.input.ShareAddr || r.Rotation == "" || r.Clients != len(p.row.Settings.Clients) {
			t.Fatal("wrong local inbound details or client count")
		}
		items = append(items, jsonObj{"machineId": p.machine.ID, "id": p.row.ID, "version": r.Rotation})
	}
	for _, a := range accounts {
		u := a.user(t, c)
		found := false
		for _, r := range view.Users {
			if r.ID == u.ID && r.Up == a.up && r.Down == a.down && r.Total == a.total && r.Monthly == a.monthly &&
				r.Pending == "" && r.Error == "" && len(r.Grants) == len(a.panels) {
				found = true
			}
		}
		if !found {
			t.Fatalf("wrong combined usage or grants in the admin view for %s", a.name)
		}
	}
	return items
}

func checkLabQuota(t *testing.T, s *server, c *config, a *labAccount) {
	t.Helper()
	ctx := t.Context()
	u := a.user(t, *c)
	// Each panel remains below the per-user cap. Only their sum exceeds it.
	for _, p := range a.panels {
		p.setUsage(t, u, 55<<30, 0)
	}
	s.reconcile(ctx)
	fresh, err := s.load()
	if err != nil {
		t.Fatal("cannot read saved usage")
	}
	*c = fresh
	u = a.user(t, *c)
	if !u.Capped || u.Pending != "" || u.LastError != "" {
		t.Fatal("did not enforce shared quota")
	}
	for _, p := range a.panels {
		v, err := subscription.Get(ctx, p.api, p.direct(u).Record)
		if err != nil || v.Enable || v.Exhausted() {
			t.Fatal("combined quota must stop both local clients without a panel reset schedule")
		}
	}
	rec := httptest.NewRecorder()
	s.handler().ServeHTTP(rec, httptest.NewRequest("GET", "/login?"+a.key, nil))
	if rec.Code == 200 {
		t.Fatal("over-quota subscription still available")
	}
	info, err := s.portalSnapshot(ctx, *c, u)
	if err != nil || info.Status != "exhausted" || info.Remaining != 0 || info.Link != "" || slices.ContainsFunc(info.Nodes, func(n portalNode) bool { return n.Link != "" }) {
		t.Fatal("over-quota user still has active credentials")
	}
	labManage(t, s, c, "userReset", jsonObj{"id": u.ID}, nil)
	a.up, a.down = 0, 0
	a.verify(t, s, *c)
	t.Log("verified cross-panel cap, native disable, aggregate reset and restoration")

	// Simulate a new billing month in the disposable local vault. Neither
	// remote panel is allowed to reset its own side of the shared balance.
	for _, p := range a.panels {
		p.setUsage(t, u, 123, 456)
	}
	for i := range c.Users {
		if c.Users[i].ID == u.ID {
			c.Users[i].Month = "2000-01"
		}
	}
	if err := s.save(*c); err != nil {
		t.Fatal("cannot prepare the monthly rollover fixture")
	}
	s.reconcile(ctx)
	fresh, err = s.load()
	if err != nil || a.user(t, fresh).Month != monthNow() {
		t.Fatal("monthly rollover was not applied")
	}
	*c = fresh
	a.verify(t, s, *c)
	t.Log("verified central monthly rollover with unchanged expiry and URL")
}

func checkLabEdit(t *testing.T, s *server, c *config, p *labPanel) {
	t.Helper()
	before := p.row
	var fields json.RawMessage
	labManage(t, s, c, "inboundGet", p.ref(), &fields)
	var edit inbound.Input
	if json.Unmarshal(fields, &edit) != nil || edit.Remark != before.Remark || edit.Port != p.input.Port ||
		edit.ShareAddr != p.input.ShareAddr || edit.Target != p.input.Target || edit.SNI != p.input.SNI {
		t.Fatal("incorrect simplified inbound form")
	}
	r := before.StreamSettings.RealitySettings
	for _, secret := range []string{r.PrivateKey, r.MLDSA65Seed, before.Settings.Decryption, before.Settings.Clients[0].SubID, before.Settings.Clients[0].ID} {
		if secret == "" || strings.Contains(string(fields), secret) {
			t.Fatal("missing credential or sensitive data returned in simplified form")
		}
	}
	p.input.Remark, p.input.SNI, p.input.Target = "lab-edited", "www.example.org", "www.example.org:443"
	preview := labAdvanced(t, s, *c, p.machine.ID, before, &p.input)
	var draft labInbound
	if json.Unmarshal([]byte(preview.JSON), &draft) != nil || draft.StreamSettings.RealitySettings.Target != p.input.Target ||
		!slices.Equal(draft.StreamSettings.RealitySettings.ServerNames, []string{p.input.SNI}) {
		t.Fatal("incorrect preview of updated target and SNI")
	}
	checkLabRealityDefaults(t, draft)
	var saved labInbound
	current := labAdvanced(t, s, *c, p.machine.ID, before, nil)
	if json.Unmarshal([]byte(current.JSON), &saved) != nil || saved.StreamSettings.RealitySettings.Target != r.Target {
		t.Fatal("preview changed saved configuration")
	}
	labManage(t, s, c, "inboundUpdate", jsonObj{"machineId": p.machine.ID, "id": before.ID, "input": p.input}, nil)
	p.reload(t)
	checkLabAdvanced(t, s, *c, p.machine.ID, p.row)
	r.Target, r.ServerNames = p.input.Target, []string{p.input.SNI}
	if !reflect.DeepEqual(r, p.row.StreamSettings.RealitySettings) || !reflect.DeepEqual(before.Settings, p.row.Settings) {
		t.Fatal("editing changed REALITY credentials, VLESS settings or attached clients")
	}
}

func checkLabRotation(t *testing.T, s *server, c *config, panels []*labPanel, items []jsonObj) {
	t.Helper()
	previous, err := s.load()
	if err != nil {
		t.Fatal(err)
	}
	var report rotationReport
	labManage(t, s, c, "inboundRotate", jsonObj{"items": items}, &report)
	if len(report.Results) != len(panels) {
		t.Fatal("incomplete batch rotation result")
	}
	*c, err = s.load()
	if err != nil || c.LinksPending || report.UsersPending {
		t.Fatal("global rotation still pending")
	}
	for i, user := range c.Users {
		prev := previous.Users[i]
		if user.Key != prev.Key || len(user.Panels) != len(prev.Panels) {
			t.Fatal("rotation changed URL or node count")
		}
		for k, b := range user.Panels {
			old := prev.Panels[k]
			if old.Record.Email != b.Record.Email || old.Record.SubID == b.Record.SubID || old.UUID == b.UUID {
				t.Fatal("global rotation missed a client")
			}
		}
	}
	for _, p := range panels {
		ok := false
		for _, r := range report.Results {
			if r.MachineID == p.machine.ID && r.ID == p.row.ID && r.Status == "ok" {
				ok = true
			}
		}
		if !ok {
			t.Fatal("rotation not verified for one machine")
		}
		before := p.row
		p.reload(t)
		if before.Tag != p.row.Tag || len(p.row.Settings.Clients) != len(before.Settings.Clients) {
			t.Fatal("rotation changed local placement or client count")
		}
		if p.input.Remark == "" && (before.Remark == p.row.Remark || !autoLabRemark.MatchString(p.row.Remark)) {
			t.Fatal("automatic remark did not rotate")
		}
		checkIndependentLabKeys(t, p.row, before)
		checkLabAdvanced(t, s, *c, p.machine.ID, p.row)
	}
	checkIndependentLabKeys(t, panels[0].row, panels[1].row)
	t.Log("verified batch rotation, client identities, route-only sniffing and fallback limits on both panels")
}

func checkLabListeners(t *testing.T, panels []*labPanel) {
	t.Helper()
	for _, p := range panels {
		ctx := t.Context()
		deadline := time.Now().Add(15 * time.Second)
		for {
			info, err := check(ctx, p.api, p.machine)
			if err == nil && info.Xray.State == "running" {
				conn, dialErr := net.DialTimeout("tcp", net.JoinHostPort(p.machine.Name, strconv.Itoa(p.row.Port)), time.Second)
				if dialErr == nil {
					conn.Close()
					break
				}
			}
			if time.Now().After(deadline) {
				t.Fatal("test inbound was not reachable after update")
			}
			time.Sleep(300 * time.Millisecond)
		}
		var watch struct {
			Auto   bool
			Spares []string
		}
		if err := p.api.Do(ctx, "GET", "/realityWatch/status/"+strconv.Itoa(p.row.ID), nil, &watch); err != nil || watch.Auto || len(watch.Spares) > 0 {
			t.Fatal("unexpected REALITY watch configuration")
		}
	}
	t.Log("both Xray instances running and listening, no automatic target replacement")
}

var autoLabRemark = regexp.MustCompile("^节点-[A-Z2-7]{7}$")

// Only for the two isolated Docker fixtures in scripts/integration.ps1.
// This deliberately does not take arbitrary target URLs or real credentials.
func TestNativePanels(t *testing.T) {
	if os.Getenv("SAS_DISPOSABLE_LAB") != "1" {
		t.Skip("requires disposable panels")
	}
	t.Setenv("SAS_KEY_FILE", "")
	v, err := openVault(t.TempDir())
	if err != nil {
		t.Fatal("cannot open disposable vault")
	}
	defer v.db.Close()
	s := newServer(v)
	c, err := s.load()
	if err != nil {
		t.Fatal(err)
	}
	var panels []*labPanel
	for i, fixture := range []struct{ host, address, passwordEnv string }{
		{"sas-it-a-28939", "east.example.com", "SAS_LAB_PASSWORD_A"},
		{"sas-it-b-28939", "west.example.com", "SAS_LAB_PASSWORD_B"},
	} {
		password := os.Getenv(fixture.passwordEnv)
		if password == "" {
			t.Fatal("missing disposable panel password")
		}
		labManage(t, s, &c, "machineSave", jsonObj{
			"url": "http://" + fixture.host + ":2053/lab/", "name": fixture.host,
			"mode": "password", "username": "isolated-admin", "password": password,
		}, nil)
		if len(c.Machines) != i+1 {
			t.Fatal("missing saved machine")
		}
		m := c.Machines[i]
		api, err := s.client(m)
		if err != nil {
			t.Fatal("cannot open panel connection")
		}
		in := inbound.Input{Port: 28441, ShareAddr: fixture.address, Target: "www.example.com:443", SNI: "www.example.com"}
		labManage(t, s, &c, "inboundCreate", jsonObj{"machineId": m.ID, "input": in}, nil)
		p := &labPanel{machine: m, api: api, input: in}
		p.reload(t)
		if !autoLabRemark.MatchString(p.row.Remark) {
			t.Fatal("invalid automatically generated remark")
		}
		checkLabAdvanced(t, s, c, m.ID, p.row)
		panels = append(panels, p)
	}
	east, west := panels[0], panels[1]
	if east.machine.GUID == west.machine.GUID || east.row.ID != west.row.ID || east.row.Remark == west.row.Remark {
		t.Fatal("expected independent machines with identical local inbound IDs and distinct remarks")
	}
	checkLabInventory(t, s, c, panels)
	checkIndependentLabKeys(t, east.row, west.row)
	t.Log("verified independent logins, GUIDs, overlapping inbound IDs and ports")

	shared := &labAccount{name: "lab", panels: panels, total: 100 << 30, monthly: true, expiry: time.Now().Add(24 * time.Hour).UnixMilli()}
	checkLabOutbounds(t, s, &c, panels)
	direct := []linkEdge{
		{MachineID: east.machine.ID, InboundID: east.row.ID, ExitID: east.machine.ID, OutboundTag: "direct"},
		{MachineID: west.machine.ID, InboundID: west.row.ID, ExitID: west.machine.ID, OutboundTag: "direct"},
	}
	applyGraph(t, s, &c, direct)
	accounts := []*labAccount{shared, {name: "second", panels: panels, total: 7 << 30}}
	for _, a := range accounts {
		a.save(t, s, &c)
	}
	u := shared.user(t, c)
	east.setUsage(t, u, 1234, 5678)
	west.setUsage(t, u, 4321, 8765)
	shared.up, shared.down = 1234+4321, 5678+8765
	for _, p := range panels {
		p.reload(t)
		if len(p.row.Settings.Clients) != 2 {
			t.Fatal("unexpected native users on a machine")
		}
	}
	verify := func() {
		t.Helper()
		for _, a := range accounts {
			a.verify(t, s, c)
		}
	}
	verify()
	t.Log("verified shared graph, per-user subscriptions and full single-node URLs")
	beforeWest := west.row
	checkLabEdit(t, s, &c, east)
	west.reload(t)
	if !reflect.DeepEqual(beforeWest.Settings, west.row.Settings) || !reflect.DeepEqual(beforeWest.StreamSettings, west.row.StreamSettings) || beforeWest.Remark != west.row.Remark {
		t.Fatal("editing an inbound modified its same-ID counterpart on a different panel")
	}
	verify()
	items := checkLabInventory(t, s, c, panels, accounts...)
	checkLabRotation(t, s, &c, panels, items)
	verify()
	checkLabListeners(t, panels)

	// Removing an edge applies to every user and preserves their accrued usage.
	applyGraph(t, s, &c, direct[:1])
	for _, account := range accounts {
		account.panels = panels[:1]
	}
	west.reload(t)
	if len(west.row.Settings.Clients) != 0 {
		t.Fatal("removed graph clients still present")
	}
	verify()
	checkLabInventory(t, s, c, panels, accounts...)
	applyGraph(t, s, &c, direct)
	for _, account := range accounts {
		account.panels = panels
	}
	west.reload(t)
	if len(west.row.Settings.Clients) != len(accounts) {
		t.Fatal("graph clients were not restored")
	}
	verify()
	t.Log("verified retained usage and URL after edge removal and restoration")
	checkLabQuota(t, s, &c, shared)
	verify()
	checkLabInventory(t, s, c, panels, accounts...)

	// The second user keeps both nodes on the same panels while the first
	// switches profiles and then receives a new single-node assignment.
	version := func() string { return s.linkInventory(t.Context(), c).Version }
	var profile struct{ ID string }
	labManage(t, s, &c, "linksCreate", jsonObj{"version": version(), "name": "Single"}, &profile)
	other := accounts[1].user(t, c)
	east.setUsage(t, shared.user(t, c), 101, 202)
	shared.up, shared.down = 101, 202
	for _, i := range []int{1, 0} {
		labManage(t, s, &c, "linksSave", jsonObj{"version": version(), "profileId": profile.ID, "edges": direct[i : i+1]}, nil)
		if i == 1 {
			u := shared.user(t, c)
			labManage(t, s, &c, "userSave", jsonObj{"id": u.ID, "name": u.Name, "input": u.Desired, "profileId": profile.ID}, nil)
		}
		shared.panels = panels[i : i+1]
		for j, p := range panels {
			p.reload(t)
			want := 1
			if i == j {
				want++
			}
			if len(p.row.Settings.Clients) != want {
				t.Fatal("wrong native client count after switching profiles")
			}
			if p.direct(other).UUID != p.direct(accounts[1].user(t, c)).UUID {
				t.Fatal("changed a client in another profile")
			}
		}
		verify()
		checkLabInventory(t, s, c, panels, accounts...)
	}
	t.Log("verified independent profile assignments and changes on shared panels, stable URLs and retained usage")
	otherTemplate := labXrayTemplate(t, west)
	otherEntry := west.direct(accounts[1].user(t, c))
	checkLabServerReset(t, s, &c, east)
	west.reload(t)
	if !reflect.DeepEqual(otherTemplate, labXrayTemplate(t, west)) || west.direct(accounts[1].user(t, c)).UUID != otherEntry.UUID {
		t.Fatal("reset altered a separate server's settings or credentials")
	}
	checkLabListeners(t, []*labPanel{west})
}

// Called only at the end of a disposable, isolated panel lab.
func checkLabServerReset(t *testing.T, s *server, c *config, target *labPanel) {
	t.Helper()
	m := target.machine
	watchID := strconv.Itoa(target.row.ID)
	spares := jsonObj{"auto": false, "spares": []string{"spare.example.org:443"}}
	if err := target.api.Do(t.Context(), "POST", "/realityWatch/save/"+watchID, spares, nil); err != nil {
		t.Fatal("could not seed REALITY spare", err)
	}
	var sources struct{ Version string }
	labManage(t, s, c, "outboundSourceList", jsonObj{"machineId": m.ID}, &sources)
	input := sourceInput{Remark: "disabled reset fixture", URL: "https://198.51.100.42/disabled", TagPrefix: "reset-", UpdateInterval: 600}
	labManage(t, s, c, "outboundSourceSave", jsonObj{"machineId": m.ID, "version": sources.Version, "input": input}, nil)
	body, _ := json.Marshal(jsonObj{"id": m.ID})
	data, err := s.manage(t.Context(), c, "machineResetPreview", body)
	if err != nil {
		t.Fatal("reset preview:", err)
	}
	info := data.(jsonObj)
	if info["inbounds"] != 1 || info["sources"] != 1 || info["users"] != len(c.Users) {
		t.Fatal("reset preview miscounted affected records")
	}
	before := make(map[string]string)
	for _, u := range c.Users {
		before[u.ID] = u.Key
	}
	body, _ = json.Marshal(jsonObj{"id": m.ID, "confirmName": m.Name, "version": info["version"]})
	if _, err = s.manage(t.Context(), c, "machineReset", body); err != nil {
		t.Fatal("reset:", err)
	}
	*c = recoveryConfig(t, s)
	if c.hasPending() || len(c.Users) != len(before) {
		t.Fatal("server reset not finalized")
	}
	for _, u := range c.Users {
		if u.Key != before[u.ID] {
			t.Fatal("lost original subscription")
		}
		for _, b := range u.Panels {
			if b.MachineID == m.ID {
				t.Fatal("stale grant")
			}
		}
	}
	var clean struct{ Inbounds, Outbounds, Routes, Balancers, Sources, Users, Links, Profiles int }
	labManage(t, s, c, "machineResetPreview", jsonObj{"id": m.ID}, &clean)
	if !reflect.ValueOf(clean).IsZero() {
		t.Fatal("reset left custom configuration", clean)
	}
	var watch struct {
		Auto   bool
		Spares []string
	}
	if err := target.api.Do(t.Context(), "GET", "/realityWatch/status/"+watchID, nil, &watch); err != nil || watch.Auto || len(watch.Spares) != 0 {
		t.Fatal("reset left a separate REALITY watch configuration")
	}
	if st, err := check(t.Context(), target.api, m); err != nil || st.Xray.State != "running" {
		t.Fatal("reset affected panel access or Xray")
	}
	t.Log("verified single-server reset, default Xray template, removal of sources, grants and local inbounds, original subscriptions and panel access")
}

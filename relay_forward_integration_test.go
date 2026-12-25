//go:build integration

package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"subandshare/internal/inbound"
	"subandshare/internal/relay"
	"subandshare/internal/subscription"
)

// Bind only to the test runner's selected private interface. The two REALITY
// targets and the request destination all live inside the isolated lab.
func forwardEndpoint(t *testing.T, ip string, h http.Handler, secure bool) string {
	t.Helper()
	l, err := net.Listen("tcp4", net.JoinHostPort(ip, "0"))
	if err != nil {
		t.Fatal("cannot create isolated HTTP listener")
	}
	srv := &httptest.Server{Listener: l, Config: &http.Server{Handler: h, ErrorLog: log.New(io.Discard, "", 0)}, EnableHTTP2: secure}
	if secure {
		// A multi-name test certificate gives the TLS target a certificate
		// record large enough for the ML-DSA-65 REALITY handshake.
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		cert := x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"reality.test"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour)}
		for i := range 240 {
			cert.DNSNames = append(cert.DNSNames, fmt.Sprintf("node-%03d.reality.test", i))
		}
		der, err := x509.CreateCertificate(rand.Reader, &cert, &cert, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
		srv.StartTLS()
	} else {
		srv.Start()
	}
	t.Cleanup(srv.Close)
	return l.Addr().String()
}

func forwardPanel(t *testing.T, s *server, c *config, host, password, share string) (*labPanel, string, string) {
	t.Helper()
	ip, err := net.ResolveTCPAddr("tcp4", host+":2053")
	if err != nil || !ip.IP.IsPrivate() || password == "" {
		t.Fatal("missing internal panel fixture")
	}
	conn, err := net.DialTimeout("tcp4", ip.String(), 2*time.Second)
	if err != nil {
		t.Fatal("fixture panel not ready")
	}
	local := conn.LocalAddr().(*net.TCPAddr).IP.String()
	conn.Close()
	target := forwardEndpoint(t, local, http.NotFoundHandler(), true)
	labManage(t, s, c, "machineSave", jsonObj{"url": "http://" + ip.String() + "/lab/", "name": host,
		"mode": "password", "username": "isolated-admin", "password": password}, nil)
	m := c.Machines[len(c.Machines)-1]
	p, err := s.client(m)
	if err != nil {
		t.Fatal("cannot open disposable panel")
	}
	in := inbound.Input{Port: 28441, ShareAddr: share, Target: target, SNI: "reality.test"}
	labManage(t, s, c, "inboundCreate", jsonObj{"machineId": m.ID, "input": in}, nil)
	panel := &labPanel{machine: m, api: p, input: in}
	panel.reload(t)
	return panel, local, ip.IP.String()
}

// The only Xray client outbound is the user's A-side VLESS link. Credentials
// stay in the container and are never written to the command line or log.
func forwardClient(t *testing.T, link string) *http.Client {
	t.Helper()
	ob, err := relay.Outbound(link, "entry")
	if err != nil {
		t.Fatal("cannot convert A subscription to an outbound")
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	cfg, err := json.Marshal(jsonObj{
		"log":       jsonObj{"loglevel": "none"},
		"inbounds":  []jsonObj{{"listen": "127.0.0.1", "port": port, "protocol": "socks", "settings": jsonObj{"auth": "noauth"}}},
		"outbounds": []jsonObj{ob},
	})
	if err != nil {
		t.Fatal("invalid Xray client configuration")
	}
	cmd := exec.CommandContext(t.Context(), "/app/bin/xray-linux-amd64", "run", "-config", "stdin:")
	cmd.Stdin = bytes.NewReader(cfg)
	if err := cmd.Start(); err != nil {
		t.Fatal("cannot start container's Xray client")
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	proxy := &url.URL{Scheme: "socks5", Host: "127.0.0.1:" + strconv.Itoa(port)}
	deadline := time.Now().Add(5 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp4", proxy.Host, 200*time.Millisecond)
		if err == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Xray client did not accept loopback connections")
		}
		time.Sleep(100 * time.Millisecond)
	}
	return &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true}}
}

// Run only via scripts/relay-integration.ps1, never against a real panel.
// The client can see only A's share address. B's share address is a Docker
// alias on the A-B transit network, which the test runner cannot resolve.
func TestRelayForward(t *testing.T) {
	if os.Getenv("SAS_FORWARD_LAB") != "1" {
		t.Skip("requires isolated relay lab")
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
	a, _, _ := forwardPanel(t, s, &c, "forward-a.test", os.Getenv("SAS_FORWARD_A"), "forward-a.test")
	b, local, exitIP := forwardPanel(t, s, &c, "forward-b.test", os.Getenv("SAS_FORWARD_B"), "transit-b.test")
	// Keep the stock direct outbound and its private-range block intact.
	// Only the explicitly selected test exit can reach our HTTP fixture.
	var view struct{ Version string }
	labManage(t, s, &c, "outboundList", jsonObj{"machineId": b.machine.ID}, &view)
	allow := []jsonObj{{"action": "allow", "ip": []string{local + "/32"}}, {"action": "block"}}
	ob := jsonObj{"tag": "fixture-only", "protocol": "freedom", "settings": jsonObj{"finalRules": allow}}
	labManage(t, s, &c, "outboundSave", jsonObj{"machineId": b.machine.ID, "version": view.Version, "value": ob}, nil)
	inventory := s.linkInventory(t.Context(), c)
	labManage(t, s, &c, "linksSave", jsonObj{"version": inventory.Version, "profileId": defaultProfile, "edges": []linkEdge{
		{MachineID: a.machine.ID, InboundID: a.row.ID, ExitID: b.machine.ID, OutboundTag: "fixture-only"},
	}}, nil)
	for _, name := range []string{"forward-user", "other-user"} {
		registerTestMember(t, s, &c, name, userPolicy{Total: 1 << 30}, 200)
	}
	e := c.Profiles[0].Edges[0]
	u, other := c.Users[0], c.Users[1]
	if e.TransitID != b.row.ID || len(u.Panels) != 2 || len(other.Panels) != 2 || other.Panels[e.hop()].UUID == u.Panels[e.hop()].UUID {
		t.Fatal("invalid dedicated transit identities")
	}
	checkLabListeners(t, []*labPanel{a, b})
	getLink := func(u subscriber) string {
		rec := httptest.NewRecorder()
		s.handler().ServeHTTP(rec, httptest.NewRequest("GET", "/login?"+u.Key, nil))
		entries, _ := subscriptionEntries(t, rec)
		if len(entries) != 1 {
			t.Fatalf("expected one published entry URL, status %d", rec.Code)
		}
		parsed, err := url.Parse(entries[0])
		if err != nil || parsed.User == nil || parsed.User.Username() != u.Panels[e.ID].UUID || parsed.Query().Get("flow") != "xtls-rprx-vision" || parsed.Hostname() != "forward-a.test" {
			t.Fatal("wrong entry identity")
		}
		return entries[0]
	}
	link := getLink(u)
	_ = getLink(other)
	upload, download := bytes.Repeat([]byte("data"), 16384), bytes.Repeat([]byte("test"), 65536)
	endpoint := forwardEndpoint(t, local, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		peer, _, err := net.SplitHostPort(req.RemoteAddr)
		if err != nil || peer != exitIP {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		got, err := io.ReadAll(io.LimitReader(req.Body, int64(len(upload)+1)))
		if err != nil || !bytes.Equal(got, upload) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write(download)
	}), false)
	transfer := func(client *http.Client) {
		resp, err := client.Post("http://"+endpoint+"/data", "application/octet-stream", bytes.NewReader(upload))
		if err != nil {
			t.Fatalf("relay request failed: %v", err)
		}
		got, err := io.ReadAll(io.LimitReader(resp.Body, int64(len(download)+1)))
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || err != nil || !bytes.Equal(got, download) {
			t.Fatalf("wrong response from B HTTP %d", resp.StatusCode)
		}
	}
	client := forwardClient(t, link)
	s.pollServerTraffic(t.Context(), c)
	c = recoveryConfig(t, s)
	transfer(client)
	t.Log("verified A-only subscription via Xray client, HTTP peer B, 64 KiB upload and 256 KiB download")
	// The native Xray traffic job runs every five seconds. Only read the raw
	// counters here, never use the panel's updateTraffic endpoint.
	deadline := time.Now().Add(25 * time.Second)
	for {
		entry, e1 := subscription.Get(t.Context(), a.api, u.Panels[e.ID].Record)
		exit, e2 := subscription.Get(t.Context(), b.api, u.Panels[e.hop()].Record)
		if e1 != nil || e2 != nil {
			t.Fatal("cannot read native Xray counters")
		}
		if entry.Up >= int64(len(upload)) && entry.Down >= int64(len(download)) && exit.Up >= int64(len(upload)) && exit.Down >= int64(len(download)) {
			me, err := s.portalSnapshot(t.Context(), c, u)
			if err != nil || me.Up != entry.Up*2 || me.Down != entry.Down*2 {
				t.Fatal("double billing did not match raw entry counters", err)
			}
			t.Logf("raw Xray bytes A %d/%d, B %d/%d; subscriber %d/%d", entry.Up, entry.Down, exit.Up, exit.Down, me.Up, me.Down)
			s.pollServerTraffic(t.Context(), c)
			c = recoveryConfig(t, s)
			for _, m := range c.Machines {
				stats := m.Traffic
				if stats == nil || stats.Month != monthNow() || stats.Used.Up < int64(len(upload)) || stats.Used.Down < int64(len(download)) {
					t.Fatal("monthly inbound samples did not track real transfer", m.Name, stats)
				}
				t.Logf("server %s monthly bytes %d/%d", m.Name, stats.Used.Up, stats.Used.Down)
			}
			if o, err := s.portalSnapshot(t.Context(), c, other); err != nil || o.Up != 0 || o.Down != 0 {
				t.Fatal("traffic leaked to the other account", err)
			}
			oldKey, oldA, oldB := u.Key, u.Panels[e.ID], u.Panels[e.hop()]
			otherA, otherB := other.Panels[e.ID].UUID, other.Panels[e.hop()].UUID
			labManage(t, s, &c, "userRotate", jsonObj{"id": u.ID}, nil)
			u = c.Users[0]
			if u.Key == oldKey || u.Panels[e.ID].UUID == oldA.UUID || u.Panels[e.hop()].UUID == oldB.UUID || u.Panels[e.ID].Record.SubID == oldA.Record.SubID || u.Panels[e.hop()].Record.SubID == oldB.Record.SubID {
				t.Fatal("personal rotation failed to replace both identities")
			}
			if a, b := c.Users[1].Panels[e.ID], c.Users[1].Panels[e.hop()]; a.UUID != otherA || b.UUID != otherB {
				t.Fatal("unrelated account rotated")
			}
			rec := httptest.NewRecorder()
			s.handler().ServeHTTP(rec, httptest.NewRequest("GET", "/login?"+oldKey, nil))
			if rec.Code != 404 {
				t.Fatal("old subscription key remains valid")
			}
			if rotated, err := s.portalSnapshot(t.Context(), c, u); err != nil || rotated.Up < me.Up || rotated.Down < me.Down {
				t.Fatal("identity rotation lost native traffic", err)
			}
			checkLabListeners(t, []*labPanel{a, b})
			client.Timeout = 4 * time.Second
			if resp, err := client.Post("http://"+endpoint+"/data", "application/octet-stream", bytes.NewReader(upload)); err == nil {
				resp.Body.Close()
				if resp.StatusCode == 200 {
					t.Fatal("old UUID can still connect after rotation")
				}
			}
			transfer(forwardClient(t, getLink(u)))
			t.Log("verified personal UUID and SubID rotation on both panels, retained raw counters and a second real transfer")
			// Global rotation must regenerate the B-side encryption/REALITY
			// credentials as well as every user's entry and transit UUID.
			var items []rotationItem
			for _, p := range []*labPanel{a, b} {
				rows, err := inbound.List(t.Context(), p.api)
				if err != nil || len(rows) != 1 || rows[0].Rotation == "" {
					t.Fatal("cannot read rotation revision")
				}
				items = append(items, rotationItem{MachineID: p.machine.ID, ID: rows[0].ID, Version: rows[0].Rotation})
			}
			type oldIdentity struct {
				key, entry, hop        string
				entryRecord, hopRecord subscription.Record
			}
			identity := func(member subscriber) oldIdentity {
				entry, hop := member.Panels[e.ID], member.Panels[e.hop()]
				return oldIdentity{member.Key, entry.UUID, hop.UUID, entry.Record, hop.Record}
			}
			old := map[string]oldIdentity{}
			for _, member := range c.Users {
				old[member.ID] = identity(member)
			}
			var report rotationReport
			labManage(t, s, &c, "inboundRotate", rotationRequest{Items: items}, &report)
			if report.UsersPending || len(report.Results) != 2 {
				t.Fatal("global rotation pending")
			}
			for _, r := range report.Results {
				if r.Status != "ok" {
					t.Fatalf("inbound rotation status %s", r.Status)
				}
			}
			for _, member := range c.Users {
				prior, current := old[member.ID], identity(member)
				if current.key != prior.key || current.entry == prior.entry || current.hop == prior.hop || current.entryRecord.SubID == prior.entryRecord.SubID || current.hopRecord.SubID == prior.hopRecord.SubID {
					t.Fatal("global rotation missed a path or changed its subscription URL")
				}
				old[member.ID] = current
			}
			checkLabListeners(t, []*labPanel{a, b})
			rotatedClient := forwardClient(t, getLink(c.Users[0]))
			transfer(rotatedClient)
			t.Log("verified new inbound cryptographic material and all user UUIDs, retained subscription URLs, real transfer after global rotation")

			// Replay the original request, then submit the same stale revisions
			// with a different request ID. Neither may revoke the new client.
			for _, batch := range []string{report.Batch, random(16)} {
				var replay rotationReport
				labManage(t, s, &c, "inboundRotate", rotationRequest{Items: items, Batch: batch}, &replay)
				if !replay.Done || replay.UsersPending {
					t.Fatal("duplicate rotation queued additional work")
				}
				for _, member := range c.Users {
					if identity(member) != old[member.ID] {
						t.Fatal("duplicate rotation changed an entry or transit identity")
					}
				}
			}
			transfer(rotatedClient)
			t.Log("verified replay and stale preview preserved all identities and the same Xray client")

			changePort := func(p *labPanel, port int) {
				t.Helper()
				labManage(t, s, &c, "inboundGet", p.ref(), &p.input)
				p.input.Port = port
				labManage(t, s, &c, "inboundUpdate", jsonObj{"machineId": p.machine.ID, "id": p.row.ID, "input": p.input}, nil)
				p.reload(t)
				checkLabListeners(t, []*labPanel{a, b})
			}
			// Moving B must refresh A's per-user outbounds without a
			// separate sync or a client reload.
			changePort(b, 28442)
			transfer(rotatedClient)
			fresh, err := s.load()
			if err != nil || fresh.hasPending() || fresh.PendingInbound != nil || len(fresh.Users) != len(old) {
				t.Fatal("transit edit left incomplete work")
			}
			for _, member := range fresh.Users {
				if identity(member) != old[member.ID] {
					t.Fatal("transit edit changed a subscription or client credentials")
				}
				settings, _ := member.Panels[e.hop()].Outbound["settings"].(jsonObj)
				if settings["port"] != float64(b.input.Port) {
					t.Fatal("entry outbound still uses the old transit port")
				}
				_ = getLink(member)
			}
			t.Log("verified live forwarding with the existing client after a transit port change, with both users' credentials preserved")
			// Moving A must publish the new port at the same subscription
			// URL. Import it immediately, without syncing the graph.
			changePort(a, 28443)
			for _, member := range fresh.Users {
				link := getLink(member)
				if target, ok := parseTarget(link); !ok || target.port != a.input.Port {
					t.Fatal("subscription retained the previous entry port")
				}
				transfer(forwardClient(t, link))
			}
			t.Log("verified both original subscriptions and traffic through the new entry port")
			// Move the live relay from 2x to 0.5x. At the same raw usage
			// the charged amount must be unchanged across the edit.
			e.Multiplier = 50
			applyGraph(t, s, &c, []linkEdge{e})
			c = recoveryConfig(t, s)
			changed := c.Users[0]
			binding := changed.Panels[e.ID]
			cp := binding.Checkpoint
			if cp == nil || cp.Charged.Up != 2*cp.Raw.Up || cp.Charged.Down != 2*cp.Raw.Down || identity(changed) != old[changed.ID] {
				t.Fatal("rate change altered identity or historical charge")
			}
			transfer(forwardClient(t, getLink(changed)))
			for until := time.Now().Add(20 * time.Second); ; time.Sleep(300 * time.Millisecond) {
				v, err := subscription.Get(t.Context(), a.api, binding.Record)
				if err != nil || time.Now().After(until) {
					t.Fatal("missing traffic after rate change", err)
				}
				delta := v.Up + v.Down - cp.Raw.Up - cp.Raw.Down
				if delta < int64(len(upload)+len(download)) {
					continue
				}
				view, err := s.portalSnapshot(t.Context(), c, changed)
				if err != nil || view.Up+view.Down != cp.Charged.Up+cp.Charged.Down+delta/2 || view.Nodes[0].Multiplier != 50 {
					t.Fatal("discounted relay traffic did not match entry counters", err)
				}
				t.Logf("verified custom 0.5x charging on %d new bytes with prior 2x charge preserved", delta)
				break
			}
			checkLabServerReset(t, s, &c, b)
			a.reload(t)
			if len(a.row.Settings.Clients) != 0 || len(c.Users[0].Panels) != 0 || c.Users[0].Carried.Up+c.Users[0].Carried.Down == 0 {
				t.Fatal("reset left a stale peer client or lost usage")
			}
			checkLabListeners(t, []*labPanel{a})
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for counters A %d/%d B %d/%d", entry.Up, entry.Down, exit.Up, exit.Down)
		}
		time.Sleep(time.Second)
	}
}

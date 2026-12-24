//go:build integration

package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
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
		raw, err := base64.StdEncoding.DecodeString(rec.Body.String())
		if err != nil || rec.Code != 200 || bytes.ContainsAny(raw, "\r\n") {
			t.Fatalf("expected one published entry URL, status %d", rec.Code)
		}
		parsed, err := url.Parse(string(raw))
		if err != nil || parsed.User == nil || parsed.User.Username() != u.Panels[e.ID].UUID || parsed.Query().Get("flow") != "xtls-rprx-vision" || parsed.Hostname() != "forward-a.test" {
			t.Fatal("wrong entry identity")
		}
		return string(raw)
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
			type oldIdentity struct{ key, entry, hop, entrySub, hopSub string }
			old := map[string]oldIdentity{}
			for _, member := range c.Users {
				entry, hop := member.Panels[e.ID], member.Panels[e.hop()]
				old[member.ID] = oldIdentity{member.Key, entry.UUID, hop.UUID, entry.Record.SubID, hop.Record.SubID}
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
				prior := old[member.ID]
				entry, hop := member.Panels[e.ID], member.Panels[e.hop()]
				if member.Key != prior.key || entry.UUID == prior.entry || hop.UUID == prior.hop || entry.Record.SubID == prior.entrySub || hop.Record.SubID == prior.hopSub {
					t.Fatal("global rotation missed a path or changed its subscription URL")
				}
			}
			checkLabListeners(t, []*labPanel{a, b})
			transfer(forwardClient(t, getLink(c.Users[0])))
			t.Log("verified new inbound cryptographic material and all user UUIDs, retained subscription URLs, real transfer after global rotation")
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for counters A %d/%d B %d/%d", entry.Up, entry.Down, exit.Up, exit.Down)
		}
		time.Sleep(time.Second)
	}
}

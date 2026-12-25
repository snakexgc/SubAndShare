package relay

import (
	"crypto/ecdh"
	"crypto/mlkem"
	"crypto/rand"
	"encoding/base64"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

const (
	testUUID = "6addfa4e-302e-4b28-945c-275f7bfcfc9a"
	testTag  = "sas-relay-test"
)

func testLink(host string, q url.Values) string {
	return "vless://" + testUUID + "@" + host + "?" + q.Encode() + "#ignored%20remark"
}

func testQuery() url.Values {
	return url.Values{
		"type": {"tcp"}, "security": {"reality"}, "encryption": {"none"},
		"pbk": {base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("a", 32)))},
		"sni": {"static.example.com"}, "sid": {"01fe"}, "spx": {"/ac3e7ef5223a521"},
		"support-x25519mlkem768": {"true"},
	}
}

func TestOutboundNativeVLESS(t *testing.T) {
	q := testQuery()
	key, err := mlkem.GenerateKey768()
	if err != nil {
		t.Fatal(err)
	}
	q.Set("encryption", "mlkem768x25519plus.random.0rtt."+base64.RawURLEncoding.EncodeToString(key.EncapsulationKey().Bytes()))
	q.Set("pqv", base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("v", 1952))))
	q.Set("fp", "chrome")
	q.Set("flow", "xtls-rprx-vision")
	q.Set("spx", "/ac3e7ef5223a521?seed=one%20two&other=3")
	link := testLink("[2001:db8::b]:28441", q)
	if len(link) <= 4096 {
		t.Fatal("fixture should exercise a full-length share link")
	}
	got, err := Outbound(link, testTag)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"protocol": "vless", "tag": testTag,
		"settings": map[string]any{
			"id": testUUID, "address": "2001:db8::b", "port": 28441, "flow": "xtls-rprx-vision", "encryption": q.Get("encryption"),
		},
		"streamSettings": map[string]any{
			"network": "tcp", "security": "reality",
			"tcpSettings": map[string]any{"header": map[string]any{"type": "none"}},
			"realitySettings": map[string]any{
				"serverName": "static.example.com", "fingerprint": "chrome", "publicKey": q.Get("pbk"),
				"shortId": "01fe", "spiderX": q.Get("spx"), "mldsa65Verify": q.Get("pqv"),
			},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("generated outbound differs from the panel's VLESS settings")
	}
}

func TestOutboundRaw(t *testing.T) {
	q := testQuery()
	q.Set("type", "raw")
	q.Set("headerType", "none")
	for _, host := range []string{"exit.example.com", "192.0.2.1"} {
		got, err := Outbound(testLink(host+":443", q), testTag)
		if err != nil {
			t.Fatal(err)
		}
		stream := got["streamSettings"].(map[string]any)
		reality := stream["realitySettings"].(map[string]any)
		if got["settings"].(map[string]any)["address"] != host || stream["network"] != "tcp" || reality["fingerprint"] != "chrome" {
			t.Fatal("unexpected address, RAW transport or default fingerprint")
		}
	}
}

func TestOutboundPreserves3xUIEncryption(t *testing.T) {
	x, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	m, err := mlkem.GenerateKey768()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"native", "xorpub", "random"} {
		for _, key := range [][]byte{x.PublicKey().Bytes(), m.EncapsulationKey().Bytes()} {
			q := testQuery()
			enc := "mlkem768x25519plus." + mode + ".0rtt." + base64.RawURLEncoding.EncodeToString(key)
			q.Set("encryption", enc)
			q.Set("fp", "edge")
			out, err := Outbound(testLink("exit.example.com:443", q), testTag)
			if err != nil {
				t.Fatal(err)
			}
			reality := out["streamSettings"].(map[string]any)["realitySettings"].(map[string]any)
			if out["settings"].(map[string]any)["encryption"] != enc || reality["fingerprint"] != "edge" {
				t.Fatal("outbound changed the encryption profile or fingerprint")
			}
		}
	}
	raw := base64.RawURLEncoding.EncodeToString(x.PublicKey().Bytes())
	for _, value := range []string{
		"mlkem768x25519plus.custom.0rtt." + raw,
		"mlkem768x25519plus.native.600s." + raw,
		"mlkem768x25519plus.random.0rtt." + raw + ".suffix",
		"mlkem768x25519plus.xorpub.0rtt." + raw + "=",
		"mlkem768x25519plus.random.0rtt." + base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("\xff", mlkem.EncapsulationKeySize768))),
	} {
		q := testQuery()
		q.Set("encryption", value)
		if out, err := Outbound(testLink("exit.example.com:443", q), testTag); err == nil || out != nil {
			t.Fatal("accepted an unsupported encryption value")
		}
	}
}

func TestOutboundInvalid(t *testing.T) {
	q := testQuery()
	const address = "exit.example.com:443"
	raw := testLink(address, q)
	reject := func(link, tag string) {
		t.Helper()
		got, err := Outbound(link, tag)
		if err == nil || got != nil {
			t.Fatal("invalid relay accepted")
		}
		for _, sensitive := range []string{testUUID, q.Get("pbk"), "secret", address} {
			if strings.Contains(err.Error(), sensitive) {
				t.Fatal("conversion error exposed credential or URL")
			}
		}
	}
	for _, bad := range []string{"", "bad tag ", "_bl_test", "line\nbreak", "-alltags-"} {
		reject(raw, bad)
	}
	for _, bad := range []string{
		":443", "exit.example.com", "exit.example.com:0", "exit.example.com:65536", "exit.example.com:bad",
		"exit.example.com:1/path", "a..b:443", "10.300.1.1:443", "[example.com]:443", "2001:db8::1:443",
		"[fe80::1%25eth0]:443", "[::]:443", "0.0.0.0:443", "224.0.0.1:443", "255.255.255.255:443",
	} {
		reject(testLink(bad, q), testTag)
	}
	for _, bad := range []string{"", "secret", "vless://no-user", strings.Replace(raw, "vless://", "trojan://", 1),
		strings.Replace(raw, testUUID, "secret", 1), strings.Replace(raw, testUUID, testUUID+":secret", 1),
		strings.Replace(raw, "?", "?type=raw&", 1), strings.Replace(raw, "?", "?foo=%zz&", 1),
		strings.Replace(raw, "?", "?fp=secret%0A&", 1)} {
		reject(bad, testTag)
	}
	for name, value := range map[string]string{
		"type": "ws", "security": "tls", "headerType": "http", "flow": "bad", "encryption": "mlkem768x25519plus.random.0rtt.secret",
		"fm": "{}", "pbk": strings.Repeat("!", 43), "pqv": "secret", "spx": "/%zz", "sid": "abc", "fp": "bad value", "sni": "10.0.0.1",
	} {
		bad := testQuery()
		bad.Set(name, value)
		reject(testLink(address, bad), testTag)
	}
	q.Del("encryption")
	reject(testLink(address, q), testTag)
}

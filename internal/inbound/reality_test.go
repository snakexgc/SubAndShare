package inbound

import (
	"encoding/hex"
	"errors"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func fixture(t *testing.T) *mock {
	return &mock{t: t, replies: map[string]any{
		"/server/getNewVlessEnc": object{"auths": []object{
			{"id": "x25519_random", "decryption": "wrong", "encryption": "wrong"},
			{"id": "mlkem768", "decryption": "unwanted", "encryption": "unwanted"},
			{"id": "mlkem768_random", "decryption": "mlkem768x25519plus.random.600s.secret-dec", "encryption": "mlkem768x25519plus.random.0rtt.client"},
		}},
		"/server/getNewX25519Cert": object{"privateKey": "secret-key", "publicKey": "client-public"},
		"/server/getNewmldsa65":    object{"seed": "secret-seed", "verify": "client-verify"},
		"/realityWatch/status/12":  object{"auto": false, "spares": []string{}},
	}}
}

func example() Input {
	return Input{Port: 443, ShareAddr: "203.0.113.14", Target: "cdn.example.com"}
}

func checkPresetRouting(t *testing.T, body object) {
	t.Helper()
	want := object{"enabled": true, "routeOnly": true, "destOverride": []any{"http", "tls", "quic"}}
	if !reflect.DeepEqual(body["sniffing"], want) {
		t.Fatal("expected HTTP, TLS and QUIC sniffing for routing only")
	}
	r := body["streamSettings"].(object)["realitySettings"].(object)
	zero := object{"afterBytes": float64(0), "burstBytesPerSec": float64(0), "bytesPerSec": float64(0)}
	for _, key := range []string{"limitFallbackDownload", "limitFallbackUpload"} {
		if !reflect.DeepEqual(r[key], zero) {
			t.Fatalf("missing or incorrect %s defaults", key)
		}
	}
}

func TestRealityProfile(t *testing.T) {
	api := fixture(t)
	var prev object
	for range 2 {
		if err := Create(t.Context(), api, example()); err != nil {
			t.Fatal(err)
		}
		b := api.last
		checkPresetRouting(t, b)
		if b["shareAddr"] != "203.0.113.14" || b["nodeId"] != nil || b["port"] != float64(443) || b["listen"] != "" || b["remark"] == "" || b["remark"] == prev["remark"] || b["shareAddrStrategy"] != "custom" || b["subSortIndex"] != float64(1) || b["excludeFromSub"] != false || b["disableFlow"] != false || b["protocol"] != "vless" || b["trafficReset"] != "never" || b["total"] != float64(0) || b["expiryTime"] != float64(0) {
			t.Fatal("unexpected inbound defaults")
		}
		settings := b["settings"].(object)
		if settings["decryption"] != "mlkem768x25519plus.random.600s.secret-dec" || settings["encryption"] != "mlkem768x25519plus.random.0rtt.client" || string(encoded(t, settings["testseed"])) != "[900,500,900,256]" || len(settings["clients"].([]any)) != 0 {
			t.Fatal("wrong encryption pair, testseed or clients")
		}
		st := b["streamSettings"].(object)
		tcp := st["tcpSettings"].(object)
		if st["network"] != "tcp" || st["security"] != "reality" || tcp["acceptProxyProtocol"] != false || tcp["header"].(object)["type"] != "none" || st["sockopt"] != nil {
			t.Fatal("wrong RAW transport")
		}
		r := st["realitySettings"].(object)
		c := r["settings"].(object)
		if r["target"] != "cdn.example.com:443" || r["serverNames"].([]any)[0] != "cdn.example.com" || r["privateKey"] != "secret-key" || r["mldsa65Seed"] != "secret-seed" || c["publicKey"] != "client-public" || c["mldsa65Verify"] != "client-verify" || c["fingerprint"] != "chrome" || !regexp.MustCompile("^/[a-zA-Z0-9]{15}$").MatchString(c["spiderX"].(string)) {
			t.Fatal("wrong REALITY setup")
		}
		var sizes []int
		for _, sid := range r["shortIds"].([]any) {
			v, err := hex.DecodeString(sid.(string))
			if err != nil {
				t.Fatal("invalid short ID")
			}
			sizes = append(sizes, len(v))
		}
		slices.Sort(sizes)
		if !slices.Equal(sizes, []int{1, 2, 3, 4, 5, 6, 7, 8}) {
			t.Fatal("invalid short ID sizes")
		}
		if prev != nil {
			old := prev["streamSettings"].(object)["realitySettings"].(object)
			if reflect.DeepEqual(old["shortIds"], r["shortIds"]) || old["settings"].(object)["spiderX"] == c["spiderX"] {
				t.Fatal("random values reused")
			}
		}
		prev = b
	}
}

func TestEditNativeRealityPreservesPanelSettings(t *testing.T) {
	api := fixture(t)
	row := Summary{ID: 12, Tag: "in-443-tcp", Port: 443, Protocol: "vless"}
	sniffing := object{"enabled": true, "destOverride": []string{"tls"}, "domainsExcluded": []string{"example.org"}}
	limits := object{"bytesPerSec": 1024}
	body := object{
		"id": row.ID, "tag": row.Tag, "enable": true, "port": row.Port, "protocol": row.Protocol,
		"settings": object{"decryption": "none", "clients": []object{{"id": "secret-client"}}},
		"sniffing": sniffing,
		"streamSettings": object{
			"network": "tcp", "security": "reality",
			"realitySettings": object{
				"target": "origin.example:443", "serverNames": []string{"origin.example"},
				"limitFallbackUpload": limits, "settings": object{"publicKey": "client-public"},
			},
		},
	}
	api.replies["/inbounds/get/12"] = body
	form, err := GetReality(t.Context(), api, row.ID)
	if err != nil || form.Target != "origin.example:443" || form.SNI != "origin.example" {
		t.Fatal("could not read native inbound", err)
	}
	in := example()
	preview, err := ReadAdvanced(t.Context(), api, row, &in)
	if err != nil || api.last != nil {
		t.Fatal("preview failed or wrote to panel", err)
	}
	if err := UpdateReality(t.Context(), api, row.ID, in); err != nil {
		t.Fatal(err)
	}
	got := api.last
	r := got["streamSettings"].(object)["realitySettings"].(object)
	settings := got["settings"].(object)
	if got["tag"] != row.Tag || settings["decryption"] != "none" || settings["clients"].([]any)[0].(object)["id"] != "secret-client" ||
		!slices.Equal(encoded(t, got["sniffing"]), encoded(t, sniffing)) || !slices.Equal(encoded(t, r["limitFallbackUpload"]), encoded(t, limits)) || r["limitFallbackDownload"] != nil {
		t.Fatal("editing overwrote native client, sniffing or fallback limits")
	}
	got["id"] = row.ID
	api.replies["/inbounds/get/12"] = got
	saved, err := ReadAdvanced(t.Context(), api, row, nil)
	if err != nil || saved != preview {
		t.Fatal("saved configuration does not match the preview", err)
	}
}

func TestRealityInput(t *testing.T) {
	in := example()
	in.SNI = "a.example.com，b.example.com, a.example.com"
	in.Target = "[2001:db8::10]:9443"
	f, names, err := realityInput(in)
	if err != nil || f.Target != in.Target || !slices.Equal(names, []string{"a.example.com", "b.example.com"}) {
		t.Fatal("unexpected SNI or IPv6 parsing")
	}
	for _, change := range []func(*Input){
		func(i *Input) { i.ShareAddr = "" },
		func(i *Input) { i.ShareAddr = "https://foo.example" },
		func(i *Input) { i.ShareAddr = "foo.example:443" },
		func(i *Input) { i.ShareAddr = "300.2.1.2" },
		func(i *Input) { i.Target = "" },
		func(i *Input) { i.Target = "foo.example:99999" },
		func(i *Input) { i.Target = "203.0.113.10" },
		func(i *Input) { i.SNI = "https://foo.example" },
		func(i *Input) { i.Port = 65536 },
	} {
		api := fixture(t)
		in := example()
		change(&in)
		if Create(t.Context(), api, in) == nil || len(api.calls) != 0 {
			t.Fatal("bad input should fail before a panel call")
		}
	}
}

func TestRealityIncompleteNeverWritten(t *testing.T) {
	for path, value := range map[string]any{
		"/server/getNewVlessEnc":   object{"auths": []object{{"id": "mlkem768_random", "decryption": "mlkem768x25519plus.random.600s.test", "encryption": "none"}}},
		"/server/getNewX25519Cert": object{"publicKey": "one-half"},
		"/server/getNewmldsa65":    object{"seed": "one-half"},
	} {
		api := fixture(t)
		api.replies[path] = value
		if Create(t.Context(), api, example()) == nil || api.last != nil {
			t.Fatal("partial settings written", path)
		}
	}
}

func TestRealityEditKeepsLatestCredentials(t *testing.T) {
	api := fixture(t)
	if err := Create(t.Context(), api, example()); err != nil {
		t.Fatal(err)
	}
	current := api.last
	current["id"] = 12
	current["enable"] = false
	r := current["streamSettings"].(object)["realitySettings"].(object)
	r["settings"].(object)["fingerprint"] = "edge"
	api.replies["/inbounds/get/12"] = current
	api.calls = nil
	view, err := GetReality(t.Context(), api, 12)
	if err != nil || view.SNI != "cdn.example.com" || view.Target != "cdn.example.com:443" || view.Port != 443 {
		t.Fatal("incorrect form", err)
	}
	assertRedacted(t, view)
	if strings.Contains(string(encoded(t, view)), "client-") {
		t.Fatal("form exposes client parameters")
	}
	r["privateKey"] = "secret-rotated"
	current["settings"].(object)["clients"] = []object{{"email": "private-user", "id": "secret-client"}}
	in := example()
	in.Target = "other.example:8443"
	in.Remark = "new"
	in.Port = 10443
	in.SNI = "new.example,alt.example"
	if err := UpdateReality(t.Context(), api, 12, in); err != nil {
		t.Fatal(err)
	}
	for _, call := range api.calls {
		if strings.Contains(call, "getNew") {
			t.Fatal("editing regenerated credentials")
		}
	}
	b := api.last
	checkPresetRouting(t, b)
	if b["remark"] != "new" || b["port"] != float64(in.Port) || b["nodeId"] != nil || b["enable"] != false || b["id"] != nil || !slices.Equal(encoded(t, b["settings"]), encoded(t, current["settings"])) {
		t.Fatal("membership or protected fields changed")
	}
	saved := b["streamSettings"].(object)["realitySettings"].(object)
	r["target"] = in.Target
	r["serverNames"] = []string{"new.example", "alt.example"}
	r["settings"].(object)["fingerprint"] = "chrome"
	if string(encoded(t, r)) != string(encoded(t, saved)) {
		t.Fatal("unexpected change to REALITY credentials")
	}
	api.replies["/realityWatch/status/12"] = object{"auto": true, "spares": []string{"spare.example:443"}}
	if err := UpdateReality(t.Context(), api, 12, in); err != nil {
		t.Fatal(err)
	}
	if api.calls[len(api.calls)-1] != "POST /realityWatch/save/12" || api.last["auto"] != false || api.last["spares"].([]any)[0] != "spare.example:443" {
		t.Fatal("automatic switching not disabled safely")
	}
	api.replies["/realityWatch/save/12"] = errors.New("offline")
	if err := UpdateReality(t.Context(), api, 12, in); err == nil || !strings.Contains(err.Error(), "已保存") {
		t.Fatal("expected partial result")
	}
	current["protocol"] = "trojan"
	api.calls = nil
	if err := UpdateReality(t.Context(), api, 12, in); err == nil || strings.Contains(string(encoded(t, api.calls)), "POST") {
		t.Fatal("must not convert another protocol")
	}
}

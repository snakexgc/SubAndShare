package inbound

import (
	"crypto/ecdh"
	"crypto/mlkem"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
)

// Match 3x-ui's getNewVlessEnc, including the shared prefix for both
// authentication algorithms and the lack of a suffix for native mode.
func panelAuth(t *testing.T, id string) object {
	t.Helper()
	kind, mode, _ := strings.Cut(id, "_")
	if mode == "" {
		mode = "native"
	}
	var server, client []byte
	switch kind {
	case "x25519":
		key, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		server, client = key.Bytes(), key.PublicKey().Bytes()
	case "mlkem768":
		key, err := mlkem.GenerateKey768()
		if err != nil {
			t.Fatal(err)
		}
		server, client = key.Bytes(), key.EncapsulationKey().Bytes()
	case "none":
		return object{"decryption": "none"}
	default:
		t.Fatal("unknown test auth mode")
	}
	prefix := "mlkem768x25519plus." + mode + "."
	return object{
		"id":         id,
		"decryption": prefix + "600s." + base64.RawURLEncoding.EncodeToString(server),
		"encryption": prefix + "0rtt." + base64.RawURLEncoding.EncodeToString(client),
	}
}

func rotationFixture(t *testing.T, mode string) (*mock, object) {
	t.Helper()
	api := fixture(t)
	settings := panelAuth(t, mode)
	delete(settings, "id")
	settings["clients"] = []object{{"email": "private-user", "id": "secret-user", "subId": "secret-sub"}}
	settings["testseed"] = []int{100, 200, 300, 400}
	row := object{
		"id": 12, "tag": "in-443", "port": 443, "listen": "127.0.0.1", "enable": false, "protocol": "vless",
		"remark": "custom", "shareAddr": "entry.example.com", "shareAddrStrategy": "custom", "settings": settings,
		"streamSettings": object{
			"network": "raw", "security": "reality",
			"realitySettings": object{
				"dest": "origin.example:443", "serverNames": []string{"origin.example"}, "shortIds": []string{"aa"},
				"privateKey": "secret-old", "mldsa65Seed": "secret-seed-old",
				"settings": object{"publicKey": "old", "fingerprint": "edge", "serverName": "origin.example"},
			},
		},
	}
	api.replies["/inbounds/list"] = []object{row}
	api.replies["/inbounds/get/12"] = row
	return api, row
}

func rotationRow(t *testing.T, api *mock) Summary {
	t.Helper()
	rows, err := List(t.Context(), api)
	if err != nil || len(rows) != 1 {
		t.Fatal("expected a single inbound", err)
	}
	assertRedacted(t, rows)
	return rows[0]
}

func TestRotateRealityModes(t *testing.T) {
	modes := []string{"x25519", "x25519_random", "x25519_xorpub", "mlkem768", "mlkem768_random", "mlkem768_xorpub"}
	for _, mode := range append(modes, "none") {
		t.Run(mode, func(t *testing.T) {
			api, original := rotationFixture(t, mode)
			var auths []object
			var selected object
			for _, id := range modes {
				pair := panelAuth(t, id)
				auths = append(auths, pair)
				if id == mode {
					selected = pair
				}
			}
			api.replies["/server/getNewVlessEnc"] = object{"auths": auths}
			before := rotationRow(t, api)
			if !before.CanRotate() || before.RotationMode != mode || before.Target != "origin.example:443" {
				t.Fatal("wrong auth or legacy target")
			}
			var prepared string
			expected, err := RotateRealityPrepared(t.Context(), api, before, func(revision string) error {
				if prepared != "" || len(revision) != 64 || api.last != nil {
					t.Fatal("expected exactly one preparation before writing")
				}
				prepared = revision
				return nil
			})
			if err != nil || prepared == "" || prepared != expected || expected == before.Rotation || api.last == nil {
				t.Fatal("missing prepared rotation", err)
			}
			settings := api.last["settings"].(object)
			if mode == "none" {
				if settings["decryption"] != "none" || settings["encryption"] != nil ||
					slices.Contains(api.calls, "GET /server/getNewVlessEnc") {
					t.Fatal("enabled VLESS encryption")
				}
			} else if settings["decryption"] != selected["decryption"] || settings["encryption"] != selected["encryption"] {
				t.Fatal("changed authentication mode or mixed key pairs")
			}
			r := api.last["streamSettings"].(object)["realitySettings"].(object)
			client := r["settings"].(object)
			if client["fingerprint"] != "edge" || client["serverName"] != "origin.example" || r["dest"] != "origin.example:443" ||
				r["privateKey"] == "secret-old" || r["mldsa65Seed"] == "secret-seed-old" || client["publicKey"] == "old" ||
				slices.Contains(r["shortIds"].([]any), any("aa")) || api.last["enable"] != false || api.last["remark"] != "custom" ||
				!slices.Equal(encoded(t, settings["testseed"]), encoded(t, original["settings"].(object)["testseed"])) {
				t.Fatal("wrong REALITY rotation or non-key settings changed")
			}
			api.last["id"] = before.ID
			api.replies["/inbounds/list"] = []object{api.last}
			after := rotationRow(t, api)
			if after.Rotation != expected || !after.SameClients(before) || after.RotationMode != mode {
				t.Fatal("prepared revision does not match the panel response")
			}
		})
	}
}

func TestRotateRealityRevision(t *testing.T) {
	api, row := rotationFixture(t, "none")
	before := rotationRow(t, api)
	changes := object{"id": 13, "tag": "edited", "enable": true, "listen": "", "port": 8443, "shareAddr": "changed.example", "disableFlow": true}
	for key, newValue := range changes {
		changed := maps.Clone(row)
		changed[key] = newValue
		api.replies["/inbounds/list"] = []object{changed}
		if rotationRow(t, api).Rotation == before.Rotation {
			t.Fatal("version missed", key)
		}
	}
	api.replies["/inbounds/list"] = []object{row}
	reality := row["streamSettings"].(object)["realitySettings"].(object)
	reality["dest"] = "changed.example:443"
	if rotationRow(t, api).Rotation == before.Rotation {
		t.Fatal("version missed legacy dest")
	}
	reality["dest"] = "origin.example:443"
	row["up"] = 999
	row["settings"].(object)["clients"] = []object{{"email": "private-user", "id": "updated", "subId": "next"}}
	after := rotationRow(t, api)
	if after.Rotation != before.Rotation || after.SameClients(before) {
		t.Fatal("version must tolerate user synchronization while the write guard checks membership")
	}
	if result, err := RotateReality(t.Context(), api, before); err == nil || result != "" || api.last != nil {
		t.Fatal("wrote despite stale clients")
	}
}

func TestRotateRealityPreparationFailures(t *testing.T) {
	failure := errors.New("failure")
	for _, stage := range []string{"mode", "stale", "prepare", "post"} {
		t.Run(stage, func(t *testing.T) {
			api, row := rotationFixture(t, "mlkem768_random")
			before := rotationRow(t, api)
			switch stage {
			case "mode":
				wrong := panelAuth(t, "x25519_random")
				wrong["id"] = before.RotationMode
				api.replies["/server/getNewVlessEnc"] = object{"auths": []object{wrong}}
			case "stale":
				row["port"] = 9443
			case "post":
				api.replies["/inbounds/update/12"] = failure
			}
			calls := 0
			expected, err := RotateRealityPrepared(t.Context(), api, before, func(string) error {
				calls++
				if stage == "prepare" {
					return failure
				}
				return nil
			})
			if err == nil || (expected != "") != (stage == "post") || (api.last != nil) != (stage == "post") {
				t.Fatal("preparation and POST failures must have different outcomes")
			}
			if stage == "prepare" || stage == "post" {
				if calls != 1 || !errors.Is(err, failure) {
					t.Fatal("lost preparation or cause")
				}
			} else if calls != 0 {
				t.Fatal("prepared an invalid write")
			}
		})
	}
}

func TestRotateRealityRejectsCustomSettings(t *testing.T) {
	api, row := rotationFixture(t, "mlkem768_random")
	valid := row["settings"].(object)
	dec, enc := field(valid, "decryption"), field(valid, "encryption")
	for _, settings := range []object{
		{"decryption": nil}, {"encryption": 1}, {"decryption": dec}, {"encryption": enc},
		{"decryption": dec, "encryption": strings.Replace(enc, ".random.", ".native.", 1)},
		{"decryption": dec, "encryption": panelAuth(t, "x25519_random")["encryption"]},
		{"decryption": strings.Replace(dec, "600s", "900s", 1), "encryption": enc},
		{"decryption": dec, "encryption": enc + ".extra"},
	} {
		row["settings"] = settings
		s := rotationRow(t, api)
		if s.CanRotate() || s.RotationMode != "" || s.Rotation != "" {
			t.Fatal("offered rotation for unsupported custom settings")
		}
	}
}

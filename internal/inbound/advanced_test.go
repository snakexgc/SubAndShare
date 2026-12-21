package inbound

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestAdvancedSections(t *testing.T) {
	row := Summary{ID: 7, Tag: "in-443-tcp", Port: 443, Protocol: "vless"}
	saved := object{
		"id": 7, "nodeId": 0, "tag": row.Tag, "protocol": row.Protocol, "port": 443, "enable": false,
		"settings": object{"clients": []object{{"id": "client-uuid"}}, "fallbacks": []any{}, "decryption": "full-dec",
			"encryption": "full-enc", "custom": json.Number("9007199254740993")},
		"streamSettings": object{"network": "tcp", "tcpSettings": object{}, "security": "reality", "finalmask": object{"tcp": []any{}},
			"realitySettings": object{"target": "origin.example:443", "privateKey": "full-private", "settings": object{"fingerprint": "edge"}}},
		"sniffing": object{"enabled": false, "routeOnly": true, "destOverride": []string{"tls"}},
	}
	api := mock{t: t, replies: map[string]any{"/inbounds/get/7": saved}}
	view, err := ReadAdvanced(t.Context(), &api, row, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got object
	if json.Unmarshal([]byte(view.JSON), &got) != nil || got["listen"] != "" || len(got) != 7 {
		t.Fatal("expected a single advanced editor object")
	}
	for _, text := range []string{view.JSON, view.Settings} {
		if !strings.Contains(text, "9007199254740993") || strings.Contains(text, "clients") || !strings.Contains(text, "full-enc") || !strings.Contains(text, "full-dec") {
			t.Fatal("incorrect settings or numeric precision")
		}
	}
	if strings.Contains(view.JSON, "fallbacks") || strings.Contains(view.JSON, "finalmask") || strings.Contains(view.JSON, "routeOnly") ||
		!strings.Contains(view.Settings, "fallbacks") || !strings.Contains(view.StreamSettings, "finalmask") || !strings.Contains(view.Sniffing, "routeOnly") ||
		!strings.Contains(view.JSON, "tcpSettings") || !strings.Contains(view.JSON, "full-private") {
		t.Fatal("expected normalized All and intact section wrappers")
	}
	draft := &Input{Port: 8443, Target: "new.example", SNI: "one.example, two.example", ShareAddr: "node.example", Remark: "new name"}
	changed, err := ReadAdvanced(t.Context(), &api, row, draft)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(changed.JSON, `"port": 8443`) || !strings.Contains(changed.StreamSettings, "new.example:443") || !strings.Contains(changed.JSON, "two.example") ||
		!strings.Contains(changed.JSON, "full-private") || !strings.Contains(changed.Settings, "full-enc") ||
		!slices.Equal(api.calls, []string{"GET /inbounds/get/7", "GET /inbounds/get/7"}) {
		t.Fatal("preview must combine the simple form and saved credentials with no write")
	}
	saved["tag"] = "different"
	if v, err := ReadAdvanced(t.Context(), &api, row, nil); err == nil || v.JSON != "" {
		t.Fatal("unexpected stale details")
	}
	saved["tag"], saved["settings"] = row.Tag, `{"clients":invalid}`
	if v, err := ReadAdvanced(t.Context(), &api, row, nil); err == nil || v.JSON != "" {
		t.Fatal("malformed panel JSON should not silently lose fields")
	}
	saved["settings"] = `{"clients":[]}`
	if v, err := ReadAdvanced(t.Context(), &api, row, nil); err == nil || v.JSON != "" {
		t.Fatal("obsolete JSON-string format must be rejected")
	}
}

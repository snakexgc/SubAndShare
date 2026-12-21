package inbound

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// Marshal both directions so tests exercise the actual 3x-ui JSON shapes.
type mock struct {
	t       *testing.T
	calls   []string
	replies map[string]any
	last    object
}

func (m *mock) Do(_ context.Context, method, path string, body, out any) error {
	m.t.Helper()
	m.calls = append(m.calls, method+" "+path)
	if body != nil {
		m.last = nil
		if err := json.Unmarshal(encoded(m.t, body), &m.last); err != nil {
			m.t.Fatal(err)
		}
	}
	if e, ok := m.replies[path].(error); ok {
		return e
	}
	if out != nil {
		return json.Unmarshal(encoded(m.t, m.replies[path]), out)
	}
	return nil
}

func encoded(t *testing.T, v any) []byte {
	t.Helper()
	buf, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return buf
}

func TestList(t *testing.T) {
	api := mock{t: t, replies: map[string]any{
		"/inbounds/list": []object{
			{"id": 1, "nodeId": 8, "remark": "jp", "port": 8443, "up": int64(1)<<54 + 1,
				"settings":       object{"clients": []object{{"email": "secret1"}, {"email": "secret2"}}},
				"streamSettings": object{"network": "tcp", "security": "reality", "privateKey": "secret3"}},
			{"id": 2, "nodeId": nil, "settings": object{"clients": []object{{"id": "secret4"}}},
				"streamSettings": object{"network": "ws", "security": "tls"}},
			{"id": 3, "settings": "{broken", "clientStats": []object{{"uuid": "secret5"}}},
			{"id": 4, "settings": `{"clients":[{"id":"secret6"}]}`, "streamSettings": `{"network":"ws","security":"tls"}`},
		},
	}}
	got, err := List(t.Context(), &api)
	if err != nil || len(got) != 4 {
		t.Fatal(got, err)
	}
	if got[0].Up != (1<<54)+1 || got[0].NodeID != 8 || got[0].Clients != 2 || got[0].Security != "reality" ||
		got[1].NodeID != 0 || got[1].Network != "ws" || got[1].Clients != 1 || got[2].Clients != 1 ||
		got[3].Network != "" || got[3].Clients != 0 {
		t.Fatalf("unexpected projection %+v", got)
	}
	assertRedacted(t, got)
}

func assertRedacted(t *testing.T, value any) {
	t.Helper()
	body := string(encoded(t, value))
	for _, term := range []string{"secret", "clientStats", "private-user"} {
		if strings.Contains(body, term) {
			t.Fatalf("sensitive data in result: %s", term)
		}
	}
}

func TestInvalidInputsNeverWrite(t *testing.T) {
	api := mock{t: t}
	if Delete(t.Context(), &api, -1) == nil || SetEnabled(t.Context(), &api, 0, true) == nil || len(api.calls) != 0 {
		t.Fatal(api.calls)
	}
	failure := errors.New("API unavailable")
	api.replies = map[string]any{"/server/getNewVlessEnc": failure}
	err := Create(t.Context(), &api, example())
	if !errors.Is(err, failure) || len(api.calls) != 1 {
		t.Fatal(err, api.calls)
	}
}

func TestToggleAndDelete(t *testing.T) {
	api := mock{t: t, replies: map[string]any{"/inbounds/get/8": object{"id": 8, "nodeId": nil}}}
	if err := SetEnabled(t.Context(), &api, 8, false); err != nil || api.last["enable"] != false || len(api.last) != 1 {
		t.Fatal(err, api.last)
	}
	if err := Delete(t.Context(), &api, 8); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(api.calls, []string{"GET /inbounds/get/8", "POST /inbounds/setEnable/8", "GET /inbounds/get/8", "POST /inbounds/del/8"}) {
		t.Fatal(api.calls)
	}
	api.calls = nil
	api.replies["/inbounds/get/8"] = object{"id": 8, "nodeId": 5}
	if SetEnabled(t.Context(), &api, 8, false) == nil || Delete(t.Context(), &api, 8) == nil ||
		!reflect.DeepEqual(api.calls, []string{"GET /inbounds/get/8", "GET /inbounds/get/8"}) {
		t.Fatal("remote mirrors must not be toggled or deleted", api.calls)
	}
}

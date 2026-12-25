package main

import (
	"crypto/mlkem"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestPreview is an opt-in, disposable UI sandbox. No credentials or data
// from a normal installation are used. Start with SAS_PREVIEW=1 and
// go test -run '^TestPreview$' -count=1 -v -timeout 31m .
func TestPreview(t *testing.T) {
	if os.Getenv("SAS_PREVIEW") != "1" {
		t.Skip("manual local browser preview")
	}
	t.Setenv("SAS_KEY_FILE", "")
	v, err := openVault(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer v.db.Close()
	mock := httptest.NewServer(previewPanels())
	defer mock.Close()
	for i, name := range []string{"香港", "东京", "新加坡"} {
		t.Logf("%s %s/%c   API token: test-admin", name, mock.URL, 'a'+i)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:18651")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("UI http://%s (temporary database)", ln.Addr())
	s := &http.Server{Handler: newServer(v).handler(), ReadHeaderTimeout: 5 * time.Second}
	stop := time.AfterFunc(30*time.Minute, func() { _ = s.Close() })
	defer stop.Stop()
	if err := s.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		t.Fatal(err)
	}
}

type previewRow = map[string]any

func previewVlessAuth() previewRow {
	key, err := mlkem.GenerateKey768()
	if err != nil {
		panic(err)
	}
	return previewRow{
		"id":         "mlkem768_random",
		"decryption": "mlkem768x25519plus.random.600s." + base64.RawURLEncoding.EncodeToString(key.Bytes()),
		"encryption": "mlkem768x25519plus.random.0rtt." + base64.RawURLEncoding.EncodeToString(key.EncapsulationKey().Bytes()),
	}
}

func previewKey(size int) string {
	b := make([]byte, size)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func previewPanels() http.Handler {
	type host struct {
		guid     string
		inbounds map[int]previewRow
		clients  previewClients
		template previewRow
	}
	hosts := map[string]*host{}
	for i, name := range []string{"HK · Central", "JP · Tokyo", "SG · Marina"} {
		h := &host{
			guid:     fmt.Sprintf("ea7b871f-c1ce-4cb8-8a50-%012d", i+1),
			clients:  make(previewClients),
			template: previewRow{"outbounds": []previewRow{{"tag": "direct", "protocol": "freedom", "settings": previewRow{}}, {"tag": "alternate", "protocol": "freedom", "settings": previewRow{}}, {"tag": "blocked", "protocol": "blackhole"}}, "routing": previewRow{"rules": []any{}}},
			inbounds: map[int]previewRow{},
		}
		h.inbounds[i+1] = previewRow{"id": i + 1, "port": 443 + i, "remark": name, "protocol": "vless", "tag": fmt.Sprintf("inbound-%d", 443+i),
			"enable": true, "settings": previewRow{"decryption": "none", "clients": []any{}}, "sniffing": previewRow{"enabled": false},
			"shareAddrStrategy": "custom", "shareAddr": fmt.Sprintf("server%d.example.com", i+1),
			"streamSettings": previewRow{"network": "tcp", "security": "reality", "realitySettings": previewRow{"target": "www.example.org:443", "serverNames": []string{"www.example.org"}, "settings": previewRow{"fingerprint": "edge"}}}}
		if i == 0 {
			auth := previewVlessAuth()
			h.inbounds[1]["settings"] = previewRow{
				"clients": []any{}, "testseed": []int{900, 500, 900, 256},
				"decryption": auth["decryption"], "encryption": auth["encryption"],
			}
		}
		hosts[string(rune('a'+i))] = h
	}
	var mu sync.Mutex
	nextID := 10
	rows := func(table map[int]previewRow) []previewRow {
		out := []previewRow{}
		for _, id := range slices.Sorted(maps.Keys(table)) {
			out = append(out, table[id])
		}
		return out
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-admin" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		key, path, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/panel/api/")
		h := hosts[key]
		if !ok || h == nil {
			http.NotFound(w, r)
			return
		}
		if path == "xray/update" {
			if r.ParseForm() != nil {
				http.Error(w, "form", 400)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if json.Unmarshal([]byte(r.Form.Get("xraySetting")), &h.template) != nil {
				http.Error(w, "template", 400)
				return
			}
			respond(w, 200, previewRow{"success": true})
			return
		}
		req := previewRow{}
		if r.ContentLength > 0 && (json.NewDecoder(r.Body).Decode(&req) != nil || req == nil) {
			w.WriteHeader(400)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		reply := func(obj any) { respond(w, 200, previewRow{"success": true, "msg": "", "obj": obj}) }
		if strings.HasPrefix(path, "clients/") {
			h.clients.request(w, r, path, req, h.inbounds, reply)
			return
		}
		last := strings.LastIndexByte(path, '/') + 1
		id, err := strconv.Atoi(path[last:])
		if err == nil && last > 0 {
			path = path[:last-1]
		}
		var result any
		switch path {
		case "xray/":
			raw, _ := json.Marshal(previewRow{"xraySetting": h.template, "inboundTags": []string{}})
			result = string(raw)
		case "xray/getOutboundsTraffic":
			result = []any{}
		case "server/status":
			result = previewRow{"panelGuid": h.guid, "panelVersion": "v3.12.0", "cpu": 2.6, "xray": previewRow{"state": "running", "version": "26.11.9"}}
		case "server/getNewX25519Cert":
			result = previewRow{"publicKey": previewKey(32), "privateKey": "test-" + random(16)}
		case "server/getNewmldsa65":
			result = previewRow{"seed": "mock-" + random(16), "verify": previewKey(1952)}
		case "server/getNewVlessEnc":
			result = previewRow{"auths": []any{previewVlessAuth()}}
		case "realityWatch/status":
			result = previewRow{"auto": false, "spares": []string{}}
		case "inbounds/list", "inbounds/get", "inbounds/add", "inbounds/update", "inbounds/del", "inbounds/setEnable":
			switch path {
			case "inbounds/list":
				result = h.clients.withGrants(rows(h.inbounds))
			case "inbounds/get":
				if row := h.inbounds[id]; row != nil {
					result = h.clients.withGrants([]previewRow{row})[0]
				}
			case "inbounds/del":
				delete(h.inbounds, id)
			case "inbounds/setEnable":
				if h.inbounds[id] == nil {
					http.NotFound(w, r)
					return
				}
				h.inbounds[id]["enable"] = req["enable"]
			case "inbounds/add", "inbounds/update":
				if path == "inbounds/add" {
					nextID++
					id = nextID
				}
				delete(req, "nodeId")
				req["id"] = id
				if req["tag"] == nil {
					req["tag"] = fmt.Sprint("inbound-", req["port"])
				}
				h.inbounds[id] = req
				result = req
			}
		default:
			http.NotFound(w, r)
			return
		}
		reply(result)
	})
}

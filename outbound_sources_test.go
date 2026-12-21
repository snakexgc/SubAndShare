package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestSourceURLs(t *testing.T) {
	for _, raw := range []string{
		"https://example.com:99999", "http://localhost:2048/a", "file:///local", "http://127.0.0.1",
		"https://user:pass@example.org", "http://[::ffff:127.0.0.1]", "http://127.1", "http://100.64.0.2",
		"http://[fe80::2]", "https://[fc00::1]", "http://metadata.local", "http://127.0.0.1.",
		"https://10.1.2.3", "https://169.254.169.254", "https://192.168.0.1", "http://172.31.0.2",
	} {
		if sourceHost(raw) != "" {
			t.Errorf("unexpected public subscription host for %q", raw)
		}
	}
	if sourceHost("https://example.org:443/a+b?token=x&path=2") != "example.org:443" || sourceHost("http://[2606:4700:4700::1111]/") == "" {
		t.Fatal("public URL rejected")
	}
}

func TestOutboundSourceManagement(t *testing.T) {
	const address = "https://feed.example.org/hidden-value?key=private&filter=a+b"
	var mu sync.Mutex
	var sent []string
	preview := previewPanels()
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, sourceAPI) {
			preview.ServeHTTP(w, r)
			return
		}
		suffix, ok := strings.CutPrefix(r.URL.Path, "/b/panel/api"+sourceAPI)
		if !ok || r.Header.Get("Authorization") != "Bearer test-admin" {
			t.Error("unexpected panel")
			http.NotFound(w, r)
			return
		}
		reply := func(obj any) { respond(w, 200, jsonObj{"success": true, "obj": obj}) }
		if r.Method == "GET" && suffix == "" {
			reply([]jsonObj{
				{"id": 3, "url": address, "enabled": true, "userAgent": "SAS-test", "lastError": "hidden-value", "updateInterval": 600, "outboundCount": 4},
				{"id": 6, "url": address, "enabled": true, "allowInsecure": true, "updateInterval": 600},
			})
			return
		}
		if r.Method != "POST" {
			t.Error("unexpected method")
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		sent = append(sent, suffix)
		switch suffix {
		case "", "/3", "/parse":
			if r.PostFormValue("url") != address || r.PostFormValue("allowInsecure") != "false" || r.PostFormValue("allowPrivate") != "false" || r.PostFormValue("userAgent") != "SAS-test" || r.PostFormValue("updateInterval") != "600" {
				t.Error("wrong outbound source form")
			}
			switch suffix {
			case "":
				reply(jsonObj{"id": 10})
			case "/3":
				if r.PostFormValue("enabled") != "false" {
					t.Error("missing enabled=false")
				}
				reply("")
			case "/parse":
				reply([]jsonObj{{"protocol": "vless", "tag": "source-east", "settings": "hidden-value"}})
			}
		case "/3/move":
			if r.PostFormValue("dir") != "down" {
				t.Error("wrong move form")
			}
			reply("")
		case "/3/refresh", "/3/del":
			reply("")
		case "/10/refresh":
			respond(w, 200, jsonObj{"success": false, "msg": "hidden-value"})
		default:
			t.Error("unexpected source API")
			http.NotFound(w, r)
		}
	}))
	request := jsonObj{"machineId": ids[1]}
	run := func(action string, ok bool) jsonObj {
		t.Helper()
		raw, _ := json.Marshal(request)
		value, err := s.manage(t.Context(), c, "outboundSource"+action, raw)
		if (err == nil) != ok {
			t.Fatalf("%s: %v", action, err)
		}
		data, _ := json.Marshal(value)
		if strings.Contains(string(data), "hidden-value") || strings.Contains(string(data), "key=private") {
			t.Fatal("credential or upstream error leaked")
		}
		obj, _ := value.(jsonObj)
		return obj
	}
	list := run("List", true)
	if rows := list["items"].([]jsonObj); len(rows) != 2 || rows[0]["host"] != "feed.example.org" || rows[0]["count"] != 4 || rows[1]["restricted"] != true {
		t.Fatal("incorrect summary")
	}
	request["id"] = 3
	request["version"] = "stale"
	run("Delete", false)
	request["version"] = list["version"]
	request["dir"] = "down"
	run("Move", true)
	run("Refresh", true)
	run("Toggle", true)
	request["input"] = sourceInput{UserAgent: "SAS-test", UpdateInterval: 600}
	run("Save", true)
	if run("Preview", true)["items"] == nil {
		t.Fatal("preview empty")
	}
	run("Delete", true)
	request["id"] = 6
	run("Refresh", false)
	request["id"] = 0
	request["input"] = sourceInput{URL: address, UserAgent: "SAS-test", UpdateInterval: 600, Enabled: true}
	if run("Save", true)["warning"] == nil {
		t.Fatal("missing warning on failed first refresh")
	}
	request["input"] = jsonObj{"url": address, "allowPrivate": true}
	run("Save", false)
	request["input"] = jsonObj{"url": "http://localhost:2053/"}
	run("Preview", false)
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(sent, []string{"/3/move", "/3/refresh", "/3", "/3", "/parse", "/3/del", "", "/10/refresh"}) {
		t.Fatalf("unexpected mutation sequence: %v", sent)
	}
}

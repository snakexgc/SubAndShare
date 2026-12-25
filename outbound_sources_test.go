package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

func TestSourceTagsRespectOrderAndFilteredEntries(t *testing.T) {
	sources := []panelSource{
		{ID: 1, sourceInput: sourceInput{Enabled: true}, OutboundCount: 2},
		{ID: 2, sourceInput: sourceInput{Enabled: true, Prepend: true}, OutboundCount: 2},
		{ID: 3, OutboundCount: 4},
		{ID: 4, sourceInput: sourceInput{Enabled: true}, OutboundCount: 1},
	}
	tags := []string{"a", "b", "c", "d", "e"}
	if got := sourceTags(sources, 1, tags); !slices.Equal(got, tags[2:4]) {
		t.Fatal("wrong source after prepending", got)
	}
	// If a stored entry was dropped, its source is unknown. Check all
	// possible positions of the affected source, but exclude certain siblings.
	if got := sourceTags(sources, 1, tags[:4]); !slices.Equal(got, tags[1:4]) {
		t.Fatal("missed a possibly referenced tag", got)
	}
	if got := sourceTags(sources, 3, tags); len(got) != 0 {
		t.Fatal("disabled source owns active tags", got)
	}
}

func TestSourceChangesApplyOnlyNewRuntimeOutbounds(t *testing.T) {
	const sourceURL = "https://feed.example.org/key"
	original := sourceInput{URL: sourceURL, Enabled: true, UpdateInterval: 600, TagPrefix: "shared-"}
	prepend, renamed, metadata, samePrefix := original, original, original, original
	prepend.Prepend, renamed.TagPrefix, metadata.Remark, samePrefix.TagPrefix = true, "new-", "changed", "shared"
	alpha := jsonObj{"tag": "shared-a", "protocol": "socks", "settings": jsonObj{"password": "original"}}
	beta := jsonObj{"tag": "shared-b", "protocol": "socks"}
	updated := jsonObj{"tag": "shared-a", "protocol": "socks", "settings": jsonObj{"password": "updated"}}
	current := []jsonObj{alpha, beta}
	for _, tc := range []struct {
		name, action, path string
		input              sourceInput
		after              []jsonObj
		protected          string
		manualRoute        string
		block, apply, warn bool
	}{
		{name: "changed credentials", action: "Refresh", path: "/1/refresh", after: []jsonObj{updated, beta}, protected: "shared-a", apply: true},
		{name: "same credentials", action: "Refresh", path: "/1/refresh", after: current},
		{name: "provider dropped a target", action: "Refresh", path: "/1/refresh", after: []jsonObj{beta}, protected: "shared-a", warn: true},
		{name: "priority", action: "Move", path: "/1/move", after: []jsonObj{beta, alpha}, apply: true},
		{name: "before manual", action: "Save", path: "/1", input: prepend, after: current, apply: true},
		{name: "metadata only", action: "Save", path: "/1", input: metadata, after: current},
		{name: "equivalent prefix", action: "Save", path: "/1", input: samePrefix, protected: "shared-a", after: current},
		{name: "delete unrelated", action: "Delete", path: "/1/del", protected: "shared-b", after: []jsonObj{beta}, apply: true},
		{name: "disable", action: "Toggle", path: "/1", after: []jsonObj{beta}, apply: true},
		{name: "protected disable", action: "Toggle", path: "/1", protected: "shared-a", block: true},
		{name: "protected rename", action: "Save", path: "/1", input: renamed, protected: "shared-a", block: true},
		{name: "protected delete", action: "Delete", path: "/1/del", protected: "shared-a", block: true},
		{name: "referenced by a panel route", action: "Delete", path: "/1/del", manualRoute: "shared-a", block: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes, applies atomic.Int32
			preview := previewPanels()
			sources := []panelSource{
				{ID: 1, sourceInput: original, OutboundCount: 1},
				{ID: 2, sourceInput: original, OutboundCount: 1},
			}
			s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path, ok := strings.CutPrefix(r.URL.Path, "/a/panel/api/xray/")
				if !ok {
					preview.ServeHTTP(w, r)
					return
				}
				reply := func(o any) { respond(w, 200, jsonObj{"success": true, "obj": o}) }
				switch path {
				case "outbound-subs":
					reply(sources)
				case "outbound-subs" + tc.path:
					writes.Add(1)
					reply(nil)
				case "":
					active, revision := current, "old"
					if writes.Load() != 0 {
						active, revision = tc.after, "new"
					}
					template := jsonObj{"revision": revision, "outbounds": []jsonObj{{"tag": "direct", "protocol": "freedom"}}}
					if tc.manualRoute != "" {
						template["routing"] = jsonObj{"rules": []jsonObj{{"outboundTag": tc.manualRoute}}}
					}
					raw, _ := json.Marshal(jsonObj{"xraySetting": template, "subscriptionOutbounds": active, "outboundTestUrl": "https://example.org/test"})
					reply(string(raw))
				case "update":
					applies.Add(1)
					cfg := r.PostFormValue("xraySetting")
					if !strings.Contains(cfg, `"revision":"new"`) || strings.Contains(cfg, "shared-") || r.PostFormValue("outboundTestUrl") != "https://example.org/test" {
						t.Error("applied a stale template, copied generated credentials or lost test URL")
					}
					reply(nil)
				default:
					t.Error("unexpected API", path)
					http.NotFound(w, r)
				}
			}))
			if tc.protected != "" {
				c.Profiles[0].Edges = []linkEdge{{MachineID: ids[1], ExitID: ids[0], OutboundTag: tc.protected}}
			}
			version, _ := sourceList(ids[0], sources)
			req, _ := json.Marshal(jsonObj{"machineId": ids[0], "version": version, "id": 1, "dir": "down", "input": tc.input})
			result, err := s.manage(t.Context(), c, "outboundSource"+tc.action, req)
			info, _ := result.(jsonObj)
			if (err != nil) != tc.block || (info["warning"] != nil) != tc.warn || (writes.Load() == 0) != tc.block || writes.Load() > 1 || (applies.Load() == 1) != tc.apply || applies.Load() > 1 {
				t.Fatalf("unexpected result %v error %v writes %d applies %d", result, err, writes.Load(), applies.Load())
			}
		})
	}
}

func TestLostSourceCreateAndDeferredApply(t *testing.T) {
	var creates, reads, refreshes, applies atomic.Int32
	preview := previewPanels()
	input := sourceInput{URL: "https://example.org/hidden-feed", Enabled: true, UpdateInterval: 600}
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, ok := strings.CutPrefix(r.URL.Path, "/a/panel/api/xray/")
		if !ok {
			preview.ServeHTTP(w, r)
			return
		}
		reply := func(o any) { respond(w, 200, jsonObj{"success": true, "obj": o}) }
		switch path {
		case "outbound-subs":
			if r.Method == "POST" {
				creates.Add(1)
				http.Error(w, "lost receipt", 503)
				return
			}
			var rows []panelSource
			if creates.Load() > 0 {
				if reads.Add(1) == 1 {
					http.Error(w, "temporarily unavailable", 503)
					return
				}
				rows = append(rows, panelSource{ID: 42, sourceInput: input})
			}
			reply(rows)
		case "outbound-subs/42/refresh":
			refreshes.Add(1)
			reply(nil)
		case "":
			var entries []jsonObj
			if refreshes.Load() > 0 {
				entries = []jsonObj{{"tag": "sub1-origin", "protocol": "socks"}}
			}
			raw, _ := json.Marshal(jsonObj{"xraySetting": jsonObj{"outbounds": []any{}}, "subscriptionOutbounds": entries})
			reply(string(raw))
		case "update":
			if applies.Add(1) <= 2 {
				http.Error(w, "reload failed", 503)
				return
			}
			reply(nil)
		default:
			t.Error("unexpected API", path)
			http.NotFound(w, r)
		}
	}))
	version, _ := sourceList(ids[0], nil)
	req, _ := json.Marshal(jsonObj{"machineId": ids[0], "version": version, "input": input})
	result, err := s.manage(t.Context(), c, "outboundSourceSave", req)
	info, _ := result.(jsonObj)
	if err != nil || info["warning"] == nil || !slices.Equal(c.PendingApply, []string{ids[0]}) || applies.Load() != 2 {
		t.Fatal("failed apply did not queue a retry", err)
	}
	s = newServer(s.vault)
	s.retryPending(t.Context())
	fresh, err := s.load()
	if err != nil || len(fresh.PendingApply) != 0 || creates.Load() != 1 || refreshes.Load() != 1 || applies.Load() != 3 {
		t.Fatal("retry failed to apply or replayed a source write", err)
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

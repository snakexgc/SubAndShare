package main

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestMachineVersionAccess(t *testing.T) {
	f := newMembers(t)
	m := f.hosts[0]
	c := recoveryConfig(t, f.server)
	c.Machines[0].GUID = "replaced"
	if err := f.save(c); err != nil {
		t.Fatal(err)
	}
	user := memberLogin(t, f.handler, nil, f.first)
	for action, req := range map[string]jsonObj{
		"machineVersions":      {"id": m, "component": "panel"},
		"machineVersionApply":  {"id": m, "component": "xray", "current": "26.11.9", "target": "v26.12.1"},
		"machineVersionStatus": {"id": m},
	} {
		checkAPI(t, f.handler, nil, action, req, 401)
		checkAPI(t, f.handler, user, action, req, 401)
		rec := checkAPI(t, f.handler, f.manager, action, req, 400)
		if !strings.Contains(rec.Body.String(), "GUID") {
			t.Fatalf("%s skipped panel identity verification: %s", action, rec.Body)
		}
	}
	req := jsonObj{"component": "xray", "items": []jsonObj{{"id": m, "current": "26.11.9", "target": "v26.12.1"}}}
	checkAPI(t, f.handler, nil, "machineVersionBatchApply", req, 401)
	checkAPI(t, f.handler, user, "machineVersionBatchApply", req, 401)
	rec := checkAPI(t, f.handler, f.manager, "machineVersionBatchApply", req, 200)
	if !strings.Contains(rec.Body.String(), "GUID") || !strings.Contains(rec.Body.String(), `"accepted":false`) {
		t.Fatal("batch skipped panel identity verification")
	}
}

func TestMachineVersionBatch(t *testing.T) {
	const action = "machineVersionBatchApply"
	const firstRun, secondRun = "1735689600123456788", "1735689600123456789"
	mock := previewPanels()
	var calls, installs, upgrades atomic.Int32
	barrier := make(chan struct{})
	s, _, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, path, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/panel/api/server/")
		reply := func(obj any) { respond(w, 200, jsonObj{"success": true, "obj": obj}) }
		if path == "" || path == "status" {
			mock.ServeHTTP(w, r)
			return
		}
		calls.Add(1)
		switch r.Method + " " + path {
		case "GET getPanelUpdateInfo":
			channel, latest := "stable", "v3.12.1"
			if host == "b" {
				channel, latest = "dev", "dev+1234abcd"
			}
			reply(jsonObj{"currentVersion": "3.12.0", "channel": channel, "latestVersion": latest, "updateAvailable": true})
		case "POST updatePanel":
			upgrades.Add(1)
			if r.PostFormValue("dev") != strconv.FormatBool(host == "b") {
				t.Error("wrong per-panel channel")
			}
			reply(jsonObj{"runId": map[string]string{"a": firstRun, "b": secondRun}[host]})
		case "GET getXrayVersion":
			reply([]string{map[string]string{"a": "v26.12.1", "b": "26.12.1", "c": "v26.11.9"}[host]})
		case "POST installXray/26.12.1", "POST installXray/v26.12.1":
			if host == "c" || (host == "a") != strings.Contains(path, "/v") {
				t.Errorf("incorrect installation tag for %s: %s", host, path)
			}
			if installs.Add(1) == 2 {
				close(barrier)
			}
			select {
			case <-barrier:
			case <-time.After(3 * time.Second):
				t.Error("independent installations did not overlap")
			}
			if host == "b" {
				respond(w, 200, jsonObj{"success": false, "msg": "failed the config check: private-config"})
				return
			}
			reply(nil)
		default:
			t.Errorf("unexpected panel request: %s %s", r.Method, path)
			w.WriteHeader(404)
		}
	}))
	h := s.handler()
	admin := adminCookie(t, h, "setup", testAdminPassword)
	xray := func(id, target string) jsonObj {
		return jsonObj{"id": id, "current": "26.11.9", "target": target}
	}
	a, b, c := xray(ids[0], "26.12.1"), xray(ids[1], "v26.12.1"), xray(ids[2], "v26.12.1")
	// A malformed later item must prevent any write to earlier valid hosts.
	for _, items := range [][]jsonObj{
		{}, {a, a}, {a, nil}, {a, xray("", "v26.12.1")}, {a, {"id": ids[1], "target": "v26.12.1"}},
		{a, xray(ids[1], "v26.12.2")}, {a, xray(ids[1], "v26.12.1?bad")},
		{a, b, c, xray("d", "26.12.1"), xray("e", "26.12.1")},
	} {
		checkAPI(t, h, admin, action, jsonObj{"component": "xray", "items": items}, 400)
	}
	for _, component := range []string{"panel", "invalid"} {
		checkAPI(t, h, admin, action, jsonObj{"component": component, "items": []jsonObj{a}}, 400)
	}
	if calls.Load() != 0 {
		t.Fatal("malformed batch reached version API")
	}
	apply := func(component string, items ...jsonObj) []jsonObj {
		t.Helper()
		rec := checkAPI(t, h, admin, action, jsonObj{"component": component, "items": items}, 200)
		var result struct{ Items []jsonObj }
		if json.Unmarshal(rec.Body.Bytes(), &result) != nil || len(result.Items) != len(items) || strings.Contains(rec.Body.String(), "private-config") {
			t.Fatal("invalid batch response or unsanitized remote error")
		}
		for i, item := range result.Items {
			if item["id"] != items[i]["id"] || item["accepted"] != (item["error"] == nil) || item["unconfirmed"] != nil {
				t.Fatal("missing or misordered per-server outcome", item)
			}
		}
		return result.Items
	}
	core := apply("xray", b, c, a, xray("removed", "26.12.1"))
	if installs.Load() != 2 || core[0]["accepted"] != false || core[1]["accepted"] != false ||
		core[2]["accepted"] != true || core[3]["accepted"] != false {
		t.Fatal("failed, unavailable or removed servers affected another install", core)
	}
	panels := apply("panel",
		jsonObj{"id": ids[1], "current": "v3.12.0", "channel": "dev", "target": "dev+1234abcd"},
		jsonObj{"id": ids[2], "current": "v3.12.0", "channel": "stable", "target": "v3.12.2"},
		jsonObj{"id": ids[0], "current": "v3.12.0", "channel": "stable", "target": "v3.12.1"})
	if upgrades.Load() != 2 || panels[0]["runId"] != secondRun || panels[1]["accepted"] != false || panels[2]["runId"] != firstRun {
		t.Fatal("wrong run IDs or ignored stale panel version", panels)
	}
}

func TestMachineVersionBatchUnconfirmed(t *testing.T) {
	mock := previewPanels()
	var writes atomic.Int32
	s, _, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getPanelUpdateInfo"):
			respond(w, 200, jsonObj{"success": true, "obj": jsonObj{
				"channel": "stable", "currentVersion": "3.12.0", "latestVersion": "v3.13.0", "updateAvailable": true,
			}})
		case strings.HasSuffix(r.URL.Path, "/getXrayVersion"):
			respond(w, 200, jsonObj{"success": true, "obj": []string{"v26.12.22"}})
		case r.Method == "POST":
			writes.Add(1)
			switch r.URL.Path {
			case "/a/panel/api/server/updatePanel":
				respond(w, 200, jsonObj{"success": true, "obj": jsonObj{"runId": ""}})
			case "/a/panel/api/server/installXray/v26.12.22":
				panic(http.ErrAbortHandler) // response lost after dispatch
			case "/b/panel/api/server/updatePanel":
				http.Error(w, "private-config", 502)
			case "/b/panel/api/server/installXray/v26.12.22":
				respond(w, 200, jsonObj{"unexpected": "private-config"})
			default:
				w.WriteHeader(403)
			}
		default:
			mock.ServeHTTP(w, r)
		}
	}))
	h := s.handler()
	admin := adminCookie(t, h, "setup", testAdminPassword)
	for _, component := range []string{"panel", "xray"} {
		var items []jsonObj
		for _, id := range ids {
			item := jsonObj{"id": id, "current": "26.11.9", "target": "v26.12.22"}
			if component == "panel" {
				item["current"], item["target"], item["channel"] = "v3.12.0", "v3.13.0", "stable"
			}
			items = append(items, item)
		}
		rec := checkAPI(t, h, admin, "machineVersionBatchApply", jsonObj{"component": component, "items": items}, 200)
		var result struct{ Items []jsonObj }
		if json.Unmarshal(rec.Body.Bytes(), &result) != nil || len(result.Items) != 3 || strings.Contains(rec.Body.String(), "private-config") {
			t.Fatal("invalid or unsanitized failure response")
		}
		for i, item := range result.Items {
			if item["accepted"] != false || item["error"] == nil || (item["unconfirmed"] == true) != (i < 2) {
				t.Errorf("wrong %s outcome for host %d: %v", component, i, item)
			}
		}
	}
	if writes.Load() != 6 {
		t.Fatal("unexpected write retries")
	}
}

func TestMachineVersions(t *testing.T) {
	const runID = "1735689600123456789"
	const unsafeTag = "v26.12.1?other"
	mock := previewPanels()
	var panelReads, xrayReads, polls, upgrades, installs atomic.Int32
	var dev, noUpdate atomic.Bool
	s, _, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply := func(obj any) { respond(w, 200, jsonObj{"success": true, "obj": obj}) }
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /b/panel/api/server/getPanelUpdateInfo":
			panelReads.Add(1)
			channel, latest := "stable", "v3.12.1"
			if dev.Load() {
				channel, latest = "dev", "dev+1234abcd"
			}
			reply(jsonObj{"currentVersion": "3.12.0", "channel": channel, "latestVersion": latest, "updateAvailable": !noUpdate.Load()})
		case "GET /b/panel/api/server/getXrayVersion":
			xrayReads.Add(1)
			reply([]string{"v26.12.1", unsafeTag, "26.12.1", "v26.11.9", "v26.10.29"})
		case "POST /b/panel/api/server/updatePanel":
			upgrades.Add(1)
			if r.PostFormValue("dev") != strconv.FormatBool(dev.Load()) {
				t.Error("update did not pin the confirmed channel")
			}
			reply(jsonObj{"runId": runID})
		case "POST /b/panel/api/server/installXray/v26.10.29":
			installs.Add(1)
			reply(nil)
		case "POST /b/panel/api/server/installXray/v26.12.1":
			installs.Add(1)
			respond(w, 200, jsonObj{"success": false, "msg": "failed the config check: private-config"})
		case "GET /b/panel/api/server/getUpdateStatus":
			switch polls.Add(1) {
			case 1:
				// Only the last digit differs. Parsing either ID as a float loses it.
				reply(jsonObj{"runId": "1735689600123456788", "state": "success"})
			case 2:
				reply(jsonObj{"runId": runID, "state": "failed", "exitCode": 9})
			default:
				reply(jsonObj{"runId": runID, "state": "success"})
			}
		default:
			if r.Method != "GET" {
				t.Errorf("unexpected write: %s %s", r.Method, r.URL)
			}
			mock.ServeHTTP(w, r)
		}
	}))
	h := s.handler()
	admin := adminCookie(t, h, "setup", testAdminPassword)
	call := func(action string, req jsonObj, status int) jsonObj {
		t.Helper()
		req["id"] = ids[1]
		rec := checkAPI(t, h, admin, action, req, status)
		var result jsonObj
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	state := call("state", jsonObj{}, 200)
	if state["machines"].([]any)[1].(jsonObj)["xrayVersion"] != "26.11.9" || panelReads.Load()+xrayReads.Load() != 0 {
		t.Fatal("server inventory should expose the running core without querying releases")
	}
	p := call("machineVersions", jsonObj{"component": "panel"}, 200)
	info := p["panel"].(jsonObj)
	if p["version"] != "v3.12.0" || info["channel"] != "stable" || info["latestVersion"] != "v3.12.1" ||
		info["updateAvailable"] != true || panelReads.Load() != 1 || xrayReads.Load() != 0 {
		t.Fatal("unexpected panel preview", p)
	}
	x := call("machineVersions", jsonObj{"component": "xray"}, 200)
	if x["xrayVersion"] != "26.11.9" || x["xray"] != "running" || panelReads.Load() != 1 ||
		!reflect.DeepEqual(x["xrayVersions"], []any{"v26.12.1", "v26.11.9", "v26.10.29"}) {
		t.Fatal("unexpected core preview", x)
	}
	apply := func(component, from, target, channel string, want int) jsonObj {
		t.Helper()
		return call("machineVersionApply", jsonObj{"component": component, "current": from, "target": target, "channel": channel}, want)
	}
	apply("panel", "v3.11.0", "v3.12.1", "stable", 400)
	apply("panel", "v3.12.0", "v3.12.2", "stable", 400)
	apply("panel", "v3.12.0", "v3.12.1", "dev", 400)
	noUpdate.Store(true)
	apply("panel", "v3.12.0", "v3.12.1", "stable", 400)
	noUpdate.Store(false)
	apply("xray", "26.10.29", "v26.12.1", "", 400)
	for _, target := range []string{unsafeTag, "latest", "v26.11.9", "v26.12.2"} {
		apply("xray", "26.11.9", target, "", 400)
	}
	call("machineVersionStatus", jsonObj{"runId": "bad-id"}, 400)
	if upgrades.Load()+installs.Load() != 0 {
		t.Fatal("invalid request modified a server")
	}
	if apply("xray", "26.11.9", "v26.10.29", "", 200)["accepted"] != true || installs.Load() != 1 {
		t.Fatal("listed Xray downgrade failed")
	}
	status := func(id string) jsonObj { return call("machineVersionStatus", jsonObj{"runId": id}, 200) }
	if got := status(""); got["xrayVersion"] != "26.11.9" || polls.Load() != 0 {
		t.Fatal("core status requested panel update progress", got)
	}
	result := apply("panel", "v3.12.0", "v3.12.1", "stable", 200)
	if result["runId"] != runID || result["accepted"] != true || status(runID)["updateState"] != "pending" {
		t.Fatal("lost task ID or accepted a stale update result", result)
	}
	if failed := status(runID); failed["updateState"] != "failed" || failed["exitCode"] != float64(9) {
		t.Fatal("missing failure details", failed)
	}
	dev.Store(true)
	apply("panel", "v3.12.0", "dev+1234abcd", "dev", 200)
	reads := panelReads.Load() + xrayReads.Load()
	if status(runID)["updateState"] != "success" || upgrades.Load() != 2 || installs.Load() != 1 ||
		panelReads.Load()+xrayReads.Load() != reads {
		t.Fatal("polling must only read running versions and task status")
	}
	rejected := apply("xray", "26.11.9", "v26.12.1", "", 400)
	if msg, _ := rejected["error"].(string); installs.Load() != 2 || !strings.Contains(msg, "配置") || strings.Contains(msg, "private-config") {
		t.Fatal("unexpected installation count or unfiltered panel error")
	}
}

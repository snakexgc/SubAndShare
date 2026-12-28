package main

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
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

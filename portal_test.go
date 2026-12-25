package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

const testMemberPassword = "local-portal-credentials"

type portalFixture struct {
	*server
	handler       http.Handler
	manager       *http.Cookie
	hosts         []string
	first, second subscriber
}

func newMembers(t *testing.T) portalFixture {
	t.Helper()
	s, c, ids := setupPanels(t, previewPanels())
	applyGraph(t, s, c, []linkEdge{{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"}})

	h := s.handler()
	admin := adminCookie(t, h, "setup", testAdminPassword)
	checkAPI(t, h, admin, "publicURL", jsonObj{"url": "https://sub.example.com"}, 200)
	for i, username := range []string{"lin", "指定用户"} {
		input := userInput{userPolicy: userPolicy{Enable: true, Monthly: i == 0, Total: 1 << 30}}
		body := jsonObj{"profileId": defaultProfile, "input": input}
		if i == 0 {
			body["name"] = "小林"
		}
		inv := issueTestInvite(t, h, admin, body)
		rec := checkAPI(t, h, nil, "register", inv.signup(username), 200)
		requireSessionCookie(t, rec, roleUser)
	}
	stored, err := s.load()
	if err != nil || len(stored.Users) != 2 {
		t.Fatal("missing subscribers")
	}
	if stored.Users[0].Name != "小林" || stored.Users[0].Account.Username != "lin" || stored.Users[1].Name != "指定用户" || stored.Users[1].Account.Username != "指定用户" {
		t.Fatal("display name or account name was not preserved")
	}
	return portalFixture{s, h, admin, ids, stored.Users[0], stored.Users[1]}
}

func loginInput(u subscriber) jsonObj {
	return jsonObj{"username": u.Account.Username, "password": testMemberPassword}
}

func memberLogin(t *testing.T, h http.Handler, previous *http.Cookie, u subscriber) *http.Cookie {
	t.Helper()
	return requireSessionCookie(t, checkAPI(t, h, previous, "login", loginInput(u), 200), "user")
}

func memberView(t *testing.T, h http.Handler, cookie *http.Cookie) portalData {
	t.Helper()
	res := checkAPI(t, h, cookie, "member/me", jsonObj{}, 200)
	var result portalData
	if json.Unmarshal(res.Body.Bytes(), &result) != nil {
		t.Fatal("invalid member data")
	}
	return result
}

func TestPortalPendingRotation(t *testing.T) {
	f := newMembers(t)
	h := f.handler
	checkAPI(t, h, f.manager, "accountRevoke", jsonObj{"id": f.second.ID}, 200)
	checkAPI(t, h, f.manager, "accountSet", jsonObj{"id": f.second.ID, "forAdmin": true}, 200)
	sessions := []*http.Cookie{memberLogin(t, h, nil, f.first), f.manager}
	for i, role := range []string{roleUser, roleAdmin} {
		t.Run(role, func(t *testing.T) {
			cookie := sessions[i]
			before := memberView(t, h, cookie)
			other := memberView(t, h, sessions[1-i])
			c, err := f.load()
			if err != nil {
				t.Fatal(err)
			}
			// Force a panel identity failure after the new key is persisted.
			guid := c.Machines[0].GUID
			c.Machines[0].GUID = "other-panel"
			if err := f.save(c); err != nil {
				t.Fatal(err)
			}
			rec := checkAPI(t, h, cookie, "member/rotate", jsonObj{}, http.StatusAccepted)
			var result jsonObj
			if json.Unmarshal(rec.Body.Bytes(), &result) != nil || len(result) != 1 || result["pending"] != true {
				t.Fatal("saved rotation must expose only its pending state")
			}
			c, err = f.load()
			if err != nil || c.Users[i].Pending != "轮换" || c.Users[i].LastError == "" {
				t.Fatal("rotation was not retained")
			}
			next := c.subscriptionURL(c.Users[i].Key)
			if next == before.Link {
				t.Fatal("old subscription key survived rotation")
			}
			c.Machines[0].GUID = guid
			if err := f.save(c); err != nil {
				t.Fatal(err)
			}
			checkAPI(t, h, cookie, "member/rotate", jsonObj{}, 400)
			for range 2 {
				if role == roleAdmin {
					v := memberView(t, h, cookie)
					if !v.Pending || v.Status != "unavailable" || v.Link != "" || len(v.Nodes) != 0 {
						t.Fatal("pending administrator received a stale grant")
					}
				} else {
					rec := checkAPI(t, h, cookie, "member/me", jsonObj{}, 503)
					var body jsonObj
					if json.Unmarshal(rec.Body.Bytes(), &body) != nil || len(body) != 2 || body["pending"] != true || body["error"] != "正在同步订阅" {
						t.Fatal("pending subscriber received unexpected data")
					}
				}
			}
			if v := memberView(t, h, sessions[1-i]); v.Pending || v.Link != other.Link {
				t.Fatal("unrelated account affected by rotation")
			}
			f.reconcile(t.Context())
			v := memberView(t, h, cookie)
			if v.Pending || v.Link != next || len(v.Nodes) != 1 || v.Nodes[0].Link == "" || v.Nodes[0].Link == before.Nodes[0].Link {
				t.Fatal("background completion did not publish the planned subscription and updated node")
			}
		})
	}
}

func TestPortalAccountLifecycle(t *testing.T) {
	f := newMembers(t)
	h := f.handler
	login := loginInput(f.first)
	checkAPI(t, h, nil, "member/register", login, 404)
	checkAPI(t, h, f.manager, "accountInvite", jsonObj{"id": f.first.ID, "username": "someone", "password": testMemberPassword}, 404)
	checkAPI(t, h, nil, "login", jsonObj{"username": f.first.Name, "password": testMemberPassword}, 400)
	checkAPI(t, h, nil, "login", jsonObj{"username": f.first.Account.Username, "password": "wrong-password"}, 400)
	snapshot := checkAPI(t, h, f.manager, "state", jsonObj{}, 200).Body.String()
	stored, err := f.load()
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(stored)
	if !strings.Contains(snapshot, `"monthly":true`) || !strings.Contains(snapshot, `"username":"lin"`) || !strings.Contains(snapshot, `"portalURL":"https://sub.example.com/"`) {
		t.Fatal("account name, portal URL or monthly grant missing")
	}
	if !strings.Contains(snapshot, `"link":"https://sub.example.com/login?`+f.first.Key+`"`) || !strings.Contains(snapshot, `"link":"https://sub.example.com/login?`+f.second.Key+`"`) {
		t.Fatal("administrator view generated incorrect subscription URLs")
	}
	if strings.Contains(snapshot, testMemberPassword) || bytes.Contains(data, []byte(testMemberPassword)) {
		t.Fatal("plaintext password persisted or returned")
	}
	if !f.first.Account.Active || f.first.Account.Admin || len(f.first.Account.Hash) == 0 || len(f.first.Account.Salt) == 0 || bytes.Equal(f.first.Account.Hash, f.second.Account.Hash) {
		t.Fatal("expected active distinct salted member credentials")
	}
	cookie := memberLogin(t, h, nil, f.first)
	other := memberLogin(t, h, nil, f.first)
	if other.Value == cookie.Value {
		t.Fatal("reused session")
	}
	checkAPI(t, h, cookie, "logout", jsonObj{}, 200)
	checkAPI(t, h, cookie, "member/me", jsonObj{}, 401)
	checkAPI(t, h, other, "member/me", jsonObj{}, 200)
	arg := jsonObj{"id": f.first.ID, "password": "changed-password"}
	checkAPI(t, h, f.manager, "accountPassword", arg, 200)
	checkAPI(t, h, other, "member/me", jsonObj{}, 401)
	checkAPI(t, h, nil, "login", login, 400)
	login["password"] = "changed-password"
	cookie = requireSessionCookie(t, checkAPI(t, h, nil, "login", login, 200), "user")
	arg["username"] = "replacement"
	checkAPI(t, h, f.manager, "accountSet", arg, 400)
	checkAuth(t, h, cookie, "user", false)
	checkAPI(t, h, f.manager, "accountRevoke", jsonObj{"id": f.first.ID}, 200)
	checkAPI(t, h, cookie, "member/me", jsonObj{}, 401)
	checkAPI(t, h, nil, "login", login, 400)
	checkAPI(t, h, f.manager, "accountSet", arg, 400)
	inv := issueTestInvite(t, h, f.manager, jsonObj{"userId": f.first.ID})
	for _, name := range []string{testAdminUsername, strings.ToLower(testAdminUsername), f.second.Account.Username, " trailing "} {
		checkAPI(t, h, nil, "register", inv.signup(name), 400)
	}
	login["username"] = "replacement"
	checkAPI(t, h, nil, "register", jsonObj{"username": login["username"], "password": login["password"], "token": inv.token}, 200)
	checkAPI(t, h, nil, "register", inv.signup("second-account"), 400)
	cookie = requireSessionCookie(t, checkAPI(t, h, nil, "login", login, 200), "user")
	if me := memberView(t, h, cookie); me.Username != "replacement" || me.Link != "https://sub.example.com/login?"+f.first.Key {
		t.Fatal("new credentials did not bind to the existing subscription")
	}
}

func TestPortalIsolationAndQuota(t *testing.T) {
	f := newMembers(t)
	h := f.handler
	cookie := memberLogin(t, h, nil, f.first)
	if me := memberView(t, h, f.manager); me.Role != "admin" || me.Status != "unassigned" || len(me.Nodes) != 0 || me.Link != "" {
		t.Fatal("unassigned administrator received a member subscription")
	}
	checkAPI(t, f.handler, cookie, "state", jsonObj{}, 401)
	checkAuth(t, h, cookie, "user", false)
	checkAuth(t, h, f.manager, "admin", false)
	checkAPI(t, h, cookie, "member/me", jsonObj{"id": f.second.ID}, 400)
	for _, action := range []string{
		"userSave", "userDelete", "machineSave", "accountInvite", "accountSet", "accountPassword", "accountRevoke", "password", "inboundAdvanced",
		"outboundList", "outboundGet", "outboundExport", "outboundSave", "outboundMove", "outboundDelete", "outboundImport", "outboundTest", "outboundReset",
		"outboundSourceList", "outboundSourceSave", "outboundSourcePreview", "outboundSourceRefresh", "outboundSourceToggle", "outboundSourceMove", "outboundSourceDelete",
		"linksGet", "linksSave", "linksSync", "linksCreate", "linksRename", "linksDelete", "inviteCreate", "inviteRevoke", "syncStatus", "syncNow",
	} {
		checkAPI(t, h, cookie, action, jsonObj{"id": f.second.ID}, 401)
	}
	checkAPI(t, h, cookie, "logout", jsonObj{}, 403, func(r *http.Request) { r.Header.Set("Origin", "https://other.example") })
	checkAPI(t, h, cookie, "logout", jsonObj{}, 403, func(r *http.Request) { r.Header.Del("X-SAS") })
	checkAPI(t, h, cookie, "logout", jsonObj{}, 415, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") })
	c, _ := f.load()
	p, err := f.server.verifiedPanel(t.Context(), c, f.hosts[0])
	if err != nil {
		t.Fatal(err)
	}
	first, second := f.first.Panels[c.Profiles[0].Edges[0].ID].Record, f.second.Panels[c.Profiles[0].Edges[0].ID].Record
	traffic := func(up, down int64) {
		t.Helper()
		if err := p.Do(t.Context(), "POST", "/clients/updateTraffic/"+first.Email, jsonObj{"upload": up, "download": down}, nil); err != nil {
			t.Fatal(err)
		}
	}
	me := func() portalData {
		t.Helper()
		res := checkAPI(t, h, cookie, "member/me", jsonObj{}, 200).Body
		for _, secret := range []string{f.second.Key, f.second.Name, f.second.Panels[c.Profiles[0].Edges[0].ID].UUID, second.Email, second.SubID, first.SubID, first.Email, "JP · Tokyo", "SG · Marina", "test-admin", "server2.example.com", "server3.example.com", "privateKey", "target", "testseed", "nodeId", "inboundIds"} {
			if strings.Contains(res.String(), secret) {
				t.Fatal("foreign user data or panel metadata disclosed")
			}
		}
		var result portalData
		if json.Unmarshal(res.Bytes(), &result) != nil || result.Role != "user" || result.Username != "lin" || len(result.Nodes) != 1 || result.Nodes[0].Name != "a · HK · Central → a · direct" {
			t.Fatal("incorrect node grant")
		}
		node := result.Nodes[0]
		if result.Status == "active" {
			if !strings.Contains(node.Link, "@server1.example.com:443?") || strings.Count(res.String(), "server1.example.com") != 1 {
				t.Fatal("expected only the member's own native endpoint")
			}
		} else if node.Link != "" || strings.Contains(res.String(), "server1.example.com") {
			t.Fatal("unavailable subscription exposed a node credential")
		}
		return result
	}
	traffic(101, 200)
	view := me()
	if view.Link != "https://sub.example.com/login?"+f.first.Key || !view.Monthly || view.Remaining != (1<<30)-301 || view.Status != "active" {
		t.Fatal("quota or link incorrect")
	}
	traffic(1<<30, 1)
	if v := me(); v.Link != "" || v.Remaining != 0 || v.Status != "exhausted" {
		t.Fatal("exhausted user can share")
	}
	traffic(0, 0)
	arg := jsonObj{"id": f.first.ID}
	checkAPI(t, f.handler, f.manager, "userRotate", arg, 200)
	if v := me(); v.Link == "" || v.Link == view.Link {
		t.Fatal("stale subscription")
	}
	grant := userInput{f.first.Desired}
	grant.ExpiryTime = time.Now().Add(-time.Hour).UnixMilli()
	arg["name"], arg["input"] = f.first.Name, grant
	checkAPI(t, f.handler, f.manager, "userSave", arg, 200)
	if v := me(); v.Link != "" || v.Status != "expired" {
		t.Fatal("expired user can share")
	}
	grant.ExpiryTime, grant.Total, grant.Monthly = 0, 0, false
	arg["input"] = grant
	checkAPI(t, f.handler, f.manager, "userSave", arg, 200)
	if v := me(); v.Total != 0 || v.Monthly || v.Link == "" {
		t.Fatal("unlimited non-monthly user")
	}
	grant.Enable = false
	arg["input"] = grant
	checkAPI(t, f.handler, f.manager, "userSave", arg, 200)
	checkAPI(t, h, cookie, "member/me", jsonObj{}, 401)
	checkAPI(t, h, nil, "login", loginInput(f.first), 400)
	checkAPI(t, f.handler, f.manager, "userReset", arg, 400)
	grant.Enable = true
	arg["input"] = grant
	checkAPI(t, f.handler, f.manager, "userSave", arg, 200)
	checkAPI(t, h, cookie, "member/me", jsonObj{}, 401)
	cookie = memberLogin(t, h, nil, f.first)
	if err := p.Do(t.Context(), "POST", "/clients/"+first.Email+"/attach", jsonObj{"inboundIds": []int{2}}, nil); err != nil {
		t.Fatal(err)
	}
	checkAPI(t, h, cookie, "member/me", jsonObj{}, 503)
	if err := p.Do(t.Context(), "POST", "/clients/"+first.Email+"/detach", jsonObj{"inboundIds": []int{2}}, nil); err != nil {
		t.Fatal(err)
	}
	checkAPI(t, f.handler, f.manager, "userDelete", arg, 200)
	checkAPI(t, h, cookie, "member/me", jsonObj{}, 401)
}

func TestPortalAuthorizedNodeLinks(t *testing.T) {
	f := newMembers(t)
	h := f.handler
	c, err := f.load()
	if err != nil {
		t.Fatal(err)
	}
	sessions := []*http.Cookie{memberLogin(t, h, nil, f.first), memberLogin(t, h, nil, f.second)}
	checkAPI(t, h, f.manager, "inboundToggle", jsonObj{"machineId": f.hosts[0], "id": 1, "enable": false}, 400)
	// Both accounts receive the same ordered graph, with different native clients.
	hk := c.Profiles[0].Edges[0]
	jp := linkEdge{MachineID: f.hosts[1], InboundID: 2, ExitID: f.hosts[1], OutboundTag: "direct"}
	applyGraph(t, f.server, &c, []linkEdge{jp, hk})
	seen := map[string]bool{}
	for i, cookie := range sessions {
		view := memberView(t, h, cookie)
		if view.Status != "active" || len(view.Nodes) != 2 {
			t.Fatal("expected shared graph")
		}
		for j, want := range []string{"server2.example.com:444", "server1.example.com:443"} {
			node := view.Nodes[j]
			u, err := url.Parse(node.Link)
			if err != nil || u.Host != want || u.User == nil || u.Fragment != node.Name || !node.Enable {
				t.Fatal("incorrect ordered link")
			}
			id := u.User.Username()
			if id == "" || seen[id] || id != c.Users[i].Panels[c.Profiles[0].Edges[j].ID].UUID {
				t.Fatal("exposed a duplicate or foreign credential")
			}
			seen[id] = true
		}
	}
	applyGraph(t, f.server, &c, nil)
	for _, cookie := range sessions {
		view := memberView(t, h, cookie)
		if view.Status != "empty" || view.Link != "" || len(view.Nodes) != 0 {
			t.Fatal("removed path leaked a subscription or raw URI")
		}
	}
}

func TestPortalSurfaceAndThrottling(t *testing.T) {
	s := newSecurityServer(t)
	h := s.handler()
	for _, path := range []string{"/portal/", "/portal/logo.svg", "/portal/mesh.svg", "/portal/portal.js", "/portal/portal.css", "/", "/login", "/app.js", "/portal/users.js", "/api/state", "/portal/api/state"} {
		r := httptest.NewRequest("GET", path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		want := 200
		if strings.HasSuffix(path, "users.js") || strings.HasSuffix(path, "/state") {
			want = 404
		}
		if rec.Code != want && !(want == 404 && rec.Code == 405) {
			t.Fatalf("GET %s status %d", path, rec.Code)
		}
	}
	adminCookie(t, h, "setup", testAdminPassword)
	for range 8 {
		if !s.auth.allow("127.0.0.1:1234", "nobody") {
			t.Fatal("unexpected limit")
		}
	}
	checkAPI(t, h, nil, "login", jsonObj{"username": "nobody", "password": "something-long"}, 429)
	if !s.auth.allow("127.0.0.1:1234", "someone") {
		t.Fatal("unrelated account throttled")
	}
}

func TestMemberSessionAndSubscriptionAreIndependent(t *testing.T) {
	f := newMembers(t)
	cookie := memberLogin(t, f.handler, nil, f.first)
	expireSession(t, f.server, cookie)
	checkAPI(t, f.handler, cookie, "member/me", jsonObj{}, 401)

	// A restart loses the browser session but preserves the activated user.
	restarted := newServer(f.vault)
	h := restarted.handler()
	cookie = memberLogin(t, h, nil, f.first)
	checkAPI(t, h, cookie, "member/me", jsonObj{}, 200)
	// Revoke using the administrator of the restarted service.
	manager := adminCookie(t, h, "login", testAdminPassword)
	checkAPI(t, h, manager, "accountRevoke", jsonObj{"id": f.first.ID}, 200)
	checkAPI(t, h, cookie, "member/me", jsonObj{}, 401)
	checkAPI(t, h, nil, "login", loginInput(f.first), 400)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/login?"+f.first.Key, nil))
	if rec.Code != 200 {
		t.Fatal("revoking web login also revoked the subscription")
	}
	decoded, err := base64.StdEncoding.DecodeString(rec.Body.String())
	if err != nil || !strings.HasPrefix(string(decoded), "vless://") || rec.Header().Get("Subscription-Userinfo") == "" || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("subscription response missing node links, quota or privacy headers")
	}
	for _, path := range []string{
		"/s/" + f.first.Key,
		"/login/" + f.first.Key,
		"/login?key=" + f.first.Key,
		"/login?" + f.first.Key + "=",
		"/login?" + f.first.Key + "&other=1",
		"/login?%" + f.first.Key,
		"/login?" + strings.Repeat("a", 47),
		"/login?" + strings.Repeat("0", 48),
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != http.StatusNotFound || rec.Header().Get("Subscription-Userinfo") != "" {
			t.Fatalf("unsupported subscription URL returned HTTP %d", rec.Code)
		}
	}
}

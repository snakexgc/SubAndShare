package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

type testInvite struct {
	ID, Link string
	token    string
}

func issueTestInvite(t *testing.T, h http.Handler, admin *http.Cookie, args jsonObj) testInvite {
	t.Helper()
	res := checkAPI(t, h, admin, "inviteCreate", args, 200)
	var inv testInvite
	if json.Unmarshal(res.Body.Bytes(), &inv) != nil || inv.ID == "" {
		t.Fatal("missing invitation ID")
	}
	u, err := url.Parse(inv.Link)
	if err != nil || u.Path != "/register" || u.RawQuery != "" || len(u.Fragment) != 64 {
		t.Fatal("expected a registration link with a private fragment")
	}
	inv.token = u.Fragment
	return inv
}

func (inv testInvite) signup(username string) jsonObj {
	return jsonObj{"token": inv.token, "username": username, "password": testMemberPassword}
}

func registerTestMember(t *testing.T, s *server, c *config, username string, grant userPolicy, status int) {
	t.Helper()
	h := s.handler()
	action := "login"
	if c.AdminUsername == "" {
		action = "setup"
	}
	admin := adminCookie(t, h, action, testAdminPassword)
	inv := issueTestInvite(t, h, admin, jsonObj{"profileId": defaultProfile, "input": grant})
	res := checkAPI(t, h, nil, "register", inv.signup(username), status)
	if status == 202 && (!strings.Contains(res.Body.String(), `"pending":true`) || res.Header().Get("Set-Cookie") != "") {
		t.Fatal("expected a pending account without a session")
	}
	checkAPI(t, h, nil, "register", inv.signup("duplicate"), 400)
	fresh, err := s.load()
	if err != nil || len(fresh.Invites) != 0 {
		t.Fatal("used invitation was not consumed", err)
	}
	*c = fresh
}

func TestInvitationSingleUseAndGrant(t *testing.T) {
	s := newSecurityServer(t)
	h := s.handler()
	admin := adminCookie(t, h, "setup", testAdminPassword)
	checkAPI(t, h, admin, "publicURL", jsonObj{"url": "https://invite.example.org/"}, 200)
	id := createProfile(t, h, admin, "轻量")
	grant := userPolicy{Total: 12345, ExpiryTime: time.Now().Add(time.Hour).UnixMilli(), Monthly: true, Enable: true}
	body := jsonObj{"name": "受邀人", "profileId": id, "input": grant}
	checkAPI(t, h, nil, "inviteCreate", body, 401)
	checkAPI(t, h, admin, "userSave", jsonObj{"username": "valid", "password": testMemberPassword, "input": grant}, 400)
	inv := issueTestInvite(t, h, admin, body)
	if inv.Link != "https://invite.example.org/register#"+inv.token {
		t.Fatal("incorrect public invitation origin")
	}
	checkAPI(t, h, nil, "inviteRevoke", jsonObj{"id": inv.ID}, 401)
	checkAPI(t, h, admin, "linksDelete", jsonObj{"profileId": id, "version": profileVersion(t, h, admin)}, 400)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/register", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "app.js") {
		t.Fatal("registration page missing")
	}
	checkAPI(t, h, nil, "inviteCheck", jsonObj{"token": inv.token}, 200)
	checkAPI(t, h, nil, "register", inv.signup("user"), 403, func(r *http.Request) { r.Header.Del("X-SAS") })
	for _, key := range []string{"role", "forAdmin", "profileId", "input", "userId"} {
		forged := inv.signup("user")
		forged[key] = "admin"
		checkAPI(t, h, nil, "register", forged, 400)
	}
	bad := inv.signup("short")
	bad["password"] = "short"
	checkAPI(t, h, nil, "register", bad, 400)
	before, err := s.load()
	if err != nil || len(before.Users) != 0 || len(before.Invites) != 1 {
		t.Fatal("unsuccessful signup changed the invitation or created a user", err)
	}
	// No in-memory session is required for redeeming an invitation.
	h = newServer(s.vault).handler()
	start := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, 2)
	for _, name := range []string{"one", "two"} {
		go func() {
			<-start
			results <- sendAPI(h, nil, "register", inv.signup(name))
		}()
	}
	close(start)
	win, lose := <-results, <-results
	if lose.Code == 200 {
		win, lose = lose, win
	}
	cookie := requireSessionCookie(t, win, roleUser)
	if lose.Code != 400 || lose.Header().Get("Set-Cookie") != "" {
		t.Fatal("invitation redeemed more than once")
	}
	checkAPI(t, h, nil, "inviteCheck", jsonObj{"token": inv.token}, 400)
	checkAPI(t, h, cookie, "state", jsonObj{}, 401)
	after, err := s.load()
	if err != nil || len(after.Invites) != 0 || len(after.Users) != 1 {
		t.Fatal("missing user or unconsumed invitation", err)
	}
	u := after.Users[0]
	if u.Account.Admin || u.Name != "受邀人" || u.ProfileID != id || u.Desired != grant || u.Pending != "" || len(u.Panels) != 0 {
		t.Fatal("registration changed the assigned policy")
	}
	if me := memberView(t, h, cookie); me.Status != "empty" || me.Total != grant.Total || me.Username != u.Account.Username {
		t.Fatal("registered session does not match the assigned profile")
	}
}

func TestRevokedAndExpiredInvitations(t *testing.T) {
	s := newSecurityServer(t)
	h := s.handler()
	admin := adminCookie(t, h, "setup", testAdminPassword)
	body := jsonObj{"profileId": defaultProfile, "input": userPolicy{}}
	for _, args := range []jsonObj{
		{"profileId": "unknown", "input": userPolicy{}},
		{"profileId": defaultProfile, "input": userPolicy{Total: -1}},
		{"profileId": defaultProfile, "input": userPolicy{ExpiryTime: 1}},
		{"userId": "missing"},
	} {
		checkAPI(t, h, admin, "inviteCreate", args, 400)
	}
	inv := issueTestInvite(t, h, admin, body)
	checkAPI(t, h, admin, "inviteRevoke", jsonObj{"id": inv.ID}, 200)
	checkAPI(t, h, nil, "register", inv.signup("one"), 400)
	inv = issueTestInvite(t, h, admin, body)
	c, err := s.load()
	if err != nil || len(c.Invites) != 1 {
		t.Fatal("missing invite", err)
	}
	c.Invites[0].Policy.ExpiryTime = time.Now().Add(-time.Minute).UnixMilli()
	if err := s.save(c); err != nil {
		t.Fatal(err)
	}
	checkAPI(t, h, nil, "register", inv.signup("late"), 400)
	state := checkAPI(t, h, admin, "state", jsonObj{}, 200).Body.String()
	if strings.Contains(state, inv.token) || !strings.Contains(state, `"invites":[]`) || !strings.Contains(state, `"users":[]`) {
		t.Fatal("expired invitation still visible or created a user")
	}
}

func TestBindingInviteFollowsOnlyTheOriginalGrant(t *testing.T) {
	f := newMembers(t)
	h, admin := f.handler, f.manager
	target := jsonObj{"userId": f.first.ID}
	checkAPI(t, h, admin, "inviteCreate", target, 400)
	checkAPI(t, h, admin, "accountRevoke", jsonObj{"id": f.first.ID}, 200)
	inv := issueTestInvite(t, h, admin, target)
	checkAPI(t, h, admin, "inviteCreate", target, 400)
	disabled := f.first.Desired
	disabled.Enable = false
	checkAPI(t, h, admin, "userSave", jsonObj{"id": f.first.ID, "name": f.first.Name, "input": disabled}, 200)
	checkAPI(t, h, nil, "register", inv.signup("stale"), 400)
	inv = issueTestInvite(t, h, admin, target)
	res := checkAPI(t, h, nil, "register", inv.signup("replacement"), 200)
	if res.Header().Get("Set-Cookie") != "" || !strings.Contains(res.Body.String(), `"disabled":true`) {
		t.Fatal("binding a disabled subscription should not grant access")
	}
	checkAPI(t, h, nil, "login", jsonObj{"username": "replacement", "password": testMemberPassword}, 400)
	c, err := f.load()
	if err != nil || len(c.Users) != 2 || c.Users[0].ID != f.first.ID || c.Users[0].Key != f.first.Key ||
		c.Users[0].Account.Username != "replacement" || c.Users[0].Desired != disabled || len(c.Invites) != 0 {
		t.Fatal("binding changed the subscription or left a usable invitation", err)
	}
}

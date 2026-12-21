package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRemoteFirstAdminRace(t *testing.T) {
	s := newSecurityServer(t)
	h := s.handler()
	checkAuth(t, h, nil, "", true)
	forged := jsonObj{"username": "owner", "password": testAdminPassword, "role": "admin"}
	checkAPI(t, h, nil, "setup", forged, 400)
	delete(forged, "role")
	checkAPI(t, h, nil, "setup", forged, 403, func(r *http.Request) {
		r.Header.Set("Origin", "https://other.example")
	})
	checkAuth(t, h, nil, "", true)

	type result struct {
		credentials jsonObj
		rec         *httptest.ResponseRecorder
	}
	start := make(chan struct{})
	done := make(chan result, 2)
	for _, name := range []string{"first", "second"} {
		go func() {
			credentials := jsonObj{"username": name, "password": name + testAdminPassword}
			<-start
			rec := sendAPI(h, nil, "setup", credentials, func(r *http.Request) {
				r.RemoteAddr = "192.0.2.2:39821"
				r.Host = "sub.example.com"
				r.Header.Set("Origin", "https://sub.example.com")
				r.Header.Set("X-Forwarded-For", "192.0.2.2")
			})
			done <- result{credentials, rec}
		}()
	}
	close(start)
	winner, loser := <-done, <-done
	if loser.rec.Code == 200 {
		winner, loser = loser, winner
	}
	if loser.rec.Code != 400 || loser.rec.Header().Get("Set-Cookie") != "" {
		t.Fatalf("second registration was not rejected cleanly (HTTP %d)", loser.rec.Code)
	}
	cookie := requireSessionCookie(t, winner.rec, "admin")
	checkAuth(t, h, cookie, "admin", false)
	state := checkAPI(t, h, cookie, "state", jsonObj{}, 200)
	var summary struct{ AdminUsername string }
	if json.Unmarshal(state.Body.Bytes(), &summary) != nil || summary.AdminUsername != winner.credentials["username"] {
		t.Fatal("admin identity does not match the successful registration")
	}
	h = newServer(s.vault).handler()
	checkAuth(t, h, cookie, "", false)
	checkAPI(t, h, nil, "setup", loser.credentials, 400)
	checkAPI(t, h, nil, "login", loser.credentials, 400)
	requireSessionCookie(t, checkAPI(t, h, nil, "login", winner.credentials, 200), "admin")
}

func TestRoleSwitchRevokesReplacedSession(t *testing.T) {
	f := newMembers(t)
	h := f.handler
	forged := loginInput(f.first)
	forged["role"] = "admin"
	checkAPI(t, h, f.manager, "login", forged, 400)
	checkAuth(t, h, f.manager, "admin", false)

	user := memberLogin(t, h, f.manager, f.first)
	checkAuth(t, h, f.manager, "", false)
	checkAPI(t, h, f.manager, "state", jsonObj{}, 401)
	checkAPI(t, h, user, "state", jsonObj{}, 401)
	checkAPI(t, h, user, "login", forged, 400)
	for _, action := range []string{"auth", "logout", "member/me"} {
		checkAPI(t, h, user, action, jsonObj{"role": "admin"}, 400)
	}
	for _, action := range []string{"member/login", "member/logout", "member/state", "member/register"} {
		checkAPI(t, h, user, action, jsonObj{}, 404)
	}
	checkAPI(t, h, user, "login", jsonObj{"username": testAdminUsername, "password": testMemberPassword}, 400)
	checkAuth(t, h, user, "user", false)

	admin := requireSessionCookie(t, checkAPI(t, h, user, "login", jsonObj{
		"username": testAdminUsername, "password": testAdminPassword,
	}, 200), "admin")
	checkAuth(t, h, user, "", false)
	checkAPI(t, h, user, "member/me", jsonObj{}, 401)
	checkAPI(t, h, admin, "member/me", jsonObj{}, 200)
	checkAPI(t, h, admin, "state", jsonObj{}, 200)
	user = memberLogin(t, h, admin, f.first)
	checkAPI(t, h, admin, "state", jsonObj{}, 401)
	checkAuth(t, h, user, "user", false)

	next := memberLogin(t, h, user, f.second)
	checkAPI(t, h, user, "member/me", jsonObj{}, 401)
	me := memberView(t, h, next)
	if me.Username != f.second.Account.Username || me.Link != "https://sub.example.com/login?"+f.second.Key || me.Role != "user" {
		t.Fatal("account switch returned the wrong subscription")
	}
	for _, cookie := range []*http.Cookie{next, nil} {
		checkSessionCleared(t, checkAPI(t, h, cookie, "logout", jsonObj{}, 200))
	}
	checkAuth(t, h, next, "", false)
}

func checkSessionCleared(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	cleared := rec.Result().Cookies()
	if len(cleared) != 1 || cleared[0].Name != "sas_session" || cleared[0].Path != "/api/" || cleared[0].Value != "" || cleared[0].MaxAge >= 0 {
		t.Fatal("shared session cookie not cleared")
	}
}

func TestInactiveCredentialsCannotLogin(t *testing.T) {
	f := newMembers(t)
	c, err := f.load()
	if err != nil {
		t.Fatal(err)
	}
	// Inactive credentials cannot authorize a session even with a valid hash.
	c.Users[0].Account.Active = false
	if err := f.save(c); err != nil {
		t.Fatal(err)
	}
	h := newServer(f.vault).handler()
	checkAPI(t, h, nil, "login", loginInput(f.first), 400)
	checkAPI(t, h, nil, "member/register", loginInput(f.first), 404)
	memberLogin(t, h, nil, f.second)
}

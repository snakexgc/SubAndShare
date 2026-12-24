package main

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestSubscriberRequiresUniqueLogin(t *testing.T) {
	f := newMembers(t)
	for _, fields := range []jsonObj{
		{},
		{"username": "new"},
		{"password": testMemberPassword},
		{"username": "new", "password": "short"},
		{"username": " space", "password": testMemberPassword},
		{"username": "LIN", "password": testMemberPassword},
		{"username": strings.ToLower(testAdminUsername), "password": testMemberPassword},
		{"username": "new", "password": testMemberPassword, "forAdmin": true},
	} {
		fields["name"], fields["input"] = "new member", userInput{f.first.Desired}
		checkAPI(t, f.handler, f.manager, "userSave", fields, 400)
	}
	c, err := f.load()
	if err != nil || len(c.Users) != 2 {
		t.Fatal("invalid account creation was persisted", err)
	}
	p, err := f.server.verifiedPanel(t.Context(), c, f.hosts[0])
	if err != nil {
		t.Fatal(err)
	}
	rows, err := clientRows(t.Context(), p)
	if err != nil || len(rows) != 2 {
		t.Fatal("invalid account creation reached the panel", err)
	}
}

func TestAdminPersonalSubscription(t *testing.T) {
	f := newMembers(t)
	h := f.handler
	checkAPI(t, h, f.manager, "member/rotate", jsonObj{}, 400)
	body := jsonObj{"name": "owner", "forAdmin": true, "input": userInput{f.first.Desired}}
	checkAPI(t, h, f.manager, "userSave", body, 200)
	body["name"] = "second owner"
	checkAPI(t, h, f.manager, "userSave", body, 400)
	c, err := f.load()
	if err != nil || len(c.Users) != 3 {
		t.Fatal("expected one administrator subscription", err)
	}
	owner := c.Users[2]
	if !owner.Account.Admin || !owner.Account.Active || owner.Account.Username != testAdminUsername || len(owner.Account.Hash) != 0 {
		t.Fatal("owner subscription must reference the administrator identity")
	}
	v := memberView(t, h, f.manager)
	if v.Role != "admin" || v.Username != testAdminUsername || v.Link != "https://sub.example.com/login?"+owner.Key || len(v.Nodes) != 1 || v.Nodes[0].Name != "a · HK · Central → a · direct" {
		t.Fatal("administrator received the wrong subscription")
	}
	c.Users[2].Pending = "更新"
	if err := f.save(c); err != nil {
		t.Fatal(err)
	}
	recovering := adminCookie(t, h, "login", testAdminPassword)
	if me := memberView(t, h, recovering); me.Role != "admin" || me.Status != "unavailable" || me.Link != "" || len(me.Nodes) != 0 {
		t.Fatal("administrator should still be able to log in during panel recovery without receiving a stale grant")
	}
	c.Users[2].Pending = ""
	if err := f.save(c); err != nil {
		t.Fatal(err)
	}
	checkAPI(t, h, f.manager, "accountPassword", jsonObj{"id": owner.ID, "password": "replacement-password"}, 400)
	grant := userInput{owner.Desired}
	grant.Enable = false
	checkAPI(t, h, f.manager, "userSave", jsonObj{"id": owner.ID, "name": owner.Name, "input": grant}, 200)
	checkAuth(t, h, f.manager, "admin", false)
	admin := adminCookie(t, h, "login", testAdminPassword)
	checkAPI(t, h, admin, "state", jsonObj{}, 200)
	if me := memberView(t, h, admin); me.Link != "" || me.Status != "disabled" {
		t.Fatal("disabled administrator subscription is usable")
	}
	checkAPI(t, h, admin, "member/rotate", jsonObj{}, 400)
	checkAPI(t, h, admin, "accountRevoke", jsonObj{"id": owner.ID}, 200)
	checkAuth(t, h, f.manager, "admin", false)
	if me := memberView(t, h, admin); me.Status != "unassigned" || me.Link != "" {
		t.Fatal("revoked subscription still assigned")
	}
}

func TestAdminBindingRace(t *testing.T) {
	f := newMembers(t)
	for _, sub := range []subscriber{f.first, f.second} {
		checkAPI(t, f.handler, f.manager, "accountRevoke", jsonObj{"id": sub.ID}, 200)
	}
	done := make(chan int, 2)
	for _, sub := range []subscriber{f.first, f.second} {
		go func() {
			done <- sendAPI(f.handler, f.manager, "accountSet", jsonObj{"id": sub.ID, "forAdmin": true}).Code
		}()
	}
	a, b := <-done, <-done
	if (a != 200 || b != 400) && (b != 200 || a != 400) {
		t.Fatalf("expected a single successful admin binding, got %d and %d", a, b)
	}
	c, err := f.load()
	if err != nil || len(c.Users) != 2 || c.Users[0].Account.Admin == c.Users[1].Account.Admin {
		t.Fatal("expected exactly one stored administrator binding", err)
	}
}

func TestMemberSelfService(t *testing.T) {
	f := newMembers(t)
	h := f.handler
	checkAPI(t, h, f.manager, "accountRevoke", jsonObj{"id": f.second.ID}, 200)
	checkAPI(t, h, f.manager, "accountSet", jsonObj{"id": f.second.ID, "forAdmin": true}, 200)
	c, err := f.load()
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range c.Users {
		p, err := f.server.verifiedPanel(t.Context(), c, c.Profiles[0].Edges[0].MachineID)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.Do(t.Context(), "POST", "/clients/updateTraffic/"+u.Panels[c.Profiles[0].Edges[0].ID].Record.Email, jsonObj{"upload": 41, "download": 65}, nil); err != nil {
			t.Fatal(err)
		}
	}
	share := func(t *testing.T, link string, status int) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", link, nil))
		if w.Code != status || (status != 200 && w.Header().Get("Subscription-Userinfo") != "") {
			t.Fatalf("subscription status %d, want %d", w.Code, status)
		}
	}
	sessions := map[string]*http.Cookie{"admin": f.manager, "user": memberLogin(t, h, nil, f.first)}
	for _, tc := range []struct {
		role, name, password string
		otherRole, otherID   string
	}{
		{"user", f.first.Account.Username, testMemberPassword, "admin", f.second.ID},
		{"admin", testAdminUsername, testAdminPassword, "user", f.first.ID},
	} {
		t.Run(tc.role, func(t *testing.T) {
			cookie := sessions[tc.role]
			before := memberView(t, h, cookie)
			other := memberView(t, h, sessions[tc.otherRole])
			if before.Role != tc.role || before.Username != tc.name || before.Up != 41 || before.Down != 65 || before.Link == "" || before.Link == other.Link {
				t.Fatal("wrong subscription before member action")
			}
			share(t, before.Link, 200)
			for _, action := range []string{"member/rotate", "member/password"} {
				checkAPI(t, h, cookie, action, jsonObj{"id": tc.otherID}, 400)
				checkAPI(t, h, cookie, action, jsonObj{"role": "admin"}, 400)
			}
			checkAPI(t, h, cookie, "member/rotate", jsonObj{}, 200)
			after := memberView(t, h, cookie)
			if after.Link == "" || after.Link == before.Link {
				t.Fatal("subscription URL not replaced")
			}
			share(t, before.Link, 404)
			share(t, after.Link, 200)
			if len(before.Nodes) != 1 || len(after.Nodes) != 1 || after.Nodes[0].Link == "" || before.Nodes[0].Link == after.Nodes[0].Link {
				t.Fatal("self-service did not rotate node credentials")
			}
			before.Nodes[0].Link = after.Nodes[0].Link
			before.Link = after.Link
			if !reflect.DeepEqual(before, after) {
				t.Fatal("key rotation changed grant or usage")
			}

			credentials := jsonObj{"username": tc.name, "password": tc.password}
			another := requireSessionCookie(t, checkAPI(t, h, nil, "login", credentials, 200), tc.role)
			password := "changed-" + tc.role + "-password"
			checkAPI(t, h, cookie, "member/password", jsonObj{"old": "wrong", "password": password}, 400)
			checkAPI(t, h, cookie, "member/password", jsonObj{"old": tc.password, "password": "short"}, 400)
			checkAPI(t, h, cookie, "member/password", jsonObj{"old": tc.password, "password": tc.password}, 400)
			checkAPI(t, h, cookie, "member/password", jsonObj{"old": tc.password, "password": password, "id": tc.otherID}, 400)
			checkSessionCleared(t, checkAPI(t, h, cookie, "member/password", jsonObj{"old": tc.password, "password": password}, 200))
			for _, expired := range []*http.Cookie{cookie, another} {
				checkAuth(t, h, expired, "", false)
				checkAPI(t, h, expired, "member/rotate", jsonObj{}, 401)
			}
			checkAPI(t, h, nil, "login", credentials, 400)
			credentials["password"] = password
			sessions[tc.role] = requireSessionCookie(t, checkAPI(t, h, nil, "login", credentials, 200), tc.role)
			if !reflect.DeepEqual(memberView(t, h, sessions[tc.role]), after) || !reflect.DeepEqual(memberView(t, h, sessions[tc.otherRole]), other) {
				t.Fatal("self-service modified another account or changed the subscription on password update")
			}
		})
	}
}

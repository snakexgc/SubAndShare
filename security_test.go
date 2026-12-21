package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
	"subandshare/internal/panel"
)

const testAdminUsername = "LocalAdmin"
const testAdminPassword = "local-only-test-password"

func newSecurityServer(t *testing.T) *server {
	t.Helper()
	t.Setenv("SAS_KEY_FILE", "")
	v, err := openVault(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = v.db.Close() })
	return newServer(v)
}

// Exercise the production mux, including origin protection and cookie parsing.
func sendAPI(h http.Handler, cookie *http.Cookie, action string, payload any, edit ...func(*http.Request)) *httptest.ResponseRecorder {
	body, err := json.Marshal(payload)
	if err != nil {
		panic(err)
	}
	r := httptest.NewRequest("POST", "https://localhost:8650/api/"+action, bytes.NewReader(body))
	r.RemoteAddr = "127.0.0.1:31000"
	r.Header.Set("X-SAS", "1")
	r.Header.Set("Content-Type", "application/json; charset=utf-8")
	r.Header.Set("Origin", "https://localhost:8650")
	if cookie != nil {
		r.AddCookie(cookie)
	}
	for _, f := range edit {
		f(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func checkAPI(t *testing.T, h http.Handler, cookie *http.Cookie, action string, payload any, status int, edit ...func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	w := sendAPI(h, cookie, action, payload, edit...)
	if w.Code != status {
		t.Fatalf("%s: got HTTP %d, want %d", action, w.Code, status)
	}
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("missing privacy headers on %s", action)
	}
	if status >= 400 && w.Header().Get("Set-Cookie") != "" {
		t.Fatalf("failed %s created a session", action)
	}
	return w
}

func requireSessionCookie(t *testing.T, rec *httptest.ResponseRecorder, role string) *http.Cookie {
	t.Helper()
	var result jsonObj
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &result) != nil || len(result) != 1 || result["role"] != role {
		t.Fatalf("expected a successful %s login", role)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected one shared session cookie, got %d", len(cookies))
	}
	c := cookies[0]
	if c.Name != "sas_session" || len(c.Value) != 64 || c.Path != "/api/" || !c.HttpOnly || !c.Secure ||
		c.SameSite != http.SameSiteStrictMode || c.Domain != "" {
		t.Fatal("invalid session cookie scope")
	}
	return c
}

func adminCookie(t *testing.T, h http.Handler, action, password string) *http.Cookie {
	t.Helper()
	w := checkAPI(t, h, nil, action, jsonObj{"username": testAdminUsername, "password": password}, 200)
	return requireSessionCookie(t, w, "admin")
}

func checkAuth(t *testing.T, h http.Handler, cookie *http.Cookie, role string, setup bool) {
	t.Helper()
	w := checkAPI(t, h, cookie, "auth", jsonObj{}, 200)
	var flags jsonObj
	if err := json.Unmarshal(w.Body.Bytes(), &flags); err != nil || len(flags) != 3 || flags["setup"] != setup ||
		flags["logged"] != (role != "") || flags["role"] != role {
		t.Fatalf("expected role=%q setup=%v", role, setup)
	}
}

func expireSession(t *testing.T, s *server, cookie *http.Cookie) {
	t.Helper()
	s.auth.mu.Lock()
	defer s.auth.mu.Unlock()
	sess, ok := s.auth.sessions[cookie.Value]
	if !ok {
		t.Fatal("missing session")
	}
	sess.expires = time.Now().Add(-time.Second)
	s.auth.sessions[cookie.Value] = sess
}

func TestAdminLifecycle(t *testing.T) {
	s := newSecurityServer(t)
	h := s.handler()
	checkAuth(t, h, nil, "", true)
	checkAPI(t, h, nil, "state", jsonObj{}, 401)
	checkAPI(t, h, nil, "setup", jsonObj{"username": testAdminUsername, "password": "short"}, 400)
	for _, name := range []string{"", " name", "trailing ", "line\nbreak", strings.Repeat("x", 65)} {
		checkAPI(t, h, nil, "setup", jsonObj{"username": name, "password": testAdminPassword}, 400)
	}
	checkAuth(t, h, nil, "", true)
	first := adminCookie(t, h, "setup", testAdminPassword)
	checkAuth(t, h, nil, "", false)
	checkAuth(t, h, first, "admin", false)
	checkAPI(t, h, first, "setup", jsonObj{"username": "another", "password": "different-password"}, 400)
	checkAPI(t, h, nil, "login", jsonObj{"password": testAdminPassword}, 400)
	checkAPI(t, h, nil, "login", jsonObj{"username": "wrong-name", "password": testAdminPassword}, 400)
	checkAPI(t, h, nil, "login", jsonObj{"username": testAdminUsername, "password": "wrong-password"}, 400)
	second := adminCookie(t, h, "login", testAdminPassword)
	if first.Value == second.Value {
		t.Fatal("login reused a session")
	}
	checkAPI(t, h, second, "state", jsonObj{}, 200)
	checkAPI(t, h, second, "logout", jsonObj{}, 200)
	checkAPI(t, h, second, "state", jsonObj{}, 401)
	checkAuth(t, h, first, "admin", false)
	third := adminCookie(t, h, "login", testAdminPassword)
	const changed = "changed-password-for-test"
	checkAPI(t, h, first, "password", jsonObj{"old": "wrong", "password": changed}, 400)
	checkAPI(t, h, first, "password", jsonObj{"old": testAdminPassword, "password": changed}, 200)
	checkAuth(t, h, first, "", false)
	checkAuth(t, h, third, "", false)
	checkAPI(t, h, nil, "login", jsonObj{"username": testAdminUsername, "password": testAdminPassword}, 400)
	session := adminCookie(t, h, "login", changed)
	checkAuth(t, h, session, "admin", false)
	expireSession(t, s, session)
	checkAPI(t, h, session, "state", jsonObj{}, 401)
	checkAuth(t, h, session, "", false)
}

func TestAdminRejectsCrossOriginAndSimpleRequests(t *testing.T) {
	h := newSecurityServer(t).handler()
	c := adminCookie(t, h, "setup", testAdminPassword)
	for _, tc := range []struct {
		key, value string
		status     int
	}{
		{"Origin", "https://external.example", 403},
		{"Origin", "https://localhost:8651", 403},
		{"Sec-Fetch-Site", "cross-site", 403},
		{"X-SAS", "", 403},
		{"X-SAS", "0", 403},
		{"Content-Type", "text/plain", 415},
		{"Content-Type", "application/x-www-form-urlencoded", 415},
	} {
		checkAPI(t, h, c, "logout", jsonObj{}, tc.status, func(r *http.Request) { r.Header.Set(tc.key, tc.value) })
	}
	// None of the rejected requests executed the mutating handler.
	checkAPI(t, h, c, "state", jsonObj{}, 200)
}

func TestCredentialRedactionAndBinding(t *testing.T) {
	const username, password, token = "test-login", "fake-panel-password", "test-admin"
	var calls atomic.Int64
	preview := previewPanels()
	mock := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/b/csrf-token":
			respond(w, 200, jsonObj{"success": true, "obj": "test-csrf-token"})
			return
		case "/b/login":
			var credentials formMachine
			if json.NewDecoder(r.Body).Decode(&credentials) != nil || credentials.Username != username || credentials.Password != password {
				w.WriteHeader(401)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "preview", Value: "ok", Path: "/b/", Secure: true, HttpOnly: true})
			respond(w, 200, jsonObj{"success": true})
			return
		}
		if c, err := r.Cookie("preview"); err == nil && c.Value == "ok" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		preview.ServeHTTP(w, r)
	}))
	defer mock.Close()
	fingerprint := sha256.Sum256(mock.Certificate().Raw)
	pin := hex.EncodeToString(fingerprint[:])
	s := newSecurityServer(t)
	h := s.handler()
	cookie := adminCookie(t, h, "setup", testAdminPassword)
	for _, f := range []formMachine{
		{Name: "a", URL: mock.URL + "/a", Mode: "token", Token: token, Pin: pin},
		{Name: "b", URL: mock.URL + "/b", Mode: "password", Username: username, Password: password, Pin: pin},
	} {
		w := checkAPI(t, h, cookie, "machineSave", f, 200)
		var saved struct{ ID string }
		if json.Unmarshal(w.Body.Bytes(), &saved) != nil || saved.ID == "" {
			t.Fatal("missing machine ID")
		}
		f.ID, f.Token, f.Password = saved.ID, "", ""
		f.Name += "-renamed"
		f.URL += "/"
		checkAPI(t, h, cookie, "machineSave", f, 200)
		before := calls.Load()
		moved := f
		moved.URL = mock.URL + "/c"
		checkAPI(t, h, cookie, "machineTest", moved, 400)
		checkAPI(t, h, cookie, "machineSave", moved, 400)
		moved = f
		moved.Pin = strings.Repeat("a", 64)
		checkAPI(t, h, cookie, "machineTest", moved, 400)
		if f.Mode == "password" {
			moved = f
			moved.Username = "someone-else"
			checkAPI(t, h, cookie, "machineSave", moved, 400)
		}
		if before != calls.Load() {
			t.Fatal("credential binding change reached upstream without fresh credentials")
		}
	}
	state := checkAPI(t, h, cookie, "state", jsonObj{}, 200)
	var snapshot struct {
		Machines []struct{ Online bool }
	}
	if err := json.Unmarshal(state.Body.Bytes(), &snapshot); err != nil || len(snapshot.Machines) != 2 ||
		!snapshot.Machines[0].Online || !snapshot.Machines[1].Online {
		t.Fatal("expected two authenticated panel connections in the snapshot")
	}
	for _, secret := range []string{testAdminPassword, password, token, "test-csrf-token", cookie.Value} {
		if strings.Contains(state.Body.String(), secret) {
			t.Fatal("state returned plaintext credentials")
		}
	}
	c, err := s.load()
	if err != nil || len(c.Machines) != 2 || c.Machines[0].Config.Token != token || c.Machines[1].Config.Password != password ||
		c.Machines[1].Config.Username != username || c.Machines[1].Config.URL != mock.URL+"/b" {
		t.Fatal("protected credentials were lost or rebound")
	}
}

func TestVaultEncryptionAndKeyLoss(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(t.TempDir(), "test.key")
	t.Setenv("SAS_KEY_FILE", keyPath)
	v, err := openVault(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = v.db.Close() })
	const pwd, token = "credential-marker-password", "credential-marker-bearer"
	c := config{Machines: []machine{{Config: panel.Config{Password: pwd}}, {Config: panel.Config{Token: token}}}}
	save := func() []byte {
		t.Helper()
		if err := v.save(c); err != nil {
			t.Fatal(err)
		}
		var ciphertext []byte
		if err := v.db.View(func(tx *bolt.Tx) error {
			ciphertext = bytes.Clone(tx.Bucket([]byte("sas")).Get(storageKey))
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if len(ciphertext) == 0 || bytes.Contains(ciphertext, []byte(pwd)) || bytes.Contains(ciphertext, []byte(token)) {
			t.Fatal("configuration not encrypted")
		}
		return ciphertext
	}
	a, b := save(), save()
	if bytes.Equal(a, b) {
		t.Fatal("repeat save reused ciphertext")
	}
	if err := v.db.Close(); err != nil {
		t.Fatal(err)
	}
	// A missing key must not be silently replaced for an existing vault.
	missing := filepath.Join(dir, "missing.key")
	t.Setenv("SAS_KEY_FILE", missing)
	if replacement, err := openVault(dir); err == nil {
		replacement.db.Close()
		t.Fatal("opened existing vault without original key")
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unexpected replacement key")
	}
	t.Setenv("SAS_KEY_FILE", keyPath)
	reopened, err := openVault(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.db.Close()
	restored, err := reopened.load()
	if err != nil || len(restored.Machines) != 2 || restored.Machines[1].Config.Token != token {
		t.Fatal("vault could not be restored")
	}
	b[len(b)-1] ^= 1
	if err := reopened.db.Update(func(tx *bolt.Tx) error { return tx.Bucket([]byte("sas")).Put(storageKey, b) }); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.load(); err == nil {
		t.Fatal("accepted a modified authentication tag")
	}
}

func TestUnauthenticatedAPIIsolation(t *testing.T) {
	s, _, _ := setupPanels(t, previewPanels())
	h := s.handler()
	cookie := adminCookie(t, h, "setup", testAdminPassword)
	checkAPI(t, h, cookie, "state", jsonObj{}, 200)
	for _, action := range []string{"state", "password", "machineSave", "inboundAdvanced", "outboundList", "outboundSave", "outboundSourceList", "outboundTest", "userSave", "accountSet", "accountInvite", "member/me", "member/rotate", "member/password"} {
		for _, invalid := range []*http.Cookie{nil, {Name: "sas_portal", Value: cookie.Value}, {Name: "sas_session", Value: strings.Repeat("0", 64)}} {
			checkAPI(t, h, invalid, action, jsonObj{}, 401)
		}
	}
	for _, path := range []string{"/api/state", "/api/member/me", "/login?" + strings.Repeat("a", 48)} {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.AddCookie(cookie)
		h.ServeHTTP(rec, r)
		if (rec.Code != 404 && rec.Code != 405) || rec.Header().Get("Subscription-Userinfo") != "" || rec.Header().Get("Set-Cookie") != "" {
			t.Fatalf("unexpected GET response on %s", path)
		}
	}
	checkAPI(t, h, cookie, "state", jsonObj{}, 200)
}

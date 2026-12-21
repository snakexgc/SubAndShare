package panel

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func mustClient(t *testing.T, cfg Config) *Client {
	t.Helper()
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.transport.CloseIdleConnections)
	return c
}

func TestValidation(t *testing.T) {
	for input, want := range map[string]string{
		" https://Panel.Example:9999/my/prefix/ ": "https://panel.example:9999/my/prefix",
		"http://[::1]:12345/":                     "http://[::1]:12345",
		"https://panel.example":                   "https://panel.example",
	} {
		if got, err := NormalizeURL(input); err != nil || got != want {
			t.Errorf("NormalizeURL(%q) = %q, %v", input, got, err)
		}
	}
	for _, raw := range []string{
		"https://login:pw@host", "http://host/path?query", "http://host/x#frag", "file:///path",
		"https://:100", "https://host:0/", "https://host:65536", "https://host/../x",
		"https://host/%2e%2e/x", "https://host/prefix%2Fname", "https://host/a%0ab",
	} {
		if _, err := NormalizeURL(raw); err == nil {
			t.Errorf("accepted URL %q", raw)
		}
	}
	for _, cfg := range []Config{
		{URL: "https://example.org"},
		{URL: "https://example.org", Username: "name"},
		{URL: "https://example.org", Token: "test", Pin: "invalid"},
		{URL: "http://example.org", Token: "test", Pin: strings.Repeat("a", 64)},
	} {
		if _, err := New(cfg); err == nil {
			t.Error("accepted invalid config")
		}
	}
}

func TestSessionCSRFAndConcurrentRenewal(t *testing.T) {
	var logins atomic.Int32
	var expired atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Requested-With") != "XMLHttpRequest" {
			t.Error("expected session auth and XHR status semantics")
		}
		setCookie := func(value string) {
			http.SetCookie(w, &http.Cookie{Name: "3x-ui", Value: value, Path: "/test/", HttpOnly: true})
		}
		var sessionID string
		if cookie, err := r.Cookie("3x-ui"); err == nil {
			sessionID = cookie.Value
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /test/csrf-token":
			if sessionID == "" {
				setCookie("anonymous")
				sessionID = "anonymous"
			}
			fmt.Fprintf(w, `{"success":true,"obj":"csrf-%s"}`, sessionID)
		case "POST /test/login":
			var data map[string]string
			if sessionID != "anonymous" || r.Header.Get("X-CSRF-Token") != "csrf-anonymous" ||
				json.NewDecoder(r.Body).Decode(&data) != nil || data["username"] != "login" || data["password"] != "test password" {
				t.Error("wrong CSRF, session or credentials")
				w.WriteHeader(403)
				return
			}
			setCookie(fmt.Sprint(logins.Add(1)))
			io.WriteString(w, `{"success":true}`)
		case "POST /test/panel/api/clients/update":
			if sessionID == "" || (sessionID == "1" && expired.Load()) {
				w.WriteHeader(401)
				return
			}
			if r.URL.Query().Get("email") != "a+b@example.org" || r.Header.Get("X-CSRF-Token") != "csrf-"+sessionID ||
				r.Header.Get("Content-Type") != "application/json" {
				t.Error("incorrect query, header or post-login CSRF token")
			}
			io.WriteString(w, `{"success":true,"obj":{"ok":true}}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	c := mustClient(t, Config{URL: server.URL + "/test/", Username: "login", Password: "test password"})
	for round := 1; round <= 2; round++ {
		expired.Store(round == 2)
		var wg sync.WaitGroup
		for range 12 {
			wg.Go(func() {
				var out struct{ OK bool }
				err := c.Do(t.Context(), "POST", "/clients/update?email=a%2Bb%40example.org", map[string]bool{"enable": true}, &out)
				if err != nil || !out.OK {
					t.Errorf("session request failed %v, %#v", err, out)
				}
			})
		}
		wg.Wait()
		if got := int(logins.Load()); got != round {
			t.Fatalf("round %d had %d total logins", round, got)
		}
	}
}

func TestCanceledCallerDoesNotWaitForLogin(t *testing.T) {
	entered, resume := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/csrf-token":
			io.WriteString(w, `{"success":true,"obj":"fake-csrf"}`)
		case "/login":
			close(entered)
			<-resume
			io.WriteString(w, `{"success":false,"msg":"private-login-detail"}`)
		default:
			t.Error("invalid login must not reach API")
			w.WriteHeader(401)
		}
	}))
	defer srv.Close()
	c := mustClient(t, Config{URL: srv.URL, Username: "fake-user", Password: "fake-pass"})
	first := make(chan error, 1)
	go func() { first <- c.Do(t.Context(), "GET", "/inbounds/list", nil, nil) }()
	select {
	case <-entered:
	case err := <-first:
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := c.Do(ctx, "GET", "/inbounds/list", nil, nil)
	close(resume)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("cancellation lost: %v", err)
	}
	if err := <-first; err == nil || strings.Contains(err.Error(), "private-login-detail") {
		t.Error("unexpected login result", err)
	}
}

func TestCertificateTrust(t *testing.T) {
	var accepted atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		accepted.Add(1)
		io.WriteString(w, `{"success":true}`)
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	defer server.Close()
	digest := sha256.Sum256(server.Certificate().Raw)
	valid := base64.StdEncoding.EncodeToString(digest[:])
	for _, pin := range []string{"", strings.Repeat("0", 64), valid, hex.EncodeToString(digest[:])} {
		c := mustClient(t, Config{URL: server.URL, Token: "private", Pin: pin})
		err := c.Do(t.Context(), "GET", "/inbounds/list", nil, nil)
		wantSuccess := pin == valid || pin == hex.EncodeToString(digest[:])
		if (err == nil) != wantSuccess {
			t.Errorf("pin %q: %v", pin, err)
		}
	}
	if accepted.Load() != 2 {
		t.Error("untrusted request reached panel")
	}
}

func TestRequestFailures(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/panel/api/redirect":
			http.Redirect(w, r, "/private", http.StatusTemporaryRedirect)
		case "/panel/api/missing":
			io.WriteString(w, `{"success":false,"msg":"获取失败 (record not found)"}`)
		case "/panel/api/rejected":
			io.WriteString(w, `{"success":false,"msg":"private-secret","obj":"private-secret"}`)
		case "/panel/api/invalid":
			io.WriteString(w, `{"obj":"private-secret"}`)
		case "/panel/api/large":
			_, _ = io.CopyN(w, bytesReader{}, maxResponseBytes+1)
		case "/panel/api/401":
			w.WriteHeader(401)
		case "/panel/api/404":
			w.WriteHeader(404)
		default:
			t.Errorf("unexpected request to %s", r.URL.Path)
		}
	}))
	defer server.Close()
	c := mustClient(t, Config{URL: server.URL, Token: "private-secret"})
	for _, path := range []string{"/redirect", "/rejected", "/invalid", "/401", "/404", "/missing", "/large"} {
		before := hits.Load()
		err := c.Do(t.Context(), "POST", path, nil, nil)
		if err == nil || strings.Contains(err.Error(), "private") || errors.Is(err, ErrNotFound) != (path == "/missing") || hits.Load() != before+1 {
			t.Errorf("%s: unexpected error or unsafe retry: %v", path, err)
		}
	}
	for _, path := range []string{"https://example.org", "//example.org", "/../login", "/%2e%2e/login", "/x#fragment"} {
		if err := c.Do(t.Context(), "GET", path, nil, nil); err == nil {
			t.Errorf("accepted nonlocal route %s", path)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.Do(ctx, "GET", "/private-url", nil, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("expected sanitized cancellation, got %v", err)
	}
}

type bytesReader struct{}

func (bytesReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

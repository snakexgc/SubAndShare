package main

import (
	"net"
	"net/http"
	"sync"
	"time"
)

const (
	roleAdmin = "admin"
	roleUser  = "user"
)

const sessionCookie = "sas_session"
const sessionCookiePath = "/api/"

type loginSession struct {
	role, userID, salt string
	expires            time.Time
}

type authStore struct {
	mu       sync.Mutex
	sessions map[string]loginSession
	// Bound concurrent password checks across both roles.
	slots    chan struct{}
	attempts map[string]int
	window   time.Time
}

func newAuthStore() authStore {
	return authStore{sessions: make(map[string]loginSession), slots: make(chan struct{}, 8), attempts: make(map[string]int)}
}

func (p *authStore) allow(remote, username string) bool {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	ip, name := "ip:"+host, "name:"+username
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	if !now.Before(p.window) {
		clear(p.attempts)
		p.window = now.Add(time.Minute)
	}
	if p.attempts[name] >= 8 || p.attempts[ip] >= 120 || len(p.attempts) >= 8192 {
		return false
	}
	p.attempts[name]++
	p.attempts[ip]++
	return true
}

func (p *authStore) revoke(role, id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, v := range p.sessions {
		if v.role == role && v.userID == id {
			delete(p.sessions, k)
		}
	}
}

func (p *authStore) session(r *http.Request) (loginSession, bool) {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil || len(cookie.Value) != 64 {
		return loginSession{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	sess, ok := p.sessions[cookie.Value]
	if !ok || !time.Now().Before(sess.expires) {
		delete(p.sessions, cookie.Value)
		return loginSession{}, false
	}
	return sess, true
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: value, Path: sessionCookiePath, MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"})
}

func (p *authStore) logout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		p.mu.Lock()
		delete(p.sessions, cookie.Value)
		p.mu.Unlock()
	}
	setSessionCookie(w, r, "", -1)
	respond(w, 200, true)
}

func (p *authStore) issue(w http.ResponseWriter, r *http.Request, identity loginSession, attemptName string) {
	id := random(32)
	p.mu.Lock()
	if old, err := r.Cookie(sessionCookie); err == nil {
		delete(p.sessions, old.Value)
	}
	now := time.Now()
	count, oldest := 0, ""
	for key, sess := range p.sessions {
		if !now.Before(sess.expires) {
			delete(p.sessions, key)
			continue
		}
		if sess.role == identity.role && sess.userID == identity.userID {
			count++
			if oldest == "" || sess.expires.Before(p.sessions[oldest].expires) {
				oldest = key
			}
		}
	}
	if count >= 8 {
		delete(p.sessions, oldest)
	}
	identity.expires = now.Add(12 * time.Hour)
	p.sessions[id] = identity
	delete(p.attempts, "name:"+attemptName)
	p.mu.Unlock()
	setSessionCookie(w, r, id, 0)
	respond(w, 200, jsonObj{"role": identity.role})
}

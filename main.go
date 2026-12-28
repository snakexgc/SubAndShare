package main

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"os"
	"os/signal"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"subandshare/internal/panel"
	"subandshare/internal/subscription"
)

//go:embed web/*
var assets embed.FS

type server struct {
	*vault
	// All configuration/remote mutations are serialized. Reads take immutable
	// snapshots from bbolt and recheck the user's grant and paths before publishing.
	write         sync.Mutex
	auth          authStore
	pool          sync.Mutex
	clients       map[panel.Config]*panel.Client
	observed      map[subscription.Record]counter // last verified raw usage, guarded by pool
	shareSlots    chan struct{}
	syncRequested chan struct{}
	resetProgress atomic.Pointer[resetProgress]
	downloads     tutorialDownloads
}

func newServer(v *vault) *server {
	return &server{vault: v, auth: newAuthStore(), clients: map[panel.Config]*panel.Client{}, shareSlots: make(chan struct{}, 16), syncRequested: make(chan struct{}, 1)}
}

func (s *server) client(m machine) (*panel.Client, error) {
	s.pool.Lock()
	defer s.pool.Unlock()
	if p := s.clients[m.Config]; p != nil {
		return p, nil
	}
	p, err := panel.New(m.Config)
	if err != nil {
		return nil, err
	}
	if len(s.clients) > 128 {
		clear(s.clients)
	}
	s.clients[m.Config] = p
	return p, nil
}

func (s *server) isAdmin(r *http.Request) bool {
	sess, ok := s.auth.session(r)
	return ok && sess.role == roleAdmin
}

func respond(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func fail(w http.ResponseWriter, status int, msg string) {
	respond(w, status, map[string]string{"error": msg})
}

func (s *server) api(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	if r.Header.Get("X-SAS") != "1" {
		fail(w, 403, "请求来源无效")
		return
	}
	t, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if t != "application/json" {
		fail(w, 415, "需要 JSON 请求")
		return
	}
	// Only authentication and the subscriber's limited view are available
	// without an administrator session. Never trust a client-supplied role.
	switch action {
	case "auth", "setup", "login", "logout", "inviteCheck", "register", "member/me", "member/password", "member/rotate",
		"member/tutorial", "member/tutorialRead", "member/downloads":
		s.accountAPI(w, r, action)
		return
	}
	if strings.Contains(action, "/") {
		http.NotFound(w, r)
		return
	}
	if !s.isAdmin(r) {
		fail(w, 401, "请重新登录")
		return
	}
	if strings.HasPrefix(action, "account") && action != "accountSet" && action != "accountRevoke" && action != "accountPassword" {
		http.NotFound(w, r)
		return
	}
	var body json.RawMessage
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	if dec.Decode(&body) != nil || dec.Decode(new(any)) != io.EOF {
		fail(w, 400, "请求过大或格式错误")
		return
	}
	// Pure reads use a private config snapshot. A slow panel must not
	// block unrelated writes, and the session may expire during a read.
	readOnly := false
	switch action {
	case "outboundList", "outboundGet", "outboundExport", "outboundTest", "outboundSourceList", "outboundSourcePreview",
		"state", "linksGet", "syncStatus", "inboundRotateCheck", "inboundGet", "inboundAdvanced", "machineTest", "machineResetPreview",
		"machineVersions", "machineVersionStatus":
		readOnly = true
	default:
		s.write.Lock()
		defer s.write.Unlock()
	}
	if r.Context().Err() != nil {
		return
	}
	if !s.isAdmin(r) {
		fail(w, 401, "请重新登录")
		return
	}
	if action == "syncStatus" {
		pending, err := s.syncStatus()
		if err != nil {
			fail(w, 500, "无法读取配置")
			return
		}
		var req struct {
			DetailsOnly bool
			ResetID     string
		}
		if json.Unmarshal(body, &req) == nil && req.DetailsOnly {
			progress := s.resetProgress.Load()
			if progress != nil && progress.machineID != req.ResetID {
				progress = nil
			}
			respond(w, 200, struct {
				pendingSnapshot
				Reset *resetProgress `json:"reset,omitempty"`
			}{pending, progress})
		} else {
			respond(w, 200, pending.Pending)
		}
		return
	}
	c, err := s.load()
	if err != nil {
		fail(w, 500, "无法读取配置")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	data, err := s.manage(ctx, &c, action, body)
	if readOnly && !s.isAdmin(r) {
		fail(w, 401, "请重新登录")
		return
	}
	if err != nil {
		if errors.Is(err, errLinkQueued) {
			respond(w, http.StatusAccepted, jsonObj{"accepted": true, "pending": true})
			return
		}
		if errors.Is(err, errSaved) {
			respond(w, 400, jsonObj{"error": err.Error(), "pending": true})
			return
		}
		fail(w, 400, err.Error())
		return
	}
	respond(w, 200, data)
}

const subscriptionPath = "/login"

func (c config) subscriptionURL(key string) string {
	return c.PublicURL + subscriptionPath + "?" + key
}

func (s *server) share(w http.ResponseWriter, r *http.Request) {
	key := r.URL.RawQuery
	if key == "" {
		http.ServeFileFS(w, r, assets, "web/index.html")
		return
	}
	if len(key) != 48 || strings.Trim(key, "0123456789abcdef") != "" {
		http.NotFound(w, r)
		return
	}
	select {
	case s.shareSlots <- struct{}{}:
		defer func() { <-s.shareSlots }()
	default:
		http.Error(w, "busy", 503)
		return
	}
	c, err := s.load()
	if err != nil {
		http.Error(w, "unavailable", 503)
		return
	}
	for _, u := range c.Users {
		if subtle.ConstantTimeCompare([]byte(key), []byte(u.Key)) != 1 {
			continue
		}
		if c.syncing(u) || u.Pending != "" || !u.Desired.Enable || (u.Desired.ExpiryTime > 0 && time.Now().UnixMilli() >= u.Desired.ExpiryTime) {
			break
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		view, links, err := s.aggregate(ctx, c, u)
		if errors.Is(err, subscription.ErrDenied) || errors.Is(err, panel.ErrNotFound) {
			break
		}
		if err != nil {
			http.Error(w, "unavailable", 503)
			return
		}
		if view.Status != "active" || len(links) == 0 {
			break
		}
		// A concurrent disable or link rotation invalidates in-flight reads.
		fresh, err := s.load()
		if err != nil || !samePanels(c, fresh, u) {
			http.Error(w, "unavailable", 503)
			return
		}
		for _, f := range fresh.Users {
			if sameGrant(u, f) && (f.Desired.ExpiryTime == 0 || time.Now().UnixMilli() < f.Desired.ExpiryTime) {
				links = slices.Insert(links, 0, usageNode(view))
				body := base64.StdEncoding.EncodeToString([]byte(strings.Join(links, "\n")))
				info := fmt.Sprintf("upload=%d; download=%d; total=%d; expire=%d", view.Up, view.Down, view.Total, view.ExpiryTime/1000)
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				w.Header().Set("Subscription-Userinfo", info)
				w.Header().Set("Profile-Update-Interval", "6")
				w.Header().Set("Profile-Title", "SubAndShare")
				fmt.Fprint(w, body)
				return
			}
		}
		break
	}
	http.NotFound(w, r)
}

func sameGrant(u, f subscriber) bool {
	return u.ID == f.ID && u.Key == f.Key && u.ProfileID == f.ProfileID && f.Pending == "" && f.Desired.Enable &&
		u.Month == f.Month && u.MonthBase == f.MonthBase && u.Capped == f.Capped && u.Carried == f.Carried && u.Desired == f.Desired &&
		reflect.DeepEqual(u.Panels, f.Panels)
}

func samePanels(a, b config, u subscriber) bool {
	if b.syncing(u) || !slices.Equal(a.edgesFor(u), b.edgesFor(u)) {
		return false
	}
	for _, e := range a.edgesFor(u) {
		if !reflect.DeepEqual(a.pathRotation(u, e), b.pathRotation(u, e)) || a.RateChanges[ruleTag(e, u)] != b.RateChanges[ruleTag(e, u)] {
			return false
		}
	}
	for _, binding := range u.Panels {
		m, ok := a.machine(binding.MachineID)
		n, found := b.machine(binding.MachineID)
		// Usage snapshots change independently of the panel identity and grants.
		m.Traffic, n.Traffic = nil, nil
		if !ok || !found || m != n {
			return false
		}
	}
	return true
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+subscriptionPath, s.share)
	mux.HandleFunc("GET /register", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, assets, "web/index.html")
	})
	s.portalRoutes(mux)
	mux.HandleFunc("GET /api/tutorial-images/{platform}/{app}/{image}", s.tutorialImage)
	mux.Handle("POST /api/{action...}", http.NewCrossOriginProtection().Handler(http.HandlerFunc(s.api)))
	web, _ := fs.Sub(assets, "web")
	mux.Handle("GET /", http.FileServerFS(web))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; object-src 'none'; form-action 'self'")
		mux.ServeHTTP(w, r)
	})
}

func run() error {
	addr := flag.String("listen", "127.0.0.1:8650", "统一服务监听地址")
	dir := flag.String("data", "data", "数据目录")
	flag.Parse()
	v, err := openVault(*dir)
	if err != nil {
		return err
	}
	defer v.db.Close()
	c, err := v.load()
	if err != nil {
		return err
	}
	if c.AdminUsername == "" {
		log.Print("请注册首个账号，完成管理员设置。")
	}
	s := newServer(v)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	s.downloads.load(*dir)
	var workers sync.WaitGroup
	workers.Go(func() { s.monitor(ctx) })
	workers.Go(func() { s.monitorTutorialDownloads(ctx) })
	defer func() { stop(); workers.Wait() }()
	srv := &http.Server{Addr: *addr, Handler: s.handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 150 * time.Second, IdleTimeout: time.Minute}
	log.Printf("SubAndShare  http://%s", *addr)
	errs := make(chan error, 1)
	go func() { errs <- srv.ListenAndServe() }()
	select {
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		return srv.Shutdown(shutdown)
	case err := <-errs:
		return err
	}
}
func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

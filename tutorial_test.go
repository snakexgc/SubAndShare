package main

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func tutorialJSON[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func putTutorialFile(t *testing.T, s *server, name, body string) string {
	t.Helper()
	path := filepath.Join(filepath.Dir(s.db.Path()), "tutorials", name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

type testTutorialList struct {
	Username  string
	Tutorials []struct {
		ID, Platform, Name, Label string
		Download                  bool
	}
}

func TestTutorialPermissions(t *testing.T) {
	f := newMembers(t)
	h := f.handler
	member := memberLogin(t, h, nil, f.first)
	f.downloads.transport = tutorialTransport(func(*http.Request) (*http.Response, error) {
		t.Error("unexpected external lookup")
		return tutorialResponse(404, "")
	})
	putTutorialFile(t, f.server, "Windows/工具.md", "## 安装\n\n<script>alert(1)</script>\n\n[链接](javascript:alert(1))\n\n![外站](https://example.org/image.png)")
	req := jsonObj{"id": "Windows/工具"}
	for _, action := range []string{"member/tutorial", "member/downloads", "member/tutorialRead"} {
		body := jsonObj{}
		if action == "member/tutorialRead" {
			body = req
		}
		checkAPI(t, h, nil, action, body, 401)
		checkAPI(t, h, member, action, jsonObj{"draft": true}, 400)
	}
	for cookie, username := range map[*http.Cookie]string{member: f.first.Account.Username, f.manager: testAdminUsername} {
		list := tutorialJSON[testTutorialList](t, checkAPI(t, h, cookie, "member/tutorial", jsonObj{}, 200))
		if len(list.Tutorials) != 1 || list.Username != username || list.Tutorials[0].Download {
			t.Fatalf("unexpected catalog for %s: %+v", username, list)
		}
		body := tutorialJSON[map[string]string](t, checkAPI(t, h, cookie, "member/tutorialRead", req, 200))["html"]
		if !strings.Contains(body, "<h2>安装</h2>") || strings.Contains(body, "<script") || strings.Contains(body, "javascript:") || strings.Contains(body, "example.org") {
			t.Fatalf("unexpected rendered tutorial %q", body)
		}
		checkAPI(t, h, cookie, "member/downloads", jsonObj{}, 200)
	}
	expireSession(t, f.server, member)
	checkAPI(t, h, member, "member/tutorialRead", req, 401)
	checkAPI(t, h, member, "member/downloads", jsonObj{}, 401)
	checkAPI(t, h, member, "member/tutorial", jsonObj{}, 401)
}

func TestTutorialBackgroundDiscoveryWithoutVisitors(t *testing.T) {
	s := newSecurityServer(t)
	var calls atomic.Int32
	s.downloads.transport = tutorialTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.URL.String() == tutorialWindowsAPI {
			return tutorialResponse(200, tutorialWindowsJSON)
		}
		return tutorialResponse(200, tutorialAndroidJSON)
	})
	putTutorialFile(t, s, "Windows/v2rayN.md", "# Windows")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go s.monitorTutorialDownloads(ctx)
		synctest.Wait()
		if calls.Load() != 1 {
			t.Fatal("monitor did not check the existing repository on startup")
		}
		putTutorialFile(t, s, "Android/v2rayNG.md", "# Android")
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if calls.Load() != 2 {
			t.Fatalf("expected one call to each repository, got %d", calls.Load())
		}
		links := s.downloads.list(tutorialTestProjects())
		if links[0].Version != "8.0.7" || links[1].Version != "2.5.0" {
			t.Fatalf("unexpected cached versions %+v", links)
		}
	})
}

func TestTutorialDiscovery(t *testing.T) {
	f := newMembers(t)
	member := memberLogin(t, f.handler, nil, f.first)
	var calls atomic.Int32
	f.downloads.transport = tutorialTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		switch r.URL.Path {
		case "/repos/2dust/v2rayN/releases":
			return tutorialResponse(200, tutorialWindowsJSON)
		case "/repos/2dust/v2rayNG/releases":
			return tutorialResponse(200, tutorialAndroidJSON)
		case "/repos/owner/tool/releases":
			return tutorialResponse(200, `[{"tag_name":"1.4.0","published_at":"2026-06-01T00:00:00Z","assets":[{"name":"app_1.4.0.zip","browser_download_url":"https://github.com/owner/tool/releases/download/1.4.0/app_1.4.0.zip"}]}]`)
		}
		t.Errorf("unexpected endpoint %s", r.URL)
		return tutorialResponse(404, "")
	})
	list := func() testTutorialList {
		return tutorialJSON[testTutorialList](t, checkAPI(t, f.handler, member, "member/tutorial", jsonObj{}, 200))
	}
	downloads := func() []tutorialDownload {
		return tutorialJSON[[]tutorialDownload](t, checkAPI(t, f.handler, member, "member/downloads", jsonObj{}, 200))
	}
	if len(list().Tutorials) != 0 || len(downloads()) != 0 {
		t.Fatal("empty directory produced tutorial entries")
	}
	for name, content := range map[string]string{
		"Windows/.hidden.md": "hidden", "Windows/test.draft.md": "draft", ".hidden/tool.md": "hidden",
		"Windows/notes.txt": "ignore", "Windows/empty.md": " \n", "Windows/other.json": `{"url":"https://example.org/unlisted"}`,
		"Windows/v2rayN.md": "# N", "Android/v2rayNG.md": "# NG", "Android/其他.md": "# Other",
		"Windows/Tool.md": "# Tool", "Windows/Tool.json": `{"repo":"owner/tool","asset":"app_{version}.zip"}`,
		"Windows/其他.md": "# Another", "Windows/其他.json": `{"url":"https://example.org/file"}`,
	} {
		putTutorialFile(t, f.server, name, content)
	}
	expected := map[string]string{
		"Windows/v2rayN":  "https://github.snakexgc.com/https://github.com/2dust/v2rayN/releases/download/v8.0.7/v2rayN-windows-64.zip",
		"Android/v2rayNG": "https://github.snakexgc.com/https://github.com/2dust/v2rayNG/releases/download/2.5.0/v2rayNG_2.5.0-fdroid_arm64-v8a.apk",
		"Windows/Tool":    "https://github.snakexgc.com/https://github.com/owner/tool/releases/download/1.4.0/app_1.4.0.zip",
		"Windows/其他":      "https://example.org/file",
	}
	entries := list().Tutorials
	_ = downloads()
	if calls.Load() != 0 {
		t.Fatal("reading tutorials triggered a GitHub request")
	}
	f.refreshTutorialDownloads(t.Context())
	f.refreshTutorialDownloads(t.Context())
	if calls.Load() != 3 {
		t.Fatalf("expected one request per repository, got %d", calls.Load())
	}
	if len(entries) != len(expected)+1 {
		t.Fatalf("unexpected tutorial entries %+v", entries)
	}
	seen := make(map[string]bool)
	for _, entry := range entries {
		_, downloadable := expected[entry.ID]
		if seen[entry.ID] || entry.ID != entry.Platform+"/"+entry.Name || entry.Download != downloadable || !downloadable && entry.ID != "Android/其他" {
			t.Fatalf("unexpected tutorial %+v", entry)
		}
		seen[entry.ID] = true
	}
	for _, item := range downloads() {
		if item.URL == "" || item.URL != expected[item.ID] {
			t.Fatalf("unexpected download %+v", item)
		}
		delete(expected, item.ID)
	}
	if len(expected) != 0 {
		t.Fatalf("missing downloads %v", expected)
	}
	file := putTutorialFile(t, f.server, "Windows/v2rayN.md", "**更新**")
	req := jsonObj{"id": "Windows/v2rayN"}
	body := tutorialJSON[map[string]string](t, checkAPI(t, f.handler, member, "member/tutorialRead", req, 200))["html"]
	if !strings.Contains(body, "<strong>更新</strong>") {
		t.Fatal("local rewrite did not take effect")
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if len(list().Tutorials) != len(entries)-1 || len(downloads()) != 3 {
		t.Fatal("deleted tutorial or its cached download is still listed")
	}
	for _, id := range []string{"Windows/v2rayN", "Windows/.hidden", "Windows/test.draft", "Windows/../Android/其他", "../vault.key"} {
		checkAPI(t, f.handler, member, "member/tutorialRead", jsonObj{"id": id}, 404)
	}
}

func TestTutorialImages(t *testing.T) {
	f := newMembers(t)
	member := memberLogin(t, f.handler, nil, f.first)
	var screenshot bytes.Buffer
	if err := png.Encode(&screenshot, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	const imagePath = "Android/images/示例 1.png"
	putTutorialFile(t, f.server, imagePath, screenshot.String())
	file := putTutorialFile(t, f.server, "Android/应用 教程.md", "![截图](images/示例%201.png)")
	req := jsonObj{"id": "Android/应用 教程"}
	body := tutorialJSON[map[string]string](t, checkAPI(t, f.handler, member, "member/tutorialRead", req, 200))["html"]
	match := regexp.MustCompile(`<img [^>]*src="([^"]+)"`).FindStringSubmatch(body)
	if match == nil || !strings.HasPrefix(match[1], "/api/") {
		t.Fatalf("expected protected image in %q", body)
	}
	get := func(cookie *http.Cookie, status int) {
		t.Helper()
		r := httptest.NewRequest("GET", html.UnescapeString(match[1]), nil)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, r)
		if rec.Code != status || status == 200 && (!bytes.Equal(rec.Body.Bytes(), screenshot.Bytes()) || rec.Header().Get("Content-Type") != "image/png") {
			t.Fatalf("GET image: got %d (%s), want %d", rec.Code, rec.Header().Get("Content-Type"), status)
		}
	}
	get(nil, 401)
	get(f.manager, 200)
	get(member, 200)
	putTutorialFile(t, f.server, imagePath, "<html>not an image</html>")
	get(member, 404)
	putTutorialFile(t, f.server, imagePath, screenshot.String())
	putTutorialFile(t, f.server, "Android/应用 教程.md", "~~~\n![示例](images/示例%201.png)\n~~~")
	get(member, 404)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	get(f.manager, 404)
}

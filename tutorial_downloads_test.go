package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func tutorialTestProjects() []tutorialProject {
	windows := defaultTutorialProject("Win", "V2RAYN")
	android := defaultTutorialProject("android", "v2rayng")
	windows.ID, android.ID = "windows", "android"
	return []tutorialProject{windows, android}
}

type tutorialTransport func(*http.Request) (*http.Response, error)

func (f tutorialTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func tutorialResponse(status int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
}

const (
	tutorialWindowsAPI  = "https://api.github.com/repos/2dust/v2rayN/releases?per_page=5"
	tutorialAndroidAPI  = "https://api.github.com/repos/2dust/v2rayNG/releases?per_page=5"
	tutorialWindowsJSON = `[{"tag_name":"v8.0.7","published_at":"2026-07-01T00:00:00Z","prerelease":true,
		"assets":[{"name":"v2rayN-windows-64.zip","browser_download_url":"https://github.com/2dust/v2rayN/releases/download/v8.0.7/v2rayN-windows-64.zip"}]}]`
	tutorialAndroidJSON = `[{"tag_name":"2.5.0","published_at":"2026-07-01T00:00:00Z",
		"assets":[{"name":"v2rayNG_2.5.0-fdroid_arm64-v8a.apk","browser_download_url":"https://github.com/2dust/v2rayNG/releases/download/2.5.0/v2rayNG_2.5.0-fdroid_arm64-v8a.apk"}]}]`
)

func TestTutorialDownloadsMatchPublishedAssets(t *testing.T) {
	latest := strings.Trim(tutorialWindowsJSON, "[]")
	newer := strings.ReplaceAll(strings.ReplaceAll(latest, "8.0.7", "8.0.8"), "07-01", "07-03")
	older := strings.ReplaceAll(strings.ReplaceAll(latest, "8.0.7", "8.0.5"), "07-01", "06-30")
	var calls atomic.Int32
	d := tutorialDownloads{transport: tutorialTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		switch r.URL.String() {
		case tutorialWindowsAPI:
			return tutorialResponse(200, "["+strings.Join([]string{
				older,
				strings.Replace(newer, "{", `{"draft":true,`, 1),
				strings.ReplaceAll(newer, "github.com/", "github.com.evil.example/"),
				latest,
				strings.ReplaceAll(newer, "windows-64.zip", "windows-arm64.zip"),
			}, ",")+"]")
		case tutorialAndroidAPI:
			return tutorialResponse(200, tutorialAndroidJSON)
		default:
			t.Errorf("unexpected release endpoint %s", r.URL)
			return tutorialResponse(404, "")
		}
	})}
	want := []tutorialDownload{
		{"windows", "8.0.7", "https://github.snakexgc.com/https://github.com/2dust/v2rayN/releases/download/v8.0.7/v2rayN-windows-64.zip", false, true},
		{"android", "2.5.0", "https://github.snakexgc.com/https://github.com/2dust/v2rayNG/releases/download/2.5.0/v2rayNG_2.5.0-fdroid_arm64-v8a.apk", false, false},
	}
	dir := t.TempDir()
	projects := tutorialTestProjects()
	d.load(dir)
	d.update(t.Context(), dir, projects)
	restarted := tutorialDownloads{transport: d.transport}
	restarted.load(dir)
	for _, cache := range []*tutorialDownloads{&d, &d, &restarted} {
		if got := cache.list(projects); !slices.Equal(got, want) {
			t.Fatalf("unexpected downloads %+v", got)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("fresh releases fetched %d times", calls.Load())
	}
}

func TestTutorialDownloadsValidateCacheAndFallback(t *testing.T) {
	dir := t.TempDir()
	projects := tutorialTestProjects()
	if err := os.WriteFile(filepath.Join(dir, tutorialCacheFile), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	d := tutorialDownloads{transport: tutorialTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.URL.String() == tutorialWindowsAPI {
			return tutorialResponse(200, strings.ReplaceAll(tutorialWindowsJSON, "v8.0.7", "../malicious"))
		}
		return tutorialResponse(200, strings.ReplaceAll(tutorialAndroidJSON, "fdroid_arm64-v8a", "arm64-v8a"))
	})}
	want := []tutorialDownload{
		{"windows", "8.0.6", "https://github.snakexgc.com/https://github.com/2dust/v2rayN/releases/download/8.0.6/v2rayN-windows-64.zip", true, true},
		{"android", "2.4.9", "https://github.snakexgc.com/https://github.com/2dust/v2rayNG/releases/download/2.4.9/v2rayNG_2.4.9-fdroid_arm64-v8a.apk", true, true},
	}
	d.load(dir)
	for range 100 {
		if got := d.list(projects); !slices.Equal(got, want) {
			t.Fatalf("unsafe cold-start fallback %+v", got)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("reading the cache made a GitHub request")
	}
	d.update(t.Context(), dir, projects)
	if got := d.list(projects); !slices.Equal(got, want) || calls.Load() != 2 {
		t.Fatalf("accepted an unsafe tag or a different asset %+v", got)
	}
}

func TestTutorialDownloadsTwelveHoursAcrossRestarts(t *testing.T) {
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		var windows, android atomic.Int32
		transport := tutorialTransport(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() == tutorialWindowsAPI {
				switch windows.Add(1) {
				case 1:
					return tutorialResponse(200, tutorialWindowsJSON)
				case 2:
					return tutorialResponse(403, "rate limited")
				default:
					return tutorialResponse(200, strings.ReplaceAll(tutorialWindowsJSON, "8.0.7", "8.0.8"))
				}
			}
			if android.Add(1) == 1 {
				return tutorialResponse(500, "")
			}
			return tutorialResponse(200, tutorialAndroidJSON)
		})
		restart := func() *tutorialDownloads {
			d := &tutorialDownloads{transport: transport}
			d.load(dir)
			return d
		}
		checkCalls := func(n int32) {
			t.Helper()
			if windows.Load() != n || android.Load() != n {
				t.Fatalf("expected %d attempts per repo, got Windows %d and Android %d", n, windows.Load(), android.Load())
			}
		}
		projects := tutorialTestProjects()
		d := restart()
		d.update(t.Context(), dir, projects)
		d.update(t.Context(), dir, projects)
		checkCalls(1)
		time.Sleep(12*time.Hour - time.Second)
		d = restart()
		d.update(t.Context(), dir, projects)
		checkCalls(1)
		got := d.list(projects)
		if got[0].Version != "8.0.7" || got[0].Stale || got[1].Version != "2.4.9" || !got[1].Stale {
			t.Fatalf("unexpected cache after restart %+v", got)
		}
		time.Sleep(time.Second)
		for range 100 {
			d.list(projects)
		}
		checkCalls(1)
		d.update(t.Context(), dir, projects)
		checkCalls(2)
		d = restart()
		time.Sleep(12*time.Hour - time.Second)
		d.update(t.Context(), dir, projects)
		checkCalls(2)
		got = d.list(projects)
		if got[0].Version != "8.0.7" || !got[0].Stale || got[1].Version != "2.5.0" || got[1].Stale {
			t.Fatalf("lost prior success after a failed refresh %+v", got)
		}
		time.Sleep(time.Second)
		d.update(t.Context(), dir, projects)
		checkCalls(3)
		got = d.list(projects)
		if got[0].Version != "8.0.8" || got[0].Stale || got[1].Stale {
			t.Fatalf("unexpected recovery %+v", got)
		}
	})
}

func TestTutorialDownloadsReadDuringUpdate(t *testing.T) {
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		d := tutorialDownloads{transport: tutorialTransport(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			time.Sleep(4 * time.Second)
			if r.URL.String() == tutorialWindowsAPI {
				return tutorialResponse(200, tutorialWindowsJSON)
			}
			return tutorialResponse(200, tutorialAndroidJSON)
		})}
		projects := tutorialTestProjects()
		first := d.list(projects)
		if calls.Load() != 0 || len(first) != 2 || !first[0].Stale || !first[1].Stale {
			t.Fatal("cold cache must return immediately without fetching")
		}
		start := time.Now()
		var worker, readers sync.WaitGroup
		worker.Go(func() { d.update(t.Context(), dir, projects) })
		synctest.Wait()
		if calls.Load() != 2 {
			t.Fatal("downloads were not requested in parallel")
		}
		for range 12 {
			readers.Go(func() {
				if got := d.list(projects); !slices.Equal(got, first) {
					t.Errorf("reader did not receive the current cache %+v", got)
				}
			})
		}
		readers.Wait()
		if calls.Load() != 2 || time.Since(start) != 0 {
			t.Fatalf("readers waited %s or started extra requests (%d total)", time.Since(start), calls.Load())
		}
		worker.Wait()
		if got := d.list(projects); got[0].Version != "8.0.7" || got[1].Version != "2.5.0" {
			t.Fatalf("did not publish updated downloads %+v", got)
		}
	})
}

func TestTutorialDownloadsFailedRepoBudgetSurvivesAssetChanges(t *testing.T) {
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		transport := tutorialTransport(func(*http.Request) (*http.Response, error) {
			calls.Add(1)
			return tutorialResponse(403, "rate limited")
		})
		projects := []tutorialProject{
			{ID: "one", Repo: "org/project", Asset: "one.zip"},
			{ID: "two", Repo: "ORG/Project", Asset: "two.apk"},
		}
		d := tutorialDownloads{transport: transport}
		d.update(t.Context(), dir, projects)
		restarted := tutorialDownloads{transport: transport}
		restarted.load(dir)
		changed := []tutorialProject{{ID: "new", Repo: "Org/PROJECT", Asset: "new.exe"}}
		time.Sleep(12*time.Hour - time.Second)
		restarted.update(t.Context(), dir, changed)
		if got := restarted.list(changed); calls.Load() != 1 || len(got) != 1 || !got[0].Stale || got[0].URL != "" {
			t.Fatalf("failed repo checked again before 12h %+v, %d API calls", got, calls.Load())
		}
		time.Sleep(time.Second)
		restarted.update(t.Context(), dir, changed)
		if calls.Load() != 2 {
			t.Fatalf("expected one retry after 12h, %d API calls", calls.Load())
		}
	})
}

func TestTutorialProjectDefaultsAndStaticLinks(t *testing.T) {
	win := defaultTutorialProject("WiNdOwS", "v2rayN")
	android := defaultTutorialProject("AnDrOiD", "V2rayNG")
	if win != defaultTutorialProject("win", "V2RAYN") || win.Label != "x64 · ZIP" || android.Label != "ARM64 · F-Droid APK" {
		t.Fatalf("unexpected defaults %+v %+v", win, android)
	}
	if defaultTutorialProject("Windows", "v2rayNG") != (tutorialProject{}) {
		t.Fatal("assigned a default to unrelated software")
	}
	invalid := []tutorialProject{
		{}, {URL: "javascript:alert(1)"}, {URL: "//github.com/a/b"}, {URL: "https://"},
		{URL: "https://github.com@evil.example"}, {URL: "https://example.org", Repo: "a/b", Asset: "x"},
		{Repo: "a/..", Asset: "x.zip"}, {Repo: "a/b/../c", Asset: "x.zip"}, {Repo: "a/b?x", Asset: "x.zip"},
		{Repo: "a/b"}, {Repo: "a/b", Asset: "../x.zip"}, {Repo: "a/b", Asset: "x%2fy"},
		{Repo: "a/b", Asset: ".."}, {Repo: "a/b", Asset: "x{unknown}.exe"}, {Repo: "a/b", Asset: "x.zip?file=.js"},
	}
	for i := range invalid {
		invalid[i].ID = "invalid"
		if invalid[i].valid() {
			t.Fatalf("accepted invalid project %+v", invalid[i])
		}
	}
	github := "https://github.com/author/project/releases/latest/download/x.zip"
	external := "http://github.com.example.org/x.apk?a=1&b=2#readme"
	projects := append(invalid, tutorialProject{ID: "github", URL: github}, tutorialProject{ID: "proxied", URL: tutorialMirror + github}, tutorialProject{ID: "external", URL: external})
	d := tutorialDownloads{transport: tutorialTransport(func(*http.Request) (*http.Response, error) {
		t.Error("static or invalid project generated a request")
		return tutorialResponse(500, "")
	})}
	want := []tutorialDownload{
		{ID: "github", URL: tutorialMirror + github},
		{ID: "proxied", URL: tutorialMirror + github},
		{ID: "external", URL: external},
	}
	d.update(t.Context(), "", projects)
	if got := d.list(projects); !slices.Equal(got, want) {
		t.Fatalf("unexpected URLs %+v", got)
	}
}

func TestTutorialDownloadsCustomAssetsAndCacheIdentity(t *testing.T) {
	const body = `[{"tag_name":"v1.2.3","published_at":"2026-01-01T00:00:00Z","assets":[
		{"name":"app-v1.2.3-1.2.3.zip","browser_download_url":"https://github.com/org/app/releases/download/v1.2.3/app-v1.2.3-1.2.3.zip"},
		{"name":"app.exe","browser_download_url":"https://github.com/org/app/releases/download/v1.2.3/app.exe"},
		{"name":"app.apk","browser_download_url":"https://github.com/other/app/releases/download/v1.2.3/app.apk"}
	]}]`
	var calls atomic.Int32
	d := tutorialDownloads{transport: tutorialTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.URL.String() != "https://api.github.com/repos/org/app/releases?per_page=5" {
			return tutorialResponse(404, "")
		}
		return tutorialResponse(200, body)
	})}
	projects := []tutorialProject{
		{ID: "one", Repo: "org/app", Asset: "app-{tag}-{version}.zip"},
		{ID: "two", Repo: "org/app", Asset: "app.apk"},
		{ID: "three", Repo: "org/app", Asset: "app-{tag}-{version}.zip"},
	}
	const url = "https://github.snakexgc.com/https://github.com/org/app/releases/download/v1.2.3/app-v1.2.3-1.2.3.zip"
	want := []tutorialDownload{
		{ID: "one", URL: url, Version: "1.2.3"},
		{ID: "two", Stale: true},
		{ID: "three", URL: url, Version: "1.2.3"},
	}
	dir := t.TempDir()
	d.update(t.Context(), dir, projects)
	if got := d.list(projects); !slices.Equal(got, want) || calls.Load() != 1 {
		t.Fatalf("did not group by repo or match exact assets %+v, %d API calls", got, calls.Load())
	}
	restarted := tutorialDownloads{transport: d.transport}
	restarted.load(dir)
	added := []tutorialProject{{ID: "new", Repo: "ORG/App", Asset: "app.exe"}}
	restarted.update(t.Context(), dir, added)
	newAsset := restarted.list(added)
	if calls.Load() != 1 || len(newAsset) != 1 || newAsset[0].Stale || newAsset[0].Version != "1.2.3" ||
		!strings.EqualFold(newAsset[0].URL, tutorialMirror+"https://github.com/org/app/releases/download/v1.2.3/app.exe") {
		t.Fatalf("new asset not matched from existing repo cache %+v, %d API calls", newAsset, calls.Load())
	}
	projects[0].ID, projects[1].Asset, projects[2].Repo = "renamed", "missing.zip", "other/app"
	want[0].ID, want[2] = "renamed", tutorialDownload{ID: "three", Stale: true}
	restarted.update(t.Context(), dir, projects)
	if got := restarted.list(projects); !slices.Equal(got, want) || calls.Load() != 2 {
		t.Fatalf("cached a different asset or repo %+v, %d API calls", got, calls.Load())
	}
}

func TestTutorialDownloadsBoundConcurrencyAndPerRequestTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var projects []tutorialProject
		for i := range 10 {
			id := fmt.Sprintf("app%d", i)
			projects = append(projects, tutorialProject{ID: id, Repo: "org/" + id, Asset: "app.zip"})
		}
		var calls, active atomic.Int32
		d := tutorialDownloads{transport: tutorialTransport(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			if n := active.Add(1); n > 4 {
				t.Errorf("too many concurrent requests %d", n)
			}
			defer active.Add(-1)
			start := time.Now()
			<-r.Context().Done()
			if elapsed := time.Since(start); elapsed != 5*time.Second {
				t.Errorf("request took %s", elapsed)
			}
			return nil, r.Context().Err()
		})}
		start := time.Now()
		d.update(t.Context(), "", projects)
		d.update(t.Context(), "", projects)
		got := d.list(projects)
		if len(got) != 10 || time.Since(start) < 15*time.Second || calls.Load() != 10 {
			t.Fatalf("returned %d results after %s, %d calls", len(got), time.Since(start), calls.Load())
		}
		for i, item := range got {
			if item.ID != projects[i].ID || !item.Stale || item.URL != "" {
				t.Fatalf("unexpected fallback %+v", item)
			}
		}
	})
}

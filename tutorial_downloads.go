package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	tutorialMirror        = "https://github.snakexgc.com/"
	tutorialCacheFile     = "tutorial-downloads.json"
	tutorialFetchTimeout  = 5 * time.Second
	tutorialCheckInterval = 12 * time.Hour
)

type tutorialDownload struct {
	ID         string `json:"id"`
	Version    string `json:"version"`
	URL        string `json:"url"`
	Stale      bool   `json:"stale"`
	Prerelease bool   `json:"prerelease"`
}

type tutorialProject struct {
	ID       string `json:"-"`
	Repo     string `json:"repo"`
	Asset    string `json:"asset"`
	URL      string `json:"url"`
	Label    string `json:"label"`
	fallback string
}

func defaultTutorialProject(platform, name string) tutorialProject {
	platform, name = strings.ToLower(strings.TrimSpace(platform)), strings.ToLower(strings.TrimSpace(name))
	switch {
	case (platform == "windows" || platform == "win") && name == "v2rayn":
		return tutorialProject{Repo: "2dust/v2rayN", Asset: "v2rayN-windows-64.zip", Label: "x64 · ZIP", fallback: "8.0.6"}
	case platform == "android" && name == "v2rayng":
		return tutorialProject{Repo: "2dust/v2rayNG", Asset: "v2rayNG_{version}-fdroid_arm64-v8a.apk", Label: "ARM64 · F-Droid APK", fallback: "2.4.9"}
	default:
		return tutorialProject{}
	}
}

var (
	tutorialRepo  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{0,38}/[a-zA-Z0-9._-]{1,100}$`)
	tutorialTag   = regexp.MustCompile(`^v?[0-9][a-zA-Z0-9._+-]{0,79}$`)
	tutorialAsset = regexp.MustCompile(`^[a-zA-Z0-9_.+-]{1,255}$`)
)

func (p tutorialProject) staticURL() string {
	u, err := url.Parse(p.URL)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(p.URL, " \\") {
		return ""
	}
	if strings.EqualFold(u.Hostname(), "github.com") {
		return tutorialMirror + p.URL
	}
	return p.URL
}

func (p tutorialProject) valid() bool {
	if p.URL != "" {
		return p.Repo == "" && p.Asset == "" && p.staticURL() != ""
	}
	if !tutorialRepo.MatchString(p.Repo) || strings.HasSuffix(p.Repo, "/.") || strings.HasSuffix(p.Repo, "/..") || len(p.Asset) > 255 {
		return false
	}
	name, _ := p.asset("v1")
	return tutorialAsset.MatchString(name) && name != "." && name != ".."
}

// Build both the expected upstream URL and the mirrored link from the same
// fixed patterns. Never trust arbitrary links from a release or the disk cache.
func (p tutorialProject) asset(tag string) (name, url string) {
	name = strings.ReplaceAll(p.Asset, "{tag}", tag)
	name = strings.ReplaceAll(name, "{version}", strings.TrimPrefix(tag, "v"))
	return name, "https://github.com/" + p.Repo + "/releases/download/" + tag + "/" + name
}

type tutorialVersion struct {
	Tag        string `json:"tag"`
	Prerelease bool   `json:"prerelease"`
}

type tutorialRelease struct {
	Tag         string    `json:"tag_name"`
	PublishedAt time.Time `json:"published_at"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	Assets      []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
	} `json:"assets"`
}

func tutorialReleases(ctx context.Context, client *http.Client, repo string) []tutorialRelease {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/repos/"+repo+"/releases?per_page=5", nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "SubAndShare")
	res, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil
	}
	var releases []tutorialRelease
	const maxSize = 4 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, maxSize+1))
	if err != nil || len(data) > maxSize || json.Unmarshal(data, &releases) != nil {
		return nil
	}
	return releases
}

func (p tutorialProject) latest(releases []tutorialRelease) tutorialVersion {
	var latest tutorialVersion
	var published time.Time
	for _, release := range releases {
		if release.Draft || !release.PublishedAt.After(published) || !tutorialTag.MatchString(release.Tag) {
			continue
		}
		name, expected := p.asset(release.Tag)
		const prefix = "https://github.com/"
		end := len(prefix) + len(p.Repo)
		for _, asset := range release.Assets {
			if asset.Name == name && len(asset.URL) == len(expected) &&
				strings.HasPrefix(asset.URL, prefix) && strings.EqualFold(asset.URL[len(prefix):end], p.Repo) &&
				asset.URL[end:] == expected[end:] {
				latest = tutorialVersion{release.Tag, release.Prerelease}
				published = release.PublishedAt
				break
			}
		}
	}
	return latest
}

// Track attempts separately from successes. Failed checks count against the
// same twice-daily budget, and never discard the last successful release list.
type tutorialRepoCache struct {
	Checked  time.Time         `json:"checked"`
	Updated  time.Time         `json:"updated"`
	Releases []tutorialRelease `json:"releases"`
}

type tutorialDownloads struct {
	mu        sync.RWMutex
	repos     map[string]tutorialRepoCache
	transport http.RoundTripper
}

// Requests only read a snapshot. A new attachment rule for a known repository
// can match its cached release list immediately, without a second GitHub call.
func (d *tutorialDownloads) list(projects []tutorialProject) []tutorialDownload {
	out := make([]tutorialDownload, 0, len(projects))
	for _, p := range projects {
		if p.ID == "" || !p.valid() {
			continue
		}
		item := tutorialDownload{ID: p.ID}
		if p.URL != "" {
			item.URL = p.staticURL()
		} else {
			d.mu.RLock()
			cached := d.repos[strings.ToLower(p.Repo)]
			d.mu.RUnlock()
			v := p.latest(cached.Releases)
			item.Stale = v.Tag == "" || time.Since(cached.Updated) >= tutorialCheckInterval
			if v.Tag == "" && p.fallback != "" {
				v.Tag, v.Prerelease = p.fallback, true
			}
			if v.Tag != "" {
				_, url := p.asset(v.Tag)
				item.Version, item.URL, item.Prerelease = strings.TrimPrefix(v.Tag, "v"), tutorialMirror+url, v.Prerelease
			}
		}
		out = append(out, item)
	}
	return out
}

// Called only by the background monitor. Do not hold the read lock over I/O.
func (d *tutorialDownloads) update(ctx context.Context, dir string, projects []tutorialProject) {
	due := map[string]string{}
	for _, p := range projects {
		if p.URL != "" || !p.valid() {
			continue
		}
		key := strings.ToLower(p.Repo)
		d.mu.RLock()
		last := d.repos[key].Checked
		d.mu.RUnlock()
		if _, queued := due[key]; !queued && time.Since(last) >= tutorialCheckInterval {
			due[key] = p.Repo
		}
	}
	if len(due) == 0 || ctx.Err() != nil {
		return
	}
	client := &http.Client{Transport: d.transport, Timeout: tutorialFetchTimeout, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	queue := make(chan string, len(due))
	for _, repo := range due {
		queue <- repo
	}
	close(queue)
	var wg sync.WaitGroup
	for range min(4, len(due)) {
		wg.Go(func() {
			for repo := range queue {
				if ctx.Err() != nil {
					return
				}
				key := strings.ToLower(repo)
				now := time.Now().UTC()
				releases := tutorialReleases(ctx, client, repo)
				d.mu.Lock()
				if d.repos == nil {
					d.repos = make(map[string]tutorialRepoCache)
				}
				entry := d.repos[key]
				entry.Checked = now
				if len(releases) > 0 {
					entry.Updated, entry.Releases = now, releases
				}
				d.repos[key] = entry
				d.mu.Unlock()
			}
		})
	}
	wg.Wait()
	if dir != "" {
		if err := d.save(dir); err != nil {
			log.Printf("无法保存教程下载缓存: %v", err)
		}
	}
}

func (d *tutorialDownloads) load(dir string) {
	f, err := os.Open(filepath.Join(dir, tutorialCacheFile))
	if err != nil {
		return
	}
	defer f.Close()
	var saved map[string]tutorialRepoCache
	const maxCache = 8 << 20
	data, err := io.ReadAll(io.LimitReader(f, maxCache+1))
	if err != nil || len(data) > maxCache || json.Unmarshal(data, &saved) != nil {
		return
	}
	for key, entry := range saved {
		if !tutorialRepo.MatchString(key) || entry.Checked.IsZero() || entry.Checked.After(time.Now()) || entry.Updated.After(entry.Checked) {
			delete(saved, key)
		}
	}
	d.mu.Lock()
	d.repos = saved
	d.mu.Unlock()
}

func (d *tutorialDownloads) save(dir string) error {
	f, err := os.CreateTemp(dir, ".tutorial-downloads-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	// The monitor is the only writer and has joined all refresh workers.
	err = json.NewEncoder(f).Encode(d.repos)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, tutorialCacheFile))
}

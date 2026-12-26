package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/text"
)

const (
	maxTutorialBytes = 256 << 10
	maxTutorialImage = 5 << 20
)

var (
	tutorialPart     = regexp.MustCompile(`^[\pL\pN][\pL\pM\pN ._()+-]{0,119}$`)
	tutorialMarkdown = goldmark.New(goldmark.WithExtensions(
		extension.Strikethrough, extension.NewTable(extension.WithTableCellAlignMethod(extension.TableCellAlignAttribute)),
	))
)

type tutorialEntry struct {
	ID       string `json:"id"`
	Platform string `json:"platform"`
	Name     string `json:"name"`
	Label    string `json:"label,omitempty"`
	Download bool   `json:"download"`
	project  tutorialProject
}

// Only read regular files underneath tutorials. A linked directory or file
// must never turn into a download of a different file from the data volume.
func readTutorialFile(root *os.Root, name string, limit int) ([]byte, error) {
	stat, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !stat.Mode().IsRegular() || stat.Size() > int64(limit) {
		return nil, fs.ErrInvalid
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if len(data) > limit {
		return nil, fs.ErrInvalid
	}
	return data, err
}

func readMarkdown(root *os.Root, id string) []byte {
	data, err := readTutorialFile(root, id+".md", maxTutorialBytes)
	if err != nil || !utf8.Valid(data) {
		return nil
	}
	return bytes.TrimSpace(bytes.TrimPrefix(data, []byte("\uFEFF")))
}

func (s *server) openTutorials() (*os.Root, error) {
	dir := filepath.Join(filepath.Dir(s.db.Path()), "tutorials")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	return os.OpenRoot(dir)
}

// Publication is file based. The catalog and the download view are both
// derived from the same directory layout; removing a document removes both.
func tutorialCatalog(root *os.Root) ([]tutorialEntry, error) {
	platforms, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, err
	}
	items := []tutorialEntry{}
	for _, dir := range platforms {
		platform := dir.Name()
		if !dir.IsDir() || !tutorialPart.MatchString(platform) {
			continue
		}
		files, err := fs.ReadDir(root.FS(), platform)
		if err != nil {
			continue
		}
		for _, file := range files {
			name, ok := strings.CutSuffix(file.Name(), ".md")
			if !ok || !file.Type().IsRegular() || !tutorialPart.MatchString(name) || strings.HasSuffix(strings.ToLower(name), ".draft") {
				continue
			}
			id := platform + "/" + name
			if len(readMarkdown(root, id)) == 0 {
				continue
			}
			var project tutorialProject
			config, err := readTutorialFile(root, id+".json", 8192)
			switch {
			case errors.Is(err, fs.ErrNotExist):
				project = defaultTutorialProject(platform, name)
			case err != nil || json.Unmarshal(bytes.TrimPrefix(config, []byte("\uFEFF")), &project) != nil:
				project = tutorialProject{}
			}
			project.ID = id
			items = append(items, tutorialEntry{
				ID: id, Platform: platform, Name: name, Label: project.Label, Download: project.valid(), project: project,
			})
		}
	}
	return items, nil
}

func tutorialScreenshot(dest string) string {
	dest = strings.TrimPrefix(dest, "./")
	name, ok := strings.CutPrefix(dest, "images/")
	if !ok {
		return ""
	}
	name, err := url.PathUnescape(name)
	if err != nil || !tutorialPart.MatchString(name) {
		return ""
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return name
	}
	return ""
}

// The renderer never accepts raw HTML. Rewrite local screenshots to a route
// scoped to the published document; arbitrary remote images are omitted.
func tutorialDocument(source []byte, item tutorialEntry) (ast.Node, map[string]bool) {
	doc := tutorialMarkdown.Parser().Parse(text.NewReader(source))
	images := map[string]bool{}
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if img, ok := n.(*ast.Image); entering && ok {
			name := tutorialScreenshot(string(img.Destination))
			if name == "" {
				img.Destination = nil
			} else {
				images[name] = true
				img.Destination = []byte("/api/tutorial-images/" + url.PathEscape(item.Platform) + "/" + url.PathEscape(item.Name) + "/" + url.PathEscape(name))
				img.SetAttributeString("loading", []byte("lazy"))
			}
		}
		return ast.WalkContinue, nil
	})
	return doc, images
}

// Only known, nonempty documents can be requested. Do not concatenate
// arbitrary user input into a path, even under os.Root.
func findTutorial(root *os.Root, id string) (tutorialEntry, []byte) {
	platform, name, ok := strings.Cut(id, "/")
	if !ok || !tutorialPart.MatchString(platform) || !tutorialPart.MatchString(name) || strings.HasSuffix(strings.ToLower(name), ".draft") {
		return tutorialEntry{}, nil
	}
	info, err := root.Lstat(platform)
	if err != nil || !info.IsDir() {
		return tutorialEntry{}, nil
	}
	return tutorialEntry{ID: id, Platform: platform, Name: name}, readMarkdown(root, id)
}

func (s *server) tutorialSession(r *http.Request) (loginSession, string, bool) {
	sess, ok := s.auth.session(r)
	if !ok {
		return sess, "", false
	}
	c, err := s.load()
	if err == nil {
		if sess.role == roleAdmin {
			return sess, c.AdminUsername, true
		}
		if u := c.personalSubscription(sess); u != nil {
			return sess, u.Account.Username, true
		}
	}
	return sess, "", false
}

func tutorialProjects(items []tutorialEntry) []tutorialProject {
	var projects []tutorialProject
	for _, item := range items {
		if item.Download {
			projects = append(projects, item.project)
		}
	}
	return projects
}

// Check local files separately from GitHub. Newly added software can be
// picked up while the server is running, even if nobody visits the portal.
func (s *server) monitorTutorialDownloads(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		s.refreshTutorialDownloads(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *server) refreshTutorialDownloads(ctx context.Context) {
	root, err := s.openTutorials()
	if err != nil {
		return
	}
	items, err := tutorialCatalog(root)
	root.Close()
	if err == nil {
		s.downloads.update(ctx, filepath.Dir(s.db.Path()), tutorialProjects(items))
	}
}

func (s *server) readTutorial(w http.ResponseWriter, r *http.Request, action, id string) {
	_, username, ok := s.tutorialSession(r)
	if !ok {
		fail(w, 401, "请重新登录")
		return
	}
	root, err := s.openTutorials()
	if err != nil {
		fail(w, 500, "无法打开教程目录")
		return
	}
	defer root.Close()
	if action == "member/tutorialRead" {
		item, source := findTutorial(root, id)
		if len(source) == 0 {
			fail(w, 404, "教程不存在，请刷新页面")
			return
		}
		doc, _ := tutorialDocument(source, item)
		var html bytes.Buffer
		if tutorialMarkdown.Renderer().Render(&html, source, doc) != nil {
			fail(w, 500, "无法读取教程")
			return
		}
		respond(w, 200, jsonObj{"html": html.String()})
		return
	}
	items, err := tutorialCatalog(root)
	if err != nil {
		fail(w, 500, "无法读取教程目录")
		return
	}
	if action == "member/tutorial" {
		respond(w, 200, jsonObj{"username": username, "tutorials": items})
		return
	}
	respond(w, 200, s.downloads.list(tutorialProjects(items)))
}

func (s *server) tutorialImage(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.tutorialSession(r); !ok {
		fail(w, 401, "请重新登录")
		return
	}
	root, err := s.openTutorials()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer root.Close()
	item, source := findTutorial(root, r.PathValue("platform")+"/"+r.PathValue("app"))
	image := r.PathValue("image")
	if len(source) == 0 {
		http.NotFound(w, r)
		return
	}
	_, images := tutorialDocument(source, item)
	dir := item.Platform + "/images"
	info, err := root.Lstat(dir)
	if !images[image] || err != nil || !info.IsDir() {
		http.NotFound(w, r)
		return
	}
	data, err := readTutorialFile(root, dir+"/"+image, maxTutorialImage)
	kind := http.DetectContentType(data)
	if err != nil || !slices.Contains([]string{"image/png", "image/jpeg", "image/webp", "image/gif"}, kind) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", kind)
	_, _ = w.Write(data)
}

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"subandshare/internal/inbound"
	"subandshare/internal/panel"
	"subandshare/internal/subscription"
)

func (s *server) portalRoutes(mux *http.ServeMux) {
	for route, file := range map[string]string{
		"{$}": "portal/index.html", "portal.js": "portal/portal.js", "portal.css": "portal/portal.css",
		"tutorial": "portal/index.html", "tutorial.js": "portal/tutorial.js", "tutorial.css": "portal/tutorial.css",
		"logo.svg": "logo.svg", "mesh.svg": "mesh.svg",
	} {
		mux.HandleFunc("GET /portal/"+route, func(w http.ResponseWriter, r *http.Request) {
			http.ServeFileFS(w, r, assets, "web/"+file)
		})
	}
}

type portalNode struct {
	MachineName string     `json:"machineName"`
	Relay       bool       `json:"relay,omitempty"`
	Multiplier  multiplier `json:"multiplier"`
	Name        string     `json:"name"`
	Protocol    string     `json:"protocol"`
	Network     string     `json:"network"`
	Security    string     `json:"security"`
	Port        int        `json:"port"`
	Enable      bool       `json:"enable"`
	Link        string     `json:"link,omitempty"`
}

// Expose only the subscriber's own client URIs, never server keys or panel records.
type portalData struct {
	Role         string       `json:"role"`
	Username     string       `json:"username"`
	Name         string       `json:"name"`
	Status       string       `json:"status"`
	Pending      bool         `json:"pending,omitempty"`
	UsagePending bool         `json:"usagePending,omitempty"`
	Monthly      bool         `json:"monthly"`
	Up           int64        `json:"up"`
	Down         int64        `json:"down"`
	Total        int64        `json:"total"`
	Remaining    int64        `json:"remaining"`
	ExpiryTime   int64        `json:"expiryTime"`
	Link         string       `json:"link"`
	Nodes        []portalNode `json:"nodes"`
}

// An administrator has no implicit grant. Only an explicitly associated
// subscription is visible here, even if other users have matching names.
func (c config) personalSubscription(sess loginSession) *subscriber {
	for i := range c.Users {
		u := &c.Users[i]
		if !u.Account.Active {
			continue
		}
		switch sess.role {
		case roleAdmin:
			if u.Account.Admin && u.Account.Username == c.AdminUsername {
				return u
			}
		case roleUser:
			if !u.Account.Admin && u.ID == sess.userID && u.Desired.Enable && u.Pending != "删除" && string(u.Account.Salt) == sess.salt {
				return u
			}
		}
	}
	return nil
}

func (s *server) personalAction(w http.ResponseWriter, r *http.Request, action string, change passwordChange) {
	denied := func() { fail(w, 401, "请重新登录") }
	if _, ok := s.auth.session(r); !ok {
		denied()
		return
	}
	s.write.Lock()
	defer s.write.Unlock()
	if r.Context().Err() != nil {
		return
	}
	sess, ok := s.auth.session(r)
	if !ok {
		denied()
		return
	}
	c, err := s.load()
	if err != nil {
		fail(w, 500, "无法读取配置")
		return
	}
	u := c.personalSubscription(sess)
	if sess.role != roleAdmin && u == nil {
		denied()
		return
	}
	switch action {
	case "member/password":
		if err := s.changePassword(&c, sess, change); err != nil {
			fail(w, 400, err.Error())
			return
		}
		s.auth.logout(w, r)
	case "member/rotate":
		if u == nil || u.Pending != "" || !u.Desired.Enable {
			fail(w, 400, "暂无可更换链接的个人订阅")
			return
		}
		i := slices.IndexFunc(c.Users, func(x subscriber) bool { return x.ID == u.ID })
		if err := s.replaceSubscriptionLink(r.Context(), &c, i); err != nil {
			// The replacement key is already durable. Never expose panel
			// diagnostics to members or invite them to rotate it again.
			if errors.Is(err, errSaved) {
				respond(w, http.StatusAccepted, jsonObj{"pending": true})
				return
			}
			fail(w, 400, "暂时无法更换订阅链接，请稍后再试")
			return
		}
		respond(w, 200, true)
	}
}

func (s *server) portalMe(w http.ResponseWriter, r *http.Request) {
	denied := func() { fail(w, 401, "请重新登录") }
	sess, ok := s.auth.session(r)
	if !ok {
		denied()
		return
	}
	c, err := s.load()
	if err != nil {
		fail(w, 503, "无法读取配置")
		return
	}
	// Report only this session's own outstanding subscription work.
	u := c.personalSubscription(sess)
	pending := u != nil && (c.syncing(*u) || u.Pending != "")
	// Keep the console available to administrators during panel outages.
	adminView := func(status string) {
		respond(w, 200, portalData{Role: roleAdmin, Username: c.AdminUsername, Status: status,
			Pending: pending && status == "unavailable", Nodes: []portalNode{}})
	}
	unavailable := func() {
		if sess.role == roleAdmin {
			adminView("unavailable")
			return
		}
		if pending {
			respond(w, http.StatusServiceUnavailable, jsonObj{"pending": true, "error": "正在同步订阅"})
			return
		}
		fail(w, 503, "暂时无法核对订阅信息，请稍后刷新")
	}
	if u == nil {
		if sess.role == roleAdmin {
			adminView("unassigned")
		} else {
			denied()
		}
		return
	}
	if sess.role == roleAdmin && !u.Desired.Enable {
		adminView("disabled")
		return
	}
	if pending {
		unavailable()
		return
	}
	select {
	case s.shareSlots <- struct{}{}:
		defer func() { <-s.shareSlots }()
	default:
		unavailable()
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	data, err := s.portalSnapshot(ctx, c, *u)
	if err != nil {
		unavailable()
		return
	}
	// Recheck the session, assignment, URL and grant after remote calls.
	fresh, err := s.load()
	if err != nil || fresh.PublicURL != c.PublicURL || !samePanels(c, fresh, *u) {
		unavailable()
		return
	}
	now, ok := s.auth.session(r)
	if !ok || sess != now {
		denied()
		return
	}
	current := fresh.personalSubscription(sess)
	if current == nil || !sameGrant(*u, *current) || u.Name != current.Name {
		unavailable()
		return
	}
	if current.Desired.ExpiryTime > 0 && current.Desired.ExpiryTime <= time.Now().UnixMilli() {
		data.Status, data.Link = "expired", ""
		for i := range data.Nodes {
			data.Nodes[i].Link = ""
		}
	}
	data.Role = sess.role
	respond(w, 200, data)
}

func (s *server) portalSnapshot(ctx context.Context, c config, u subscriber) (portalData, error) {
	data, _, err := s.aggregate(ctx, c, u)
	return data, err
}

type panelShare struct {
	usage    counter
	nodes    []portalNode
	links    []string
	disabled bool
	err      error
}

func sameIDs(a, b []int) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// Scope the two common reads to a single subscription request. Neither
// identity checks nor client traffic are shared across distinct grants.
type sharePanel struct {
	client func() (*panel.Client, error)
	rows   func() ([]inbound.Summary, error)
}

func (s *server) sharePanels(ctx context.Context, c config, u subscriber) map[string]sharePanel {
	panels := make(map[string]sharePanel)
	for _, b := range u.Panels {
		id := b.MachineID
		if _, ok := panels[id]; ok {
			continue
		}
		client := sync.OnceValues(func() (*panel.Client, error) {
			return s.verifiedPanel(ctx, c, id)
		})
		rows := sync.OnceValues(func() ([]inbound.Summary, error) {
			p, err := client()
			if err != nil {
				return nil, err
			}
			return inbound.List(ctx, p)
		})
		panels[id] = sharePanel{client: client, rows: rows}
	}
	return panels
}

func (s *server) panelShare(ctx context.Context, c config, u subscriber, e linkEdge, panels map[string]sharePanel) (out panelShare) {
	if path := c.pathRotation(u, e); path != nil {
		// Do not query an unavailable panel or publish the old credentials.
		out.usage = path.Usage
		return
	}
	if c.RateChanges[ruleTag(e, u)] {
		out.usage = s.lastUsage(u.Panels[e.ID])
		return
	}
	b, ok := u.Panels[e.ID]
	if !ok || b.Closing != nil || b.Creating || b.NextRecord != nil || !sameIDs(b.IDs, []int{e.InboundID}) {
		out.err = subscription.ErrDenied
		return
	}
	m, _ := c.machine(e.MachineID)
	exit, _ := c.machine(e.ExitID)
	entry := panels[b.MachineID]
	p, err := entry.client()
	if err != nil {
		out.err = err
		return
	}
	var v subscription.View
	var links []string
	blocked := e.cross() && u.Panels[e.hop()].TransitBlocked
	if u.Capped || blocked {
		v, err = subscription.Get(ctx, p, b.Record)
	} else {
		v, links, err = subscription.PortalLinks(ctx, p, b.Record, u.native(e, e.ID, false))
	}
	if err != nil || !sameIDs(v.InboundIDs, b.IDs) || v.UUID != b.UUID || v.Flow != "xtls-rprx-vision" {
		out.err = subscription.ErrDenied
		if err != nil {
			out.err = err
		}
		return
	}
	out.usage = counter{v.Up, v.Down}
	s.rememberUsage(b.Record, out.usage)
	if blocked {
		return
	}
	out.disabled = !v.Enable && !v.Expired() && !v.Exhausted()
	if e.cross() {
		h, ok := u.Panels[e.hop()]
		if !ok || h.Creating || h.NextRecord != nil {
			out.err = subscription.ErrDenied
			return
		}
		hp, err := panels[h.MachineID].client()
		if err != nil {
			out.err = err
			return
		}
		hv, err := subscription.Get(ctx, hp, h.Record)
		if err != nil || hv.UUID != h.UUID || hv.Flow != "xtls-rprx-vision" || !sameIDs(hv.InboundIDs, h.IDs) {
			out.err = subscription.ErrDenied
			return
		}
		out.disabled = out.disabled || (!hv.Enable && !hv.Expired() && !hv.Exhausted())
		if !hv.CanShare() {
			links = nil
		}
	}
	rows, err := entry.rows()
	if err != nil {
		out.err = err
		return
	}
	i := slices.IndexFunc(rows, func(r inbound.Summary) bool { return r.ID == e.InboundID && r.NodeID == 0 })
	if i < 0 {
		out.err = subscription.ErrDenied
		return
	}
	row := rows[i]
	name := e.NodeName
	if name == "" {
		remark := strings.TrimSpace(row.Remark)
		if remark == "" {
			remark = fmt.Sprintf("入站 #%d", row.ID)
		}
		name = m.Name + " · " + remark + " → " + exit.Name + " · " + e.OutboundTag
	}
	node := portalNode{MachineName: m.Name, Relay: e.cross(), Multiplier: e.rate(), Name: name, Protocol: row.Protocol, Network: row.Network, Security: row.Security, Port: row.Port, Enable: eligible(row)}
	if node.Enable {
		for _, link := range links {
			parsed, err := url.Parse(link)
			target, ok := parseTarget(link)
			if err != nil || parsed.User == nil || parsed.User.Username() != b.UUID || parsed.Query().Get("flow") != "xtls-rprx-vision" || !ok || !target.matches(row) {
				continue
			}
			parsed.Fragment = name
			parsed.RawFragment = ""
			node.Link = parsed.String()
			out.links = []string{node.Link}
			break
		}
	}
	out.nodes = []portalNode{node}
	return
}

func (s *server) aggregate(ctx context.Context, c config, u subscriber) (portalData, []string, error) {
	if c.syncing(u) || u.Pending != "" {
		return portalData{}, nil, subscription.ErrDenied
	}
	edges := c.edgesFor(u)
	panels := s.sharePanels(ctx, c, u)
	parts := make([]panelShare, len(edges))
	var wg sync.WaitGroup
	for i, e := range edges {
		wg.Go(func() { parts[i] = s.panelShare(ctx, c, u, e, panels) })
	}
	wg.Wait()
	out := portalData{Username: u.Account.Username, Name: u.Name, Nodes: []portalNode{}, Monthly: u.Desired.Monthly, Total: u.Desired.Total, ExpiryTime: u.Desired.ExpiryTime}
	used := u.Carried
	var links []string
	disabled := !u.Desired.Enable
	for i, part := range parts {
		if path := c.pathRotation(u, edges[i]); path != nil && !path.Entry || c.RateChanges[ruleTag(edges[i], u)] {
			out.UsagePending = true
		}
		if part.err != nil {
			return portalData{}, nil, part.err
		}
		if !u.addUsage(&used, edges[i].ID, part.usage) {
			return portalData{}, nil, subscription.ErrDenied
		}
		disabled = disabled || part.disabled
		links = append(links, part.links...)
		out.Nodes = append(out.Nodes, part.nodes...)
	}
	out.Up, out.Down = used.Up, used.Down
	out.Remaining = max(0, out.Total-used.Up-used.Down)
	switch {
	case out.ExpiryTime > 0 && out.ExpiryTime <= time.Now().UnixMilli():
		out.Status = "expired"
	case u.Capped || used.spent(out.Total):
		out.Status = "exhausted"
		out.Remaining = 0
	case disabled:
		out.Status = "disabled"
	case len(links) == 0:
		out.Status = "empty"
	default:
		out.Status = "active"
		out.Link = c.subscriptionURL(u.Key)
		return out, links, nil
	}
	for i := range out.Nodes {
		out.Nodes[i].Link = ""
	}
	return out, nil, nil
}

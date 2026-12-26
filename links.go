package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"subandshare/internal/inbound"
	"subandshare/internal/outbound"
	"subandshare/internal/panel"
	"subandshare/internal/relay"
	"subandshare/internal/subscription"
)

type linkEdge struct {
	ID          string     `json:"id,omitempty"`
	MachineID   string     `json:"machineId"`
	InboundID   int        `json:"inboundId"`
	ExitID      string     `json:"exitId"`
	OutboundTag string     `json:"outboundTag"`
	TransitID   int        `json:"transitId,omitempty"`
	NodeName    string     `json:"nodeName,omitempty"`
	Multiplier  multiplier `json:"multiplier,omitempty"`
}

func (e linkEdge) cross() bool { return e.MachineID != e.ExitID }
func (e linkEdge) hop() string { return e.ID + "-hop" }
func (e linkEdge) equal(other linkEdge) bool {
	return e.route() == other.route()
}

func eligible(r inbound.Summary) bool {
	return r.NodeID == 0 && r.Enable && !r.ExcludeFromSub && r.Vision &&
		r.Tag != "" && (r.ExpiryTime <= 0 || r.ExpiryTime > time.Now().UnixMilli())
}

type linkMachine struct {
	ID             string                 `json:"id"`
	Targets        []string               `json:"targets"`
	FirstInboundID int                    `json:"firstInboundId"`
	Error          string                 `json:"error,omitempty"`
	Rows           []inbound.Summary      `json:"-"`
	Revision       string                 `json:"-"`
	Snapshot       *outbound.LinkSnapshot `json:"-"`
}

func (m linkMachine) row(id int) (inbound.Summary, bool) {
	for _, r := range m.Rows {
		if r.NodeID == 0 && r.ID == id {
			return r, true
		}
	}
	return inbound.Summary{}, false
}

type linkInventory struct {
	Version        string             `json:"version"`
	GlobalLinks    []globalLink       `json:"globalLinks"`
	Profiles       []profileInventory `json:"profiles"`
	Machines       []linkMachine      `json:"machines"`
	Pending        bool               `json:"pending"`
	RatePending    bool               `json:"ratePending,omitempty"`
	PendingProfile string             `json:"pendingProfile"`
	Error          string             `json:"error,omitempty"`
}

func (v linkInventory) machine(id string) linkMachine {
	for _, m := range v.Machines {
		if m.ID == id {
			return m
		}
	}
	return linkMachine{Error: "服务器不存在"}
}

// Keep the profile revision separate from the panel inventory. Editing
// existing paths never needs to rediscover their endpoints or transit IDs.
func (c config) localLinks() linkInventory {
	v := linkInventory{Machines: []linkMachine{}, Pending: c.LinksPending, PendingProfile: c.PendingProfile, Error: c.LinksError}
	v.RatePending = len(c.RateChanges) > 0
	defaults := c.linkDefaults()
	v.GlobalLinks = make([]globalLink, 0, len(defaults))
	seen := make(map[linkRoute]bool)
	for i, summary := range c.profileSummaries() {
		v.Profiles = append(v.Profiles, profileInventory{summary, append([]linkEdge{}, c.Profiles[i].Edges...), defaults})
		for _, e := range c.Profiles[i].Edges {
			if !seen[e.route()] {
				v.GlobalLinks = append(v.GlobalLinks, defaults[e.route()].globalLink)
				seen[e.route()] = true
			}
		}
	}
	raw, _ := json.Marshal([]any{v.Profiles, v.GlobalLinks})
	v.Version = fmt.Sprintf("%x", sha256.Sum256(raw))
	return v
}

func (s *server) linkInventory(ctx context.Context, c config) linkInventory {
	v := c.localLinks()
	v.Machines = make([]linkMachine, len(c.Machines))
	// Bound concurrent template reads. Only access protected resources
	// after checking the GUID, and keep failures local to their panel.
	slots := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, m := range c.Machines {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			row := &v.Machines[i]
			row.ID, row.Targets = m.ID, []string{}
			p, err := s.verifiedPanel(ctx, c, m.ID)
			if err != nil {
				row.Error = err.Error()
				return
			}
			var reads sync.WaitGroup
			var rowsErr error
			reads.Go(func() { row.Rows, rowsErr = inbound.List(ctx, p) })
			targets, revision, snapshot, err := outbound.ReadLinkSnapshot(ctx, p)
			reads.Wait()
			if rowsErr != nil {
				row.Error = rowsErr.Error()
				return
			}
			row.Targets, row.Revision, row.Snapshot = targets, revision, snapshot
			if err != nil {
				row.Error = err.Error()
			}
		})
	}
	wg.Wait()
	// Preserve deterministic versions regardless of response order.
	hash := sha256.New()
	for i := range v.Machines {
		row := &v.Machines[i]
		for _, r := range row.Rows {
			if r.NodeID != 0 {
				continue
			}
			if eligible(r) {
				row.FirstInboundID = r.ID
			}
			break
		}
		fmt.Fprintf(hash, "%s/%s/%s/%d/%v", row.ID, row.Revision, row.Error, row.FirstInboundID, row.Targets)
		for _, r := range row.Rows {
			if r.NodeID == 0 {
				fmt.Fprintf(hash, "/%d/%s/%t", r.ID, r.Tag, eligible(r))
			}
		}
	}
	v.Version += fmt.Sprintf(".%x", hash.Sum(nil))
	return v
}

func (e *linkEdge) cleanName() error {
	e.NodeName = strings.TrimSpace(e.NodeName)
	if e.NodeName != "" && (!validUsername(e.NodeName) || strings.ContainsAny(e.NodeName, "\u2028\u2029")) {
		return errors.New("节点名称不能超过 64 个字符，不能包含换行或控制字符")
	}
	return nil
}

func validateEdges(v linkInventory, edges []linkEdge, old []linkEdge) ([]linkEdge, error) {
	var result []linkEdge
	for _, e := range edges {
		if err := e.cleanName(); err != nil {
			return nil, err
		}
		a, b := v.machine(e.MachineID), v.machine(e.ExitID)
		r, ok := a.row(e.InboundID)
		if a.Error != "" || b.Error != "" || !ok || !eligible(r) ||
			!slices.Contains(b.Targets, e.OutboundTag) || strings.EqualFold(e.OutboundTag, "blocked") || outbound.IsLink(e.OutboundTag) {
			return nil, errors.New("链路的入口或出口不可用，请刷新并检查配置")
		}
		if slices.ContainsFunc(result, e.equal) {
			return nil, errors.New("链路重复")
		}
		e.ID, e.TransitID = random(8), 0
		if e.cross() {
			if b.FirstInboundID == 0 {
				return nil, errors.New("出口服务器第一个本机入站必须启用 VLESS + RAW + REALITY 和 Vision")
			}
			e.TransitID = b.FirstInboundID
		}
		for _, prior := range old {
			if e.equal(prior) && e.TransitID == prior.TransitID {
				e.ID = prior.ID
				break
			}
		}
		result = append(result, e)
	}
	return result, nil
}

// Use only stored IDs. A duplicate or new endpoint requires full validation.
func matchExistingPaths(before, after []linkEdge) bool {
	if len(before) != len(after) {
		return false
	}
	seen := make(map[string]bool, len(before))
	for i, e := range after {
		j := slices.IndexFunc(before, e.equal)
		if j < 0 || seen[before[j].ID] {
			return false
		}
		after[i].ID, after[i].TransitID = before[j].ID, before[j].TransitID
		seen[before[j].ID] = true
	}
	return true
}

func (s *server) manageLinks(ctx context.Context, c *config, action string, body []byte) (any, error) {
	if action == "linksGlobalSave" {
		return s.saveGlobalLinks(c, body)
	}
	if action == "linksSync" && c.hasPending() {
		return true, s.resumePending(ctx, c)
	}
	if action == "linksSave" && len(c.RateChanges) > 0 {
		return nil, errors.New("已保存的倍率正在后台同步，请稍后再修改")
	}
	if action != "linksGet" && !(action == "linksSave" && c.LinksPending && c.Rotation == nil && len(c.DetachKeys) == 0) {
		if err := s.beforeEdit(ctx, c); err != nil {
			return nil, err
		}
	}
	var req struct {
		Version, ProfileID, Name string
		Edges                    []linkEdge
		DetailsOnly              bool
		Background               bool
	}
	// A browser that lost a save response only needs the persisted
	// profiles. Do not wait for remote inventories to confirm that write.
	if action == "linksGet" && json.Unmarshal(body, &req) == nil && req.DetailsOnly {
		return c.localLinks(), nil
	}
	if action == "linksSync" && len(body) != 0 && json.Unmarshal(body, &req) != nil {
		return nil, errors.New("无效链路参数")
	}
	if action != "linksGet" && action != "linksSync" {
		err := json.Unmarshal(body, &req)
		if errors.Is(err, errMultiplier) {
			return nil, err
		}
		local, remote, full := strings.Cut(req.Version, ".")
		if err != nil || local != c.localLinks().Version || full && (len(remote) != sha256.Size*2 || strings.Trim(remote, "0123456789abcdef") != "") {
			return nil, errors.New("链路配置已变化，请刷新")
		}
		// These edits touch only local metadata. The local revision also
		// covers profile assignments and outstanding invitations.
		switch action {
		case "linksCreate", "linksRename", "linksDelete":
			return s.editProfile(c, action, req.ProfileID, req.Name)
		}
		if !full {
			return nil, errors.New("链路配置已变化，请刷新")
		}
		if action == "linksSave" && !c.LinksPending && req.Edges != nil {
			if p := c.profile(req.ProfileID); p != nil && matchExistingPaths(p.Edges, req.Edges) {
				if err := c.profileDetails(p, req.Edges, body); err != nil {
					return nil, err
				}
				return s.saveLinkDetails(c, p, req.Edges)
			}
		}
	}
	v := s.linkInventory(ctx, *c)
	if action != "linksGet" && action != "linksSync" && req.Version != v.Version {
		return nil, errors.New("链路配置已变化，请刷新")
	}
	switch action {
	case "linksGet":
		return v, nil
	case "linksSave", "linksSync":
	default:
		return nil, errors.New("未知链路操作")
	}
	if action == "linksSave" {
		p := c.profile(req.ProfileID)
		if p == nil {
			return nil, errors.New("找不到链路规则，请刷新")
		}
		if c.PendingProfile != "" && c.PendingProfile != p.ID {
			return nil, errors.New("请先完成待处理规则的链路同步")
		}
		if req.Edges == nil {
			return nil, errors.New("请提交完整的连线列表")
		}
		edges, err := validateEdges(v, req.Edges, p.Edges)
		if err != nil {
			return nil, err
		}
		// A manual repair may remove a broken target. The full sync below
		// supersedes the narrower inbound refresh, but not its watch setting.
		if change := c.PendingInbound; change != nil {
			if change.Watch {
				if err := s.beforeEdit(ctx, c); err != nil {
					return nil, err
				}
			}
			c.PendingInbound = nil
		}
		if err := c.profileDetails(p, edges, body); err != nil {
			return nil, err
		}
		p.Edges = edges
		c.storeLinkDefaults(c.linkDefaults())
		// A repair within an interrupted global rotation must finish
		// updating all users, including those in other profiles.
		if c.LinksPending && c.PendingProfile == "" {
			return true, s.startLinkSync(ctx, c, "", nil, req.Background)
		}
		return true, s.startLinkSync(ctx, c, p.ID, nil, req.Background)
	}
	changed := false
	for i, p := range c.Profiles {
		if c.PendingProfile != "" && c.PendingProfile != p.ID {
			continue
		}
		edges, err := validateEdges(v, p.Edges, p.Edges)
		if err != nil {
			return nil, fmt.Errorf("规则「%s」：%w", p.Name, err)
		}
		changed = changed || !slices.Equal(p.Edges, edges)
		c.Profiles[i].Edges = edges
	}
	if changed {
		// The first eligible transit may have moved, even on a profile
		// with no subscribers yet. Persist the newly validated endpoints.
		return true, s.startLinkSync(ctx, c, "", nil, req.Background)
	}
	return true, s.manualLinkSync(ctx, c, v, req.Background)
}

// Persist user identities before any panel changes. An interrupted operation
// reuses the same email, UUID and subscription ID on the next synchronization.
func planBindings(c *config, u *subscriber) {
	for _, e := range c.edgesFor(*u) {
		if u.Pending == "删除" {
			break
		}
		if _, ok := u.Panels[e.ID]; !ok {
			b := newBinding(e.MachineID, e.InboundID, false, e.cross())
			b.Multiplier = e.rate()
			u.Panels[e.ID] = b
		}
		if e.cross() {
			if _, ok := u.Panels[e.hop()]; !ok {
				u.Panels[e.hop()] = newBinding(e.ExitID, e.TransitID, true, false)
			}
		}
	}
}

func newBinding(machineID string, inboundID int, transit, double bool) panelBinding {
	return panelBinding{MachineID: machineID, IDs: []int{inboundID}, Record: newRecord(), UUID: subscription.NewUUID(), Creating: true, Transit: transit, Double: double}
}

const linkBatchSize = 16

var errLinkQueued = errors.New("链路任务已在后台排队")

func (s *server) startLinkSync(ctx context.Context, c *config, profileID string, verified map[string]bool, background bool) error {
	c.LinksPending, c.PendingProfile = true, profileID
	c.LinkStages = make(map[string]bool)
	work := 0
	for i := range c.Users {
		u := &c.Users[i]
		if !c.syncing(*u) || u.Pending != "" {
			continue
		}
		if verified[u.ID] || len(u.Panels) == 0 && len(c.edgesFor(*u)) == 0 {
			c.LinkStages["verified:"+u.ID] = true
			continue
		}
		u.Pending = "链路同步"
		work += max(len(u.Panels), len(c.edgesFor(*u)))
	}
	if err := s.save(*c); err != nil {
		return err
	}
	// Only callers that understand accepted/pending opt into asynchronous
	// completion. The durable plan also resumes after a process restart.
	if background && work >= linkBatchSize {
		s.wakeSync()
		return errLinkQueued
	}
	return s.finishLinkSync(ctx, c)
}

// Resume only unfinished work. Starting a new sync here would disable
// entries that were already re-enabled before an interruption.
func (s *server) finishLinkSync(ctx context.Context, c *config) error {
	var err error
	if len(c.RateChanges) > 0 {
		err = s.applyRateChanges(ctx, c)
	} else if len(c.DetachKeys) > 0 {
		err = s.finishDetach(ctx, c)
	} else if c.PendingInbound != nil {
		err = s.applyInboundChange(ctx, c)
	} else {
		err = s.applyLinks(ctx, c)
	}
	if err != nil {
		c.LinksError = err.Error()
		if saveErr := s.save(*c); saveErr != nil {
			return saveErr
		}
		return fmt.Errorf("%w链路同步。%w", errSaved, err)
	}
	c.LinksPending, c.PendingProfile, c.LinksError = false, "", ""
	c.PendingInbound = nil
	c.DetachKeys = nil
	c.RateChanges = nil
	c.LinkStages = nil
	return s.save(*c)
}

func (s *server) applyLinks(ctx context.Context, c *config) error {
	// An interrupted v1.3.0 rate edit may already have disabled entries.
	// Complete its full route sync before enabling them. Checkpoint the
	// expensive staging work even if it spans multiple retry windows.
	if c.LinksPending && c.Rotation == nil && c.LinkStages == nil {
		c.LinkStages = make(map[string]bool)
	}
	// A single durable plan covers all identities and former panels. Legacy
	// pending work and individual edits can still need new bindings here.
	changed := false
	for i := range c.Users {
		u := &c.Users[i]
		if u.Pending == "" || c.LinkStages[u.ID] {
			continue
		}
		// Keep the former panels in the durable plan even if a retry
		// runs after the last obsolete client was removed.
		for _, b := range u.Panels {
			if !slices.Contains(c.LinkMachines, b.MachineID) {
				c.LinkMachines = append(c.LinkMachines, b.MachineID)
				changed = true
			}
		}
		before := len(u.Panels)
		planBindings(c, u)
		changed = changed || before != len(u.Panels)
	}
	if changed {
		if err := s.save(*c); err != nil {
			return err
		}
	}
	// Stage only idempotent operations in batches. Identity replacement,
	// billing boundaries, retiring and resetting retain their own checkpoints.
	progress := new(linkProgress)
	for i := range c.Users {
		u := &c.Users[i]
		if u.Pending == "" || c.LinkStages[u.ID] {
			continue
		}
		if err := s.stageUser(ctx, c, u, progress); err != nil {
			u.LastError = err.Error()
			return err
		}
		if c.LinkStages != nil {
			c.LinkStages[u.ID] = true
		}
	}
	if progress.count > 0 {
		if err := s.save(*c); err != nil {
			return err
		}
	}
	if err := s.writeLinkRules(ctx, c); err != nil {
		return err
	}
	c.LinkMachines = nil
	progress = new(linkProgress)
	for i := 0; i < len(c.Users); {
		u := &c.Users[i]
		if u.Pending == "" {
			i++
			continue
		}
		if u.Pending == "删除" {
			c.Users = slices.Delete(c.Users, i, i+1)
		} else {
			for _, e := range c.edgesFor(*u) {
				key := "enabled:" + ruleTag(e, *u)
				if err := s.putBinding(ctx, c, u, e.ID, u.native(e, e.ID, u.Capped), progress, c.LinkStages[key]); err != nil {
					u.LastError = err.Error()
					return err
				}
				if c.LinkStages != nil {
					c.LinkStages[key] = true
					if err := progress.step(s, c); err != nil {
						return err
					}
				}
			}
			for _, e := range c.edgesFor(*u) {
				delete(c.LinkStages, "enabled:"+ruleTag(e, *u))
				delete(c.LinkStages, ruleTag(e, *u))
			}
			u.Pending, u.LastError = "", ""
			i++
		}
	}
	// finishLinkSync commits the remaining completions and clears the plan
	// together. An individual edit has no enclosing transaction.
	if c.LinkStages == nil {
		return s.save(*c)
	}
	return nil
}

// A GUID check is shared only within one short batch and phase. Each
// credential is still checked separately before and after panel mutations.
type linkProgress struct {
	count   int
	panels  map[string]*panel.Client
	until   time.Time
	resumed map[string]*quotaPanel
}

func (p *linkProgress) client(ctx context.Context, s *server, c config, id string) (*panel.Client, error) {
	if time.Now().After(p.until) {
		p.panels = make(map[string]*panel.Client)
		p.until = time.Now().Add(2 * time.Second)
	}
	if client := p.panels[id]; client != nil {
		return client, nil
	}
	client, err := s.verifiedPanel(ctx, c, id)
	if err == nil {
		p.panels[id] = client
	}
	return client, err
}

func (p *linkProgress) step(s *server, c *config) error {
	p.count++
	if p.count < linkBatchSize {
		return nil
	}
	p.count = 0
	clear(p.panels)
	return s.save(*c)
}

func (s *server) pauseEntries(ctx context.Context, c *config, u *subscriber) error {
	// Legacy global rotations also used "轮换" during a full link sync.
	// They must respect LinkStages and may be creating or retiring clients.
	if u.Pending == "轮换" && (!c.LinksPending || c.Rotation != nil) {
		return s.stageLinkReplacement(ctx, c, u)
	}
	for _, key := range slices.Sorted(maps.Keys(u.Panels)) {
		b := u.Panels[key]
		if b.Creating || b.Transit || b.Closing != nil || c.LinkStages[ruleTag(linkEdge{ID: key}, *u)] {
			continue
		}
		p, err := s.verifiedPanel(ctx, *c, b.MachineID)
		if err == nil {
			rec := b.Record
			if b.NextRecord != nil {
				// A previous attempt may already have replaced the native subId.
				if _, e := subscription.Get(ctx, p, *b.NextRecord); e == nil {
					rec = *b.NextRecord
				}
			}
			v, e := subscription.Get(ctx, p, rec)
			err = e
			if u.Pending == "删除" && errors.Is(err, panel.ErrNotFound) {
				// A delete may have committed before its response was lost.
				// retire will verify absence again before dropping the binding.
				continue
			}
			if err == nil && !sameIDs(v.InboundIDs, b.IDs) {
				err = subscription.ErrDenied
			}
			if err == nil && v.Enable {
				v.Enable = false
				err = subscription.Update(ctx, p, rec, v.Input)
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *server) stageUser(ctx context.Context, c *config, u *subscriber, progress *linkProgress) error {
	// Do not install new routes or enable any client until all entries
	// are paused and any personal credential replacement has completed.
	if err := s.pauseEntries(ctx, c, u); err != nil {
		return err
	}
	want := map[string]bool{}
	if u.Pending != "删除" {
		for _, e := range c.edgesFor(*u) {
			want[e.ID] = true
			if e.cross() {
				want[e.hop()] = true
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(u.Panels)) {
		if !want[key] {
			if err := s.retire(ctx, c, u, key, u.Panels[key], u.Pending == "删除"); err != nil {
				return err
			}
		}
	}
	if u.Pending == "删除" {
		return nil
	}
	if u.Pending == "重置" {
		if err := s.resetPanels(ctx, c, u); err != nil {
			return err
		}
	}
	if err := s.setRates(ctx, c, u); err != nil {
		return err
	}
	if u.Desired.Enable && u.Desired.Total > 0 && !u.Capped {
		usage, err := s.currentUsage(ctx, *c, *u)
		if err != nil {
			return err
		}
		if usage.spent(u.Desired.Total) {
			u.Capped = true
			if err = s.save(*c); err != nil {
				return err
			}
		}
	}
	// Transit clients and their outbound credentials are ready first.
	for _, e := range c.edgesFor(*u) {
		if c.LinkStages[ruleTag(e, *u)] {
			continue
		}
		if e.cross() {
			k := e.hop()
			x := u.native(e, k, u.Capped)
			if err := s.putBinding(ctx, c, u, k, x, progress, false); err != nil {
				return err
			}
			if err := s.refreshTransit(ctx, *c, u, e); err != nil {
				return err
			}
		}
		x := u.native(e, e.ID, true)
		if err := s.putBinding(ctx, c, u, e.ID, x, progress, false); err != nil {
			return err
		}
		if c.LinkStages != nil {
			c.LinkStages[ruleTag(e, *u)] = true
		}
		if err := progress.step(s, c); err != nil {
			return err
		}
	}
	return nil
}

func (s *server) refreshTransit(ctx context.Context, c config, u *subscriber, e linkEdge) error {
	k := e.hop()
	b, ok := u.Panels[k]
	if !ok || !b.Transit || b.MachineID != e.ExitID || !sameIDs(b.IDs, []int{e.TransitID}) {
		return subscription.ErrDenied
	}
	x := u.native(e, k, u.Capped)
	if x.Enable && (x.ExpiryTime == 0 || x.ExpiryTime > time.Now().UnixMilli()) {
		p, err := s.verifiedPanel(ctx, c, b.MachineID)
		if err != nil {
			return err
		}
		view, links, err := subscription.PortalLinks(ctx, p, b.Record, x)
		if err != nil {
			return err
		}
		// A dormant transit cannot issue a link. Its next enable, renewal
		// or reset will resolve the current endpoint before enabling entry.
		if view.Exhausted() || view.Expired() {
			if c.PendingInbound == nil {
				b.TransitBlocked, b.Outbound = true, nil
				u.Panels[k] = b
			}
			return nil
		}
		if len(links) == 0 {
			return errors.New("无法取得中转账号的分享链接，请检查流量与到期时间")
		}
		rows, err := inbound.List(ctx, p)
		if err != nil {
			return err
		}
		index := slices.IndexFunc(rows, func(r inbound.Summary) bool { return r.NodeID == 0 && r.ID == e.TransitID && eligible(r) })
		if index < 0 {
			return errors.New("中转入站已不可用")
		}
		var link string
		row := rows[index]
		for _, candidate := range links {
			parsed, parseErr := url.Parse(candidate)
			target, ok := parseTarget(candidate)
			// Editing an inbound preserves the keys. A cached URL can
			// match those keys while still advertising the previous port.
			if row.ShareAddrStrategy == "custom" && row.ShareAddr != "" &&
				(target.port != row.Port || canonicalHost(target.host) != canonicalHost(row.ShareAddr)) {
				continue
			}
			if parseErr == nil && parsed.User != nil && parsed.User.Username() == b.UUID && parsed.Query().Get("flow") == "xtls-rprx-vision" &&
				ok && target.matches(row) && row.AcceptsShortID(parsed.Query().Get("sid")) {
				link = candidate
				break
			}
		}
		if link == "" {
			return errors.New("无法核对中转账号的分享链接")
		}
		next, err := relay.Outbound(link, ruleTag(e, *u))
		if err != nil {
			return err
		}
		// The panel may pick a different valid short ID on each read.
		// Keep the previous choice only if the listener still advertises it.
		previous := relaySettings(b.Outbound)
		if sid, _ := previous["shortId"].(string); row.AllowsShortID(sid) {
			relaySettings(next)["shortId"] = sid
		}
		b.Outbound = next
		b.TransitBlocked = false
		u.Panels[k] = b
	}
	return nil
}

func relaySettings(out map[string]any) map[string]any {
	stream, _ := out["streamSettings"].(map[string]any)
	settings, _ := stream["realitySettings"].(map[string]any)
	return settings
}

func ruleTag(e linkEdge, u subscriber) string { return "sas-link-" + e.ID + "-" + u.ID }

func (s *server) writeLinkRules(ctx context.Context, c *config) error {
	panels := map[string]*panel.Client{}
	rows := map[string][]inbound.Summary{}
	// Both current and former servers are in the catalog. Synchronizing
	// an empty rule list removes only rules previously created here.
	ids := map[string]bool{}
	for _, id := range c.LinkMachines {
		ids[id] = true
	}
	for _, u := range c.Users {
		if u.Pending != "" && len(c.DetachKeys) == 0 {
			for _, b := range u.Panels {
				ids[b.MachineID] = true
			}
		}
	}
	if c.LinksPending && c.Rotation == nil && c.PendingProfile == "" && c.PendingInbound == nil && len(c.DetachKeys) == 0 {
		for e := range c.allEdges() {
			ids[e.MachineID], ids[e.ExitID] = true, true
		}
	}
	for _, m := range c.Machines {
		if !ids[m.ID] {
			continue
		}
		p, err := s.verifiedPanel(ctx, *c, m.ID)
		if err != nil {
			return err
		}
		panels[m.ID] = p
		rows[m.ID], err = inbound.List(ctx, p)
		if err != nil {
			return err
		}
	}
	rules, err := c.linkRules(ids, rows)
	if err != nil {
		return err
	}
	return s.applyLinkRules(ctx, c, ids, panels, rules)
}

func (c config) linkRules(ids map[string]bool, rows map[string][]inbound.Summary) (map[string][]outbound.LinkRule, error) {
	rules := map[string][]outbound.LinkRule{}
	tag := func(id string, number int) string {
		for _, r := range rows[id] {
			if r.ID == number && r.NodeID == 0 {
				return r.Tag
			}
		}
		return ""
	}
	for _, u := range c.Users {
		if u.Pending == "删除" {
			continue
		}
		for _, e := range c.edgesFor(u) {
			if !ids[e.MachineID] && !ids[e.ExitID] {
				continue
			}
			b, ok := u.Panels[e.ID]
			if !ok {
				return nil, errors.New("入口账号尚未创建")
			}
			t := ruleTag(e, u)
			r := outbound.LinkRule{Tag: t, Inbound: tag(e.MachineID, e.InboundID), Users: []string{b.Record.Email}, Target: e.OutboundTag}
			if e.cross() {
				h, ok := u.Panels[e.hop()]
				if !ok {
					return nil, errors.New("中转账号尚未创建")
				}
				if h.Outbound == nil {
					if !h.TransitBlocked && u.Desired.Enable && !u.Capped && (u.Desired.ExpiryTime == 0 || u.Desired.ExpiryTime > time.Now().UnixMilli()) {
						return nil, errors.New("中转出站尚未生成")
					}
					continue
				}
				r.Target, r.Outbound = t, h.Outbound
				rules[e.ExitID] = append(rules[e.ExitID], outbound.LinkRule{Tag: t, Inbound: tag(e.ExitID, e.TransitID), Users: []string{h.Record.Email}, Target: e.OutboundTag})
			}
			rules[e.MachineID] = append(rules[e.MachineID], r)
		}
	}
	return rules, nil
}

func (s *server) applyLinkRules(ctx context.Context, c *config, ids map[string]bool, panels map[string]*panel.Client, rules map[string][]outbound.LinkRule) error {
	for _, m := range c.Machines {
		if !ids[m.ID] {
			continue
		}
		apply := outbound.SyncLinks
		queued := slices.Contains(c.PendingApply, m.ID)
		if queued || c.PendingInbound != nil && m.ID == c.PendingInbound.MachineID {
			apply = outbound.ApplyLinks
		}
		err := apply(ctx, panels[m.ID], rules[m.ID])
		if err == nil && queued {
			c.PendingApply = slices.DeleteFunc(c.PendingApply, func(id string) bool { return id == m.ID })
		}
		if !queued && errors.Is(err, outbound.ErrApplyUnconfirmed) {
			err = s.applyPanel(ctx, c, m.ID)
		}
		if err != nil {
			return fmt.Errorf("%s：%w", m.Name, err)
		}
	}
	return nil
}

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"subandshare/internal/inbound"
	"subandshare/internal/outbound"
	"subandshare/internal/panel"
	"subandshare/internal/subscription"
)

var errResetChanged = errors.New("服务器配置或关联授权已变化，请重新读取重置预览")

// Display only. Destructive reset authorization never survives this request.
type resetProgress struct {
	machineID string
	Phase     string `json:"phase"`
	Completed int    `json:"completed"`
	Total     int    `json:"total"`
}

func (s *server) reportReset(id, phase string, done, total int) {
	s.resetProgress.Store(&resetProgress{id, phase, done, total})
}

type detachInventory struct {
	client *panel.Client
	rows   []inbound.Summary
}

// This snapshot lives only for the duration of the request. Never enqueue a
// bulk delete: a panel can reuse an inbound ID after deleting its last row.
type resetScope struct {
	template  outbound.ResetInfo
	listeners []inbound.ResetTarget
	sources   []panelSource
	keys      map[string][]string
	peers     []string
	preview   jsonObj
	version   string
	rows      []inbound.Summary
}

func usesMachine(e linkEdge, id string) bool { return e.MachineID == id || e.ExitID == id }

// /inbounds/list is user-scoped, but the template and its tags cover the
// entire panel. Never reset routing if any listener is outside that list.
func verifyResetTags(template outbound.ResetInfo, rows []inbound.Summary) error {
	tags := make([]string, len(rows))
	for i, row := range rows {
		tags[i] = row.Tag
	}
	if !template.MatchesInbounds(tags) {
		return errors.New("面板全局入站与当前账号可见的入站不一致，无法安全重置")
	}
	return nil
}

func (s *server) inspectMachine(ctx context.Context, c config, m machine, p *panel.Client) (resetScope, error) {
	var plan resetScope
	var err error
	plan.template, err = outbound.InspectReset(ctx, p)
	if err != nil {
		return plan, err
	}
	if err = p.Do(ctx, "GET", sourceAPI, nil, &plan.sources); err != nil {
		return plan, err
	}
	seen := map[int]bool{}
	for _, src := range plan.sources {
		if src.ID <= 0 || seen[src.ID] {
			return plan, errors.New("面板返回的订阅源编号无效或重复")
		}
		seen[src.ID] = true
	}
	sourceRevision, _ := sourceList(m.ID, plan.sources)
	plan.rows, err = inbound.List(ctx, p)
	if err != nil {
		return plan, err
	}
	if err := verifyResetTags(plan.template, plan.rows); err != nil {
		return plan, err
	}
	type grant struct {
		key, machineID string
		inboundID      int
		transit        bool
	}
	byProfile := map[string][]grant{}
	managed := map[string]string{}
	plan.keys = map[string][]string{}
	// Include identities and exact assignments, but exclude changing traffic
	// counters, panel statistics and credentials from the displayed preview.
	hash := sha256.New()
	enc := json.NewEncoder(hash)
	_ = enc.Encode([]any{m.ID, m.Name, m.GUID, m.Config.URL, plan.template, sourceRevision})
	links := 0
	for _, profile := range c.Profiles {
		for _, e := range profile.Edges {
			if !usesMachine(e, m.ID) {
				continue
			}
			links++
			_ = enc.Encode([]any{profile.ID, e})
			byProfile[profile.ID] = append(byProfile[profile.ID], grant{e.ID, e.MachineID, e.InboundID, false})
			if e.cross() {
				byProfile[profile.ID] = append(byProfile[profile.ID], grant{e.hop(), e.ExitID, e.TransitID, true})
			}
		}
	}
	for _, u := range c.Users {
		for _, g := range byProfile[u.ProfileID] {
			k := g.key
			b, ok := u.Panels[k]
			host, known := c.machine(b.MachineID)
			if !ok || !known || b.Creating || b.NextRecord != nil || b.Closing != nil ||
				b.MachineID != g.machineID || b.Transit != g.transit || len(b.IDs) != 1 || b.IDs[0] != g.inboundID {
				return plan, errResetChanged
			}
			plan.keys[u.ID] = append(plan.keys[u.ID], k)
			_ = enc.Encode([]any{u.ID, k, b.MachineID, host.GUID, b.IDs, b.Record, b.UUID})
			if b.MachineID == m.ID {
				managed[b.Record.Email] = b.Record.SubID
			} else if !slices.Contains(plan.peers, b.MachineID) {
				plan.peers = append(plan.peers, b.MachineID)
			}
		}
		for k, b := range u.Panels {
			if b.MachineID == m.ID && !slices.Contains(plan.keys[u.ID], k) {
				return plan, errors.New("该服务器存在未清理的用户授权，无法安全重置")
			}
		}
	}
	seen = map[int]bool{}
	for _, r := range plan.rows {
		if r.NodeID != 0 {
			continue
		}
		if r.ID <= 0 || seen[r.ID] {
			return plan, errors.New("本地入站编号无效或重复")
		}
		seen[r.ID] = true
		item, err := inbound.InspectReset(ctx, p, r.ID, managed)
		if err != nil {
			return plan, err
		}
		plan.listeners = append(plan.listeners, item)
	}
	slices.SortFunc(plan.listeners, func(a, b inbound.ResetTarget) int { return a.ID - b.ID })
	_ = enc.Encode(plan.listeners)
	plan.version = fmt.Sprintf("%x", hash.Sum(nil))
	plan.preview = jsonObj{"name": m.Name, "version": plan.version, "inbounds": len(plan.listeners),
		"sources": len(plan.sources), "outbounds": plan.template.Outbounds, "routes": plan.template.Routes,
		"balancers": plan.template.Balancers, "links": links, "profiles": len(byProfile), "users": len(plan.keys)}
	return plan, nil
}

func (s *server) manageMachineReset(ctx context.Context, c *config, action string, body []byte) (any, error) {
	if action != "machineReset" && action != "machineResetPreview" {
		return nil, errors.New("无效的重置操作")
	}
	var req struct{ ID, Version, ConfirmName string }
	if json.Unmarshal(body, &req) != nil || req.ID == "" {
		return nil, errors.New("请选择要重置的服务器")
	}
	m, ok := c.machine(req.ID)
	if !ok || m.GUID == "" {
		return nil, errors.New("找不到已验证的服务器")
	}
	if c.pendingWork() {
		return nil, errors.New("正在同步已有修改，完成后请重新预览")
	}
	if action == "machineReset" && (req.ConfirmName == "" || req.ConfirmName != m.Name || req.Version == "") {
		return nil, errors.New("请先预览并输入完整的服务器名称")
	}
	if action == "machineReset" {
		s.reportReset(m.ID, "正在核对重置范围", 0, 0)
		defer s.resetProgress.Store(nil)
	}
	p, err := s.verifiedPanel(ctx, *c, m.ID)
	if err != nil {
		return nil, err
	}
	plan, err := s.inspectMachine(ctx, *c, m, p)
	if err != nil {
		return nil, err
	}
	if action == "machineResetPreview" {
		return plan.preview, nil
	}
	if plan.version != req.Version {
		return nil, errResetChanged
	}
	// Check both sides before changing any profile. A native client delete
	// removes every membership of that email, including any foreign mirrors.
	// Reuse only this preflight's inventory. finishDetach independently
	// rechecks each panel and membership immediately before retirement.
	inventories := map[string]detachInventory{m.ID: {p, plan.rows}}
	checked := 0
	for _, u := range c.Users {
		if len(plan.keys[u.ID]) == 0 {
			continue
		}
		s.reportReset(m.ID, "正在核对用户授权", checked, len(plan.keys))
		total := u.Carried
		for _, key := range plan.keys[u.ID] {
			if err := s.checkDetach(ctx, *c, u, key, &total, inventories); err != nil {
				return nil, fmt.Errorf("无法核对关联授权，未执行重置。%w", err)
			}
		}
		checked++
	}
	index := slices.IndexFunc(c.Machines, func(v machine) bool { return v.ID == m.ID })
	c.Machines[index].Traffic, _ = m.Traffic.sample(monthNow(), plan.rows)
	for i := range c.Profiles {
		c.Profiles[i].Edges = slices.DeleteFunc(c.Profiles[i].Edges, func(e linkEdge) bool { return usesMachine(e, m.ID) })
	}
	c.storeLinkDefaults(c.linkDefaults())
	if len(plan.keys) > 0 {
		c.LinksPending, c.DetachKeys, c.LinkMachines = true, plan.keys, plan.peers
		for i := range c.Users {
			if len(plan.keys[c.Users[i].ID]) > 0 {
				c.Users[i].Pending = "解除服务器授权"
			}
		}
	}
	if err := s.save(*c); err != nil {
		return nil, err
	}
	if c.LinksPending {
		err = s.finishLinkSync(ctx, c)
		if err != nil && ctx.Err() == nil && c.LinksPending {
			err = s.finishLinkSync(ctx, c)
		}
		if err != nil {
			return nil, fmt.Errorf("已停止重置。后台只会继续清理关联授权，完成后请重新预览。%v", err)
		}
	}
	// No destructive request beyond this point is persisted or replayed.
	s.reportReset(m.ID, "正在核对入站并清理订阅源", 0, 0)
	p, err = s.verifiedPanel(ctx, *c, m.ID)
	if err != nil {
		return nil, err
	}
	if err := plan.preparePanel(ctx, p); err != nil {
		return nil, err
	}
	// 3x-ui rewrites routing when an inbound is removed. Restore the
	// template first so those effects cannot invalidate our version check.
	s.reportReset(m.ID, "正在恢复默认模板", 0, 0)
	err = outbound.ResetTemplate(ctx, p, plan.template)
	if err != nil && !errors.Is(err, outbound.ErrApplyUnconfirmed) {
		return nil, err
	}
	if err != nil && !slices.Contains(c.PendingApply, m.ID) {
		// Even if a later deletion fails, reapply the saved template only.
		c.PendingApply = append(c.PendingApply, m.ID)
		if saveErr := s.save(*c); saveErr != nil {
			return nil, saveErr
		}
	}
	s.reportReset(m.ID, "正在清理入站", 0, 0)
	if deleteErr := plan.removeListeners(ctx, p); deleteErr != nil {
		return nil, deleteErr
	}
	// The next new listener may reuse the same number before the poller
	// samples the empty panel. Keep the total, retire the old baselines.
	traffic := c.Machines[index].Traffic
	c.Machines[index].Traffic, _ = traffic.sample(monthNow(), []inbound.Summary{})
	if err != nil {
		if saveErr := s.save(*c); saveErr != nil {
			return nil, saveErr
		}
		return true, s.applyPanel(ctx, c, m.ID)
	}
	c.PendingApply = slices.DeleteFunc(c.PendingApply, func(id string) bool { return id == m.ID })
	return true, s.save(*c)
}

func (s *server) checkDetach(ctx context.Context, c config, u subscriber, key string, total *counter, inventories map[string]detachInventory) error {
	b := u.Panels[key]
	inventory, cached := inventories[b.MachineID]
	var err error
	if !cached {
		inventory.client, err = s.verifiedPanel(ctx, c, b.MachineID)
		if err != nil {
			return err
		}
	}
	v, err := subscription.Get(ctx, inventory.client, b.Record)
	if b.Closing != nil && errors.Is(err, panel.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if v.UUID != b.UUID || len(b.IDs) != 1 || !sameIDs(v.InboundIDs, b.IDs) {
		return subscription.ErrDenied
	}
	if b.Closing == nil && !u.addUsage(total, key, counter{v.Up, v.Down}) {
		return errors.New("无法结转已用流量，请核对用户的面板计数和倍率调整记录")
	}
	if !cached {
		inventory.rows, err = inbound.List(ctx, inventory.client)
		if err != nil {
			return err
		}
		if inventories != nil {
			inventories[b.MachineID] = inventory
		}
	}
	if !slices.ContainsFunc(inventory.rows, func(r inbound.Summary) bool { return r.ID == b.IDs[0] && r.NodeID == 0 }) {
		return subscription.ErrDenied
	}
	return nil
}

// Retire only the confirmed credentials and rebuild their peers' managed
// routes. Unrelated entries are left running. The selected template itself
// is restored from factory defaults in the foreground.
func (s *server) finishDetach(ctx context.Context, c *config) error {
	progress := s.resetProgress.Load()
	completed := 0
	for i := range c.Users {
		u := &c.Users[i]
		if len(c.DetachKeys[u.ID]) == 0 {
			continue
		}
		if progress != nil {
			s.reportReset(progress.machineID, "正在解除用户授权", completed, len(c.DetachKeys))
		}
		for _, key := range c.DetachKeys[u.ID] {
			b, ok := u.Panels[key]
			if !ok {
				continue
			}
			total := u.Carried
			if err := s.checkDetach(ctx, *c, *u, key, &total, nil); err != nil {
				return err
			}
			if err := s.retire(ctx, c, u, key, b, false); err != nil {
				return err
			}
		}
		completed++
	}
	if progress != nil {
		s.reportReset(progress.machineID, "正在同步关联路由", 0, 0)
	}
	if err := s.writeLinkRules(ctx, c); err != nil {
		return err
	}
	for i := range c.Users {
		u := &c.Users[i]
		if len(c.DetachKeys[u.ID]) > 0 {
			u.Pending, u.LastError = "", ""
		}
	}
	c.LinkMachines = nil
	return nil
}

func (plan resetScope) preparePanel(ctx context.Context, p *panel.Client) error {
	current, err := outbound.InspectReset(ctx, p)
	if err != nil {
		return err
	}
	if current != plan.template {
		return errResetChanged
	}
	// Stop all listeners before restoring direct routing, including native
	// clients outside this application. Never pivot live traffic to direct.
	for i, item := range plan.listeners {
		actual, err := inbound.InspectReset(ctx, p, item.ID, nil)
		if err != nil {
			return err
		}
		if actual != item {
			return errResetChanged
		}
		if item.Enabled {
			err = inbound.SetEnabled(ctx, p, item.ID, false)
			plan.listeners[i].Enabled = false
			actual, readErr := inbound.InspectReset(ctx, p, item.ID, nil)
			if readErr != nil {
				return readErr
			}
			if actual != plan.listeners[i] {
				if err != nil {
					return err
				}
				return errResetChanged
			}
		}
	}
	rows, err := inbound.List(ctx, p)
	if err != nil {
		return err
	}
	if err := verifyResetTags(current, rows); err != nil {
		return err
	}
	local := map[int]inbound.Summary{}
	for _, r := range rows {
		if r.NodeID != 0 {
			continue
		}
		if r.Enable {
			return errResetChanged
		}
		local[r.ID] = r
	}
	if len(local) != len(plan.listeners) {
		return errResetChanged
	}
	for _, item := range plan.listeners {
		if local[item.ID].ID != item.ID {
			return errResetChanged
		}
	}
	return plan.removeSources(ctx, p)
}

func (plan resetScope) removeListeners(ctx context.Context, p *panel.Client) error {
	for _, item := range plan.listeners {
		actual, err := inbound.InspectReset(ctx, p, item.ID, nil)
		if err != nil {
			return err
		}
		if actual != item {
			return errResetChanged
		}
		if err := item.ClearWatch(ctx, p); err != nil {
			return err
		}
		if err := inbound.Delete(ctx, p, item.ID); err != nil {
			// A response can be lost after deletion. Read back, never
			// retry a delete against a potentially recycled numeric ID.
			remaining, readErr := inbound.List(ctx, p)
			if readErr != nil || slices.ContainsFunc(remaining, func(r inbound.Summary) bool { return r.ID == item.ID }) {
				return err
			}
		}
	}
	rows, err := inbound.List(ctx, p)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(rows, func(r inbound.Summary) bool { return r.NodeID == 0 }) {
		return errResetChanged
	}
	var remaining []panelSource
	if err := p.Do(ctx, "GET", sourceAPI, nil, &remaining); err != nil {
		return err
	}
	if len(remaining) != 0 {
		return errResetChanged
	}
	after, err := outbound.InspectReset(ctx, p)
	if err != nil {
		return err
	}
	if after.Version != plan.template.DefaultVersion {
		return errResetChanged
	}
	return verifyResetTags(after, rows)
}

func (plan resetScope) removeSources(ctx context.Context, p *panel.Client) error {
	read := func() ([]panelSource, error) {
		var rows []panelSource
		err := p.Do(ctx, "GET", sourceAPI, nil, &rows)
		return rows, err
	}
	rows, err := read()
	if err != nil {
		return err
	}
	for i, src := range plan.sources {
		before, _ := sourceList("", plan.sources[i:])
		current, _ := sourceList("", rows)
		if current != before {
			return errResetChanged
		}
		writeErr := p.Do(ctx, "POST", fmt.Sprintf("%s/%d/del", sourceAPI, src.ID), nil, nil)
		rows, err = read()
		if err != nil {
			return err
		}
		if slices.ContainsFunc(rows, func(v panelSource) bool { return v.ID == src.ID }) {
			if writeErr != nil {
				return writeErr
			}
			return errors.New("3x-ui 未确认删除出站订阅源")
		}
	}
	if len(rows) > 0 {
		return errResetChanged
	}
	return nil
}

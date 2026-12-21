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
	"time"

	"subandshare/internal/inbound"
	"subandshare/internal/outbound"
	"subandshare/internal/panel"
	"subandshare/internal/relay"
	"subandshare/internal/subscription"
)

type linkEdge struct {
	ID          string `json:"id,omitempty"`
	MachineID   string `json:"machineId"`
	InboundID   int    `json:"inboundId"`
	ExitID      string `json:"exitId"`
	OutboundTag string `json:"outboundTag"`
	TransitID   int    `json:"transitId,omitempty"`
}

func (e linkEdge) cross() bool { return e.MachineID != e.ExitID }
func (e linkEdge) hop() string { return e.ID + "-hop" }
func (e linkEdge) equal(other linkEdge) bool {
	return e.MachineID == other.MachineID && e.InboundID == other.InboundID &&
		e.ExitID == other.ExitID && e.OutboundTag == other.OutboundTag
}

func eligible(r inbound.Summary) bool {
	return r.NodeID == 0 && r.Enable && !r.ExcludeFromSub && r.Vision &&
		r.Tag != "" && (r.ExpiryTime <= 0 || r.ExpiryTime > time.Now().UnixMilli())
}

type linkMachine struct {
	ID             string            `json:"id"`
	Targets        []string          `json:"targets"`
	FirstInboundID int               `json:"firstInboundId"`
	Error          string            `json:"error,omitempty"`
	Rows           []inbound.Summary `json:"-"`
	Revision       string            `json:"-"`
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
	Version  string        `json:"version"`
	Edges    []linkEdge    `json:"edges"`
	Machines []linkMachine `json:"machines"`
	Pending  bool          `json:"pending"`
	Error    string        `json:"error,omitempty"`
}

func (v linkInventory) machine(id string) linkMachine {
	for _, m := range v.Machines {
		if m.ID == id {
			return m
		}
	}
	return linkMachine{Error: "服务器不存在"}
}

func (s *server) linkInventory(ctx context.Context, c config) linkInventory {
	v := linkInventory{Edges: append([]linkEdge{}, c.Links...), Machines: []linkMachine{}, Pending: c.LinksPending, Error: c.LinksError}
	hash := sha256.New()
	raw, _ := json.Marshal(c.Links)
	hash.Write(raw)
	for _, m := range c.Machines {
		row := linkMachine{ID: m.ID, Targets: []string{}}
		p, err := s.verifiedPanel(ctx, c, m.ID)
		if err == nil {
			row.Rows, err = inbound.List(ctx, p)
		}
		if err == nil {
			row.Targets, row.Revision, err = outbound.LinkInventory(ctx, p)
		}
		if err != nil {
			row.Error = err.Error()
		}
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
		v.Machines = append(v.Machines, row)
	}
	v.Version = fmt.Sprintf("%x", hash.Sum(nil))
	return v
}

func validateEdges(v linkInventory, edges []linkEdge, old []linkEdge) ([]linkEdge, error) {
	var result []linkEdge
	for _, e := range edges {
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

func (s *server) manageLinks(ctx context.Context, c *config, action string, body []byte) (any, error) {
	v := s.linkInventory(ctx, *c)
	switch action {
	case "linksGet":
		return v, nil
	case "linksSave":
		var req struct {
			Version string
			Edges   []linkEdge
		}
		if json.Unmarshal(body, &req) != nil || req.Version != v.Version {
			return nil, errors.New("链路配置已变化，请刷新")
		}
		if !c.LinksPending && slices.ContainsFunc(c.Users, func(u subscriber) bool { return u.Pending != "" }) {
			return nil, errors.New("请先完成待处理的同步任务")
		}
		edges, err := validateEdges(v, req.Edges, c.Links)
		if err != nil {
			return nil, err
		}
		c.Links = edges
	case "linksSync":
		if !c.LinksPending && slices.ContainsFunc(c.Users, func(u subscriber) bool { return u.Pending != "" }) {
			return nil, errors.New("请先重试待处理的用户任务")
		}
		edges, err := validateEdges(v, c.Links, c.Links)
		if err != nil {
			return nil, err
		}
		c.Links = edges
	default:
		return nil, errors.New("未知链路操作")
	}
	return true, s.syncAllLinks(ctx, c)
}

// Persist user identities before any panel changes. An interrupted operation
// reuses the same email, UUID and subscription ID on the next synchronization.
func (s *server) prepareUser(c *config, u *subscriber) error {
	for _, e := range c.Links {
		if u.Pending == "删除" {
			break
		}
		if _, ok := u.Panels[e.ID]; !ok {
			u.Panels[e.ID] = newBinding(e.MachineID, e.InboundID, false, e.cross())
		}
		if e.cross() {
			if _, ok := u.Panels[e.hop()]; !ok {
				u.Panels[e.hop()] = newBinding(e.ExitID, e.TransitID, true, false)
			}
		}
	}
	return s.save(*c)
}

func newBinding(machineID string, inboundID int, transit, double bool) panelBinding {
	return panelBinding{MachineID: machineID, IDs: []int{inboundID}, Record: newRecord(), UUID: subscription.NewUUID(), Creating: true, Transit: transit, Double: double}
}

func (s *server) syncAllLinks(ctx context.Context, c *config) error {
	c.LinksPending = true
	for _, e := range c.Links {
		for _, id := range []string{e.MachineID, e.ExitID} {
			if !slices.Contains(c.LinkMachines, id) {
				c.LinkMachines = append(c.LinkMachines, id)
			}
		}
	}
	for i := range c.Users {
		u := &c.Users[i]
		if u.Pending == "" {
			u.Pending = "链路同步"
		}
	}
	if err := s.save(*c); err != nil {
		return err
	}
	err := s.applyLinks(ctx, c)
	if err != nil {
		c.LinksError = err.Error()
		if saveErr := s.save(*c); saveErr != nil {
			return saveErr
		}
		return fmt.Errorf("链路同步未完成，请重新同步：%w", err)
	}
	c.LinksPending, c.LinksError = false, ""
	c.LinkMachines = nil
	for _, e := range c.Links {
		for _, id := range []string{e.MachineID, e.ExitID} {
			if !slices.Contains(c.LinkMachines, id) {
				c.LinkMachines = append(c.LinkMachines, id)
			}
		}
	}
	return s.save(*c)
}

func (s *server) applyLinks(ctx context.Context, c *config) error {
	// During topology changes, stop old entries before replacing any rules.
	for i := range c.Users {
		u := &c.Users[i]
		if u.Pending == "" {
			continue
		}
		if err := s.prepareUser(c, u); err != nil {
			return err
		}
		if err := s.stageUser(ctx, c, u); err != nil {
			return s.taskError(c, u, err)
		}
	}
	if err := s.writeLinkRules(ctx, *c); err != nil {
		return err
	}
	for i := 0; i < len(c.Users); {
		u := &c.Users[i]
		if u.Pending == "" {
			i++
			continue
		}
		if u.Pending == "删除" {
			c.Users = slices.Delete(c.Users, i, i+1)
		} else {
			for _, e := range c.Links {
				if err := s.putBinding(ctx, c, u, e.ID, u.Desired.native(u.Panels[e.ID].IDs, u.Capped)); err != nil {
					return s.taskError(c, u, err)
				}
			}
			u.Pending, u.LastError = "", ""
			i++
		}
		if err := s.save(*c); err != nil {
			return err
		}
	}
	return nil
}

func (s *server) stageUser(ctx context.Context, c *config, u *subscriber) error {
	// Stage entries disabled, including existing credentials, before
	// touching transit credentials or native routing rules.
	for _, key := range slices.Sorted(maps.Keys(u.Panels)) {
		b := u.Panels[key]
		if b.Creating || b.Transit || b.Closing != nil {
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
	want := map[string]bool{}
	if u.Pending != "删除" {
		for _, e := range c.Links {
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
	for _, e := range c.Links {
		if e.cross() {
			k := e.hop()
			b := u.Panels[k]
			x := u.Desired.native(b.IDs, u.Capped)
			if err := s.putBinding(ctx, c, u, k, x); err != nil {
				return err
			}
			b = u.Panels[k]
			if x.Enable && (x.ExpiryTime == 0 || x.ExpiryTime > time.Now().UnixMilli()) {
				p, err := s.verifiedPanel(ctx, *c, b.MachineID)
				if err != nil {
					return err
				}
				_, links, err := subscription.PortalLinks(ctx, p, b.Record, x)
				if err != nil {
					return err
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
				for _, candidate := range links {
					parsed, parseErr := url.Parse(candidate)
					target, ok := parseTarget(candidate)
					if parseErr == nil && parsed.User != nil && parsed.User.Username() == b.UUID && parsed.Query().Get("flow") == "xtls-rprx-vision" && ok && target.matches(rows[index]) {
						link = candidate
						break
					}
				}
				if link == "" {
					return errors.New("无法核对中转账号的分享链接")
				}
				b.Outbound, err = relay.Outbound(link, ruleTag(e, *u))
				if err != nil {
					return err
				}
				u.Panels[k] = b
				if err = s.save(*c); err != nil {
					return err
				}
			}
		}
		x := u.Desired.native(u.Panels[e.ID].IDs, true)
		if err := s.putBinding(ctx, c, u, e.ID, x); err != nil {
			return err
		}
	}
	return nil
}

func ruleTag(e linkEdge, u subscriber) string { return "sas-link-" + e.ID + "-" + u.ID }

func (s *server) writeLinkRules(ctx context.Context, c config) error {
	rules := map[string][]outbound.LinkRule{}
	panels := map[string]*panel.Client{}
	rows := map[string][]inbound.Summary{}
	// Both current and former servers are in the catalog. Synchronizing
	// an empty rule list removes only rules previously created here.
	ids := map[string]bool{}
	for _, id := range c.LinkMachines {
		ids[id] = true
	}
	for _, e := range c.Links {
		ids[e.MachineID], ids[e.ExitID] = true, true
	}
	for _, m := range c.Machines {
		if !ids[m.ID] {
			continue
		}
		p, err := s.verifiedPanel(ctx, c, m.ID)
		if err != nil {
			return err
		}
		panels[m.ID] = p
		rows[m.ID], err = inbound.List(ctx, p)
		if err != nil {
			return err
		}
	}
	tag := func(id string, number int) string {
		for _, r := range rows[id] {
			if r.ID == number && r.NodeID == 0 {
				return r.Tag
			}
		}
		return ""
	}
	for _, e := range c.Links {
		for _, u := range c.Users {
			if u.Pending == "删除" {
				continue
			}
			b, ok := u.Panels[e.ID]
			if !ok {
				return errors.New("入口账号尚未创建")
			}
			t := ruleTag(e, u)
			r := outbound.LinkRule{Tag: t, Inbound: tag(e.MachineID, e.InboundID), Users: []string{b.Record.Email}, Target: e.OutboundTag}
			if e.cross() {
				h, ok := u.Panels[e.hop()]
				if !ok {
					return errors.New("中转账号尚未创建")
				}
				if h.Outbound == nil {
					if u.Desired.Enable && !u.Capped && (u.Desired.ExpiryTime == 0 || u.Desired.ExpiryTime > time.Now().UnixMilli()) {
						return errors.New("中转出站尚未生成")
					}
					continue
				}
				r.Target, r.Outbound = t, h.Outbound
				rules[e.ExitID] = append(rules[e.ExitID], outbound.LinkRule{Tag: t, Inbound: tag(e.ExitID, e.TransitID), Users: []string{h.Record.Email}, Target: e.OutboundTag})
			}
			rules[e.MachineID] = append(rules[e.MachineID], r)
		}
	}
	for _, m := range c.Machines {
		if !ids[m.ID] {
			continue
		}
		if err := outbound.SyncLinks(ctx, panels[m.ID], rules[m.ID]); err != nil {
			return fmt.Errorf("%s：%w", m.Name, err)
		}
	}
	return nil
}

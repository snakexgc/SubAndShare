package main

import (
	"errors"
	"iter"
	"slices"
	"strings"
)

const defaultProfile = "default"

type linkProfile struct {
	ID    string     `json:"id"`
	Name  string     `json:"name"`
	Edges []linkEdge `json:"edges"`
}

func (c config) profile(id string) *linkProfile {
	for i := range c.Profiles {
		if c.Profiles[i].ID == id {
			return &c.Profiles[i]
		}
	}
	return nil
}

func (c config) validateProfiles() error {
	ids := make(map[string]bool, len(c.Profiles))
	for _, p := range c.Profiles {
		if p.ID == "" || ids[p.ID] {
			return errors.New("链路规则标识无效或重复")
		}
		ids[p.ID] = true
	}
	if !ids[defaultProfile] || c.PendingProfile != "" && !ids[c.PendingProfile] {
		return errors.New("缺少默认规则或待同步的链路规则")
	}
	for _, u := range c.Users {
		if u.Panels == nil || !ids[u.ProfileID] {
			return errors.New("用户缺少链路规则或账号集合")
		}
	}
	for _, inv := range c.Invites {
		if !ids[inv.ProfileID] {
			return errors.New("邀请缺少链路规则")
		}
	}
	return nil
}

// A user's grant is always exactly one profile, even when it has no edges.
func (c config) edgesFor(u subscriber) []linkEdge {
	if p := c.profile(u.ProfileID); p != nil {
		return p.Edges
	}
	return nil
}

func (c config) allEdges() iter.Seq[linkEdge] {
	return func(yield func(linkEdge) bool) {
		for _, p := range c.Profiles {
			for _, e := range p.Edges {
				if !yield(e) {
					return
				}
			}
		}
	}
}

func (c config) syncing(u subscriber) bool {
	if c.Rotation != nil || len(c.RateChanges) > 0 {
		// Rotation and rate changes track availability per path.
		return false
	}
	if len(c.DetachKeys) > 0 {
		return u.Pending != ""
	}
	if change := c.PendingInbound; change != nil {
		return slices.ContainsFunc(c.edgesFor(u), change.affects)
	}
	return c.LinksPending && !c.LinkStages["verified:"+u.ID] && (c.PendingProfile == "" || c.PendingProfile == u.ProfileID)
}

type profileSummary struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	NodeCount   int    `json:"nodeCount"`
	UserCount   int    `json:"userCount"`
	InviteCount int    `json:"inviteCount"`
}

func (c config) profileSummaries() []profileSummary {
	users, invites := map[string]int{}, map[string]int{}
	for _, u := range c.Users {
		users[u.ProfileID]++
	}
	for _, inv := range c.Invites {
		if !inv.expired() {
			invites[inv.ProfileID]++
		}
	}
	out := make([]profileSummary, 0, len(c.Profiles))
	for _, p := range c.Profiles {
		out = append(out, profileSummary{p.ID, p.Name, len(p.Edges), users[p.ID], invites[p.ID]})
	}
	return out
}

type profileInventory struct {
	profileSummary
	Edges    []linkEdge `json:"edges"`
	defaults map[linkRoute]linkDefault
}

func (s *server) editProfile(c *config, action, id, name string) (any, error) {
	if c.LinksPending {
		return nil, errors.New("请先完成链路同步")
	}
	p := c.profile(id)
	if action != "linksCreate" && p == nil {
		return nil, errors.New("找不到链路规则，请刷新")
	}
	if action == "linksDelete" {
		if id == defaultProfile {
			return nil, errors.New("不能删除默认规则")
		}
		c.removeExpiredInvites()
		if slices.ContainsFunc(c.Users, func(u subscriber) bool { return u.ProfileID == id }) ||
			slices.ContainsFunc(c.Invites, func(inv invitation) bool { return inv.ProfileID == id }) {
			return nil, errors.New("请先为相关用户切换规则，并撤销使用此规则的邀请")
		}
		c.Profiles = slices.DeleteFunc(c.Profiles, func(p linkProfile) bool { return p.ID == id })
		c.storeLinkDefaults(c.linkDefaults())
		return true, s.save(*c)
	}
	name = strings.TrimSpace(name)
	if !validUsername(name) {
		return nil, errors.New("规则名称需为 1 至 64 个字符，不能包含控制字符")
	}
	if action == "linksCreate" {
		id = random(8)
	}
	for _, other := range c.Profiles {
		if other.ID != id && strings.EqualFold(other.Name, name) {
			return nil, errors.New("链路规则名称已存在")
		}
	}
	if action == "linksCreate" {
		c.Profiles = append(c.Profiles, linkProfile{ID: id, Name: name})
	} else {
		p.Name = name
	}
	return jsonObj{"id": id}, s.save(*c)
}

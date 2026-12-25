package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// A route may have different edge IDs and private credentials in each
// profile. Neither the profile ID nor the chosen transit is part of its key.
type linkRoute struct {
	MachineID   string `json:"machineId"`
	InboundID   int    `json:"inboundId"`
	ExitID      string `json:"exitId"`
	OutboundTag string `json:"outboundTag"`
}

func (e linkEdge) route() linkRoute {
	return linkRoute{e.MachineID, e.InboundID, e.ExitID, e.OutboundTag}
}

type globalLink struct {
	linkRoute
	NodeName   string     `json:"nodeName"`
	Multiplier multiplier `json:"multiplier"`
}

type linkOverride struct {
	Name bool `json:"nameOverride,omitempty"`
	Rate bool `json:"rateOverride,omitempty"`
}

type linkDefault struct {
	globalLink
	// Normally the effective value tells us whether a field is local.
	// Remember an explicit "keep" even when the new default equals it.
	Kept map[string]linkOverride `json:",omitempty"`
}

func (d linkDefault) overrides(profile string, e linkEdge) linkOverride {
	k := d.Kept[profile]
	return linkOverride{k.Name || e.NodeName != d.NodeName, k.Rate || e.rate() != d.Multiplier}
}

// Reconstruct the index from live routes. A new installation and an upgrade
// both start with automatic names, 1x local and 2x transit. Existing custom
// values stay protected without rewriting any profile on first read.
func (c config) linkDefaults() map[linkRoute]linkDefault {
	defaults := make(map[linkRoute]linkDefault)
	for e := range c.allEdges() {
		key := e.route()
		defaults[key] = linkDefault{globalLink: globalLink{key, "", multiplier(0).resolved(e.cross())}}
	}
	for _, d := range c.LinkDefaults {
		if _, ok := defaults[d.linkRoute]; ok {
			d.Kept = maps.Clone(d.Kept)
			defaults[d.linkRoute] = d
		}
	}
	return defaults
}

// Drop defaults with no remaining reference and exceptions belonging to
// removed profiles. Use profile order for deterministic storage and display.
func (c *config) storeLinkDefaults(defaults map[linkRoute]linkDefault) {
	var rows []linkDefault
	index := make(map[linkRoute]int)
	for _, p := range c.Profiles {
		for _, e := range p.Edges {
			key := e.route()
			d, ok := defaults[key]
			if !ok {
				continue
			}
			k := d.Kept[p.ID]
			i, added := index[key]
			if !added {
				if d.NodeName == "" && d.Multiplier == multiplier(0).resolved(e.cross()) && len(d.Kept) == 0 {
					continue
				}
				i = len(rows)
				index[key] = i
				rows = append(rows, linkDefault{globalLink: d.globalLink})
			}
			if k.Name || k.Rate {
				if rows[i].Kept == nil {
					rows[i].Kept = make(map[string]linkOverride)
				}
				rows[i].Kept[p.ID] = k
			}
		}
	}
	c.LinkDefaults = rows
}

// Override flags are admin-only metadata, never part of an edge used for
// routing or accepted as authority from an editor.
func (p profileInventory) MarshalJSON() ([]byte, error) {
	type item struct {
		linkEdge
		linkOverride
	}
	edges := make([]item, len(p.Edges))
	for i, e := range p.Edges {
		edges[i] = item{e, p.defaults[e.route()].overrides(p.ID, e)}
	}
	return json.Marshal(struct {
		profileSummary
		Edges []item `json:"edges"`
	}{p.profileSummary, edges})
}

type detailOptions struct {
	Name       *string `json:"nodeName"`
	FollowName bool    `json:"followName"`
	FollowRate bool    `json:"followRate"`
}

// A profile can reset either field independently. Do not treat a missing
// name on a new path as an explicit request for automatic naming.
func (c *config) profileDetails(p *linkProfile, edges []linkEdge, raw []byte) error {
	var req struct{ Edges []detailOptions }
	if json.Unmarshal(raw, &req) != nil || len(req.Edges) != len(edges) {
		return errors.New("链路明细无效")
	}
	defaults := c.linkDefaults()
	old := make(map[linkRoute]linkEdge, len(p.Edges))
	for _, e := range p.Edges {
		old[e.route()] = e
	}
	for i := range edges {
		e := &edges[i]
		d, ok := defaults[e.route()]
		if !ok {
			continue
		}
		prev, exists := old[e.route()]
		options := req.Edges[i]
		k := d.Kept[p.ID]
		if options.FollowName || !exists && options.Name == nil {
			e.NodeName = d.NodeName
		}
		if options.FollowRate || !exists && e.Multiplier == 0 && d.Multiplier != multiplier(0).resolved(e.cross()) {
			e.Multiplier = d.Multiplier
		}
		if options.FollowName || !exists || prev.NodeName != e.NodeName {
			k.Name = false
		}
		if options.FollowRate || !exists || prev.rate() != e.rate() {
			k.Rate = false
		}
		if k.Name || k.Rate {
			d.Kept[p.ID] = k
		} else {
			delete(d.Kept, p.ID)
		}
	}
	c.storeLinkDefaults(defaults)
	return nil
}

type globalDecision struct {
	ProfileID string `json:"profileId"`
	Name      string `json:"name,omitempty"`
	Rate      string `json:"rate,omitempty"`
}
type globalChange struct {
	linkRoute
	NodeName   *string          `json:"nodeName,omitempty"`
	Multiplier *multiplier      `json:"multiplier,omitempty"`
	Decisions  []globalDecision `json:"decisions"`
}

var errGlobalDecision = errors.New("请逐项确认单独设置是保留还是覆盖，并检查规则是否已变化")

func decisionValid(required bool, v string) bool {
	if required {
		return v == "keep" || v == "overwrite"
	}
	return v == ""
}

func (c *config) applyGlobalChange(defaults map[linkRoute]linkDefault, change globalChange, rates map[string]bool) error {
	old, ok := defaults[change.linkRoute]
	if !ok || change.NodeName == nil && change.Multiplier == nil {
		return errors.New("请选择现有链路并指定名称或倍率")
	}
	next := old
	next.Kept = make(map[string]linkOverride)
	if change.NodeName != nil {
		e := linkEdge{NodeName: *change.NodeName}
		if err := e.cleanName(); err != nil {
			return err
		}
		next.NodeName = e.NodeName
	}
	if change.Multiplier != nil {
		next.Multiplier = *change.Multiplier
	}
	decisions := make(map[string]globalDecision)
	for _, v := range change.Decisions {
		if v.ProfileID == "" || decisions[v.ProfileID].ProfileID != "" || v.Name == "" && v.Rate == "" {
			return errGlobalDecision
		}
		decisions[v.ProfileID] = v
	}
	for _, p := range c.Profiles {
		for i := range p.Edges {
			e := &p.Edges[i]
			if e.route() != change.linkRoute {
				continue
			}
			flags := old.overrides(p.ID, *e)
			v := decisions[p.ID]
			if !decisionValid(flags.Name && change.NodeName != nil, v.Name) ||
				!decisionValid(flags.Rate && change.Multiplier != nil, v.Rate) {
				return fmt.Errorf("规则「%s」：%w", p.Name, errGlobalDecision)
			}
			delete(decisions, p.ID)
			k := old.Kept[p.ID]
			if change.NodeName != nil {
				k.Name = v.Name == "keep" && e.NodeName == next.NodeName
				if v.Name != "keep" {
					e.NodeName = next.NodeName
				}
			}
			if change.Multiplier != nil {
				k.Rate = v.Rate == "keep" && e.rate() == next.Multiplier
				if v.Rate != "keep" && e.rate() != next.Multiplier {
					e.Multiplier = next.Multiplier
					rates[e.ID] = true
				}
			}
			if k.Name || k.Rate {
				next.Kept[p.ID] = k
			}
		}
	}
	if len(decisions) != 0 {
		return errGlobalDecision
	}
	defaults[change.linkRoute] = next
	return nil
}

func (s *server) saveGlobalLinks(c *config, body []byte) (any, error) {
	if c.hasPending() {
		return nil, errors.New("后台正在同步，请完成后再修改统一设置")
	}
	var req struct {
		Version string         `json:"version"`
		Changes []globalChange `json:"changes"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		if errors.Is(err, errMultiplier) {
			return nil, err
		}
		return nil, errors.New("统一设置格式无效")
	}
	local, _, _ := strings.Cut(req.Version, ".")
	if local != c.localLinks().Version {
		return nil, errors.New("链路配置已变化，请刷新后重新核对")
	}
	if len(req.Changes) == 0 {
		return nil, errors.New("没有选择要修改的链路")
	}
	// Stage the whole batch privately. A missing decision on the last row
	// cannot commit the first row or enqueue any panel work.
	next := *c
	next.Profiles = slices.Clone(c.Profiles)
	for i, p := range c.Profiles {
		next.Profiles[i].Edges = slices.Clone(p.Edges)
	}
	defaults := c.linkDefaults()
	rates := map[string]bool{}
	seen := map[linkRoute]bool{}
	for _, change := range req.Changes {
		if seen[change.linkRoute] {
			return nil, errors.New("同一链路不能重复修改")
		}
		seen[change.linkRoute] = true
		if err := next.applyGlobalChange(defaults, change, rates); err != nil {
			return nil, err
		}
	}
	next.storeLinkDefaults(defaults)
	if err := s.commitDetails(&next, "", rates); err != nil {
		return nil, err
	}
	*c = next
	return jsonObj{"pending": len(next.RateChanges) > 0}, nil
}

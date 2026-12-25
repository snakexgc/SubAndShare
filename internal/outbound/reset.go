package outbound

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
)

var ErrResetChanged = errors.New("Xray 模板或入站范围已变更，请重新预览清空范围")

// ResetInfo contains no credentials. Counts exclude entries identical to
// native defaults, but include managed relays and modified default entries.
type ResetInfo struct {
	Version, DefaultVersion      string
	Outbounds, Routes, Balancers int
	inboundVersion               string
}

func resetDigest(value any) string {
	raw, _ := json.Marshal(value) // decoded panel JSON only
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}

func inboundDigest(tags []string) string {
	ordered := append([]string{}, tags...) // normalize nil and empty, keep duplicates
	slices.Sort(ordered)
	return resetDigest(ordered)
}

func (info ResetInfo) MatchesInbounds(tags []string) bool {
	return info.inboundVersion == inboundDigest(tags)
}

// Track the full inbound inventory separately from the editable template.
// Ignore generated subscription outbounds, which change during cleanup.
// Tolerate malformed rows that prevent ordinary edits in read() and setLinks.
func readResetTemplate(ctx context.Context, p API) (*snapshot, error) {
	var raw string
	err := p.Do(ctx, "POST", "/xray/", object{}, &raw)
	if err != nil && ctx.Err() == nil {
		err = p.Do(ctx, "POST", "/xray/", object{}, &raw)
	}
	if err != nil {
		return nil, err
	}
	var data struct {
		Template object   `json:"xraySetting"`
		TestURL  string   `json:"outboundTestUrl"`
		Inbounds []string `json:"inboundTags"`
	}
	d := json.NewDecoder(strings.NewReader(raw))
	d.UseNumber()
	if !json.Valid([]byte(raw)) || d.Decode(&data) != nil || data.Template == nil {
		return nil, errors.New("无法读取 3x-ui 的 Xray 模板")
	}
	return &snapshot{Template: data.Template, TestURL: data.TestURL, Inbounds: data.Inbounds}, nil
}

// Fetch the panel's own factory template, including its stats, local API and
// private-address protections. Never substitute an empty template on failure.
func defaultTemplate(ctx context.Context, p API) (object, error) {
	var cfg object
	if err := p.Do(ctx, "GET", "/xray/getDefaultJsonConfig", nil, &cfg); err != nil {
		return nil, err
	}
	ins, outs := array(cfg["inbounds"]), array(cfg["outbounds"])
	routing := obj(cfg["routing"])
	rules := array(routing["rules"])
	invalid := errors.New("3x-ui 返回的默认 Xray 模板不完整或包含非默认代理配置")
	if len(ins) != 1 || len(outs) != 2 || len(rules) == 0 {
		return nil, invalid
	}
	api, direct, blocked := obj(ins[0]), obj(outs[0]), obj(outs[1])
	if tag(obj(cfg["api"])) != "api" || tag(api) != "api" || api["listen"] != "127.0.0.1" ||
		tag(direct) != "direct" || direct["protocol"] != "freedom" ||
		tag(blocked) != "blocked" || blocked["protocol"] != "blackhole" ||
		obj(rules[0])["outboundTag"] != "api" || !slices.Contains(array(obj(rules[0])["inboundTag"]), "api") {
		return nil, invalid
	}
	if v := routing["balancers"]; v != nil && (array(v) == nil || len(array(v)) != 0) {
		return nil, invalid
	}
	for _, rule := range rules[1:] {
		if obj(rule)["outboundTag"] != "blocked" {
			return nil, invalid
		}
	}
	return cfg, nil
}

// Compare a multiset, so an extra duplicate of a factory rule is still counted.
func resetCount(entries, defaults []any) int {
	matches := make(map[string]int, len(defaults))
	for _, entry := range defaults {
		matches[resetDigest(entry)]++
	}
	count := 0
	for _, entry := range entries {
		key := resetDigest(entry)
		if matches[key] > 0 {
			matches[key]--
		} else {
			count++
		}
	}
	return count
}

func InspectReset(ctx context.Context, p API) (ResetInfo, error) {
	defaults, err := defaultTemplate(ctx, p)
	if err != nil {
		return ResetInfo{}, err
	}
	s, err := readResetTemplate(ctx, p)
	if err != nil {
		return ResetInfo{}, err
	}
	routing := obj(s.Template["routing"])
	rules := array(routing["rules"])
	return ResetInfo{
		Version: resetDigest(s.Template), DefaultVersion: resetDigest(defaults),
		inboundVersion: inboundDigest(s.Inbounds),
		Outbounds:      resetCount(s.list(), array(defaults["outbounds"])),
		Routes:         resetCount(rules, array(obj(defaults["routing"])["rules"])),
		Balancers:      len(array(routing["balancers"])),
	}, nil
}

func ResetTemplate(ctx context.Context, p API, info ResetInfo) error {
	if info.Version == "" || info.DefaultVersion == "" || info.inboundVersion == "" {
		return ErrResetChanged
	}
	expected := info.Version
	// Update even when already at defaults: removing panel-managed resources
	// can still require a hot apply. Verify every section, including DNS and
	// policy. A lost receipt only permits reapplying a confirmed factory state.
	for range 2 {
		defaults, err := defaultTemplate(ctx, p)
		if err != nil {
			return err
		}
		if resetDigest(defaults) != info.DefaultVersion {
			return ErrResetChanged
		}
		raw, err := json.Marshal(defaults)
		if err != nil {
			return err
		}
		current, err := readResetTemplate(ctx, p)
		if err != nil {
			return err
		}
		if resetDigest(current.Template) != expected || !info.MatchesInbounds(current.Inbounds) {
			return ErrResetChanged
		}
		// This panel setting is outside the reset scope. On retry use the
		// most recent readback, including changes made since the first POST.
		form := url.Values{"xraySetting": {string(raw)}, "outboundTestUrl": {current.TestURL}}
		writeErr := p.Do(ctx, "POST", "/xray/update", form, nil)
		current, err = readResetTemplate(ctx, p)
		if err != nil {
			return err
		}
		if !info.MatchesInbounds(current.Inbounds) {
			return ErrResetChanged
		}
		if actual := resetDigest(current.Template); actual != info.DefaultVersion {
			if actual != expected {
				return ErrResetChanged
			}
			if writeErr != nil {
				return writeErr
			}
			return errors.New("3x-ui 未保存默认 Xray 模板")
		}
		if writeErr == nil {
			return nil
		}
		expected = info.DefaultVersion
	}
	return ErrApplyUnconfirmed
}

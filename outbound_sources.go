package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

const sourceAPI = "/xray/outbound-subs"

type sourceInput struct {
	Remark         string `json:"remark"`
	URL            string `json:"url"`
	TagPrefix      string `json:"tagPrefix"`
	UserAgent      string `json:"userAgent"`
	UpdateInterval int    `json:"updateInterval"`
	Enabled        bool   `json:"enabled"`
	Prepend        bool   `json:"prepend"`
}

type panelSource struct {
	sourceInput
	ID            int
	AllowPrivate  bool
	AllowInsecure bool
	LastUpdated   int64
	LastError     string
	OutboundCount int
}

// Reject non-public literals here. The 3x-ui server doing the actual fetch
// checks DNS, redirects and dial addresses in its own network.
func sourceHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil ||
		u.Hostname() == "" || strings.HasSuffix(u.Host, ":") || strings.ContainsAny(raw, "#\\ \t\r\n") {
		return ""
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return ""
		}
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		if ip.Zone() != "" || !ip.IsGlobalUnicast() || ip.IsPrivate() ||
			netip.MustParsePrefix("100.64.0.0/10").Contains(ip) || netip.MustParsePrefix("0.0.0.0/8").Contains(ip) ||
			netip.MustParsePrefix("240.0.0.0/4").Contains(ip) {
			return ""
		}
	} else {
		labels := strings.Split(host, ".")
		last := labels[len(labels)-1]
		if len(labels) < 2 || len(host) > 253 || strings.Trim(last, "0123456789") == "" ||
			slices.Contains([]string{"localhost", "local", "localdomain", "internal", "lan"}, last) {
			return ""
		}
		for _, label := range labels {
			if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") ||
				strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
				return ""
			}
		}
	}
	return u.Host
}

func (in sourceInput) form() (url.Values, error) {
	if sourceHost(in.URL) == "" {
		return nil, errors.New("请填写有效的公网 HTTP 或 HTTPS 订阅地址")
	}
	if strings.ContainsAny(in.UserAgent+in.TagPrefix+in.Remark, "\x00\r\n") {
		return nil, errors.New("备注、前缀和 User-Agent 不能含有换行符或空字符")
	}
	return url.Values{
		"url": {in.URL}, "userAgent": {in.UserAgent}, "remark": {in.Remark}, "tagPrefix": {in.TagPrefix},
		"updateInterval": {strconv.Itoa(in.UpdateInterval)}, "enabled": {strconv.FormatBool(in.Enabled)},
		"prepend": {strconv.FormatBool(in.Prepend)}, "allowPrivate": {"false"}, "allowInsecure": {"false"},
	}, nil
}

// Omit fetch statistics from the version so the panel's scheduled refresh
// does not invalidate an open editor. Never return URLs or raw fetch errors.
func sourceList(machineID string, sources []panelSource) (string, []jsonObj) {
	h := sha256.New()
	enc := json.NewEncoder(h)
	_ = enc.Encode(machineID)
	items := make([]jsonObj, 0, len(sources))
	for _, s := range sources {
		_ = enc.Encode([]any{s.ID, s.sourceInput, s.AllowPrivate, s.AllowInsecure})
		host := sourceHost(s.URL)
		items = append(items, jsonObj{
			"id": s.ID, "remark": s.Remark, "host": host, "tagPrefix": s.TagPrefix, "userAgent": s.UserAgent,
			"enabled": s.Enabled, "prepend": s.Prepend, "updateInterval": s.UpdateInterval, "lastUpdated": s.LastUpdated,
			"count": s.OutboundCount, "hasError": s.LastError != "", "restricted": host == "" || s.AllowPrivate || s.AllowInsecure,
		})
	}
	return fmt.Sprintf("%x", h.Sum(nil)), items
}

func (s *server) manageOutboundSources(ctx context.Context, c config, action string, b []byte) (any, error) {
	var req struct {
		MachineID, Version, Dir string
		ID                      int
		Input                   sourceInput
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || req.MachineID == "" || req.ID < 0 {
		return nil, errors.New("订阅源参数无效")
	}
	p, err := s.verifiedPanel(ctx, c, req.MachineID)
	if err != nil {
		return nil, err
	}
	var sources []panelSource
	if err = p.Do(ctx, "GET", sourceAPI, nil, &sources); err != nil {
		return nil, err
	}
	version, items := sourceList(req.MachineID, sources)
	if action == "outboundSourceList" {
		return jsonObj{"version": version, "items": items}, nil
	}
	if req.Version != version {
		return nil, errors.New("此服务器的订阅源已变更，请刷新列表后再操作")
	}
	var old panelSource
	path := sourceAPI
	if req.ID > 0 {
		i := slices.IndexFunc(sources, func(v panelSource) bool { return v.ID == req.ID })
		if i < 0 {
			return nil, errors.New("未找到此服务器的订阅源")
		}
		old = sources[i]
		path += "/" + strconv.Itoa(old.ID)
	} else if action != "outboundSourceSave" && action != "outboundSourcePreview" {
		return nil, errors.New("请选择订阅源")
	}
	switch action {
	case "outboundSourceMove":
		if req.Dir != "up" && req.Dir != "down" {
			return nil, errors.New("无效的排序方向")
		}
		return true, p.Do(ctx, "POST", path+"/move", url.Values{"dir": {req.Dir}}, nil)
	case "outboundSourceDelete":
		return true, p.Do(ctx, "POST", path+"/del", nil, nil)
	case "outboundSourceRefresh":
		if old.AllowPrivate || old.AllowInsecure || sourceHost(old.URL) == "" {
			return nil, errors.New("请先将此源改为公网订阅地址并启用证书校验")
		}
		return true, p.Do(ctx, "POST", path+"/refresh", nil, nil)
	case "outboundSourceToggle":
		req.Input = old.sourceInput
		req.Input.Enabled = !old.Enabled
	case "outboundSourcePreview", "outboundSourceSave":
		req.Input.URL = strings.TrimSpace(req.Input.URL)
		if req.Input.URL == "" {
			req.Input.URL = old.URL
		}
	default:
		return nil, errors.New("未知订阅源操作")
	}
	in := req.Input
	form, err := in.form()
	if err != nil {
		return nil, err
	}
	if action == "outboundSourcePreview" {
		var entries []struct {
			Tag      string `json:"tag"`
			Protocol string `json:"protocol"`
		}
		if err := p.Do(ctx, "POST", sourceAPI+"/parse", form, &entries); err != nil {
			return nil, err
		}
		items := entries[:0]
		for _, e := range entries {
			if !strings.EqualFold(strings.TrimSpace(e.Tag), "blocked") && !strings.HasPrefix(e.Tag, "sas-link-") {
				items = append(items, e)
			}
		}
		return jsonObj{"items": items}, nil
	}
	if in.UpdateInterval < 60 || in.UpdateInterval > 2147483647 {
		return nil, errors.New("更新间隔至少为 60 秒，请检查设置")
	}
	if req.ID == 0 {
		var created struct{ ID int }
		if err := p.Do(ctx, "POST", path, form, &created); err != nil {
			return nil, err
		}
		if created.ID <= 0 {
			return nil, errors.New("面板未返回新订阅源编号，请刷新列表核对")
		}
		path += "/" + strconv.Itoa(created.ID)
	} else if err := p.Do(ctx, "POST", path, form, nil); err != nil {
		return nil, err
	}
	if in.Enabled && (!old.Enabled || old.URL != in.URL || old.UserAgent != in.UserAgent) {
		if err := p.Do(ctx, "POST", path+"/refresh", nil, nil); err != nil {
			return jsonObj{"warning": "订阅源已保存，拉取尚未确认。请检查地址和网络后刷新该源。"}, nil
		}
	}
	return true, nil
}

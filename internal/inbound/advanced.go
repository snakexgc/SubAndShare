package inbound

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Each tab is formatted on the server so that copying an individual section
// never rounds large JSON numbers in the browser.
type ConfigView struct {
	JSON           string `json:"json"`
	Settings       string `json:"settings"`
	StreamSettings string `json:"streamSettings,omitempty"`
	Sniffing       string `json:"sniffing,omitempty"`
	Source         string `json:"source"`
}

// Match the order and field set of the 3x-ui advanced editor. Never include
// management metadata, traffic counters or a VLESS client's credentials.
type advancedInbound struct {
	Listen         string  `json:"listen"`
	Port           int     `json:"port"`
	Protocol       string  `json:"protocol"`
	Tag            string  `json:"tag"`
	Settings       object  `json:"settings"`
	Sniffing       object  `json:"sniffing,omitempty"`
	StreamSettings *object `json:"streamSettings,omitempty"`
}

func readSection(raw json.RawMessage) (object, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return object{}, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out object
	if !json.Valid(raw) || dec.Decode(&out) != nil || out == nil {
		return nil, errors.New("配置段必须是 JSON 对象")
	}
	return out, nil
}

func ReadAdvanced(ctx context.Context, api API, expected Summary, draft *Input) (ConfigView, error) {
	var row struct {
		Summary
		Settings, Sniffing, StreamSettings json.RawMessage
	}
	if expected.ID <= 0 || expected.NodeID != 0 {
		return ConfigView{}, errors.New("请选择有效的本地入站")
	}
	if err := api.Do(ctx, "GET", "/inbounds/get/"+strconv.Itoa(expected.ID), nil, &row); err != nil {
		return ConfigView{}, err
	}
	if row.ID != expected.ID || row.Tag != expected.Tag || row.NodeID != expected.NodeID ||
		row.Listen != expected.Listen || row.Port != expected.Port || row.Protocol != expected.Protocol {
		return ConfigView{}, errors.New("面板入站已变更，请刷新列表")
	}
	settings, err := readSection(row.Settings)
	if err != nil {
		return ConfigView{}, fmt.Errorf("settings %w", err)
	}
	for k := range settings {
		if strings.EqualFold(k, "clients") {
			delete(settings, k)
		}
	}
	stream, err := readSection(row.StreamSettings)
	if err != nil {
		return ConfigView{}, fmt.Errorf("streamSettings %w", err)
	}
	sniff, err := readSection(row.Sniffing)
	if err != nil {
		return ConfigView{}, fmt.Errorf("sniffing %w", err)
	}
	if draft != nil {
		reality, _ := stream["realitySettings"].(object)
		if row.Protocol != "vless" || (stream["network"] != "tcp" && stream["network"] != "raw") || stream["security"] != "reality" || reality == nil {
			return ConfigView{}, errors.New("当前入站不适用简化表单")
		}
		form, names, err := realityInput(*draft)
		if err != nil {
			return ConfigView{}, err
		}
		applyRealityForm(settings, reality, form, names)
		row.Port = form.Port
	}
	all := advancedInbound{Listen: row.Listen, Port: row.Port, Protocol: row.Protocol, Tag: row.Tag, Settings: settings}
	view := ConfigView{Source: "panel"}
	// The individual tabs wrap the form values, before normalization for All.
	view.Settings = formatted(object{"settings": settings})
	if row.Protocol != "mtproto" && row.Protocol != "amneziawg" && row.Protocol != "tuic" {
		view.Sniffing = formatted(object{"sniffing": sniff})
		all.Sniffing = normalizedSniffing(sniff)
	}
	switch row.Protocol {
	case "vless", "vmess", "trojan", "shadowsocks", "hysteria", "wireguard", "tunnel", "masque":
		view.StreamSettings = formatted(object{"streamSettings": stream})
		trimStream(stream)
		all.StreamSettings = &stream
	}
	if fb, ok := settings["fallbacks"].([]any); ok && len(fb) == 0 {
		delete(settings, "fallbacks")
	}
	view.JSON = formatted(all)
	return view, nil
}

func formatted(v any) string {
	// Only values decoded from valid JSON and fixed form fields reach here.
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b)
}

func normalizedSniffing(s object) object {
	if s["enabled"] != true {
		return object{"enabled": false}
	}
	out := object{"enabled": true}
	if v, ok := s["destOverride"]; ok {
		out["destOverride"] = v
	}
	for _, k := range []string{"metadataOnly", "routeOnly"} {
		if s[k] == true {
			out[k] = true
		}
	}
	for _, k := range []string{"ipsExcluded", "domainsExcluded"} {
		if list, _ := s[k].([]any); len(list) > 0 {
			out[k] = list
		}
	}
	return out
}

func trimStream(stream object) {
	if mask, ok := stream["finalmask"].(object); ok {
		for _, key := range []string{"tcp", "udp"} {
			if list, _ := mask[key].([]any); len(list) == 0 {
				delete(mask, key)
			}
		}
		if mask["tcp"] == nil && mask["udp"] == nil && mask["quicParams"] == nil {
			delete(stream, "finalmask")
		}
	}
	if h, ok := stream["hysteriaSettings"].(object); ok && (h["auth"] == nil || h["auth"] == "") {
		delete(h, "auth")
	}
}

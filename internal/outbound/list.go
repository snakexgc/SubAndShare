package outbound

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
)

type traffic struct {
	Tag  string `json:"tag"`
	Up   int64  `json:"up"`
	Down int64  `json:"down"`
}

type summary struct {
	traffic
	Protocol   string   `json:"protocol"`
	Network    string   `json:"network,omitempty"`
	Security   string   `json:"security,omitempty"`
	Addresses  []string `json:"addresses,omitempty"`
	Subscribed bool     `json:"subscribed"`
	Managed    bool     `json:"managed,omitempty"`
	Testable   bool     `json:"testable"`
	References []string `json:"references,omitempty"`
}

type inventory struct {
	Version      string    `json:"version"`
	Rows         []summary `json:"rows"`
	TrafficError string    `json:"trafficError,omitempty"`
}

// Return endpoints only. Passwords, private keys and other template sections
// are not part of the list response.
func addresses(o object) []string {
	var found []string
	add := func(host string, port any) {
		if host == "" || strings.ContainsAny(host, "@/?#") {
			return
		}
		if port != nil && fmt.Sprint(port) != "" {
			host = net.JoinHostPort(strings.Trim(host, "[]"), fmt.Sprint(port))
		}
		found = append(found, host)
	}
	settings := obj(o["settings"])
	addServers := func(key string) {
		for _, v := range array(settings[key]) {
			server := obj(v)
			add(str(server["address"]), server["port"])
		}
	}
	switch strings.ToLower(str(o["protocol"])) {
	case "vmess":
		addServers("vnext")
	case "trojan", "shadowsocks", "http", "socks":
		addServers("servers")
	case "vless", "hysteria", "masque":
		add(str(settings["address"]), settings["port"])
	case "dns":
		add(str(settings["rewriteAddress"]), settings["rewritePort"])
	case "wireguard", "amneziawg":
		for _, v := range array(settings["peers"]) {
			add(str(obj(v)["endpoint"]), nil)
		}
	}
	return found
}

func testable(o object) bool {
	switch strings.ToLower(str(o["protocol"])) {
	case "", "blackhole", "freedom", "dns", "loopback":
		return false
	}
	return tag(o) != "" && tag(o) != "-alltags-" && !hidden(o) && !IsLink(tag(o))
}

func (s *snapshot) summary(ctx context.Context, p API, version string) inventory {
	view := inventory{Version: version, Rows: []summary{}}
	var counts []traffic
	byTag := map[string]traffic{}
	if err := p.Do(ctx, "GET", "/xray/getOutboundsTraffic", nil, &counts); err != nil {
		view.TrafficError = "出站流量暂不可用"
	} else {
		for _, item := range counts {
			byTag[item.Tag] = item
		}
	}
	add := func(o object, sub bool) {
		st := obj(o["streamSettings"])
		row := summary{traffic: byTag[tag(o)], Protocol: str(o["protocol"]), Network: str(st["network"]), Security: str(st["security"]), Addresses: addresses(o), Subscribed: sub, Testable: testable(o)}
		row.Tag = tag(o)
		if !sub {
			row.Managed = IsLink(row.Tag)
			row.References, _ = s.references(row.Tag, "")
		}
		view.Rows = append(view.Rows, row)
	}
	for _, o := range s.visible() {
		add(o, false)
	}
	for _, o := range s.Subscriptions {
		if !hidden(o) && !IsLink(tag(o)) {
			add(o, true)
		}
	}
	return view
}

type probe struct {
	Tag        string `json:"tag"`
	Success    bool   `json:"success"`
	Delay      int64  `json:"delay"`
	Mode       string `json:"mode"`
	HTTPStatus int    `json:"httpStatus,omitempty"`
	Connect    int64  `json:"connectMs,omitempty"`
	TLS        int64  `json:"tlsMs,omitempty"`
	TTFB       int64  `json:"ttfbMs,omitempty"`
	Egress     *struct {
		IPv4    string `json:"ipv4,omitempty"`
		IPv6    string `json:"ipv6,omitempty"`
		Country string `json:"country,omitempty"`
	} `json:"egress,omitempty"`
}

// Resolve probe inputs from the current panel only. Test submissions cannot
// supply an unrelated destination or a different server's credentials.
func (s *snapshot) test(ctx context.Context, p API, r request) ([]probe, error) {
	if !slices.Contains([]string{"tcp", "real", "http"}, r.Mode) {
		return nil, errors.New("无效的出站测试方式")
	}
	var selected []object
	if r.All {
		if r.Tag != "" {
			return nil, errors.New("不能同时选择单条与全部测试")
		}
		for _, o := range append(s.visible(), s.Subscriptions...) {
			if testable(o) {
				selected = append(selected, o)
			}
		}
	} else {
		_, o, err := s.lookup(r.Tag, r.Subscribed)
		if err != nil {
			return nil, err
		}
		if testable(o) {
			selected = append(selected, o)
		}
	}
	if len(selected) == 0 {
		return nil, errors.New("没有可测试的代理出站")
	}
	all := slices.Clone(s.list())
	for _, v := range s.Subscriptions {
		all = append(all, v)
	}
	raw, _ := json.Marshal(all)
	var results []probe
	for chunk := range slices.Chunk(selected, 20) {
		batch, _ := json.Marshal(chunk)
		var group []probe
		err := p.Do(ctx, "POST", "/xray/testOutbounds", url.Values{"outbounds": {string(batch)}, "allOutbounds": {string(raw)}, "mode": {r.Mode}}, &group)
		if err != nil {
			return nil, err
		}
		if len(group) != len(chunk) {
			return nil, errors.New("面板返回的测试结果数量不符")
		}
		for i := range group {
			group[i].Tag = tag(chunk[i])
		}
		results = append(results, group...)
	}
	return results, nil
}

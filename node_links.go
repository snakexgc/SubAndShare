package main

import (
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"subandshare/internal/inbound"
)

func trafficSize(n int64) string {
	units := [...]string{"B", "KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	size, i := float64(n), 0
	for size >= 1024 && i < len(units)-1 {
		size /= 1024
		i++
	}
	value := strconv.FormatFloat(size, 'f', 2, 64)
	return strings.TrimSuffix(strings.TrimRight(value, "0"), ".") + " " + units[i]
}

// This entry is only a label for subscription clients. It never shares a
// subscriber's credentials or points at a real server.
func usageNode(u subscriber, view portalData) string {
	used := "待统计"
	if u.Month == monthNow() {
		used = trafficSize(max(0, view.Up+view.Down-u.MonthBase))
	}
	remaining := "不限"
	if view.Total > 0 {
		remaining = trafficSize(view.Remaining)
	}
	link := url.URL{
		Scheme: "vless", User: url.User("00000000-0000-4000-8000-000000000000"),
		Host: "usage.invalid:1", RawQuery: "encryption=none&security=none&type=tcp",
		Fragment: "本月已用 " + used + " · 剩余 " + remaining,
	}
	return link.String()
}

// 3x-ui can reorder links, omit an inbound or expand one into several hosts.
// Identify the listener without rewriting the original credential or query.
type linkTarget struct {
	host                  string
	port                  int
	publicKey, encryption string
}

func parseTarget(link string) (linkTarget, bool) {
	var t linkTarget
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "vless" {
		return t, false
	}
	t.host = u.Hostname()
	t.port, _ = strconv.Atoi(u.Port())
	q := u.Query()
	t.publicKey, t.encryption = q.Get("pbk"), q.Get("encryption")
	return t, t.host != "" && t.port > 0 && t.port <= 65535
}

func canonicalHost(host string) string {
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Unmap().String()
	}
	return strings.ToLower(strings.TrimSuffix(host, "."))
}

// Match the single granted inbound. A matching cryptographic identity can
// identify a link even if the panel overrides the host or port.
func (t linkTarget) matches(r inbound.Summary) bool {
	if !r.Enable || r.ExcludeFromSub || r.Protocol != "vless" {
		return false
	}
	hasEncryption := r.Encryption != "" && r.Encryption != "none"
	if r.RealityPublicKey != "" && r.RealityPublicKey != t.publicKey || hasEncryption && r.Encryption != t.encryption {
		return false
	}
	if r.RealityPublicKey != "" || hasEncryption {
		return true
	}
	return r.Port == t.port && (r.ShareAddrStrategy != "custom" || r.ShareAddr == "" || canonicalHost(r.ShareAddr) == canonicalHost(t.host))
}

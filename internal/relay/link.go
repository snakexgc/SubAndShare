// Package relay converts a panel-issued transit client's share link into the
// outbound used by the entry server.
package relay

import (
	"crypto/mlkem"
	"encoding/base64"
	"errors"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

var (
	clientID = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	shortID  = regexp.MustCompile(`(?i)^(?:[0-9a-f]{2}){0,8}$`)
	label    = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
)

func domain(host string) bool {
	if len(host) > 253 || strings.Trim(host, "0123456789.") == "" {
		return false
	}
	for _, part := range strings.Split(host, ".") {
		if !label.MatchString(part) {
			return false
		}
	}
	return true
}

func destination(host string) bool {
	if ip := net.ParseIP(host); ip != nil {
		return !ip.IsUnspecified() && !ip.IsMulticast() && !ip.Equal(net.IPv4bcast)
	}
	return domain(host)
}

func keyBytes(value string, size int) []byte {
	enc := base64.RawURLEncoding.Strict()
	if len(value) != enc.EncodedLen(size) {
		return nil
	}
	data, err := enc.DecodeString(value)
	if err != nil || len(data) != size {
		return nil
	}
	return data
}

func validEncryption(value string) bool {
	if value == "none" {
		return true
	}
	key, ok := strings.CutPrefix(value, "mlkem768x25519plus.random.0rtt.")
	if !ok {
		return false
	}
	_, err := mlkem.NewEncapsulationKey768(keyBytes(key, mlkem.EncapsulationKeySize768))
	return err == nil
}

// Outbound accepts a single native VLESS + RAW + REALITY URI. Never return
// parse errors verbatim: net/url errors can contain the entire credential.
func Outbound(link, tag string) (map[string]any, error) {
	if tag == "" || tag != strings.TrimSpace(tag) || tag == "-alltags-" || strings.HasPrefix(tag, "_bl_") || strings.IndexFunc(tag, unicode.IsControl) >= 0 {
		return nil, errors.New("中转出站标签无效")
	}
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "vless" || u.User == nil || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("中转需要一条有效的 VLESS 分享链接")
	}
	id := u.User.Username()
	if _, hasPassword := u.User.Password(); hasPassword || !clientID.MatchString(id) {
		return nil, errors.New("中转用户 UUID 无效")
	}
	host := u.Hostname()
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil || port == 0 || net.JoinHostPort(host, u.Port()) != u.Host || !destination(host) {
		return nil, errors.New("中转入站的分享地址或端口无效")
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, errors.New("中转分享链接参数格式错误")
	}
	for name, values := range q {
		if len(values) != 1 || strings.IndexFunc(values[0], unicode.IsControl) >= 0 {
			return nil, errors.New("中转分享链接含重复或无效参数")
		}
		// A transport extension we don't implement must not silently turn
		// into plain TCP. support-x25519mlkem768 is only a capability hint.
		switch name {
		case "type", "headerType", "security", "flow", "encryption", "sni", "fp", "pbk", "sid", "spx", "pqv", "support-x25519mlkem768":
		default:
			return nil, errors.New("中转分享链接含不支持的传输参数")
		}
	}
	network, header, flow := q.Get("type"), q.Get("headerType"), q.Get("flow")
	if (network != "tcp" && network != "raw") || (header != "" && header != "none") || q.Get("security") != "reality" ||
		(flow != "" && flow != "xtls-rprx-vision") {
		return nil, errors.New("中转仅支持 VLESS + RAW + REALITY")
	}
	if !validEncryption(q.Get("encryption")) {
		return nil, errors.New("中转入站的 VLESS 加密参数无效")
	}
	pbk, pqv, sid, spx := q.Get("pbk"), q.Get("pqv"), q.Get("sid"), q.Get("spx")
	fp := q.Get("fp")
	if fp == "" {
		fp = "chrome"
	}
	if !domain(q.Get("sni")) || !label.MatchString(fp) || keyBytes(pbk, 32) == nil || (pqv != "" && keyBytes(pqv, 1952) == nil) {
		return nil, errors.New("中转入站的 REALITY 域名、指纹或公钥无效")
	}
	if !shortID.MatchString(sid) {
		return nil, errors.New("中转入站的 REALITY Short ID 无效")
	}
	if _, err := url.ParseRequestURI(spx); spx != "" && (err != nil || !strings.HasPrefix(spx, "/")) {
		return nil, errors.New("中转入站的 REALITY SpiderX 无效")
	}

	return map[string]any{
		"tag": tag, "protocol": "vless",
		"settings": map[string]any{
			"address": host, "port": int(port), "id": id, "flow": flow, "encryption": q.Get("encryption"),
		},
		"streamSettings": map[string]any{
			"network": "tcp", "security": "reality",
			"tcpSettings": map[string]any{"header": map[string]any{"type": "none"}},
			"realitySettings": map[string]any{
				"serverName": q.Get("sni"), "fingerprint": fp, "publicKey": pbk,
				"shortId": sid, "spiderX": spx, "mldsa65Verify": pqv,
			},
		},
	}, nil
}

// Package panel is a client for the JSON API of a single 3x-ui panel.
package panel

import (
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Config holds the panel's login URL and either an admin API token or login credentials.
type Config struct {
	URL, Username, Password, Token, Pin string
}

// NormalizeURL preserves the configured panel prefix without a trailing slash.
func NormalizeURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") ||
		u.Hostname() == "" || u.User != nil || strings.ContainsAny(raw, "?#") ||
		strings.HasSuffix(u.Host, ":") {
		return "", errors.New("请填写完整的 HTTP 或 HTTPS 面板地址，不能带账号、参数或片段")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", errors.New("面板端口必须在 1 到 65535 之间")
		}
	}
	if !safePath(u) {
		return "", errors.New("面板路径无效")
	}
	u.Host = strings.ToLower(u.Host)
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u.String(), nil
}

func safePath(u *url.URL) bool {
	if strings.ContainsAny(u.Path, "\\\x00\r\n") || strings.Contains(u.Path, "//") ||
		strings.Contains(strings.ToLower(u.EscapedPath()), "%2f") {
		return false
	}
	for segment := range strings.SplitSeq(u.Path, "/") {
		if segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

// NormalizePin returns the standard Base64 SHA-256 fingerprint expected by 3x-ui.
func NormalizePin(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	s = strings.TrimPrefix(s, "sha256/")
	digest, err := hex.DecodeString(strings.ReplaceAll(s, ":", ""))
	if err != nil || len(digest) != sha256.Size {
		digest, err = base64.StdEncoding.DecodeString(s)
		if err != nil || len(digest) != sha256.Size {
			return "", errors.New("证书指纹应为十六进制或 Base64 编码的 SHA-256")
		}
	}
	return base64.StdEncoding.EncodeToString(digest), nil
}

var errPin = errors.New("面板证书指纹不匹配")
var errExpired = errors.New("面板证书已过期或尚未生效")

func tlsConfig(pin string) *tls.Config {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if pin != "" {
		// A configured leaf certificate is the trust anchor for self-signed
		// panels. VerifyConnection also runs on resumed TLS connections.
		cfg.InsecureSkipVerify = true
		cfg.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errPin
			}
			leaf := cs.PeerCertificates[0]
			digest := sha256.Sum256(leaf.Raw)
			if base64.StdEncoding.EncodeToString(digest[:]) != pin {
				return errPin
			}
			if now := time.Now(); now.Before(leaf.NotBefore) || now.After(leaf.NotAfter) {
				return errExpired
			}
			return nil
		}
	}
	return cfg
}

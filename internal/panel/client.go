package panel

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"time"
)

const maxResponseBytes = 16 << 20

// ErrNotFound means the panel reported an absent record. An HTTP 404 can
// indicate a misconfigured panel URL and does not qualify.
var ErrNotFound = errors.New("面板中未找到该记录")

var errUnauthorized = errors.New("面板认证失败，请检查凭据或令牌有效期")

// UnconfirmedVersionWrite marks a dispatched update with no reliable outcome.
// Check the running version before deciding whether to try another install.
type UnconfirmedVersionWrite struct{ Err error }

func (e *UnconfirmedVersionWrite) Error() string { return e.Err.Error() }
func (e *UnconfirmedVersionWrite) Unwrap() error { return e.Err }

// Client may be shared across calls for the same panel and credentials.
type Client struct {
	config    Config
	transport *http.Transport
	mu        sync.Mutex
	current   *session
}

type session struct {
	ready chan struct{}
	err   error
	http  *http.Client
	csrf  string
}

func New(c Config) (*Client, error) {
	base, err := NormalizeURL(c.URL)
	if err != nil {
		return nil, err
	}
	c.URL = base
	c.Token = strings.TrimSpace(c.Token)
	if c.Token == "" && (strings.TrimSpace(c.Username) == "" || c.Password == "") {
		return nil, errors.New("请填写面板用户名和密码，或提供管理员 API 令牌")
	}
	pin, err := NormalizePin(c.Pin)
	if err != nil {
		return nil, err
	}
	if pin != "" && !strings.HasPrefix(base, "https://") {
		return nil, errors.New("证书指纹仅适用于 HTTPS 面板")
	}
	return &Client{config: c, transport: &http.Transport{
		TLSClientConfig:        tlsConfig(pin),
		TLSHandshakeTimeout:    8 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
		IdleConnTimeout:        30 * time.Second,
		ForceAttemptHTTP2:      true,
	}}, nil
}

// Do sends JSON or url.Values (for 3x-ui's form handlers) relative to /panel/api.
// When out is provided it receives only the successful envelope's obj.
func (c *Client) Do(ctx context.Context, method, path string, body, out any) error {
	u, err := url.ParseRequestURI(path)
	if err != nil || !strings.HasPrefix(path, "/") || strings.Contains(path, "#") || !safePath(u) {
		return errors.New("无效的面板接口路径")
	}
	s, err := c.authenticate(ctx, nil)
	if err != nil {
		return err
	}
	err = c.send(ctx, s, method, "/panel/api"+path, body, out)
	if c.config.Token == "" && errors.Is(err, errUnauthorized) {
		// 3x-ui's authentication middleware rejects expired sessions before
		// dispatch. Never replay a write on an ambiguous transport failure.
		s, err = c.authenticate(ctx, s)
		if err == nil {
			err = c.send(ctx, s, method, "/panel/api"+path, body, out)
		}
	}
	return err
}

func (c *Client) authenticate(ctx context.Context, expired *session) (*session, error) {
	c.mu.Lock()
	if s := c.current; s != nil && s != expired {
		// Concurrent calls share one sign-in attempt, even on a bad password.
		// A caller can still cancel while another is waiting on the panel.
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-s.ready:
			return s, s.err
		}
	}
	s := &session{ready: make(chan struct{}), http: &http.Client{
		Transport: c.transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
	c.current = s
	c.mu.Unlock()
	if c.config.Token == "" {
		s.err = c.login(ctx, s)
		if s.err != nil {
			c.mu.Lock()
			c.current = nil
			c.mu.Unlock()
		}
	}
	close(s.ready)
	return s, s.err
}

func (c *Client) login(ctx context.Context, s *session) error {
	// One jar per panel and login generation. SetLoginUser clears the
	// anonymous session in v3.12, so writes need a second CSRF token.
	s.http.Jar, _ = cookiejar.New(nil)
	if err := c.getCSRF(ctx, s); err != nil {
		return err
	}
	login := map[string]string{"username": c.config.Username, "password": c.config.Password}
	if err := c.send(ctx, s, http.MethodPost, "/login", login, nil); err != nil {
		return err
	}
	return c.getCSRF(ctx, s)
}

func (c *Client) getCSRF(ctx context.Context, s *session) error {
	var token string
	if err := c.send(ctx, s, http.MethodGet, "/csrf-token", nil, &token); err != nil {
		return err
	}
	if token == "" {
		return errors.New("面板没有返回 CSRF 令牌")
	}
	s.csrf = token
	return nil
}

func (c *Client) send(ctx context.Context, s *session, method, path string, body, out any) error {
	timeout := 15 * time.Second
	if method == http.MethodPost {
		switch {
		case strings.HasPrefix(path, "/panel/api/server/installXray/"):
			// 3x-ui downloads and verifies the binary before it replies.
			timeout = 100 * time.Second
		case path == "/panel/api/server/updatePanel", strings.HasPrefix(path, "/panel/api/xray/"):
			// Starting the updater and applying templates can involve downloads.
			timeout = 45 * time.Second
		}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var raw []byte
	var err error
	contentType := "application/json"
	if form, ok := body.(url.Values); ok {
		raw = []byte(form.Encode())
		contentType = "application/x-www-form-urlencoded"
	} else if body != nil {
		raw, err = json.Marshal(body)
		if err != nil {
			return errors.New("面板请求数据格式错误")
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.config.URL+path, bytes.NewReader(raw))
	if err != nil {
		return errors.New("无法创建面板请求")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}
	if c.config.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.config.Token)
	} else if s.csrf != "" && method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("X-CSRF-Token", s.csrf)
	}
	unconfirmed := func(err error) error {
		if method == http.MethodPost && (path == "/panel/api/server/updatePanel" || strings.HasPrefix(path, "/panel/api/server/installXray/")) {
			return &UnconfirmedVersionWrite{Err: err}
		}
		return err
	}
	res, err := s.http.Do(req)
	if err != nil {
		return unconfirmed(transportError(err))
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return errUnauthorized
	case http.StatusForbidden:
		return errors.New("面板拒绝访问，请检查 API 令牌权限或 CSRF 验证")
	case http.StatusNotFound:
		return errors.New("面板接口不存在（HTTP 404），请检查访问路径和版本")
	default:
		err := fmt.Errorf("面板请求失败（HTTP %d）", res.StatusCode)
		if res.StatusCode < 400 || res.StatusCode >= 500 || res.StatusCode == http.StatusRequestTimeout {
			return unconfirmed(err)
		}
		return err
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes+1))
	if err != nil {
		return unconfirmed(transportError(err))
	}
	if len(data) > maxResponseBytes {
		return unconfirmed(errors.New("面板响应超过 16 MiB"))
	}
	var result struct {
		Success *bool           `json:"success"`
		Msg     string          `json:"msg"`
		Obj     json.RawMessage `json:"obj"`
	}
	if json.Unmarshal(data, &result) != nil || result.Success == nil {
		return unconfirmed(errors.New("面板响应格式异常，请检查面板地址和版本"))
	}
	if !*result.Success {
		return panelError(path, result.Msg)
	}
	if out != nil && json.Unmarshal(result.Obj, out) != nil {
		return unconfirmed(errors.New("无法解析面板返回的数据，请检查 3x-ui 版本"))
	}
	return nil
}

// Remote errors can contain credentials, full URLs or private configuration.
// Only relay known categories to the caller.
func panelError(path, msg string) error {
	if path == "/login" {
		return errors.New("面板登录失败，请检查用户名和密码。已启用双重验证时请使用管理员 API 令牌")
	}
	msg = strings.ToLower(strings.TrimSpace(msg))
	switch {
	case path == "/panel/api/server/getPanelUpdateInfo", path == "/panel/api/server/getXrayVersion":
		return errors.New("面板未能获取版本信息，请检查其 GitHub 连接和 3x-ui 日志")
	case path == "/panel/api/server/updatePanel" && strings.Contains(msg, "already in progress"):
		return errors.New("面板升级正在进行中，请稍后核对版本")
	case path == "/panel/api/server/updatePanel" && (strings.Contains(msg, "only on linux") || strings.Contains(msg, "bash is required")):
		return errors.New("面板在线升级需要支持 Bash 的 Linux 安装环境")
	case strings.HasPrefix(path, "/panel/api/server/installXray/") && strings.Contains(msg, "failed the config check"):
		return errors.New("目标 Xray-core 版本未通过当前配置检查，面板已取消安装")
	case strings.HasPrefix(path, "/panel/api/server/installXray/") && strings.Contains(msg, "restart failed"):
		return errors.New("Xray-core 已安装，但重启失败，请检查 3x-ui 日志")
	case msg == "record not found", strings.HasSuffix(msg, "(record not found)"),
		strings.HasSuffix(msg, ": record not found"), strings.HasSuffix(msg, "：record not found"):
		return ErrNotFound
	case strings.Contains(msg, "address already in use"), strings.Contains(msg, "port already"):
		return errors.New("面板报告端口已被占用")
	default:
		return errors.New("面板未能完成操作，请核对配置并查看 3x-ui 日志")
	}
}

func transportError(err error) error {
	var cert *tls.CertificateVerificationError
	var network net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, errPin):
		return errPin
	case errors.Is(err, errExpired):
		return errExpired
	case errors.As(err, &cert):
		return errors.New("面板 TLS 证书验证失败，请检查证书或提供已核实的证书指纹")
	case errors.As(err, &network) && network.Timeout():
		return fmt.Errorf("面板请求超时 (%w)", context.DeadlineExceeded)
	default:
		return errors.New("面板通信失败，请检查网络、协议和端口")
	}
}

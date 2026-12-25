package inbound

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"subandshare/internal/vless"
)

// The edit form is deliberately a projection. It never carries credentials,
// short IDs, or any client data in either direction.
type Input struct {
	Remark    string `json:"remark"`
	ShareAddr string `json:"shareAddr"`
	Port      int    `json:"port"`
	Target    string `json:"target"`
	SNI       string `json:"sni"`
}

var label = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)

func domainName(host string) bool {
	if len(host) > 253 || net.ParseIP(host) != nil {
		return false
	}
	for _, part := range strings.Split(host, ".") {
		if !label.MatchString(part) {
			return false
		}
	}
	return true
}

func dnsName(s string) bool {
	return domainName(s) && strings.Trim(s, "0123456789.") != ""
}

func validHost(host string) bool {
	return net.ParseIP(host) != nil || dnsName(host)
}

func realityInput(in Input) (Input, []string, error) {
	f := Input{Remark: strings.TrimSpace(in.Remark), ShareAddr: strings.TrimSpace(in.ShareAddr), Port: in.Port}
	if f.Port < 1 || f.Port > 65535 {
		return f, nil, errors.New("端口应在 1 至 65535 之间")
	}
	if !validHost(f.ShareAddr) {
		return f, nil, errors.New("请填写自定义分享地址，仅限 IP 或域名，无需协议和端口")
	}
	if f.Remark == "" {
		f.Remark = "节点-" + rand.Text()[:7]
	}
	if len([]rune(f.Remark)) > 64 || strings.ContainsAny(f.Remark, "\r\n\x00") {
		return f, nil, errors.New("备注最多 64 个字符，不能包含换行")
	}
	target := strings.TrimSpace(in.Target)
	if !strings.Contains(target, ":") || net.ParseIP(target) != nil {
		target = net.JoinHostPort(target, "443")
	}
	host, port, err := net.SplitHostPort(target)
	n, parseErr := strconv.ParseUint(port, 10, 16)
	if err != nil || parseErr != nil || n == 0 || !validHost(host) {
		return f, nil, errors.New("REALITY 目标应为域名或 IP，可附加端口，例如 example.com:443")
	}
	f.Target = net.JoinHostPort(host, strconv.Itoa(int(n)))
	names := strings.TrimSpace(in.SNI)
	if names == "" {
		names = host
	}
	var servers []string
	for _, name := range strings.FieldsFunc(names, func(r rune) bool { return r == ',' || r == '，' || r == ' ' || r == '\n' || r == '\t' }) {
		if !dnsName(name) {
			return f, nil, errors.New("SNI 需要填写域名，多个域名请用逗号分隔")
		}
		if !slices.Contains(servers, name) {
			servers = append(servers, name)
		}
	}
	if len(servers) == 0 {
		return f, nil, errors.New("请填写 SNI 域名")
	}
	f.SNI = strings.Join(servers, ", ")
	return f, servers, nil
}

// Match the panel's eight sizes, in random order. Each ID has 1–8 random bytes.
func shortIDs() []string {
	ids := make([]string, 8)
	for i := range ids {
		b := make([]byte, i+1)
		rand.Read(b)
		ids[i] = hex.EncodeToString(b)
	}
	for i := len(ids) - 1; i > 0; i-- {
		j, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			panic(err)
		}
		ids[i], ids[j.Int64()] = ids[j.Int64()], ids[i]
	}
	return ids
}

func spiderX() string {
	const chars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	out := []byte("/")
	for len(out) < 16 {
		var b [16]byte
		rand.Read(b[:])
		for _, v := range b {
			if v < 248 {
				out = append(out, chars[int(v)%len(chars)])
			}
			if len(out) == 16 {
				break
			}
		}
	}
	return string(out)
}

type realityKeys struct {
	Dec, Enc, Private, Public, Seed, Verify, Spider string
	Short                                           []string
}

func generateKeys(ctx context.Context, api API, mode string) (realityKeys, error) {
	var keys realityKeys
	if mode != "none" {
		// Xray emits several modes in one call. Keep the exact pair from the
		// same row. A different mode or a missing key must never become "none".
		var response struct {
			Auths []struct{ ID, Decryption, Encryption string }
		}
		if err := api.Do(ctx, "GET", "/server/getNewVlessEnc", nil, &response); err != nil {
			return keys, fmt.Errorf("生成 VLESS 加密参数失败。%w", err)
		}

		for _, pair := range response.Auths {
			if pair.ID == mode {
				keys.Dec, keys.Enc = pair.Decryption, pair.Encryption
				break
			}
		}
		if mode == "" || vless.AuthID(keys.Dec, keys.Enc) != mode {
			return keys, errors.New("3x-ui 未返回与所选模式匹配的 VLESS 加解密参数，请检查面板和 Xray 版本")
		}
	}
	var cert struct{ PrivateKey, PublicKey string }
	if err := api.Do(ctx, "GET", "/server/getNewX25519Cert", nil, &cert); err != nil {
		return keys, fmt.Errorf("生成 REALITY 密钥失败。%w", err)
	}
	if cert.PrivateKey == "" || cert.PublicKey == "" {
		return keys, errors.New("3x-ui 未返回完整的 REALITY 密钥对")
	}
	var sig struct{ Seed, Verify string }
	if err := api.Do(ctx, "GET", "/server/getNewmldsa65", nil, &sig); err != nil {
		return keys, fmt.Errorf("生成 ML-DSA-65 密钥失败。%w", err)
	}
	if sig.Seed == "" || sig.Verify == "" {
		return keys, errors.New("3x-ui 未返回完整的 ML-DSA-65 密钥对")
	}

	keys.Private, keys.Public = cert.PrivateKey, cert.PublicKey
	keys.Seed, keys.Verify = sig.Seed, sig.Verify
	keys.Short, keys.Spider = shortIDs(), spiderX()
	return keys, nil
}

func (k realityKeys) apply(settings, r object) {
	if k.Dec != "" {
		settings["decryption"], settings["encryption"] = k.Dec, k.Enc
	}
	r["shortIds"], r["privateKey"], r["mldsa65Seed"] = k.Short, k.Private, k.Seed
	client, _ := r["settings"].(object)
	if client == nil {
		client = object{}
		r["settings"] = client
	}
	client["publicKey"], client["mldsa65Verify"], client["spiderX"] = k.Public, k.Verify, k.Spider
}

func newReality(ctx context.Context, api API, in Input) (object, error) {
	f, names, err := realityInput(in)
	if err != nil {
		return nil, err
	}
	keys, err := generateKeys(ctx, api, "mlkem768_random")
	if err != nil {
		return nil, err
	}
	body := object{
		"remark": f.Remark, "protocol": "vless", "listen": "", "port": f.Port,
		"enable": true, "tag": "sas-" + strings.ToLower(rand.Text()),
		"sniffing": object{"enabled": true, "destOverride": []string{"http", "tls", "quic"}, "routeOnly": true},
	}
	body["shareAddrStrategy"], body["shareAddr"] = "custom", f.ShareAddr
	body["subSortIndex"], body["excludeFromSub"], body["disableFlow"] = 1, false, false
	body["total"], body["expiryTime"], body["trafficReset"] = 0, 0, "never"
	body["settings"] = object{
		"clients":  []any{},
		"testseed": []int{900, 500, 900, 256},
	}
	r := object{
		"show": false, "xver": 0, "target": f.Target, "serverNames": names,
		"maxTimediff": 0, "minClientVer": "", "maxClientVer": "",
		"settings": object{"serverName": "", "fingerprint": "chrome"},
	}
	body["streamSettings"] = object{
		"network": "tcp", "security": "reality",
		"tcpSettings":     object{"acceptProxyProtocol": false, "header": object{"type": "none"}},
		"realitySettings": r,
	}
	for _, key := range []string{"limitFallbackDownload", "limitFallbackUpload"} {
		r[key] = object{"afterBytes": 0, "burstBytesPerSec": 0, "bytesPerSec": 0}
	}
	keys.apply(body["settings"].(object), r)
	// A new inbound has no separate realityWatch entry, so auto is off.
	return body, nil
}

func field(m object, key string) string { v, _ := m[key].(string); return v }

func realityBody(ctx context.Context, api API, id int) (object, object, error) {
	current, err := load(ctx, api, id)
	if err != nil {
		return nil, nil, err
	}
	body, err := project(current)
	if err != nil {
		return nil, nil, err
	}
	stream, _ := body["streamSettings"].(object)
	r, _ := stream["realitySettings"].(object)
	settings, _ := body["settings"].(object)
	if body["protocol"] != "vless" || (stream["network"] != "tcp" && stream["network"] != "raw") || stream["security"] != "reality" || r == nil || settings == nil {
		return nil, nil, errors.New("此入站不适用 VLESS + RAW + REALITY 简化表单，请在原面板编辑")
	}
	body["enable"], body["nodeId"] = current["enable"], current["nodeId"]
	return body, r, nil
}

func realityDestination(r object) (string, string) {
	var names []string
	list, _ := r["serverNames"].([]any)
	for _, v := range list {
		if s, ok := v.(string); ok {
			names = append(names, s)
		}
	}
	target := field(r, "target")
	if target == "" {
		target = field(r, "dest")
	}
	return target, strings.Join(names, ", ")
}

func GetReality(ctx context.Context, api API, id int) (Input, error) {
	body, r, err := realityBody(ctx, api, id)
	if err != nil {
		return Input{}, err
	}
	port, _ := strconv.Atoi(fmt.Sprint(body["port"]))
	target, sni := realityDestination(r)
	return Input{Remark: field(body, "remark"), ShareAddr: field(body, "shareAddr"), Port: port, Target: target, SNI: sni}, nil
}

var ErrWatchPending = errors.New("入站已保存，自动替换设置尚未应用")

type watchConfig struct {
	Auto   bool     `json:"auto"`
	Spares []string `json:"spares"`
}

// Finish only the watch setting after a partial save. Read the current spare
// list again rather than replaying an old inbound or overwriting new spares.
func DisableWatch(ctx context.Context, api API, id int) error {
	var watch watchConfig
	if err := api.Do(ctx, "GET", fmt.Sprintf("/realityWatch/status/%d", id), nil, &watch); err != nil {
		return err
	}
	if !watch.Auto {
		return nil
	}
	watch.Auto = false
	return api.Do(ctx, "POST", fmt.Sprintf("/realityWatch/save/%d", id), watch, nil)
}

func UpdateReality(ctx context.Context, api API, id int, in Input) error {
	f, names, err := realityInput(in)
	if err != nil {
		return err
	}
	var watch watchConfig
	if err := api.Do(ctx, "GET", fmt.Sprintf("/realityWatch/status/%d", id), nil, &watch); err != nil {
		return fmt.Errorf("读取 REALITY 自动替换设置失败。%w", err)
	}
	body, r, err := realityBody(ctx, api, id)
	if err != nil {
		return err
	}
	// Re-read the authoritative payload immediately before writing. Never
	// regenerate an existing key, nor replace a client list from the browser.
	body["remark"], body["port"], body["shareAddrStrategy"], body["shareAddr"] = f.Remark, f.Port, "custom", f.ShareAddr
	applyRealityForm(body["settings"].(object), r, f, names)
	if err := validate(body); err != nil {
		return err
	}
	if err := api.Do(ctx, "POST", fmt.Sprintf("/inbounds/update/%d", id), body, nil); err != nil {
		// A dropped response can follow a committed update. Only continue
		// with the dependent work after confirming the complete edit.
		if current, readErr := GetReality(ctx, api, id); readErr != nil || current != f {
			return err
		}
	}
	if watch.Auto {
		watch.Auto = false
		if err := api.Do(ctx, "POST", fmt.Sprintf("/realityWatch/save/%d", id), watch, nil); err != nil {
			return fmt.Errorf("%w。%w", ErrWatchPending, err)
		}
	}
	return nil
}

// Preview and save apply the same changes to freshly loaded configuration.
func applyRealityForm(settings, r object, f Input, names []string) {
	settings["testseed"] = []int{900, 500, 900, 256}
	r["target"], r["serverNames"] = f.Target, names
	client, _ := r["settings"].(object)
	if client == nil {
		client = object{}
		r["settings"] = client
	}
	client["fingerprint"] = "chrome"
	if field(client, "serverName") != "" {
		client["serverName"] = names[0]
	}
}

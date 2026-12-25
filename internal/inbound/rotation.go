package inbound

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"subandshare/internal/vless"
)

// Match the automatic remark format used by the form and the server.
var generatedRemark = regexp.MustCompile("^节点-[A-Z2-9]{7}$")

func digestOf(v any) string {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func rotationMode(settings, r object) string {
	if r == nil || settings == nil {
		return ""
	}
	if _, ok := r["settings"].(object); !ok && r["settings"] != nil {
		return ""
	}
	for _, key := range []string{"decryption", "encryption"} {
		if value, exists := settings[key]; exists {
			if _, ok := value.(string); !ok {
				return ""
			}
		}
	}
	return vless.AuthID(field(settings, "decryption"), field(settings, "encryption"))
}

// Only an opaque revision leaves the server. Include the full transport
// (including legacy REALITY dest) but exclude counters and client identities:
// these can legitimately change before a later read-only verification.
func rotationRevision(s Summary, settings, stream object) string {
	return digestOf([]any{
		s.ID, s.NodeID, s.Protocol, s.Tag, s.Port, s.Listen, s.Enable, s.Remark,
		s.ShareAddr, s.ShareAddrStrategy, s.ExcludeFromSub, s.Vision,
		settings["decryption"], settings["encryption"], settings["testseed"], settings["flow"], stream,
	})
}

func memberDigest(settings object) string {
	clients, _ := settings["clients"].([]any)
	ids := make([]string, 0, len(clients))
	for _, v := range clients {
		client, _ := v.(object)
		ids = append(ids, digestOf([]string{field(client, "email"), field(client, "id"), field(client, "subId")}))
	}
	slices.Sort(ids)
	return digestOf(ids)
}

func (s Summary) SameClients(r Summary) bool {
	return r.members == s.members && s.Clients == r.Clients
}

func (s Summary) CanRotate() bool { return s.NodeID == 0 && s.Rotation != "" }

func oldShortIDs(r object) []string {
	var ids []string
	items, _ := r["shortIds"].([]any)
	for _, x := range items {
		if id, ok := x.(string); ok {
			ids = append(ids, strings.ToLower(id))
		}
	}
	return ids
}

func (k *realityKeys) fresh(settings, r object) bool {
	client, _ := r["settings"].(object)
	if k.Private == field(r, "privateKey") || k.Public == field(client, "publicKey") ||
		k.Seed == field(r, "mldsa65Seed") || k.Verify == field(client, "mldsa65Verify") ||
		(k.Dec != "" && (k.Dec == field(settings, "decryption") || k.Enc == field(settings, "encryption"))) {
		return false
	}
	for k.Spider == field(client, "spiderX") {
		k.Spider = spiderX()
	}
	// In particular, a fresh one-byte ID can otherwise match the old one.
	old := oldShortIDs(r)
	for i := 0; i < 12; i++ {
		if !slices.ContainsFunc(k.Short, func(s string) bool { return slices.Contains(old, s) }) {
			return true
		}
		k.Short = shortIDs()
	}
	return false
}

// RotateReality returns the expected revision once a write was attempted.
// A transport error after that point has an unknown outcome. The caller must
// reconcile against panel state before deciding whether another write is safe.
func RotateReality(ctx context.Context, api API, s Summary) (string, error) {
	return RotateRealityPrepared(ctx, api, s, nil)
}

// RotateRealityPrepared records the exact expected revision immediately
// before POST. A failed preparation leaves the panel untouched.
func RotateRealityPrepared(ctx context.Context, api API, s Summary, beforeWrite func(expected string) error) (string, error) {
	if !s.CanRotate() || s.RotationMode == "" {
		return "", errors.New("入站不支持此轮换方式")
	}
	keys, err := generateKeys(ctx, api, s.RotationMode)
	if err != nil {
		return "", err
	}
	body, r, err := realityBody(ctx, api, s.ID)
	if err != nil {
		return "", err
	}
	settings := body["settings"].(object)
	stream := body["streamSettings"].(object)
	if s.Tag != field(body, "tag") || fmt.Sprint(body["port"]) != strconv.Itoa(s.Port) ||
		s.Listen != field(body, "listen") || body["enable"] != s.Enable || s.Remark != field(body, "remark") ||
		s.ShareAddr != field(body, "shareAddr") || s.ShareAddrStrategy != field(body, "shareAddrStrategy") ||
		s.ExcludeFromSub != (body["excludeFromSub"] == true) || s.Vision != (body["disableFlow"] != true) ||
		s.RotationMode != rotationMode(settings, r) || s.members != memberDigest(settings) ||
		s.Rotation != rotationRevision(s, settings, stream) {
		return "", errors.New("入站或客户端已变更，请刷新后核对")
	}
	if !keys.fresh(settings, r) {
		return "", errors.New("面板返回的密钥与旧值重复，已取消写入")
	}
	keys.apply(settings, r)
	if s.AutoRemark {
		for field(body, "remark") == s.Remark {
			body["remark"] = "节点-" + rand.Text()[:7]
		}
	}
	if err := validate(body); err != nil {
		return "", err
	}
	s.Remark = field(body, "remark")
	want := rotationRevision(s, settings, stream)
	if want == s.Rotation || rotationMode(settings, r) != s.RotationMode {
		return "", errors.New("无法核对轮换后的入站参数")
	}
	if beforeWrite != nil {
		if err := beforeWrite(want); err != nil {
			return "", err
		}
	}
	return want, api.Do(ctx, "POST", fmt.Sprintf("/inbounds/update/%d", s.ID), body, nil)
}

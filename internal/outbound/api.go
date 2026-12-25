// Package outbound edits only the selected panel's Xray template. Generated
// subscription entries live outside the template and must never be merged in.
package outbound

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

type API interface {
	Do(context.Context, string, string, any, any) error
}

// ErrApplyUnconfirmed means that the panel persisted the requested template
// and routing references, but did not confirm the corresponding Xray reload.
var ErrApplyUnconfirmed = errors.New("模板已写入，但面板未确认应用成功")

type object = map[string]any

type request struct {
	MachineID, Version, Tag, Direction, Mode string
	Subscribed, All                          bool
	Value                                    object
	Values                                   []object
	Protected                                []string `json:"-"`
}

func Decode(raw []byte) (request, error) {
	var req request
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	d.DisallowUnknownFields()
	err := d.Decode(&req)
	return req, err
}

type snapshot struct {
	Template      object   `json:"xraySetting"`
	TestURL       string   `json:"outboundTestUrl"`
	Subscriptions []object `json:"subscriptionOutbounds"`
	Inbounds      []string `json:"inboundTags"`
	Reverse       []string `json:"clientReverseTags"`
}

func (s *snapshot) list() []any { return array(s.Template["outbounds"]) }
func (s *snapshot) version(machineID string) string {
	raw, _ := json.Marshal([]any{machineID, s})
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

func read(ctx context.Context, p API) (*snapshot, error) {
	var payload string
	if err := p.Do(ctx, "POST", "/xray/", object{}, &payload); err != nil {
		return nil, err
	}
	var s snapshot
	d := json.NewDecoder(strings.NewReader(payload))
	d.UseNumber()
	if !json.Valid([]byte(payload)) || d.Decode(&s) != nil || s.Template == nil {
		return nil, errors.New("无法读取 3x-ui 的 Xray 模板")
	}
	if v := s.Template["outbounds"]; v != nil && array(v) == nil {
		return nil, errors.New("模板的 outbounds 不是数组")
	}
	for _, entry := range s.list() {
		if obj(entry) == nil {
			return nil, errors.New("出站配置格式有误，请在 3x-ui 核对")
		}
	}
	slices.Sort(s.Inbounds)
	slices.Sort(s.Reverse)
	return &s, nil
}

func (r request) Run(ctx context.Context, p API, action string) (any, error) {
	s, err := read(ctx, p)
	if err != nil {
		return nil, err
	}
	version := s.version(r.MachineID)
	if action == "outboundList" {
		return s.summary(ctx, p, version), nil
	}
	if r.Version != version {
		return nil, errors.New("服务器上的配置已更改，请刷新出站列表后重试")
	}
	switch action {
	case "outboundExport":
		return s.manual(), nil
	case "outboundGet":
		_, v, err := s.lookup(r.Tag, r.Subscribed)
		return v, err
	case "outboundReset":
		tag := r.Tag
		if r.All {
			if tag != "" {
				return nil, errors.New("请选择一条出站或单独重置全部流量")
			}
			tag = "-alltags-"
		} else if _, _, err := s.lookup(tag, r.Subscribed); err != nil {
			return nil, err
		}
		return true, p.Do(ctx, "POST", "/xray/resetOutboundsTraffic", url.Values{"tag": {tag}}, nil)
	case "outboundTest":
		return s.test(ctx, p, r)
	case "outboundSave", "outboundImport", "outboundMove", "outboundDelete":
		if r.Subscribed {
			return nil, errors.New("订阅出站由订阅源管理")
		}
		if err := s.change(action, r); err != nil {
			return nil, err
		}
		return true, s.commit(ctx, p)
	default:
		return nil, errors.New("未知出站操作")
	}
}

func (s *snapshot) commit(ctx context.Context, p API) error {
	return s.commitConfig(ctx, p, "出站")
}

func (s *snapshot) commitConfig(ctx context.Context, p API, section string) error {
	raw, err := json.Marshal(s.Template)
	if err != nil {
		return fmt.Errorf("%s格式有误", section)
	}
	// The update API consumes form fields and applies the template itself.
	// It can report a restart error after the database transaction committed.
	err = p.Do(ctx, "POST", "/xray/update", url.Values{"xraySetting": {string(raw)}, "outboundTestUrl": {s.TestURL}}, nil)
	fresh, check := read(ctx, p)
	if check != nil && ctx.Err() == nil {
		fresh, check = read(ctx, p)
	}
	if check != nil {
		return errors.New("写入后无法核对 3x-ui，请刷新并检查 Xray 运行状态")
	}
	// An outbound rename or link operation can change rules at the same
	// time. Verify both sections even when only one was requested.
	actual, _ := json.Marshal([]any{fresh.list(), fresh.Template["routing"]})
	want, _ := json.Marshal([]any{s.list(), s.Template["routing"]})
	if !bytes.Equal(actual, want) {
		if err != nil {
			return fmt.Errorf("%s未按预期保存，请刷新核对。%w", section, err)
		}
		return fmt.Errorf("面板回读的%s与提交内容不一致，请刷新核对", section)
	}
	if err != nil {
		return ErrApplyUnconfirmed
	}
	return nil
}

func obj(v any) object    { m, _ := v.(object); return m }
func array(v any) []any   { a, _ := v.([]any); return a }
func str(v any) string    { s, _ := v.(string); return s }
func tag(o object) string { return str(o["tag"]) }
func hiddenTag(name string) bool {
	return name == "api" || strings.HasPrefix(name, "_bl_") || strings.EqualFold(strings.TrimSpace(name), "blocked")
}
func hidden(o object) bool { return hiddenTag(tag(o)) }

func (s *snapshot) visible() []object {
	entries := []object{}
	for _, v := range s.list() {
		if !hidden(obj(v)) {
			entries = append(entries, obj(v))
		}
	}
	return entries
}

func (s *snapshot) lookup(name string, sub bool) (int, object, error) {
	var found object
	pos := -1
	if name != "" && name != "-alltags-" && !hiddenTag(name) && !IsLink(name) {
		if sub {
			for i, o := range s.Subscriptions {
				if tag(o) == name {
					if pos >= 0 {
						return -1, nil, errors.New("订阅出站标签重复，请核对订阅源")
					}
					pos, found = i, o
				}
			}
		} else {
			for i, v := range s.list() {
				if tag(obj(v)) == name {
					if pos >= 0 {
						return -1, nil, errors.New("出站标签重复，请在 3x-ui 核对")
					}
					pos, found = i, obj(v)
				}
			}
		}
	}
	if pos < 0 {
		return -1, nil, errors.New("找不到对应的出站，请刷新列表")
	}
	return pos, found, nil
}

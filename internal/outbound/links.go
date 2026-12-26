package outbound

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
)

const linkPrefix = "sas-link-"

func IsLink(name string) bool { return strings.HasPrefix(name, linkPrefix) }

func (s *snapshot) manual() []object {
	return slices.DeleteFunc(s.visible(), func(o object) bool { return IsLink(tag(o)) })
}

// Subscription outbounds are injected at runtime. They can be selected by
// tag but must never be copied into the editable template.
func (s *snapshot) linkTargets() ([]string, error) {
	targets := []string{}
	seen := map[string]bool{}
	for _, o := range append(s.manual(), s.Subscriptions...) {
		name := tag(o)
		if name == "" || name == "api" || name == "-alltags-" || hidden(o) || IsLink(name) || str(o["protocol"]) == "" {
			continue
		}
		if seen[name] {
			return nil, fmt.Errorf("出站标签「%s」重复，请在 3x-ui 核对", name)
		}
		seen[name] = true
		targets = append(targets, name)
	}
	return targets, nil
}

func LinkInventory(ctx context.Context, p API) (targets []string, version string, err error) {
	targets, version, _, err = ReadLinkSnapshot(ctx, p)
	return
}

// LinkSnapshot is private to one inventory read. Never expose the template
// to the browser or use it to commit a later write.
type LinkSnapshot struct{ data *snapshot }

func ReadLinkSnapshot(ctx context.Context, p API) ([]string, string, *LinkSnapshot, error) {
	s, err := read(ctx, p)
	if err != nil {
		return nil, "", nil, err
	}
	targets, err := s.linkTargets()
	return targets, s.version(""), &LinkSnapshot{s}, err
}

// A rule always matches both the local inbound and the native client email.
// An entry routed to another server additionally owns a private VLESS outbound.
type LinkRule struct {
	Tag, Inbound, Target string
	Users                []string
	Outbound             map[string]any
}

// Matches runs the same validation and comparison as SyncLinks, on a copy.
// setLinks replaces the outbounds and routing.rules arrays.
func (v *LinkSnapshot) Matches(rules []LinkRule) bool {
	if v == nil || v.data == nil {
		return false
	}
	s := *v.data
	s.Template = maps.Clone(s.Template)
	if routing := obj(s.Template["routing"]); routing != nil {
		s.Template["routing"] = maps.Clone(routing)
	}
	changed, err := s.changeLinks(rules)
	return err == nil && !changed
}

// SyncLinks replaces the entire managed subset of one server in one update.
// An empty plan removes the managed rules and outbounds only.
func SyncLinks(ctx context.Context, p API, rules []LinkRule) error {
	return syncLinks(ctx, p, rules, false)
}

// Applying an inbound edit must also reconcile the running core when the
// inbound tag and the routing template happen to be unchanged.
func ApplyLinks(ctx context.Context, p API, rules []LinkRule) error {
	return syncLinks(ctx, p, rules, true)
}

func syncLinks(ctx context.Context, p API, rules []LinkRule, force bool) error {
	s, err := read(ctx, p)
	if err != nil {
		return err
	}
	changed, err := s.changeLinks(rules)
	if err != nil || !force && !changed {
		return err
	}
	return s.commitConfig(ctx, p, "链路规则")
}

func (s *snapshot) changeLinks(rules []LinkRule) (bool, error) {
	before, err := json.Marshal(s.Template)
	if err != nil {
		return false, err
	}
	if err := s.setLinks(rules); err != nil {
		return false, err
	}
	after, err := json.Marshal(s.Template)
	return !bytes.Equal(before, after), err
}

func (s *snapshot) setLinks(plan []LinkRule) error {
	routing := obj(s.Template["routing"])
	if s.Template["routing"] != nil && routing == nil || routing["rules"] != nil && array(routing["rules"]) == nil {
		return errors.New("路由模板格式有误，请在 3x-ui 核对")
	}
	var ordinary []any
	api := []any{}
	for _, v := range array(routing["rules"]) {
		r := obj(v)
		switch {
		case r == nil:
			return errors.New("路由规则格式有误，请在 3x-ui 核对")
		case IsLink(str(r["ruleTag"])):
			if len(array(r["inboundTag"])) != 1 || len(array(r["user"])) == 0 || str(r["outboundTag"]) == "" {
				return errors.New("链路保留标签与远端规则冲突")
			}
		case r["outboundTag"] == "api":
			api = append(api, r)
		default:
			ordinary = append(ordinary, r)
		}
	}
	if routing == nil {
		routing = object{}
	}
	if routing["rules"] != nil || len(plan) > 0 {
		// Only inspect foreign references when validating a private outbound.
		routing["rules"] = append(slices.Clone(api), ordinary...)
		s.Template["routing"] = routing
	}
	list := []any{}
	private := map[string]bool{}
	for _, v := range s.list() {
		o := obj(v)
		if !IsLink(tag(o)) {
			list = append(list, o)
			continue
		}
		if str(o["protocol"]) != "vless" || private[tag(o)] {
			return errors.New("链路保留标签与远端出站冲突")
		}
		private[tag(o)] = true
	}
	targets, err := s.linkTargets()
	if err != nil && len(plan) > 0 {
		return err
	}
	names := map[string]bool{}
	matches := map[[2]string]bool{}
	managed := make([]any, 0, len(plan))
	for _, r := range plan {
		if !IsLink(r.Tag) || len(r.Tag) == len(linkPrefix) || names[r.Tag] || strings.IndexFunc(r.Tag, unicode.IsSpace) >= 0 ||
			strings.IndexFunc(r.Tag, unicode.IsControl) >= 0 {
			return errors.New("链路标签无效或重复")
		}
		names[r.Tag] = true
		if strings.TrimSpace(r.Inbound) == "" || r.Inbound == "api" || len(r.Users) == 0 ||
			len(s.Inbounds) > 0 && !slices.Contains(s.Inbounds, r.Inbound) {
			return errors.New("链路缺少有效的本机入站或用户")
		}
		for _, name := range r.Users {
			key := [2]string{r.Inbound, name}
			if strings.TrimSpace(name) == "" || matches[key] {
				return errors.New("链路用户为空或在同一入站中重复")
			}
			matches[key] = true
		}
		if r.Outbound != nil {
			if len(list) == 0 || tag(r.Outbound) != r.Tag || str(r.Outbound["protocol"]) != "vless" || r.Target != "" && r.Target != r.Tag {
				return errors.New("请保留默认出站并核对链路中转配置")
			}
			r.Target = r.Tag
			private[r.Tag] = true
			list = append(list, r.Outbound)
		} else if !slices.Contains(targets, r.Target) {
			return fmt.Errorf("目标出站「%s」不可用，请重新选择", r.Target)
		}
		managed = append(managed, object{
			"type": "field", "ruleTag": r.Tag, "inboundTag": []string{r.Inbound},
			"user": r.Users, "outboundTag": r.Target,
		})
	}
	if len(private) > 0 {
		s.Template["outbounds"] = list
		for t := range private {
			if refs, _ := s.references(t, ""); len(refs) > 0 {
				return fmt.Errorf("链路专用出站与现有%s冲突，请核对远端配置", strings.Join(refs, "、"))
			}
		}
	}
	if routing["rules"] != nil || len(plan) > 0 {
		routing["rules"] = append(append(slices.Clone(api), managed...), ordinary...)
	}
	return s.validateTags()
}

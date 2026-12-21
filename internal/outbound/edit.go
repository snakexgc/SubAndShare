package outbound

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
)

func (s *snapshot) change(action string, r request) error {
	if IsLink(r.Tag) || hiddenTag(r.Tag) {
		return errors.New("系统或链路专用出站不能手动修改")
	}
	if slices.Contains(r.Protected, r.Tag) && (action == "outboundDelete" || action == "outboundSave" && r.Tag != tag(r.Value)) {
		return errors.New("请先在链路规则中移除此出站的连线，再删除或更改标签")
	}
	list := s.list()
	add := func(o object) {
		at := slices.IndexFunc(list, func(v any) bool { return IsLink(tag(obj(v))) })
		if at < 0 {
			at = len(list)
		}
		list = slices.Insert(list, at, any(o))
	}
	switch action {
	case "outboundImport":
		if len(r.Values) == 0 {
			return errors.New("请选择需要导入的出站")
		}
		for _, o := range r.Values {
			if err := validate(o); err != nil {
				return err
			}
			add(o)
		}
	case "outboundSave":
		if err := validate(r.Value); err != nil {
			return err
		}
		if r.Tag == "" {
			add(r.Value)
			break
		}
		i, _, err := s.lookup(r.Tag, false)
		if err != nil {
			return err
		}
		list[i] = r.Value
		if next := tag(r.Value); r.Tag != next {
			if _, err := s.references(r.Tag, next); err != nil {
				return err
			}
		}
	case "outboundDelete":
		i, _, err := s.lookup(r.Tag, false)
		if err != nil {
			return err
		}
		if len(s.manual()) <= 1 {
			return errors.New("请至少保留一条手动出站")
		}
		if refs, _ := s.references(r.Tag, ""); len(refs) > 0 {
			return fmt.Errorf("该出站仍被%s引用，请先解除引用", strings.Join(refs, "、"))
		}
		list = slices.Delete(list, i, i+1)
	case "outboundMove":
		i, _, err := s.lookup(r.Tag, false)
		if err != nil {
			return err
		}
		// Keep internal balancer loopbacks in their slots.
		var slots []int
		for j, v := range list {
			if !hidden(obj(v)) && !IsLink(tag(obj(v))) {
				slots = append(slots, j)
			}
		}
		from := slices.Index(slots, i)
		to := from
		switch r.Direction {
		case "up":
			to--
		case "down":
			to++
		case "first":
			to = 0
		default:
			return errors.New("排序方向无效")
		}
		if to < 0 || to >= len(slots) || to == from {
			return errors.New("已到达目标位置")
		}
		step := 1
		if to < from {
			step = -1
		}
		for j := from; j != to; j += step {
			a, b := slots[j], slots[j+step]
			list[a], list[b] = list[b], list[a]
		}
	}
	s.Template["outbounds"] = list
	return s.validateTags()
}

func validate(o object) error {
	name := tag(o)
	if name == "" || strings.TrimSpace(name) != name || hidden(o) || IsLink(name) || name == "-alltags-" || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return errors.New("请填写有效的出站标签，不能使用保留标签或首尾空格")
	}
	if strings.TrimSpace(str(o["protocol"])) == "" {
		return errors.New("请填写出站协议")
	}
	for _, k := range []string{"settings", "streamSettings", "mux"} {
		if v, ok := o[k]; ok && obj(v) == nil {
			return fmt.Errorf("%s 应为 JSON 对象", k)
		}
	}
	return nil
}

func (s *snapshot) validateTags() error {
	used := map[string]bool{}
	for _, name := range s.Reverse {
		used[name] = true
	}
	for _, v := range s.Subscriptions {
		used[tag(v)] = true
	}
	for _, v := range array(obj(s.Template["routing"])["balancers"]) {
		used[tag(obj(v))] = true
	}
	deps := map[string][]string{}
	for _, v := range s.list() {
		o := obj(v)
		name := tag(o)
		if name == "" {
			continue
		}
		if used[name] {
			return fmt.Errorf("标签「%s」已被使用，请使用不同的标签", name)
		}
		used[name] = true
		if ref := str(obj(obj(o["streamSettings"])["sockopt"])["dialerProxy"]); ref != "" {
			if IsLink(ref) {
				return errors.New("不能将中转专用出站用作链式代理")
			}
			deps[name] = append(deps[name], ref)
		}
	}
	done, visiting := map[string]bool{}, map[string]bool{}
	var visit func(string) error
	visit = func(name string) error {
		if done[name] {
			return nil
		}
		if visiting[name] {
			return fmt.Errorf("出站「%s」存在循环引用", name)
		}
		visiting[name] = true
		for _, next := range deps[name] {
			if !used[next] {
				return fmt.Errorf("出站「%s」找不到上游「%s」", name, next)
			}
			if err := visit(next); err != nil {
				return err
			}
		}
		done[name] = true
		return nil
	}
	for name := range deps {
		if err := visit(name); err != nil {
			return err
		}
	}
	return nil
}

// An empty replacement inspects references without changing the template.
// Rewrite exact references only. Prefix selectors may serve several targets.
func (s *snapshot) references(name, replacement string) ([]string, error) {
	if name == "" {
		return nil, nil
	}
	var refs []string
	var conflict error
	note := func(kind string) {
		if !slices.Contains(refs, kind) {
			refs = append(refs, kind)
		}
	}
	ref := func(o object, key, kind string) {
		if str(o[key]) != name {
			return
		}
		note(kind)
		if replacement != "" {
			if IsLink(str(o["ruleTag"])) {
				conflict = errors.New("请先在链路规则中移除此出站的连线")
				return
			}
			o[key] = replacement
		}
	}
	selector := func(v any, kind string) {
		entries := array(v)
		for i, e := range entries {
			prefix := str(e)
			if prefix == "" || !strings.HasPrefix(name, prefix) {
				continue
			}
			note(kind)
			if replacement == "" {
				continue
			}
			shared := prefix != name
			if !shared {
				for _, other := range append(s.visible(), s.Subscriptions...) {
					if t := tag(other); t != replacement && strings.HasPrefix(t, prefix) {
						shared = true
						break
					}
				}
			}
			if !shared {
				entries[i] = replacement
			} else if !strings.HasPrefix(replacement, prefix) {
				conflict = fmt.Errorf("%s使用前缀「%s」匹配该标签，请保留前缀", kind, prefix)
			}
		}
	}
	routing := obj(s.Template["routing"])
	for _, r := range array(routing["rules"]) {
		ref(obj(r), "outboundTag", "路由规则")
	}
	for _, b := range array(routing["balancers"]) {
		ref(obj(b), "fallbackTag", "负载均衡")
		selector(obj(b)["selector"], "负载均衡")
	}
	for _, key := range []string{"observatory", "burstObservatory"} {
		selector(obj(s.Template[key])["subjectSelector"], "观测器")
	}
	for _, v := range s.list() {
		o := obj(v)
		ref(obj(obj(o["streamSettings"])["sockopt"]), "dialerProxy", "链式代理")
	}
	for _, o := range s.Subscriptions {
		if str(obj(obj(o["streamSettings"])["sockopt"])["dialerProxy"]) == name {
			note("订阅出站")
			if replacement != "" {
				conflict = errors.New("该标签被订阅出站引用，请先调整订阅源")
			}
		}
	}
	for _, server := range array(obj(s.Template["dns"])["servers"]) {
		ref(obj(server), "outboundTag", "DNS 服务器")
	}
	return refs, conflict
}

package outbound

import (
	"context"
	"fmt"
	"reflect"
)

// ApplyCurrent asks a running 3x-ui core to reconcile its configuration. The
// template is read afresh so a slow subscription fetch or a previous failed
// apply cannot replay an older copy. Subscription entries stay panel-managed.
func ApplyCurrent(ctx context.Context, p API) error {
	current, err := read(ctx, p)
	if err != nil {
		return err
	}
	return current.commitConfig(ctx, p, "出站")
}

// SourceView keeps generated credentials inside the outbound package.
type SourceView struct {
	Tags []string
	cfg  *snapshot
}

func ReadSources(ctx context.Context, p API) (SourceView, error) {
	cfg, err := read(ctx, p)
	if err != nil {
		return SourceView{}, err
	}
	v := SourceView{cfg: cfg}
	for _, entry := range cfg.Subscriptions {
		v.Tags = append(v.Tags, tag(entry))
	}
	return v, nil
}

func (v SourceView) CheckRemoval(tags []string, protected map[string]bool) error {
	for _, name := range tags {
		if protected[name] {
			return fmt.Errorf("订阅出站「%s」仍被链路规则使用", name)
		}
		if refs, _ := v.cfg.references(name, ""); len(refs) != 0 {
			return fmt.Errorf("订阅出站「%s」仍被%s引用", name, refs[0])
		}
	}
	return nil
}

// Refreshes can change credentials without changing any tag. Conversely, a
// source moved across the manual outbounds may retain its position among the
// other subscriptions, so its prepend flag needs a separate comparison.
func (v SourceView) ApplyChanges(ctx context.Context, p API, prependChanged bool, protected map[string]bool) error {
	next, err := ReadSources(ctx, p)
	if err != nil && ctx.Err() == nil {
		next, err = ReadSources(ctx, p)
	}
	if err != nil {
		return err
	}
	if len(v.Tags) == 0 && len(next.Tags) == 0 {
		return nil
	}
	if !prependChanged && reflect.DeepEqual(v.cfg.Subscriptions, next.cfg.Subscriptions) {
		return nil
	}
	// An external provider can also drop a referenced target on refresh.
	present := make(map[string]bool, len(next.Tags))
	for _, name := range next.Tags {
		present[name] = true
	}
	for _, name := range v.Tags {
		if !present[name] {
			if err := next.CheckRemoval([]string{name}, protected); err != nil {
				return fmt.Errorf("刷新后缺少已引用的出口。%w", err)
			}
		}
	}
	return next.cfg.commitConfig(ctx, p, "订阅出站")
}

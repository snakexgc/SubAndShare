package inbound

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// ResetTarget identifies a local inbound independently of volatile traffic
// and the clients this operation is about to revoke. Never send these hashes
// or the original settings to the browser.
type ResetTarget struct {
	ID      int
	Enabled bool
	Version string
	Watch   string
}

func InspectReset(ctx context.Context, api API, id int, managed map[string]string) (ResetTarget, error) {
	raw, err := load(ctx, api, id)
	if err != nil {
		return ResetTarget{}, err
	}
	// Unlike an edit, a reset can fingerprint malformed settings as-is.
	body := make(object)
	for _, k := range editable {
		if v, ok := raw[k]; ok {
			body[k] = v
		}
	}
	if settings, ok := body["settings"].(object); ok {
		if clients, ok := settings["clients"].([]any); ok {
			other := []string{}
			for _, value := range clients {
				client, _ := value.(object)
				if sub := managed[field(client, "email")]; sub != "" && sub == field(client, "subId") {
					continue
				}
				other = append(other, digestOf(value))
			}
			slices.Sort(other)
			delete(settings, "clients")
			if len(other) > 0 {
				settings["clients"] = other
			}
		}
	}
	enabled, ok := raw["enable"].(bool)
	if !ok {
		return ResetTarget{}, errors.New("面板未返回入站启用状态")
	}
	target := ResetTarget{ID: id, Enabled: enabled, Version: digestOf(body)}
	if stream, ok := body["streamSettings"].(object); ok && stream["security"] == "reality" {
		// 3x-ui supports REALITY on transports other than VLESS/TCP too.
		watch, err := readWatch(ctx, api, id)
		if err != nil {
			return ResetTarget{}, err
		}
		if watch.Auto || len(watch.Spares) != 0 {
			target.Watch = digestOf(watch)
		}
	}
	return target, nil
}

func readWatch(ctx context.Context, api API, id int) (watchConfig, error) {
	var watch watchConfig
	err := api.Do(ctx, "GET", fmt.Sprintf("/realityWatch/status/%d", id), nil, &watch)
	return watch, err
}

// Deleting the last inbound can make its numeric ID reusable. Clear any
// separate REALITY watch entry while the original local listener still exists.
func (target ResetTarget) ClearWatch(ctx context.Context, api API) error {
	if target.Watch == "" {
		return nil
	}
	writeErr := api.Do(ctx, "POST", fmt.Sprintf("/realityWatch/save/%d", target.ID), watchConfig{Spares: []string{}}, nil)
	watch, err := readWatch(ctx, api, target.ID)
	if err != nil {
		return err
	}
	if !watch.Auto && len(watch.Spares) == 0 {
		return nil
	}
	if writeErr != nil {
		return writeErr
	}
	return errors.New("面板未确认清空 REALITY 备用目标")
}

// Package inbound manages a 3x-ui panel's local inbounds.
package inbound

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

type API interface {
	Do(context.Context, string, string, any, any) error
}

// ID is unique within a panel. Only NodeID 0 belongs to that panel.
type Summary struct {
	ID                int    `json:"id"`
	NodeID            int    `json:"nodeId"`
	Remark            string `json:"remark"`
	Port              int    `json:"port"`
	Protocol          string `json:"protocol"`
	Tag               string `json:"tag"`
	Listen            string `json:"listen"`
	ShareAddr         string `json:"shareAddr"`
	ShareAddrStrategy string `json:"shareAddrStrategy"`
	ExcludeFromSub    bool   `json:"excludeFromSub,omitempty"`
	// Public parameters used only to identify the panel's share URIs.
	RealityPublicKey string `json:"-"`
	Encryption       string `json:"-"`
	Enable           bool   `json:"enable"`
	Up               int64  `json:"up"`
	Down             int64  `json:"down"`
	Total            int64  `json:"total"`
	Clients          int    `json:"clients"`
	Network          string `json:"network"`
	Security         string `json:"security"`
	Target           string `json:"target,omitempty"`
	SNI              string `json:"sni,omitempty"`
	Vision           bool   `json:"vision"`
	Rotation         string `json:"rotation,omitempty"`
	RotationMode     string `json:"rotationMode,omitempty"`
	RotateMLKEM      bool   `json:"rotateMLKEM,omitempty"`
	AutoRemark       bool   `json:"autoRemark,omitempty"`
	members          string
	shortIDs         []string
	ExpiryTime       int64 `json:"expiryTime"`
}

// AllowsShortID checks a saved transit parameter without disclosing any
// identifiers in the browser's inventory.
func (s Summary) AllowsShortID(id string) bool {
	return id != "" && slices.Contains(s.shortIDs, strings.ToLower(id))
}

// Some panel versions do not include the server-side list in their inventory.
func (s Summary) AcceptsShortID(id string) bool {
	return len(s.shortIDs) == 0 || slices.Contains(s.shortIDs, strings.ToLower(id))
}

type object = map[string]any

func jsonObject(value any) (object, error) {
	if value == nil {
		return nil, nil
	}
	if v, ok := value.(object); ok {
		return v, nil
	}
	return nil, errors.New("需要 JSON 对象")
}

func List(ctx context.Context, api API) ([]Summary, error) {
	// Only the projection below leaves this package. Client keys and the
	// full transport stay on the server.
	var rows []struct {
		Summary
		Settings       any               `json:"settings"`
		StreamSettings any               `json:"streamSettings"`
		DisableFlow    bool              `json:"disableFlow"`
		ClientStats    []json.RawMessage `json:"clientStats"`
	}
	if err := api.Do(ctx, http.MethodGet, "/inbounds/list", nil, &rows); err != nil {
		return nil, err
	}
	result := make([]Summary, 0, len(rows))
	for _, row := range rows {
		s := row.Summary
		// A damaged row must not hide the other inbounds or prevent deletion.
		settings, _ := jsonObject(row.Settings)
		stream, _ := jsonObject(row.StreamSettings)
		if clients, ok := settings["clients"].([]any); ok {
			s.Clients = len(clients)
		} else {
			s.Clients = len(row.ClientStats)
		}
		s.Network, _ = stream["network"].(string)
		s.Security, _ = stream["security"].(string)
		if s.Security == "reality" {
			reality, _ := stream["realitySettings"].(object)
			s.shortIDs = oldShortIDs(reality)
			client, _ := reality["settings"].(object)
			s.RealityPublicKey = field(client, "publicKey")
		}
		if s.Protocol == "vless" {
			s.Encryption = field(settings, "encryption")
		}
		s.Target, s.SNI = "", ""
		s.Rotation, s.RotationMode, s.RotateMLKEM, s.AutoRemark = "", "", false, false
		if s.Protocol == "vless" && (s.Network == "tcp" || s.Network == "raw") && s.Security == "reality" {
			r, _ := stream["realitySettings"].(object)
			s.Target, s.SNI = realityDestination(r)
			s.Vision = !row.DisableFlow
			s.RotationMode = rotationMode(settings, r)
			if s.RotationMode != "" {
				s.Rotation = rotationRevision(s, settings, stream)
			}
			s.members = memberDigest(settings)
			s.RotateMLKEM = strings.HasPrefix(s.RotationMode, "mlkem768")
			s.AutoRemark = s.Remark == "" || generatedRemark.MatchString(s.Remark)
		}
		result = append(result, s)
	}
	return result, nil
}

// Preserve writable panel fields during edits. Do not forward the panel's
// own ID or counters back to the update endpoint.
var editable = []string{
	"remark", "listen", "port", "protocol", "tag", "total", "expiryTime",
	"subSortIndex", "excludeFromSub", "trafficReset", "trafficResetDay",
	"preserveClientTraffic", "disableFlow", "shareAddrStrategy", "shareAddr",
	"settings", "streamSettings", "sniffing",
}

func project(raw object) (object, error) {
	out := make(object)
	for _, key := range editable {
		if value, ok := raw[key]; ok {
			out[key] = value
		}
	}
	for _, key := range []string{"settings", "streamSettings", "sniffing"} {
		if field, ok := out[key]; ok {
			parsed, err := jsonObject(field)
			if err != nil {
				return nil, fmt.Errorf("%s %w", key, err)
			}
			out[key] = parsed
		}
	}
	return out, nil
}

func validate(raw object) error {
	var header struct {
		Port     int    `json:"port"`
		Protocol string `json:"protocol"`
	}
	data, err := json.Marshal(object{"port": raw["port"], "protocol": raw["protocol"]})
	if err != nil || json.Unmarshal(data, &header) != nil || strings.TrimSpace(header.Protocol) == "" {
		return errors.New("请检查入站协议和端口")
	}
	if header.Port < 1 || header.Port > 65535 {
		return errors.New("入站端口应在 1 至 65535 之间")
	}
	if settings, _ := raw["settings"].(object); settings == nil {
		return errors.New("入站 settings 需要 JSON 对象")
	}
	return nil
}

func Create(ctx context.Context, api API, in Input) error {
	body, err := newReality(ctx, api, in)
	if err != nil {
		return err
	}
	if err := validate(body); err != nil {
		return err
	}
	return api.Do(ctx, http.MethodPost, "/inbounds/add", body, nil)
}

func load(ctx context.Context, api API, id int) (object, error) {
	if id <= 0 {
		return nil, errors.New("无效的入站 ID")
	}
	var raw object
	if err := api.Do(ctx, http.MethodGet, fmt.Sprintf("/inbounds/get/%d", id), nil, &raw); err != nil {
		return nil, err
	}
	if fmt.Sprint(raw["id"]) != fmt.Sprint(id) || (raw["nodeId"] != nil && fmt.Sprint(raw["nodeId"]) != "0") {
		return nil, errors.New("面板未返回指定的本地入站，请刷新列表")
	}
	return raw, nil
}

func SetEnabled(ctx context.Context, api API, id int, enable bool) error {
	if _, err := load(ctx, api, id); err != nil {
		return err
	}
	return api.Do(ctx, http.MethodPost, fmt.Sprintf("/inbounds/setEnable/%d", id), object{"enable": enable}, nil)
}

func Delete(ctx context.Context, api API, id int) error {
	if _, err := load(ctx, api, id); err != nil {
		return err
	}
	return api.Do(ctx, http.MethodPost, fmt.Sprintf("/inbounds/del/%d", id), nil, nil)
}

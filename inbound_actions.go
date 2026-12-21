package main

import (
	"context"
	"encoding/json"
	"errors"

	"subandshare/internal/inbound"
)

// An inbound ID is meaningful only on its own panel. Always require the
// server selection, including on installations with just one server.
func (s *server) manageInbound(ctx context.Context, c config, action string, b []byte) (any, error) {
	switch action {
	case "inboundRotate", "inboundRotateCheck":
		return s.rotate(ctx, c, b, action == "inboundRotateCheck")
	case "inboundAdvanced":
		var f advancedRequest
		if err := json.Unmarshal(b, &f); err != nil {
			return nil, errors.New("入站参数无效")
		}
		return s.advancedView(ctx, c, f)
	}
	var f struct {
		MachineID string
		ID        int
		Input     inbound.Input
		Enable    *bool
	}
	if err := json.Unmarshal(b, &f); err != nil || f.MachineID == "" || (action != "inboundCreate" && f.ID <= 0) {
		return nil, errors.New("请选择服务器和有效的本地入站")
	}
	if (action == "inboundDelete" || action == "inboundToggle" && f.Enable != nil && !*f.Enable) && c.granted(f.MachineID, f.ID) {
		return nil, errors.New("请先在链路规则中删除使用此入站的连线")
	}
	if c.LinksPending && (action == "inboundUpdate" || action == "inboundCreate" || action == "inboundDelete" || action == "inboundToggle") {
		return nil, errors.New("请先完成链路同步")
	}
	p, err := s.verifiedPanel(ctx, c, f.MachineID)
	if err != nil {
		return nil, err
	}
	switch action {
	case "inboundCreate":
		err = inbound.Create(ctx, p, f.Input)
	case "inboundGet":
		return inbound.GetReality(ctx, p, f.ID)
	case "inboundUpdate":
		err = inbound.UpdateReality(ctx, p, f.ID, f.Input)
	case "inboundToggle":
		if f.Enable == nil {
			return nil, errors.New("请指定入站启用状态")
		}
		return true, inbound.SetEnabled(ctx, p, f.ID, *f.Enable)
	case "inboundDelete":
		err = inbound.Delete(ctx, p, f.ID)
	default:
		return nil, errors.New("未知入站操作")
	}
	if err != nil {
		return nil, err
	}
	if action == "inboundUpdate" && c.granted(f.MachineID, f.ID) {
		if err = s.syncAllLinks(ctx, &c); err != nil {
			return nil, err
		}
	}
	return true, nil
}

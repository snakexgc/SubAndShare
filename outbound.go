package main

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"subandshare/internal/outbound"
)

func (s *server) manageOutbound(ctx context.Context, c *config, action string, b []byte) (any, error) {
	req, err := outbound.Decode(b)
	if err != nil || req.MachineID == "" {
		return nil, errors.New("请选择服务器并检查出站参数")
	}
	p, err := s.verifiedPanel(ctx, *c, req.MachineID)
	if err != nil {
		return nil, err
	}
	for e := range c.allEdges() {
		if e.ExitID == req.MachineID {
			req.Protected = append(req.Protected, e.OutboundTag)
		}
	}
	result, err := req.Run(ctx, p, action)
	if err != nil && !errors.Is(err, outbound.ErrApplyUnconfirmed) {
		return result, err
	}
	// The panel has confirmed the new template, including all native routing
	// references. Keep the same path IDs and client credentials in every profile.
	next, _ := req.Value["tag"].(string)
	if action == "outboundSave" && req.Tag != "" && req.Tag != next && slices.Contains(req.Protected, req.Tag) {
		for _, profile := range c.Profiles {
			for i := range profile.Edges {
				e := &profile.Edges[i]
				if e.ExitID == req.MachineID && e.OutboundTag == req.Tag {
					e.OutboundTag = next
				}
			}
		}
		for i := range c.LinkDefaults {
			d := &c.LinkDefaults[i]
			if d.ExitID == req.MachineID && d.OutboundTag == req.Tag {
				d.OutboundTag = next
			}
		}
		if saveErr := s.save(*c); saveErr != nil {
			return nil, fmt.Errorf("出站已改名，但链路配置保存失败：%w", saveErr)
		}
	}
	if errors.Is(err, outbound.ErrApplyUnconfirmed) {
		err = s.applyPanel(ctx, c, req.MachineID)
	}
	return result, err
}

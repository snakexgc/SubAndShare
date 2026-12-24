package main

import (
	"context"
	"errors"
	"subandshare/internal/outbound"
)

func (s *server) manageOutbound(ctx context.Context, c config, action string, b []byte) (any, error) {
	req, err := outbound.Decode(b)
	if err != nil || req.MachineID == "" {
		return nil, errors.New("请选择服务器并检查出站参数")
	}
	p, err := s.verifiedPanel(ctx, c, req.MachineID)
	if err != nil {
		return nil, err
	}
	for e := range c.allEdges() {
		if e.ExitID == req.MachineID {
			req.Protected = append(req.Protected, e.OutboundTag)
		}
	}
	return req.Run(ctx, p, action)
}

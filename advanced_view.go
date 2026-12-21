package main

import (
	"context"
	"errors"

	"subandshare/internal/inbound"
)

type advancedRequest struct {
	MachineID, Tag, Protocol, Listen string
	ID, Port                         int
	Draft                            *inbound.Input
}

func (s *server) advancedView(ctx context.Context, c config, f advancedRequest) (inbound.ConfigView, error) {
	if f.ID <= 0 || f.Protocol == "" {
		return inbound.ConfigView{}, errors.New("入站或所属服务器已变更，请刷新列表")
	}
	p, err := s.verifiedPanel(ctx, c, f.MachineID)
	if err != nil {
		return inbound.ConfigView{}, err
	}
	// Never accept a remote mirror, even when its other fields match.
	row := inbound.Summary{ID: f.ID, NodeID: 0, Tag: f.Tag, Port: f.Port, Listen: f.Listen, Protocol: f.Protocol}
	return inbound.ReadAdvanced(ctx, p, row, f.Draft)
}

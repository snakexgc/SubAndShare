package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"subandshare/internal/inbound"
	"subandshare/internal/outbound"
)

// The inbound is already saved. Recover only its dependent settings, even
// if the service is restarted before the entry panels are updated.
type inboundChange struct {
	inboundRef
	Watch bool
}

func (change inboundChange) affects(e linkEdge) bool {
	return e.MachineID == change.MachineID && e.InboundID == change.ID ||
		e.cross() && e.ExitID == change.MachineID && e.TransitID == change.ID
}

func (s *server) applyInboundChange(ctx context.Context, c *config) error {
	change := c.PendingInbound
	p, err := s.verifiedPanel(ctx, *c, change.MachineID)
	if err != nil {
		return err
	}
	var watchErr error
	if change.Watch {
		watchErr = inbound.DisableWatch(ctx, p, change.ID)
		change.Watch = watchErr != nil
	}
	if !c.granted(change.MachineID, change.ID) {
		return errors.Join(watchErr, outbound.ApplyCurrent(ctx, p))
	}
	// An edit keeps the original inbound ID and client grants. Refresh
	// only routes on this panel and entries using it as a transit hop.
	c.LinkMachines = []string{change.MachineID}
	for i := range c.Users {
		u := &c.Users[i]
		for _, e := range c.edgesFor(*u) {
			if !e.cross() || e.ExitID != change.MachineID || e.TransitID != change.ID {
				continue
			}
			if err := s.refreshTransit(ctx, *c, u, e); err != nil {
				return err
			}
			if !slices.Contains(c.LinkMachines, e.MachineID) {
				c.LinkMachines = append(c.LinkMachines, e.MachineID)
			}
		}
	}
	if err := s.writeLinkRules(ctx, c); err != nil {
		return err
	}
	c.LinkMachines = nil
	return watchErr
}

// An inbound ID is meaningful only on its own panel. Always require the
// server selection, including on installations with just one server.
func (s *server) manageInbound(ctx context.Context, c *config, action string, b []byte) (any, error) {
	switch action {
	case "inboundRotate", "inboundRotateCheck":
		if action == "inboundRotate" && c.Rotation == nil {
			if err := s.beforeEdit(ctx, c); err != nil {
				return nil, err
			}
		}
		return s.rotate(ctx, c, b, action == "inboundRotateCheck")
	case "inboundAdvanced":
		var f advancedRequest
		if err := json.Unmarshal(b, &f); err != nil {
			return nil, errors.New("入站参数无效")
		}
		return s.advancedView(ctx, *c, f)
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
	correcting := action == "inboundUpdate" && c.PendingInbound != nil && c.PendingInbound.inboundRef == (inboundRef{f.MachineID, f.ID})
	if !correcting && action != "inboundGet" {
		if err := s.beforeEdit(ctx, c); err != nil {
			return nil, err
		}
	}
	p, err := s.verifiedPanel(ctx, *c, f.MachineID)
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
		watch := errors.Is(err, inbound.ErrWatchPending)
		if (err == nil || watch) && (correcting || watch || c.granted(f.MachineID, f.ID)) {
			c.PendingInbound = &inboundChange{inboundRef{f.MachineID, f.ID}, watch}
			c.LinksPending = true
			if err = s.save(*c); err != nil {
				return nil, err
			}
			err = s.finishLinkSync(ctx, c)
			if err != nil && ctx.Err() == nil && c.LinksPending {
				// Allow a transient panel read or reload failure to recover
				// in the same request. Never replay the inbound update.
				err = s.finishLinkSync(ctx, c)
			}
			return true, err
		}
	case "inboundToggle":
		if f.Enable == nil {
			return nil, errors.New("请指定入站启用状态")
		}
		err = inbound.SetEnabled(ctx, p, f.ID, *f.Enable)
	case "inboundDelete":
		err = inbound.Delete(ctx, p, f.ID)
	default:
		return nil, errors.New("未知入站操作")
	}
	if err != nil {
		return nil, err
	}
	if err = outbound.ApplyCurrent(ctx, p); err != nil {
		return true, s.applyPanel(ctx, c, f.MachineID)
	}
	return true, nil
}

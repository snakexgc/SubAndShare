package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"subandshare/internal/inbound"
	"subandshare/internal/outbound"
	"subandshare/internal/panel"
	"subandshare/internal/subscription"
)

// Reconcile one already-bound identity. Never create or detach a membership
// to repair an ownership mismatch. After a lost update receipt the planned
// UUID and subId are sufficient proof of the prior write.
func rotationClientView(ctx context.Context, p *panel.Client, b panelBinding) (subscription.View, bool, error) {
	v, err := subscription.Get(ctx, p, b.Record)
	committed := b.NextRecord == nil
	id := b.UUID
	if err != nil && b.NextRecord != nil && errors.Is(err, subscription.ErrDenied) {
		v, err = subscription.Get(ctx, p, *b.NextRecord)
		id, committed = b.NextUUID, true
	}
	if err != nil {
		return v, false, err
	}
	if v.UUID != id || !sameIDs(v.InboundIDs, b.IDs) || len(b.IDs) != 1 || b.Creating || b.Closing != nil {
		return v, false, subscription.ErrDenied
	}
	return v, committed, nil
}

func (s *server) rotateBinding(ctx context.Context, c *config, u *subscriber, e linkEdge, hop bool, v *rotationPanel, path *rotationPath) error {
	key, number, id := e.ID, e.InboundID, e.MachineID
	if hop {
		key, number, id = e.hop(), e.TransitID, e.ExitID
	}
	b, ok := u.Panels[key]
	if !ok || b.MachineID != id || b.Transit != hop || !sameIDs(b.IDs, []int{number}) {
		return subscription.ErrDenied
	}
	if _, ok := v.row(number); !ok {
		return subscription.ErrDenied
	}
	view, committed, err := rotationClientView(ctx, v.p, b)
	if err != nil {
		return err
	}
	// Keep entries off until their own rules and any relay have been
	// installed. In particular an unavailable exit can never fall through
	// to a panel's default outbound.
	want := u.native(e, key, !hop || u.Capped)
	exhausted := hop && view.Exhausted()
	if exhausted {
		// Native traffic enforcement may have stopped only the traffic
		// row. Disable the client itself before Xray reloads its config.
		want.Enable = false
	}
	record := b.Record
	if committed && b.NextRecord != nil {
		record = *b.NextRecord
	}
	if exhausted || view.Total != want.Total || view.ExpiryTime != want.ExpiryTime || view.Enable != want.Enable && (!want.Enable || !view.Exhausted() && !view.Expired()) {
		if err := subscription.Update(ctx, v.p, record, want); err != nil {
			return err
		}
	}
	if !hop {
		path.Usage = counter{view.Up, view.Down}
	}
	if !committed {
		if err := subscription.Rotate(ctx, v.p, b.Record, *b.NextRecord, b.NextUUID); err != nil {
			return err
		}
	}
	if b.NextRecord != nil {
		b.Record, b.UUID, b.NextRecord, b.NextUUID = *b.NextRecord, b.NextUUID, nil, ""
		u.Panels[key] = b
	}
	if hop {
		if !want.Enable || view.Expired() {
			// Retain the private route until we know its entry is off.
			// An unavailable entry can still be serving the old UUID.
			if path.Entry {
				b.Outbound = nil
			}
			b.TransitBlocked = exhausted
			u.Panels[key] = b
		} else {
			if err := s.refreshTransit(ctx, *c, u, e); err != nil {
				return err
			}
			if !path.Entry && u.Panels[key].TransitBlocked {
				// Keep the previous private route until the entry can be
				// verified disabled. Removing it early can expose direct.
				b.TransitBlocked = true
				u.Panels[key] = b
			}
		}
		if u.Panels[key].TransitBlocked {
			c.Rotation.Blocked++
		}
		path.Transit = true
		c.Rotation.Apply[e.MachineID] = true
	} else {
		path.Entry = true
		s.rememberUsage(b.Record, path.Usage)
		if e.cross() && path.Transit {
			h := u.Panels[e.hop()]
			if h.TransitBlocked || u.Capped || !u.Desired.Enable || view.Expired() {
				h.Outbound = nil
				u.Panels[e.hop()] = h
			}
		}
	}
	c.Rotation.Apply[id] = true
	return nil
}

// A panel applies only its own template. Rules still use the complete
// assignment list, including unrelated users on the same entry.
func applyRotationPanel(ctx context.Context, c config, id string, v *rotationPanel) error {
	rules, err := c.linkRules(map[string]bool{id: true}, map[string][]inbound.Summary{id: v.rows})
	if err != nil {
		return err
	}
	return outbound.ApplyLinks(ctx, v.p, rules[id])
}

func (s *server) rotatePaths(ctx context.Context, c *config, panels map[string]*rotationPanel) error {
	p := c.Rotation
	for i := range c.Users {
		u := &c.Users[i]
		used := u.Carried
		for _, e := range c.edgesFor(*u) {
			path := c.pathRotation(*u, e)
			if path == nil {
				continue
			}
			stage := func(id string, n int, hop bool) error {
				v := panels[id]
				if ctx.Err() != nil || v == nil || v.err != nil || p.waiting(id, n) {
					return nil
				}
				if err := s.rotateBinding(ctx, c, u, e, hop, v, path); err != nil {
					u.LastError = fmt.Sprintf("轮换待重试 · %v", err)
					p.Errors[id] = u.LastError
					if errors.Is(err, context.DeadlineExceeded) {
						v.err = err
					}
				}
				return s.save(*c)
			}
			if !path.Entry {
				if err := stage(e.MachineID, e.InboundID, false); err != nil {
					return err
				}
			}
			if !path.Transit {
				if err := stage(e.ExitID, e.TransitID, true); err != nil {
					return err
				}
			}
			if u.addUsage(&used, e.ID, path.Usage) && used.spent(u.Desired.Total) {
				u.Capped = true
			}
		}
	}
	// Reload independent Xray instances concurrently. A slow or lost
	// acknowledgement must not consume the entire retry window.
	var wg sync.WaitGroup
	var applying []string
	for _, m := range c.Machines {
		v := panels[m.ID]
		if ctx.Err() != nil || !p.Apply[m.ID] || v == nil || v.err != nil {
			continue
		}
		applying = append(applying, m.ID)
		wg.Go(func() { v.err = applyRotationPanel(ctx, *c, m.ID, v) })
	}
	wg.Wait()
	for _, machineID := range applying {
		if err := panels[machineID].err; err != nil {
			p.Errors[machineID] = "应用中转路由失败 · " + err.Error()
			continue
		}
		delete(p.Apply, machineID)
		c.PendingApply = slices.DeleteFunc(c.PendingApply, func(id string) bool { return id == machineID })
		if err := s.save(*c); err != nil {
			return err
		}
	}
	for i := range c.Users {
		u := &c.Users[i]
		for _, e := range c.edgesFor(*u) {
			path := c.pathRotation(*u, e)
			if ctx.Err() != nil || path == nil || !path.Entry || !path.Transit || p.Apply[e.MachineID] || p.Apply[e.ExitID] {
				continue
			}
			entry, exit := panels[e.MachineID], panels[e.ExitID]
			if entry == nil || exit == nil || entry.err != nil || exit.err != nil {
				continue
			}
			x := u.native(e, e.ID, u.Capped)
			if x.Enable && (x.ExpiryTime == 0 || x.ExpiryTime > time.Now().UnixMilli()) {
				b := u.Panels[e.ID]
				view, _, err := rotationClientView(ctx, entry.p, b)
				if err == nil && !view.Enable && !view.Exhausted() && !view.Expired() {
					err = subscription.Update(ctx, entry.p, b.Record, x)
				}
				if err != nil {
					u.LastError = "恢复入口待重试 · " + err.Error()
					p.Errors[e.MachineID] = u.LastError
					if errors.Is(err, context.DeadlineExceeded) {
						entry.err = err
					}
					continue
				}
			}
			delete(p.Paths, ruleTag(e, *u))
			if !slices.ContainsFunc(c.edgesFor(*u), func(edge linkEdge) bool { return c.pathRotation(*u, edge) != nil }) {
				u.LastError = ""
			}
			if err := s.save(*c); err != nil {
				return err
			}
		}
	}
	return nil
}

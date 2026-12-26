package main

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"sync"
	"time"

	"subandshare/internal/inbound"
)

// manualLinkSync is only used for an explicit sync with no pending work.
// The inventory just verified each panel's GUID and all graph endpoints.
// Never infer that the remote routes are intact from local bindings alone.
func (s *server) manualLinkSync(ctx context.Context, c *config, inventory linkInventory, background bool) error {
	if len(c.LinkMachines) > 0 || c.hasPending() {
		return s.startLinkSync(ctx, c, "", nil, background)
	}
	ids := make(map[string]bool)
	for e := range c.allEdges() {
		ids[e.MachineID], ids[e.ExitID] = true, true
	}
	rows := make(map[string][]inbound.Summary)
	for _, m := range inventory.Machines {
		rows[m.ID] = m.Rows
	}
	rules, err := c.linkRules(ids, rows)
	if err != nil {
		return s.startLinkSync(ctx, c, "", nil, background)
	}
	for id := range ids {
		if !inventory.machine(id).Snapshot.Matches(rules[id]) {
			// A shared template changed. Pause affected entries before
			// repairing it, using fresh reads and the normal durable plan.
			return s.startLinkSync(ctx, c, "", nil, background)
		}
	}
	samples := make(map[string]*quotaPanel)
	for _, u := range c.Users {
		for _, b := range u.Panels {
			if ids[b.MachineID] {
				samples[b.MachineID] = &quotaPanel{}
			}
		}
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for _, m := range c.Machines {
		q := samples[m.ID]
		if q == nil {
			continue
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			if p, err := s.client(m); err == nil {
				q.views, _ = pollClientViews(ctx, p)
			}
		})
	}
	wg.Wait()
	// Live transit links need per-client validation. Bound fan-out and
	// reserve time to durably schedule any remaining, unverified work.
	audit, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	current := make([]bool, len(c.Users))
	for i, u := range c.Users {
		if audit.Err() != nil {
			break
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			current[i] = s.bindingsCurrent(audit, *c, u, samples)
		})
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}
	verified := make(map[string]bool)
	for i, u := range c.Users {
		if current[i] {
			verified[u.ID] = true
		}
	}
	if len(verified) == len(c.Users) {
		return nil
	}
	return s.startLinkSync(ctx, c, "", verified, background)
}

// An incomplete batch response, an uncertain charge or any ownership
// mismatch takes the regular per-record verification and repair path.
func (s *server) bindingsCurrent(ctx context.Context, c config, u subscriber, samples map[string]*quotaPanel) bool {
	if u.Pending != "" || u.LastError != "" || u.ResetInFlight != "" || len(u.ResetQueue) > 0 {
		return false
	}
	total := u.Carried
	checked := 0
	cloned := false
	for _, e := range c.edgesFor(u) {
		current := func(key, id string, number int, hop bool) bool {
			b, ok := u.Panels[key]
			if !ok || b.MachineID != id || b.Transit != hop || len(b.IDs) != 1 || b.IDs[0] != number ||
				b.NextUUID != "" || b.TransitBlocked || !hop && (b.Double != e.cross() || b.Multiplier != e.rate()) {
				return false
			}
			view, ok := samples[id].view(b)
			x := u.native(e, key, u.Capped)
			if !ok || view.Enable != x.Enable || view.Total != x.Total || view.ExpiryTime != x.ExpiryTime {
				return false
			}
			raw := counter{view.Up, view.Down}
			if !hop {
				if last := s.lastUsage(b); raw.Up < last.Up || raw.Down < last.Down {
					return false
				}
				s.rememberUsage(b.Record, raw)
			}
			checked++
			return u.addUsage(&total, key, raw)
		}
		if !current(e.ID, e.MachineID, e.InboundID, false) {
			return false
		}
		if !e.cross() {
			continue
		}
		if !current(e.hop(), e.ExitID, e.TransitID, true) {
			return false
		}
		// A valid account alone does not prove that the saved relay
		// points at the current host, port and transport parameters.
		if !cloned {
			u.Panels = maps.Clone(u.Panels)
			cloned = true
		}
		prior, _ := json.Marshal(u.Panels[e.hop()].Outbound)
		if err := s.refreshTransit(ctx, c, &u, e); err != nil {
			return false
		}
		now, err := json.Marshal(u.Panels[e.hop()].Outbound)
		if err != nil || !bytes.Equal(prior, now) {
			return false
		}
	}
	if checked != len(u.Panels) {
		return false
	}
	if limit := u.Desired.Total; u.Desired.Enable && !u.Capped && total.spent(limit-limit/100) {
		live, err := s.currentUsage(ctx, c, u)
		return err == nil && !live.spent(limit)
	}
	return true
}

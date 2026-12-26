package main

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"subandshare/internal/inbound"
)

// Each panel owns its inbound IDs and its own reset schedule. Keep the
// running total separate so retiring an inbound never removes past usage.
type serverTraffic struct {
	Month    string
	Used     counter
	Inbounds map[int]counter
}

func (v *serverTraffic) equal(other *serverTraffic) bool {
	return v == other || v != nil && other != nil && v.Month == other.Month &&
		v.Used == other.Used && maps.Equal(v.Inbounds, other.Inbounds)
}

// 3x-ui 3.12 exposes current inbound counters, not per-month history. The
// first successful sample each month establishes a baseline. Inbounds added
// after that start at zero. Invalid samples leave the entire panel unchanged.
func (v *serverTraffic) sample(month string, rows []inbound.Summary) (*serverTraffic, bool) {
	if rows == nil || v != nil && month < v.Month {
		return v, false
	}
	next := &serverTraffic{Month: month, Inbounds: make(map[int]counter)}
	continuing := v != nil && month == v.Month
	if continuing {
		next.Used = v.Used
	}
	for _, row := range rows {
		if row.NodeID != 0 {
			continue
		}
		if _, duplicate := next.Inbounds[row.ID]; duplicate || row.ID <= 0 || row.Up < 0 || row.Down < 0 {
			return v, false
		}
		now := counter{row.Up, row.Down}
		next.Inbounds[row.ID] = now
		if !continuing {
			continue
		}
		prev := v.Inbounds[row.ID]
		delta := now
		// 3x-ui resets both directions together. A client-only reset may
		// change lastTrafficResetTime without resetting the inbound itself.
		if now.Up >= prev.Up && now.Down >= prev.Down {
			delta.Up -= prev.Up
			delta.Down -= prev.Down
		}
		if !next.Used.add(delta) {
			return v, false
		}
	}
	if v.equal(next) {
		return v, true
	}
	return next, true
}

// The state request already fetched the inbounds. Preview them without
// writing the config or exposing the saved per-inbound baselines.
func (v *serverTraffic) summary(month string, rows []inbound.Summary) jsonObj {
	current, ok := v.sample(month, rows)
	if current == nil || current.Month != month {
		return nil
	}
	used := current.Used
	return jsonObj{"month": month, "up": used.Up, "down": used.Down, "total": used.Up + used.Down, "stale": !ok}
}

func (s *server) pollServerTraffic(ctx context.Context, snapshot config) {
	s.sampleTraffic(ctx, snapshot, nil)
}

// Verify each panel once per cycle. The two independent reads share that
// identity check, but a failed client list must not discard an inbound sample.
func (s *server) sampleTraffic(ctx context.Context, snapshot config, quotas map[string]*quotaPanel) {
	if ctx.Err() != nil || len(snapshot.Machines) == 0 {
		return
	}
	updates := make([]*serverTraffic, len(snapshot.Machines))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i, m := range snapshot.Machines {
		if ctx.Err() != nil {
			break
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			sub, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			p, err := s.verifiedPanel(sub, snapshot, m.ID)
			if q := quotas[m.ID]; q != nil {
				q.unavailable = err
				if err == nil {
					var clients sync.WaitGroup
					clients.Go(func() {
						// A nil list falls back to the individual endpoints.
						q.views, _ = pollClientViews(sub, p)
					})
					defer clients.Wait()
				}
			}
			if err != nil {
				return
			}
			rows, err := inbound.List(sub, p)
			if err != nil {
				return
			}
			if next, ok := m.Traffic.sample(monthNow(), rows); ok && next != m.Traffic {
				updates[i] = next
			}
		})
	}
	wg.Wait()
	if ctx.Err() != nil || !slices.ContainsFunc(updates, func(v *serverTraffic) bool { return v != nil }) {
		return
	}

	// Never hold the write lock over panel I/O. Merge only into the exact
	// panel and baseline we sampled, leaving any concurrent admin edits intact.
	s.write.Lock()
	defer s.write.Unlock()
	current, err := s.load()
	if err != nil || ctx.Err() != nil {
		return
	}
	changed := false
	for i, update := range updates {
		if update == nil || update.Month != monthNow() {
			continue
		}
		before := snapshot.Machines[i]
		j := slices.IndexFunc(current.Machines, func(m machine) bool { return m.ID == before.ID })
		if j < 0 {
			continue
		}
		m := &current.Machines[j]
		if m.GUID != before.GUID || m.Config != before.Config || !m.Traffic.equal(before.Traffic) {
			continue
		}
		m.Traffic = update
		changed = true
	}
	if changed {
		_ = s.save(current)
	}
}

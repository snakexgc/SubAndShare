package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"subandshare/internal/panel"
	"subandshare/internal/subscription"
)

type counter struct{ Up, Down int64 }

// An unavailable entry has no live counters. Keep the most recent raw
// sample for partial feeds and snapshot it in the durable rotation plan.
// A cached value must never authorize an increase in quota.
func (s *server) rememberUsage(record subscription.Record, raw counter) {
	s.pool.Lock()
	defer s.pool.Unlock()
	if s.observed == nil {
		s.observed = make(map[subscription.Record]counter)
	}
	s.observed[record] = raw
}

func (s *server) lastUsage(b panelBinding) counter {
	s.pool.Lock()
	defer s.pool.Unlock()
	raw := s.observed[b.Record]
	if cp := b.Checkpoint; cp != nil && (raw.Up < cp.Raw.Up || raw.Down < cp.Raw.Down) {
		return cp.Raw
	}
	return raw
}

func (s *server) pruneUsage(c config) {
	active := make(map[subscription.Record]bool)
	for _, u := range c.Users {
		for _, b := range u.Panels {
			if !b.Transit {
				active[b.Record] = true
			}
		}
	}
	s.pool.Lock()
	defer s.pool.Unlock()
	maps.DeleteFunc(s.observed, func(r subscription.Record, _ counter) bool { return !active[r] })
}

func (v *counter) add(next counter) bool {
	if next.Up < 0 || next.Down < 0 || next.Up > math.MaxInt64-next.Down || v.Up > math.MaxInt64-v.Down-next.Up-next.Down {
		return false
	}
	v.Up += next.Up
	v.Down += next.Down
	return true
}
func (v counter) spent(total int64) bool { return total > 0 && v.Up >= total-v.Down }

// Only the entry is billed. The transit's physical counters stay separate.
func (u subscriber) addUsage(total *counter, key string, raw counter) bool {
	b := u.Panels[key]
	if b.Transit {
		return true
	}
	charged, ok := b.charge(raw)
	return ok && total.add(charged)
}

func (s *server) currentUsage(ctx context.Context, c config, u subscriber) (counter, error) {
	return s.sampledUsage(ctx, c, u, nil)
}

func (s *server) sampledUsage(ctx context.Context, c config, u subscriber, samples map[string]*quotaPanel) (counter, error) {
	total := u.Carried
	var failures []error
	for key, b := range u.Panels {
		if b.Transit || b.Creating {
			continue
		}
		if path := c.pathRotation(u, linkEdge{ID: key}); path != nil {
			if !u.addUsage(&total, key, path.Usage) {
				return total, subscription.ErrDenied
			}
			if !path.Entry {
				failures = append(failures, subscription.ErrPartial)
			}
			continue
		}
		if b.Closing != nil {
			if !u.addUsage(&total, key, *b.Closing) {
				return total, subscription.ErrDenied
			}
			continue
		}
		if q := samples[b.MachineID]; q != nil {
			if q.unavailable != nil {
				failures = append(failures, q.unavailable)
				continue
			}
			if v, ok := q.view(b); ok && v.Enable && v.Total == b.rawLimit(u.Desired.Total) && v.ExpiryTime == u.Desired.ExpiryTime {
				raw, prior := counter{v.Up, v.Down}, s.lastUsage(b)
				if raw.Up >= prior.Up && raw.Down >= prior.Down && u.addUsage(&total, key, raw) {
					s.rememberUsage(b.Record, raw)
					continue
				}
			}
		}
		m, _ := c.machine(b.MachineID)
		p, err := s.verifiedPanel(ctx, c, b.MachineID)
		var v subscription.View
		if err == nil {
			rec := b.Record
			if b.NextRecord != nil {
				if _, e := subscription.Get(ctx, p, *b.NextRecord); e == nil {
					rec = *b.NextRecord
				}
			}
			v, err = subscription.Get(ctx, p, rec)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("%s：%w", m.Name, err))
			continue
		}
		s.rememberUsage(b.Record, counter{v.Up, v.Down})
		if !u.addUsage(&total, key, counter{v.Up, v.Down}) {
			return total, subscription.ErrDenied
		}
	}
	return total, errors.Join(failures...)
}

func (u *subscriber) beginReset() {
	u.Pending = "重置"
	u.ResetQueue = slices.Sorted(maps.Keys(u.Panels))
	u.ResetInFlight = ""
}

func (s *server) resetPanels(ctx context.Context, c *config, u *subscriber) error {
	for _, id := range slices.Clone(u.ResetQueue) {
		b := u.Panels[id]
		p, err := s.verifiedPanel(ctx, *c, b.MachineID)
		if err != nil {
			return err
		}
		if u.ResetInFlight == id {
			// A lost reply is ambiguous. Never erase usage that may have
			// accrued after a successful reset.
			v, err := subscription.Get(ctx, p, b.Record)
			if err != nil {
				return err
			}
			if v.Up != 0 || v.Down != 0 {
				return errors.New("重置结果未确认且已有流量，请核对后确认重试重置")
			}
		} else {
			u.ResetInFlight = id
			if err = s.save(*c); err != nil {
				return err
			}
			if err = subscription.Reset(ctx, p, b.Record); err != nil {
				if !errors.Is(err, subscription.ErrPartial) {
					u.ResetInFlight = ""
				}
				return err
			}
		}
		u.ResetInFlight = ""
		b.Checkpoint = nil
		s.rememberUsage(b.Record, counter{})
		u.Panels[id] = b
		u.ResetQueue = slices.DeleteFunc(u.ResetQueue, func(machine string) bool { return machine == id })
		if err = s.save(*c); err != nil {
			return err
		}
	}
	u.Capped, u.Carried, u.Month, u.MonthBase = false, counter{}, monthNow(), 0
	return s.save(*c)
}

// Native panels cap their own clients. Poll the combined usage as well,
// since no panel sees another panel's traffic. Never rely on a subscription
// refresh to revoke credentials already imported by a client.
func (s *server) monitor(ctx context.Context) {
	// Do not queue an accepted rate edit behind an unrelated panel's slow
	// read. Wakeups coalesce on syncRequested. retryPending obtains the
	// writer lock and reloads the current plan before acting on each one.
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.syncRequested:
				s.retryPending(ctx)
			}
		}
	}()
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	s.reconcile(ctx)
	for {
		select {
		case <-ctx.Done():
			<-done
			return
		case <-t.C:
			s.reconcile(ctx)
		}
	}
}

func (s *server) reconcile(ctx context.Context) {
	snapshot, err := s.load()
	if err != nil {
		return
	}
	if snapshot.hasPending() {
		s.retryPending(ctx)
		snapshot, err = s.load()
		if err != nil {
			return
		}
	}
	s.pruneUsage(snapshot)
	samples := quotaPanels(snapshot, monthNow())
	s.sampleTraffic(ctx, snapshot, samples)
	for _, u := range snapshot.Users {
		if ctx.Err() != nil {
			return
		}
		if !canPollQuota(snapshot, u) {
			continue
		}
		if u.Month >= monthNow() {
			if u.Capped {
				if !confirmedStopped(snapshot, u, samples) {
					s.enforce(ctx, u)
				}
				continue
			}
			limit := u.Desired.Total
			if limit == 0 {
				continue
			}
			sub, cancel := context.WithTimeout(ctx, 20*time.Second)
			total, err := s.sampledUsage(sub, snapshot, u, samples)
			// Recheck the final 1% against live per-client counters. A
			// suspected overrun is always rechecked by enforce under lock.
			if err == nil && !total.spent(limit) && total.spent(limit-limit/100) {
				total, _ = s.currentUsage(sub, snapshot, u)
			}
			cancel()
			if !total.spent(limit) {
				continue
			}
		}
		s.enforce(ctx, u)
	}
}

func (s *server) enforce(ctx context.Context, prior subscriber) {
	s.write.Lock()
	defer s.write.Unlock()
	if ctx.Err() != nil {
		return
	}
	c, err := s.load()
	if err != nil {
		return
	}
	// Inbound edits keep clients live. Continue enforcing caps while
	// waiting for an updated relay address or a panel reload.
	if c.PendingInbound == nil && c.syncing(prior) {
		return
	}
	idx := slices.IndexFunc(c.Users, func(x subscriber) bool { return sameGrant(prior, x) })
	if idx < 0 {
		return
	}
	u := &c.Users[idx]
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	month := monthNow()
	if u.Desired.Monthly && u.Month < month && (!c.pendingWork() ||
		c.independentOfRotation(*u) && !slices.ContainsFunc(c.Users, func(v subscriber) bool { return v.Pending != "" })) {
		u.beginReset()
		if s.save(c) == nil {
			_ = s.finishUser(ctx, &c, idx)
		}
		return
	}
	if !u.Capped || u.Month < month {
		usage, err := s.currentUsage(ctx, c, *u)
		// A partial read can prove exhaustion, but cannot establish the
		// month boundary for a cumulative quota. Retry it on the next poll.
		if u.Month < month && !u.Desired.Monthly && err == nil {
			u.Month, u.MonthBase = month, usage.Up+usage.Down
		}
		u.Capped = u.Capped || usage.spent(u.Desired.Total)
		if (u.Capped != prior.Capped || u.Month != prior.Month) && s.save(c) != nil {
			return
		}
	}
	if !u.Capped {
		return
	}
	// A failed stop on one panel must not prevent stopping the others.
	var failures []error
	for _, b := range u.Panels {
		p, e := s.verifiedPanel(ctx, c, b.MachineID)
		if e == nil {
			e = stopPanel(ctx, p, b)
		}
		if e != nil {
			m, _ := c.machine(b.MachineID)
			failures = append(failures, fmt.Errorf("%s：%w", m.Name, e))
		}
	}
	msg := ""
	if e := errors.Join(failures...); e != nil {
		msg = "限额停用待重试 · " + e.Error()
	}
	if msg != u.LastError {
		u.LastError = msg
		_ = s.save(c)
	}
}

func stopPanel(ctx context.Context, p *panel.Client, b panelBinding) error {
	v, err := subscription.Get(ctx, p, b.Record)
	if err != nil || !v.Enable {
		return err
	}
	if !sameIDs(v.InboundIDs, b.IDs) {
		return subscription.ErrDenied
	}
	v.Enable = false
	return subscription.Update(ctx, p, b.Record, v.Input)
}

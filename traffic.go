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

func (v *counter) add(next counter) bool {
	if next.Up < 0 || next.Down < 0 || next.Up > math.MaxInt64-next.Down || v.Up > math.MaxInt64-v.Down-next.Up-next.Down {
		return false
	}
	v.Up += next.Up
	v.Down += next.Down
	return true
}
func (v counter) spent(total int64) bool { return total > 0 && v.Up >= total-v.Down }

// Each entry client accounts for one subscriber's path. Cross-server paths
// are charged twice, while native transit statistics remain separate.
func (u subscriber) addUsage(total *counter, key string, raw counter) bool {
	b := u.Panels[key]
	if b.Transit {
		return true
	}
	next := *total
	if !next.add(raw) || b.Double && !next.add(raw) {
		return false
	}
	*total = next
	return true
}

func (s *server) currentUsage(ctx context.Context, c config, u subscriber) (counter, error) {
	total := u.Carried
	var failures []error
	for key, b := range u.Panels {
		if b.Transit || b.Creating {
			continue
		}
		if b.Closing != nil {
			if !u.addUsage(&total, key, *b.Closing) {
				return total, subscription.ErrDenied
			}
			continue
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
		if !u.addUsage(&total, key, counter{v.Up, v.Down}) {
			return total, subscription.ErrDenied
		}
	}
	return total, errors.Join(failures...)
}

func (u *subscriber) beginReset() {
	u.Pending = "重置"
	u.ResetQueue = slices.Sorted(maps.Keys(u.Panels))
}

func (s *server) resetPanels(ctx context.Context, c *config, u *subscriber) error {
	var failures []error
	for _, id := range slices.Clone(u.ResetQueue) {
		b := u.Panels[id]
		p, err := s.verifiedPanel(ctx, *c, b.MachineID)
		if err == nil {
			err = subscription.Reset(ctx, p, b.Record)
		}
		if err != nil {
			m, _ := c.machine(b.MachineID)
			failures = append(failures, fmt.Errorf("%s：%w", m.Name, err))
			continue
		}
		u.ResetQueue = slices.DeleteFunc(u.ResetQueue, func(machine string) bool { return machine == id })
		if err = s.save(*c); err != nil {
			return err
		}
	}
	if len(failures) > 0 {
		return errors.Join(failures...)
	}
	u.Capped, u.Carried, u.Month, u.MonthBase = false, counter{}, monthNow(), 0
	return s.save(*c)
}

// Native panels cap their own clients. Poll the combined usage as well,
// since no panel sees another panel's traffic. Never rely on a subscription
// refresh to revoke credentials already imported by a client.
func (s *server) monitor(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		s.reconcile(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *server) reconcile(ctx context.Context) {
	snapshot, err := s.load()
	if err != nil {
		return
	}
	for _, u := range snapshot.Users {
		if ctx.Err() != nil {
			return
		}
		if !u.Desired.Enable || u.Pending != "" || snapshot.syncing(u) {
			continue
		}
		if u.Month >= monthNow() && !u.Capped {
			if u.Desired.Total == 0 {
				continue
			}
			sub, cancel := context.WithTimeout(ctx, 20*time.Second)
			total, _ := s.currentUsage(sub, snapshot, u)
			cancel()
			if !total.spent(u.Desired.Total) {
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
	if c.syncing(prior) {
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
	if u.Desired.Monthly && u.Month < month {
		if c.LinksPending || slices.ContainsFunc(c.Users, func(u subscriber) bool { return u.Pending != "" }) {
			return
		}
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
		if u.Month < month && err == nil {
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

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"strconv"
	"strings"

	"subandshare/internal/panel"
	"subandshare/internal/subscription"
)

// Hundredths of the traffic rate. Zero is reserved for configurations from
// before custom rates were introduced, so an explicit 0x needs its own value.
type multiplier int64

const freeRate multiplier = -1

var errMultiplier = errors.New("节点倍率应在 0 至 100 之间，最多两位小数")

func (m *multiplier) UnmarshalJSON(raw []byte) error {
	whole, fraction, _ := strings.Cut(string(raw), ".")
	n, err := strconv.ParseUint(whole, 10, 8)
	if err != nil || len(fraction) > 2 {
		return errMultiplier
	}
	f, err := strconv.ParseUint((fraction + "00")[:2], 10, 8)
	if err != nil || n*100+f > 10000 {
		return errMultiplier
	}
	*m = multiplier(n*100 + f)
	if *m == 0 {
		*m = freeRate
	}
	return nil
}

func (m multiplier) MarshalJSON() ([]byte, error) {
	return json.Marshal(float64(max(0, m)) / 100)
}

func (m multiplier) resolved(cross bool) multiplier {
	if m != 0 {
		return m
	}
	if cross {
		return 200
	}
	return 100
}

func (e linkEdge) rate() multiplier { return e.Multiplier.resolved(e.cross()) }

// Preserve the charge before the last rate change. The panel's physical
// counters never need resetting, and repeated edits need only one checkpoint.
type rateCheckpoint struct {
	Raw, Charged counter
}

// Compute a*b/d with no floating-point rounding or intermediate overflow.
func scaleBytes(a, b, d int64, roundUp bool) (int64, bool) {
	hi, lo := bits.Mul64(uint64(a), uint64(b))
	if hi >= uint64(d) {
		return 0, false
	}
	q, rem := bits.Div64(hi, lo, uint64(d))
	if q > math.MaxInt64 {
		return 0, false
	}
	if roundUp && rem != 0 {
		q++
	}
	return int64(q), q <= math.MaxInt64
}

func (b panelBinding) charge(raw counter) (counter, bool) {
	var charged counter
	if b.Checkpoint != nil {
		raw.Up -= b.Checkpoint.Raw.Up
		raw.Down -= b.Checkpoint.Raw.Down
		charged = b.Checkpoint.Charged
	}
	if raw.Up < 0 || raw.Down < 0 || raw.Up > math.MaxInt64-raw.Down {
		return counter{}, false
	}
	rate := int64(b.Multiplier.resolved(b.Double))
	if rate == int64(freeRate) {
		return charged, true
	}
	// Round the combined byte count once so that up + down always matches
	// the quota calculation, even for a fractional multiplier.
	total, ok := scaleBytes(raw.Up+raw.Down, rate, 100, false)
	if !ok {
		return counter{}, false
	}
	up, _ := scaleBytes(raw.Up, rate, 100, false)
	ok = charged.add(counter{up, total - up})
	return charged, ok
}

// Native limits are raw bytes. Keep the old panel limit until an existing
// grant is synchronized, and allow discounted nodes their full raw quota.
func (b panelBinding) rawLimit(total int64) int64 {
	if total == 0 || b.Multiplier == freeRate {
		return 0
	}
	if b.Multiplier == 0 {
		return total
	}
	var start int64
	if cp := b.Checkpoint; cp != nil {
		start = cp.Raw.Up + cp.Raw.Down
		total = max(0, total-cp.Charged.Up-cp.Charged.Down)
	}
	n, ok := scaleBytes(total, 100, int64(b.Multiplier), true)
	if !ok || n > math.MaxInt64-start {
		return math.MaxInt64
	}
	return max(1, start+n)
}

func (u subscriber) native(e linkEdge, key string, capped bool) subscription.Input {
	b := u.Panels[key]
	if !b.Transit && e.cross() && u.Panels[e.hop()].TransitBlocked {
		capped = true
	}
	total := u.Panels[e.ID].rawLimit(u.Desired.Total)
	if b.Transit && total > 0 {
		// Only the entry is metered. Leave room for relay overhead.
		total = max(total, u.Desired.Total)
	}
	return subscription.Input{Total: total, ExpiryTime: u.Desired.ExpiryTime, Enable: u.Desired.Enable && !capped, InboundIDs: b.IDs}
}

func (b *panelBinding) changeRate(raw counter, next multiplier) error {
	charged, ok := b.charge(raw)
	if !ok {
		return errors.New("无法核对倍率调整前的流量")
	}
	b.Checkpoint = &rateCheckpoint{Raw: raw, Charged: charged}
	b.Multiplier = next
	return nil
}

// Entries are already paused by stageUser. Freeze the old charge only after
// verifying its owner, and persist it before updating any panel limits.
func (s *server) setRates(ctx context.Context, c *config, u *subscriber) error {
	changed := false
	for _, e := range c.edgesFor(*u) {
		b := u.Panels[e.ID]
		next := e.rate()
		if b.Multiplier == next {
			continue
		}
		if !b.Creating && b.Multiplier.resolved(b.Double) != next {
			p, err := s.verifiedPanel(ctx, *c, b.MachineID)
			if err != nil {
				return err
			}
			v, err := subscription.Get(ctx, p, b.Record)
			if err != nil {
				return err
			}
			if v.UUID != b.UUID || !sameIDs(v.InboundIDs, b.IDs) {
				return subscription.ErrDenied
			}
			if err := b.changeRate(counter{v.Up, v.Down}, next); err != nil {
				return err
			}
		}
		b.Multiplier = next
		u.Panels[e.ID] = b
		changed = true
	}
	if changed {
		return s.save(*c)
	}
	return nil
}

// Name, order and rate edits leave the routing graph intact. Acknowledge
// the durable plan without waiting for the user's own proxy to be updated.
func (s *server) saveLinkDetails(c *config, p *linkProfile, edges []linkEdge) (any, error) {
	rates := make(map[string]bool)
	for i := range edges {
		if err := edges[i].cleanName(); err != nil {
			return nil, err
		}
		rates[edges[i].ID] = true
	}
	p.Edges = edges
	if err := s.commitDetails(c, p.ID, rates); err != nil {
		return nil, err
	}
	if len(c.RateChanges) > 0 {
		return jsonObj{"pending": true}, nil
	}
	return true, nil
}

// One atomic save covers every affected profile and its per-user rate jobs.
func (s *server) commitDetails(c *config, profileID string, rates map[string]bool) error {
	changed := make(map[string]bool)
	for _, u := range c.Users {
		if profileID != "" && u.ProfileID != profileID {
			continue
		}
		for _, e := range c.edgesFor(u) {
			if !rates[e.ID] {
				continue
			}
			b, ok := u.Panels[e.ID]
			if !ok {
				return subscription.ErrDenied
			}
			if b.Multiplier.resolved(b.Double) != e.rate() {
				changed[ruleTag(e, u)] = true
			}
		}
	}
	if len(changed) == 0 {
		return s.save(*c)
	}
	c.LinksPending, c.PendingProfile, c.RateChanges = true, profileID, changed
	if err := s.save(*c); err != nil {
		return err
	}
	s.wakeSync()
	return nil
}

func (s *server) wakeSync() {
	select {
	case s.syncRequested <- struct{}{}:
	default:
	}
}

func (s *server) updateRateLimit(ctx context.Context, c *config, u *subscriber, e linkEdge, p *panel.Client, hop bool) error {
	key, id, number := e.ID, e.MachineID, e.InboundID
	if hop {
		key, id, number = e.hop(), e.ExitID, e.TransitID
	}
	b, ok := u.Panels[key]
	if !ok || b.MachineID != id || b.Transit != hop || b.Creating || b.Closing != nil || b.NextRecord != nil || !sameIDs(b.IDs, []int{number}) {
		return subscription.ErrDenied
	}
	v, err := subscription.Get(ctx, p, b.Record)
	if err != nil {
		return err
	}
	if v.UUID != b.UUID || !sameIDs(v.InboundIDs, b.IDs) {
		return subscription.ErrDenied
	}
	if !hop {
		raw := counter{v.Up, v.Down}
		s.rememberUsage(b.Record, raw)
		// Never move the billing boundary after a lost acknowledgement.
		if b.Multiplier != e.rate() {
			prior := b
			if err := b.changeRate(raw, e.rate()); err != nil {
				return err
			}
			u.Panels[key] = b
			if err := s.save(*c); err != nil {
				u.Panels[key] = prior
				return err
			}
		}
	}
	return subscription.UpdateLimit(ctx, p, b.Record, v, u.native(e, key, u.Capped).Total)
}

// Persist each new billing boundary before its write. Completed paths are
// saved with the next boundary, an error, or a bounded progress checkpoint.
func (s *server) applyRateChanges(ctx context.Context, c *config) error {
	panels := make(map[string]*panel.Client)
	failed := make(map[string]error)
	var firstErr error
	completed := 0
	for i := range c.Users {
		u := &c.Users[i]
		for _, e := range c.edgesFor(*u) {
			key := ruleTag(e, *u)
			if !c.RateChanges[key] {
				continue
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			apply := func(id string, hop bool) error {
				if panels[id] == nil && failed[id] == nil {
					panels[id], failed[id] = s.verifiedPanel(ctx, *c, id)
				}
				err := failed[id]
				if err == nil {
					err = s.updateRateLimit(ctx, c, u, e, panels[id], hop)
				}
				if errors.Is(err, context.DeadlineExceeded) {
					failed[id] = err
				}
				if err != nil {
					m, _ := c.machine(id)
					return fmt.Errorf("%s · %w", m.Name, err)
				}
				return nil
			}
			err := apply(e.MachineID, false)
			if err == nil && e.cross() {
				err = apply(e.ExitID, true)
			}
			if err != nil {
				if firstErr == nil {
					firstErr = fmt.Errorf("节点倍率同步失败 · %s · %w", u.Name, err)
				}
				continue
			}
			delete(c.RateChanges, key)
			completed++
			// finishLinkSync commits the last deletion and LinksPending
			// together. An empty queue must never become a topology sync.
			if completed >= linkBatchSize && len(c.RateChanges) != 0 {
				if err := s.save(*c); err != nil {
					return err
				}
				completed = 0
			}
		}
	}
	if firstErr == nil && len(c.RateChanges) != 0 {
		return subscription.ErrDenied
	}
	return firstErr
}

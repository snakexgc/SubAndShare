package main

import (
	"context"
	"math"

	"subandshare/internal/panel"
	"subandshare/internal/subscription"
)

// /clients/list returns both the native client and its traffic record. An
// incomplete response must not silently look like a stopped, unused grant.
// Require both rows to agree and exclude ambiguous owners even if a second
// record is itself malformed. Callers still compare with their own binding.
func pollClientViews(ctx context.Context, p *panel.Client) (map[subscription.Record]subscription.View, error) {
	var rows []struct {
		subscription.Record
		UUID, Flow                    string
		InboundIDs                    []int
		Enable                        *bool
		TotalGB, ExpiryTime           *int64
		TrafficReset                  *string
		Reset, ResetDay, ResetWeekday int
		Traffic                       *struct {
			subscription.Record
			UUID                          string
			Enable                        *bool
			Up, Down, Total, ExpiryTime   *int64
			Reset, ResetDay, ResetWeekday int
		}
	}
	if err := p.Do(ctx, "GET", "/clients/list", nil, &rows); err != nil {
		return nil, err
	}
	emails, subs := make(map[string]int, len(rows)), make(map[string]int, len(rows))
	for _, r := range rows {
		emails[r.Email]++
		subs[r.SubID]++
	}
	views := make(map[subscription.Record]subscription.View, len(rows))
	for _, r := range rows {
		t := r.Traffic
		// 3x-ui 3.12 joins traffic by unique email. Its list endpoint
		// leaves the virtual traffic.subId and traffic.uuid columns blank.
		// Reject conflicting values, and always require the client's own
		// subId and UUID to match the local binding.
		if r.Email == "" || r.SubID == "" || emails[r.Email] != 1 || subs[r.SubID] != 1 ||
			r.UUID == "" || r.Flow == "" || len(r.InboundIDs) == 0 ||
			r.TrafficReset == nil || *r.TrafficReset != "never" || r.Reset != 0 || r.ResetDay != 0 || r.ResetWeekday != 0 ||
			t == nil || t.Email != r.Email || t.SubID != "" && t.SubID != r.SubID || t.UUID != "" && t.UUID != r.UUID ||
			t.Reset != 0 || t.ResetDay != 0 || t.ResetWeekday != 0 ||
			t.Enable == nil || r.Enable == nil || *t.Enable != *r.Enable ||
			t.Total == nil || r.TotalGB == nil || *t.Total != *r.TotalGB || *t.Total < 0 ||
			t.ExpiryTime == nil || r.ExpiryTime == nil || *t.ExpiryTime != *r.ExpiryTime ||
			t.Up == nil || t.Down == nil || *t.Up < 0 || *t.Down < 0 || *t.Up > math.MaxInt64-*t.Down {
			continue
		}
		views[r.Record] = subscription.View{
			Input: subscription.Input{Enable: *r.Enable, Total: *r.TotalGB, ExpiryTime: *r.ExpiryTime, InboundIDs: r.InboundIDs},
			UUID:  r.UUID, Flow: r.Flow, Up: *t.Up, Down: *t.Down,
		}
	}
	return views, nil
}

// These samples live for a single reconciliation. Never use them for a reset,
// a month boundary, a grant change, or the decision to disable a subscriber.
type quotaPanel struct {
	views       map[subscription.Record]subscription.View
	unavailable error // GUID check failed. Do not retry it for every subscriber.
}

func canPollQuota(c config, u subscriber) bool {
	return u.Desired.Enable && u.Pending == "" && (c.PendingInbound != nil || !c.syncing(u))
}

func quotaPanels(c config, month string) map[string]*quotaPanel {
	panels := make(map[string]*quotaPanel)
	for _, u := range c.Users {
		if !canPollQuota(c, u) || u.Month < month || !u.Capped && u.Desired.Total == 0 {
			continue
		}
		for key, b := range u.Panels {
			if b.Creating || b.Closing != nil || b.NextRecord != nil || c.pathRotation(u, linkEdge{ID: key}) != nil ||
				b.Transit && !u.Capped || panels[b.MachineID] != nil {
				continue
			}
			panels[b.MachineID] = &quotaPanel{}
		}
	}
	return panels
}

func (q *quotaPanel) view(b panelBinding) (subscription.View, bool) {
	if q == nil || b.Creating || b.Closing != nil || b.NextRecord != nil {
		return subscription.View{}, false
	}
	v, ok := q.views[b.Record]
	return v, ok && v.UUID == b.UUID && v.Flow == "xtls-rprx-vision" && sameIDs(v.InboundIDs, b.IDs)
}

// Keep retrying failed stops and incomplete rotations. A fully inactive
// subscriber needs no further writes or individual reads this cycle.
func confirmedStopped(c config, u subscriber, samples map[string]*quotaPanel) bool {
	if u.LastError != "" || c.Rotation != nil {
		return false
	}
	for _, b := range u.Panels {
		if v, ok := samples[b.MachineID].view(b); !ok || v.Enable {
			return false
		}
	}
	return true
}

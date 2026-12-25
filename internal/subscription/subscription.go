// Package subscription manages one 3x-ui client within a single panel.
// Its traffic already includes all of that client's local inbounds.
package subscription

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"time"

	"subandshare/internal/panel"
)

type API interface {
	Do(context.Context, string, string, any, any) error
}

type Record struct {
	Email string `json:"email"`
	SubID string `json:"subId"`
}

// Total is in bytes. ExpiryTime is an absolute Unix timestamp in milliseconds.
// Zero means unlimited in either field. Reset scheduling is handled centrally.
type Input struct {
	Total      int64 `json:"total"`
	ExpiryTime int64 `json:"expiryTime"`
	Enable     bool  `json:"enable"`
	InboundIDs []int `json:"inboundIds"`
}

type View struct {
	Input
	UUID string `json:"-"`
	Flow string `json:"-"`
	Up   int64  `json:"up"`
	Down int64  `json:"down"`
}

func (v View) Exhausted() bool {
	return v.Total > 0 && v.Up >= v.Total-v.Down
}

func (v View) Expired() bool {
	return v.ExpiryTime != 0 && v.ExpiryTime <= time.Now().UnixMilli()
}

func (v View) CanShare() bool {
	return v.Enable && !v.Exhausted() && !v.Expired()
}

func (v View) matchesGrant(x Input) bool {
	// A client switched off by the quota job keeps its original grant.
	return (v.Enable == x.Enable || x.Enable && (v.Exhausted() || v.Expired())) &&
		v.Total == x.Total && v.ExpiryTime == x.ExpiryTime &&
		equalIDs(v.InboundIDs, x.InboundIDs)
}

var (
	ErrDenied  = errors.New("订阅不可用或归属不匹配")
	ErrPending = errors.New("面板报告仍有待完成的变更，请检查面板配置")
	ErrPartial = errors.New("面板可能仅完成部分变更，请核对后重试")
	safeID     = regexp.MustCompile(`^[a-zA-Z0-9_@.~+-]+$`)
	validUUID  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
)

const visionFlow = "xtls-rprx-vision"

func NewUUID() string {
	var id [16]byte
	rand.Read(id[:])
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}

func (x Input) Validate() error {
	if x.Total < 0 || x.ExpiryTime < 0 {
		return errors.New("流量和到期时间不能为负数")
	}
	if len(x.InboundIDs) == 0 {
		return errors.New("请至少选择一个入站")
	}
	seen := make(map[int]bool, len(x.InboundIDs))
	for _, id := range x.InboundIDs {
		if id <= 0 || seen[id] {
			return errors.New("入站编号应为不重复的正整数")
		}
		seen[id] = true
	}
	return nil
}

type client struct {
	Record
	UUID         string `json:"uuid,omitempty"`
	Flow         string `json:"flow,omitempty"`
	Total        int64  `json:"totalGB"`
	ExpiryTime   int64  `json:"expiryTime"`
	Enable       bool   `json:"enable"`
	LimitHwid    int    `json:"limitHwid,omitempty"`
	TrafficReset string `json:"trafficReset"`
}

type owner struct {
	ExternalLinks []json.RawMessage `json:"externalLinks"`
	Client        client            `json:"client"`
	InboundIDs    []int             `json:"inboundIds"`
}

// A native subId is not a unique key. Never select the first of multiple
// records, even if one matches: /subLinks would return the other users too.
func lookup(ctx context.Context, a API, r Record) (owner, error) {
	for _, id := range []string{r.Email, r.SubID} {
		if id == "." || id == ".." || !safeID.MatchString(id) {
			return owner{}, ErrDenied
		}
	}
	var rows []owner
	err := a.Do(ctx, "GET", "/clients/get/subId/"+r.SubID, nil, &rows)
	if errors.Is(err, panel.ErrNotFound) {
		// Distinguish a genuinely absent record from an email that has
		// changed owner or subId. HTTP 404 is not a missing record.
		err = a.Do(ctx, "GET", "/clients/get?email="+url.QueryEscape(r.Email), nil, nil)
		if err == nil {
			return owner{}, ErrDenied
		}
	}
	if err != nil {
		return owner{}, err
	}
	if len(rows) != 1 || rows[0].Client.Record != r {
		return owner{}, ErrDenied
	}
	// A panel-side schedule can silently erase usage or reactivate a
	// quota-disabled client. Reject it before any reads or writes by email.
	if cycle := rows[0].Client.TrafficReset; cycle != "" && cycle != "never" {
		return owner{}, ErrDenied
	}
	return rows[0], nil
}

func Get(ctx context.Context, a API, r Record) (View, error) {
	o, err := lookup(ctx, a, r)
	if err != nil {
		return View{}, err
	}
	return o.view(ctx, a)
}

func (o owner) view(ctx context.Context, a API) (View, error) {
	c := o.Client
	var t struct {
		Record
		Up, Down, Total, ExpiryTime int64
		Enable                      bool
	}
	if err := a.Do(ctx, "GET", "/clients/traffic/"+c.Email, nil, &t); err != nil {
		return View{}, err
	}
	if t.Record != c.Record || t.Up < 0 || t.Down < 0 || t.Up > math.MaxInt64-t.Down || c.Total < 0 {
		return View{}, ErrDenied
	}
	v := View{
		Input: Input{Total: c.Total, ExpiryTime: c.ExpiryTime, Enable: c.Enable && t.Enable, InboundIDs: o.InboundIDs},
		UUID:  c.UUID, Flow: c.Flow,
		Up: t.Up, Down: t.Down,
	}
	// Fail closed if the counter used by the enforcement job and the
	// account disagree. The enforcement job can switch off the traffic
	// row between the two GETs when a quota or expiry is reached.
	quotaStop := c.Enable && !t.Enable && (v.Exhausted() || v.Expired())
	if t.Total != c.Total || t.ExpiryTime != c.ExpiryTime || (t.Enable != c.Enable && !quotaStop) {
		return View{}, ErrPartial
	}
	return v, nil
}

func Update(ctx context.Context, a API, r Record, x Input) error {
	return save(ctx, a, r, x, false, "")
}

// UpdateLimit changes only the quota on a verified, existing grant. Never
// detach, re-create, or re-enable a client while changing its billing rate.
func UpdateLimit(ctx context.Context, a API, r Record, before View, total int64) error {
	if total < 0 || !safeID.MatchString(r.Email) || before.UUID == "" || len(before.InboundIDs) != 1 {
		return ErrDenied
	}
	if before.Total == total {
		return nil
	}
	patch := map[string]any{"totalGB": total}
	if !before.Enable && before.Exhausted() {
		// An exhausted traffic row may be off while its client is still on.
		patch["enable"] = false
	}
	var reply struct{ NodePending bool }
	if err := a.Do(ctx, "POST", "/clients/update?email="+url.QueryEscape(r.Email), patch, &reply); err != nil {
		return fmt.Errorf("%w (%w)", ErrPartial, err)
	}
	v, err := Get(ctx, a, r)
	if err != nil {
		return fmt.Errorf("%w (%w)", ErrPartial, err)
	}
	want := before.Input
	want.Total = total
	if v.UUID != before.UUID || v.Flow != before.Flow || !v.matchesGrant(want) {
		return ErrPartial
	}
	if reply.NodePending {
		return ErrPending
	}
	return nil
}

// Ensure uses the identity persisted before the first write, including on a
// retry after a lost reply. The API writes "id" but reports it as "uuid".
func Ensure(ctx context.Context, a API, r Record, x Input, uuid string) error {
	if !validUUID.MatchString(uuid) {
		return ErrDenied
	}
	return save(ctx, a, r, x, true, uuid)
}

func save(ctx context.Context, a API, r Record, x Input, create bool, uuid string) error {
	if err := x.Validate(); err != nil {
		return err
	}
	o, err := lookup(ctx, a, r)
	missing := errors.Is(err, panel.ErrNotFound)
	if err != nil && !(create && missing) {
		return err
	}
	pending := false
	post := func(path string, body any) error {
		var reply struct {
			NodePending bool `json:"nodePending"`
		}
		if err := a.Do(ctx, "POST", "/clients/"+path, body, &reply); err != nil {
			return fmt.Errorf("%w (%w)", ErrPartial, err)
		}
		pending = pending || reply.NodePending
		return nil
	}
	if missing {
		c := client{Record: r, Total: x.Total, ExpiryTime: x.ExpiryTime, Enable: x.Enable, TrafficReset: "never", Flow: visionFlow}
		payload := struct {
			client
			ID string `json:"id"`
		}{c, uuid}
		if err := post("add", map[string]any{"client": payload, "inboundIds": x.InboundIDs}); err != nil {
			return err
		}
	} else {
		if create && o.Client.UUID != uuid {
			return ErrDenied
		}
		// Detach keeps the client and its usage. Revoke removed grants
		// before enabling an account, then add only the missing grants.
		change := func(action string, ids []int) error {
			if len(ids) == 0 {
				return nil
			}
			return post(r.Email+"/"+action, map[string][]int{"inboundIds": ids})
		}
		if err := change("detach", difference(o.InboundIDs, x.InboundIDs)); err != nil {
			return err
		}
		// Resend limits even on retry: a previous failure may have left
		// some of the attached inbounds out of sync with the client row.
		patch := map[string]any{"totalGB": x.Total, "expiryTime": x.ExpiryTime, "enable": x.Enable,
			"trafficReset": "never"}
		if create {
			patch["flow"] = visionFlow
		}
		if err := post("update?email="+url.QueryEscape(r.Email), patch); err != nil {
			return err
		}
		if err := change("attach", difference(x.InboundIDs, o.InboundIDs)); err != nil {
			return err
		}
	}
	v, err := Get(ctx, a, r)
	if err != nil {
		return fmt.Errorf("%w (%w)", ErrPartial, err)
	}
	if !v.matchesGrant(x) || create && (v.UUID != uuid || v.Flow != visionFlow) {
		return ErrPartial
	}
	if pending {
		return ErrPending
	}
	return nil
}

// Rotate retains the email that 3x-ui uses for routing and traffic. Commit
// both native credentials in one partial update, never delete/re-add a user.
func Rotate(ctx context.Context, a API, old, next Record, uuid string) error {
	if old.Email != next.Email || old.SubID == next.SubID || !validUUID.MatchString(uuid) ||
		!safeID.MatchString(next.SubID) || next.SubID == "." || next.SubID == ".." {
		return ErrDenied
	}
	o, err := lookup(ctx, a, old)
	if errors.Is(err, ErrDenied) {
		// Already committed before we lost the reply or persisted progress.
		v, e := Get(ctx, a, next)
		if e == nil && v.UUID == uuid && v.Flow == visionFlow {
			return nil
		}
		return err
	}
	if err != nil {
		return err
	}
	if o.Client.UUID == uuid {
		return ErrDenied
	}
	patch := map[string]string{"id": uuid, "subId": next.SubID, "flow": visionFlow}
	var reply struct{ NodePending bool }
	if err := a.Do(ctx, "POST", "/clients/update?email="+url.QueryEscape(old.Email), patch, &reply); err != nil {
		return fmt.Errorf("%w (%w)", ErrPartial, err)
	}
	v, err := Get(ctx, a, next)
	if err != nil {
		return fmt.Errorf("%w (%w)", ErrPartial, err)
	}
	if v.UUID != uuid || v.Flow != visionFlow || !equalIDs(v.InboundIDs, o.InboundIDs) {
		return ErrPartial
	}
	if reply.NodePending {
		return ErrPending
	}
	return nil
}

func difference(a, b []int) []int {
	seen := make(map[int]bool, len(b))
	for _, id := range b {
		seen[id] = true
	}
	var out []int
	for _, id := range a {
		if !seen[id] {
			out = append(out, id)
		}
	}
	return out
}

func equalIDs(a, b []int) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// Reset is never automatically retried. A successful reset can re-enable a
// depleted user and new connections can start accruing traffic immediately.
func Reset(ctx context.Context, a API, r Record) error {
	if _, err := lookup(ctx, a, r); err != nil {
		return err
	}
	if err := a.Do(ctx, "POST", "/clients/resetTraffic/"+r.Email, nil, nil); err != nil {
		return fmt.Errorf("%w (%w)", ErrPartial, err)
	}
	return nil
}

func Delete(ctx context.Context, a API, r Record) error {
	if _, err := lookup(ctx, a, r); err != nil {
		if errors.Is(err, panel.ErrNotFound) {
			return nil
		}
		return err
	}
	if err := a.Do(ctx, "POST", "/clients/del?email="+url.QueryEscape(r.Email), nil, nil); err != nil {
		return fmt.Errorf("%w (%w)", ErrPartial, err)
	}
	if _, err := lookup(ctx, a, r); !errors.Is(err, panel.ErrNotFound) {
		return ErrPartial
	}
	return nil
}

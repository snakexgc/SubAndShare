package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"subandshare/internal/panel"
	"subandshare/internal/subscription"
)

type userPolicy struct {
	Total      int64 `json:"total"`
	ExpiryTime int64 `json:"expiryTime"`
	Enable     bool  `json:"enable"`
	Monthly    bool  `json:"monthly"`
}

type userInput struct{ userPolicy }

func newRecord() subscription.Record {
	return subscription.Record{Email: "sas_" + random(12), SubID: random(16)}
}

func (c config) checkDisplayName(name, userID, inviteID string) error {
	if !validUsername(name) {
		return errors.New("请填写 1 至 64 个字符的显示名称，不能包含控制字符")
	}
	for _, u := range c.Users {
		if u.ID != userID && strings.EqualFold(name, u.Name) {
			return errors.New("显示名称已被使用")
		}
	}
	for _, inv := range c.Invites {
		if inv.UserID == "" && inv.ID != inviteID && !inv.expired() && strings.EqualFold(name, inv.Name) {
			return errors.New("显示名称已被使用")
		}
	}
	return nil
}

func newSubscriber(a portalAccount, name, profileID string, policy userPolicy) subscriber {
	return subscriber{ID: random(8), Key: random(24), Account: a, Name: name, ProfileID: profileID,
		Desired: policy, Panels: map[string]panelBinding{}, Month: monthNow(), Pending: "创建"}
}

func (s *server) user(ctx context.Context, c *config, action string, body []byte) (any, error) {
	var f struct {
		ID, Name, ProfileID string
		Input               userInput
		accountInput
	}
	if json.Unmarshal(body, &f) != nil {
		return nil, errors.New("无效用户参数")
	}
	idx := slices.IndexFunc(c.Users, func(u subscriber) bool { return u.ID == f.ID })
	if c.LinksPending && (idx < 0 || !c.independentOfRotation(c.Users[idx]) ||
		f.ProfileID != "" && f.ProfileID != c.Users[idx].ProfileID) {
		return nil, errors.New("请先完成该用户关联的链路同步")
	}
	creating := action == "userSave" && f.ID == ""
	var u subscriber
	if creating {
		if !f.ForAdmin {
			return nil, errors.New("请通过邀请链接注册普通用户")
		}
		a, err := c.newAccount(f.accountInput)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(f.Name) == "" {
			f.Name = a.Username
		}
		u = newSubscriber(a, strings.TrimSpace(f.Name), defaultProfile, f.Input.userPolicy)
		idx = len(c.Users)
	} else if idx >= 0 {
		u = c.Users[idx]
	} else {
		return nil, errors.New("未找到用户")
	}
	if !creating && u.Pending != "" && action != "userRetry" {
		return nil, errors.New("请先重试待处理任务")
	}
	for i, v := range c.Users {
		if i != idx && v.Pending != "" {
			return nil, errors.New("请先完成其他用户待处理的任务")
		}
	}
	switch action {
	case "userRotate":
		return true, s.replaceSubscriptionLink(ctx, c, idx)
	case "userReset":
		if !u.Desired.Enable {
			return nil, errors.New("请先启用用户")
		}
		u.beginReset()
	case "userDelete":
		c.cancelBindingInvite(u.ID)
		u.Pending = "删除"
	case "userRetry":
		if u.Pending == "" {
			return nil, errors.New("没有待重试的任务")
		}
		if u.Pending == "重置" {
			u.ResetInFlight = ""
		}
	case "userSave":
		name := strings.TrimSpace(f.Name)
		if err := c.checkDisplayName(name, u.ID, ""); err != nil {
			return nil, err
		}
		if f.ProfileID == "" {
			f.ProfileID = u.ProfileID
		}
		if c.profile(f.ProfileID) == nil {
			return nil, errors.New("请选择有效的链路规则")
		}
		if f.Input.Total < 0 || f.Input.ExpiryTime < 0 {
			return nil, errors.New("流量和到期时间不能为负数")
		}
		// Display names never reach the panel. Do not publish a pending
		// task (which temporarily revokes the feed) for a local edit.
		if !creating && u.Desired == f.Input.userPolicy && u.ProfileID == f.ProfileID {
			revoked := false
			if u.Name != name {
				before := len(c.Invites)
				c.cancelBindingInvite(u.ID)
				revoked = len(c.Invites) != before
				c.Users[idx].Name = name
				if err := s.save(*c); err != nil {
					return nil, err
				}
			}
			return jsonObj{"id": u.ID, "local": true, "name": name, "inviteRevoked": revoked}, nil
		}
		if !creating && f.Input.Enable {
			usage, err := s.currentUsage(ctx, *c, u)
			if err != nil {
				return nil, err
			}
			u.Capped = usage.spent(f.Input.Total)
			// Re-enabling a user or changing cycles preserves the quota
			// counters, including any usage from previous months.
			if month := monthNow(); u.Month < month && (!u.Desired.Enable || f.Input.Monthly != u.Desired.Monthly) {
				u.Month, u.MonthBase = month, usage.Up+usage.Down
			}
		}
		if !creating {
			c.cancelBindingInvite(u.ID)
			u.Name, u.Desired, u.Pending = name, f.Input.userPolicy, "更新"
		}
		u.ProfileID = f.ProfileID
	default:
		return nil, errors.New("未知操作")
	}
	u.LastError = ""
	if creating {
		c.Users = append(c.Users, u)
	} else {
		c.Users[idx] = u
	}
	if err := s.save(*c); err != nil {
		return nil, err
	}
	if u.Pending == "删除" || !u.Desired.Enable {
		s.auth.revoke(roleUser, u.ID)
	}
	if err := s.finishUser(ctx, c, idx); err != nil {
		return nil, err
	}
	if action == "userSave" {
		return jsonObj{"id": u.ID}, nil
	}
	return true, nil
}

func planIdentity(b *panelBinding) {
	next := b.Record
	next.SubID = random(16)
	b.NextRecord, b.NextUUID = &next, subscription.NewUUID()
}

func (b *panelBinding) commitIdentity() {
	b.Record, b.UUID, b.NextRecord, b.NextUUID = *b.NextRecord, b.NextUUID, nil, ""
}

// Only an explicit member/rotate or userRotate replaces the subscription token.
// Save it with every planned identity before contacting the first panel.
func (s *server) replaceSubscriptionLink(ctx context.Context, c *config, i int) error {
	u := &c.Users[i]
	if c.LinksPending && !c.independentOfRotation(*u) || slices.ContainsFunc(c.Users, func(u subscriber) bool { return u.Pending != "" }) {
		return errors.New("请先完成待处理的同步任务")
	}
	if !u.Desired.Enable {
		return errors.New("请先启用用户")
	}
	u.Pending, u.Key = "轮换", random(24)
	for key, b := range u.Panels {
		planIdentity(&b)
		b.Outbound = nil
		u.Panels[key] = b
	}
	if err := s.save(*c); err != nil {
		return err
	}
	return s.finishUser(ctx, c, i)
}

// Revoke old identities independently across panels. Serialize writes within
// each panel and only mutate the shared plan after all workers have stopped.
func (s *server) stageLinkReplacement(ctx context.Context, c *config, u *subscriber) error {
	keys := slices.Sorted(maps.Keys(u.Panels))
	byPanel := make(map[string][]int)
	for i, key := range keys {
		id := u.Panels[key].MachineID
		byPanel[id] = append(byPanel[id], i)
	}
	errs := make([]error, len(keys))
	var wg sync.WaitGroup
	for id, indices := range byPanel {
		wg.Go(func() {
			p, err := s.verifiedPanel(ctx, *c, id)
			for _, i := range indices {
				errs[i] = err
				if err == nil {
					errs[i] = pauseAndRotate(ctx, p, u.Panels[keys[i]])
				}
			}
		})
	}
	wg.Wait()
	var firstErr error
	for i, key := range keys {
		b := u.Panels[key]
		if errs[i] != nil {
			if firstErr == nil {
				m, _ := c.machine(b.MachineID)
				firstErr = fmt.Errorf("%s：%w", m.Name, errs[i])
			}
		} else if b.NextRecord != nil {
			b.commitIdentity()
			u.Panels[key] = b
		}
	}
	if err := s.save(*c); err != nil {
		return err
	}
	return firstErr
}

// A lost reply may leave the new identity on the panel but the old one in
// the vault. Verify the UUID and attachment before touching either record.
func pauseAndRotate(ctx context.Context, p *panel.Client, b panelBinding) error {
	v, committed, err := rotationClientView(ctx, p, b)
	if err != nil {
		return err
	}
	// Quota enforcement can disable just the traffic row on a live client.
	if v.Enable || !committed && (v.Exhausted() || v.Expired()) {
		r := b.Record
		if committed && b.NextRecord != nil {
			r = *b.NextRecord
		}
		v.Enable = false
		if err := subscription.Update(ctx, p, r, v.Input); err != nil {
			return err
		}
	}
	if committed {
		return nil
	}
	return subscription.Rotate(ctx, p, b.Record, *b.NextRecord, b.NextUUID)
}

func (s *server) finishUser(ctx context.Context, c *config, i int) error {
	// Rebuild shared panel templates from all assignments, but only stage
	// credentials for the user with the durable pending task.
	err := s.applyLinks(ctx, c)
	if err != nil && i < len(c.Users) && c.Users[i].Pending != "" {
		return s.taskError(c, &c.Users[i], err)
	}
	return err
}

func (s *server) taskError(c *config, u *subscriber, err error) error {
	u.LastError = err.Error()
	if e := s.save(*c); e != nil {
		return e
	}
	return fmt.Errorf("%w%s任务。%w", errSaved, u.Pending, err)
}

func (s *server) putBinding(ctx context.Context, c *config, u *subscriber, key string, x subscription.Input, progress *linkProgress, resumed bool) error {
	b := u.Panels[key]
	p, err := progress.client(ctx, s, *c, b.MachineID)
	if err != nil {
		return err
	}
	if resumed {
		// A checkpoint proves this entry was enabled once, but the panel
		// might have changed during the interruption.
		if progress.resumed == nil {
			progress.resumed = make(map[string]*quotaPanel)
		}
		q := progress.resumed[b.MachineID]
		if q == nil {
			q = new(quotaPanel)
			q.views, _ = pollClientViews(ctx, p)
			progress.resumed[b.MachineID] = q
		}
		if v, ok := q.view(b); ok && v.Enable == x.Enable && v.Total == x.Total && v.ExpiryTime == x.ExpiryTime {
			return nil
		}
	}
	if b.NextRecord != nil {
		if err = subscription.Rotate(ctx, p, b.Record, *b.NextRecord, b.NextUUID); err != nil {
			return err
		}
		b.commitIdentity()
		u.Panels[key] = b
		if err = s.save(*c); err != nil {
			return err
		}
	}
	if err = subscription.Ensure(ctx, p, b.Record, x, b.UUID); err != nil {
		return err
	}
	b.Creating = false
	u.Panels[key] = b
	// applyLinks checkpoints successful ensures in bounded batches. The
	// intended identity is already durable and safe to verify on replay.
	return nil
}

func (s *server) retire(ctx context.Context, c *config, u *subscriber, key string, b panelBinding, deleting bool) error {
	p, err := s.verifiedPanel(ctx, *c, b.MachineID)
	if err != nil {
		return err
	}
	if b.NextRecord != nil {
		if v, e := subscription.Get(ctx, p, *b.NextRecord); e == nil && v.UUID == b.NextUUID {
			b.commitIdentity()
			u.Panels[key] = b
			if err = s.save(*c); err != nil {
				return err
			}
		}
	}
	carried := u.Carried
	if !deleting && b.Closing == nil {
		v, err := subscription.Get(ctx, p, b.Record)
		if errors.Is(err, panel.ErrNotFound) && b.Creating {
			delete(u.Panels, key)
			return s.save(*c)
		}
		if err != nil {
			return err
		}
		if v.Enable {
			v.Enable = false
			if err = subscription.Update(ctx, p, b.Record, v.Input); err != nil {
				return err
			}
			v, err = subscription.Get(ctx, p, b.Record)
			if err != nil {
				return err
			}
		}
		b.Closing = &counter{v.Up, v.Down}
		if !u.addUsage(&carried, key, *b.Closing) {
			return errors.New("流量计数异常")
		}
		u.Panels[key] = b
		if err = s.save(*c); err != nil {
			return err
		}
	} else if !deleting && !u.addUsage(&carried, key, *b.Closing) {
		return errors.New("流量计数异常")
	}
	if err = subscription.Delete(ctx, p, b.Record); err != nil {
		return err
	}
	u.Carried = carried
	delete(u.Panels, key)
	return s.save(*c)
}

func monthNow() string { return time.Now().Format("2006-01") }

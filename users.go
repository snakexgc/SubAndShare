package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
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

func (p userPolicy) native(ids []int, capped bool) subscription.Input {
	return subscription.Input{Total: p.Total, ExpiryTime: p.ExpiryTime, Enable: p.Enable && !capped, InboundIDs: ids}
}

func newRecord() subscription.Record {
	return subscription.Record{Email: "sas_" + random(12), SubID: random(16)}
}

func (s *server) user(ctx context.Context, c *config, action string, body []byte) (any, error) {
	var f struct {
		ID, Name string
		Input    userInput
		accountInput
	}
	if json.Unmarshal(body, &f) != nil {
		return nil, errors.New("无效用户参数")
	}
	if c.LinksPending {
		return nil, errors.New("请先完成链路同步")
	}
	idx := slices.IndexFunc(c.Users, func(u subscriber) bool { return u.ID == f.ID })
	creating := action == "userSave" && f.ID == ""
	var u subscriber
	if creating {
		a, err := c.newAccount(f.accountInput)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(f.Name) == "" {
			f.Name = a.Username
		}
		u = subscriber{ID: random(8), Key: random(24), Account: a, Panels: map[string]panelBinding{}}
		idx = len(c.Users)
	} else if idx >= 0 {
		u = c.Users[idx]
	} else {
		return nil, errors.New("未找到用户")
	}
	if u.Pending != "" && action != "userRetry" {
		return nil, errors.New("请先重试待处理任务")
	}
	for i, v := range c.Users {
		if i != idx && v.Pending != "" {
			return nil, errors.New("请先完成其他用户待处理的任务")
		}
	}
	switch action {
	case "userRotate":
		return true, s.rotateUser(ctx, c, idx, true)
	case "userReset":
		if !u.Desired.Enable {
			return nil, errors.New("请先启用用户")
		}
		u.beginReset()
	case "userDelete":
		u.Pending = "删除"
	case "userRetry":
		if u.Pending == "" {
			return nil, errors.New("没有待重试的任务")
		}
	case "userSave":
		name := strings.TrimSpace(f.Name)
		if name == "" || len([]rune(name)) > 64 {
			return nil, errors.New("请填写 1 至 64 个字符的用户名称")
		}
		for i, v := range c.Users {
			if i != idx && strings.EqualFold(name, v.Name) {
				return nil, errors.New("用户名称已存在")
			}
		}
		if f.Input.Total < 0 || f.Input.ExpiryTime < 0 {
			return nil, errors.New("流量和到期时间不能为负数")
		}
		if !creating && f.Input.Enable {
			usage, err := s.currentUsage(ctx, *c, u)
			if err != nil {
				return nil, err
			}
			u.Capped = usage.spent(f.Input.Total)
		}
		if creating || f.Input.Monthly != u.Desired.Monthly || !u.Desired.Enable {
			u.Month = monthNow()
		}
		u.Name, u.Desired, u.Pending = name, f.Input.userPolicy, "更新"
		if creating {
			u.Pending = "创建"
		}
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

func planRotation(u *subscriber, changeLink bool) {
	u.Pending = "轮换"
	if changeLink {
		u.Key = random(24)
	}
	for key, b := range u.Panels {
		next := b.Record
		next.SubID = random(16)
		b.NextRecord, b.NextUUID = &next, subscription.NewUUID()
		b.Outbound = nil
		u.Panels[key] = b
	}
}

func (s *server) rotateUser(ctx context.Context, c *config, i int, changeLink bool) error {
	if c.LinksPending || slices.ContainsFunc(c.Users, func(u subscriber) bool { return u.Pending != "" }) {
		return errors.New("请先完成待处理的同步任务")
	}
	if !c.Users[i].Desired.Enable {
		return errors.New("请先启用用户")
	}
	planRotation(&c.Users[i], changeLink)
	if err := s.save(*c); err != nil {
		return err
	}
	return s.finishUser(ctx, c, i)
}

func (s *server) finishUser(ctx context.Context, c *config, i int) error {
	// All native templates are compiled from the single shared topology.
	// Only the user with a durable pending task has credentials changed.
	err := s.applyLinks(ctx, c)
	if err != nil && i < len(c.Users) {
		return s.taskError(c, &c.Users[i], err)
	}
	return err
}

func (s *server) taskError(c *config, u *subscriber, err error) error {
	u.LastError = err.Error()
	if e := s.save(*c); e != nil {
		return e
	}
	return fmt.Errorf("已保留%s任务，可重试。%w", u.Pending, err)
}

func (s *server) putBinding(ctx context.Context, c *config, u *subscriber, key string, x subscription.Input) error {
	b := u.Panels[key]
	p, err := s.verifiedPanel(ctx, *c, b.MachineID)
	if err != nil {
		return err
	}
	if b.NextRecord != nil {
		if err = subscription.Rotate(ctx, p, b.Record, *b.NextRecord, b.NextUUID); err != nil {
			return err
		}
		b.Record, b.UUID, b.NextRecord, b.NextUUID = *b.NextRecord, b.NextUUID, nil, ""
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
	return s.save(*c)
}

func (s *server) retire(ctx context.Context, c *config, u *subscriber, key string, b panelBinding, deleting bool) error {
	p, err := s.verifiedPanel(ctx, *c, b.MachineID)
	if err != nil {
		return err
	}
	if b.NextRecord != nil {
		if v, e := subscription.Get(ctx, p, *b.NextRecord); e == nil && v.UUID == b.NextUUID {
			b.Record, b.UUID, b.NextRecord, b.NextUUID = *b.NextRecord, b.NextUUID, nil, ""
			u.Panels[key] = b
			if err = s.save(*c); err != nil {
				return err
			}
		}
	}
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
		u.Panels[key] = b
		if err = s.save(*c); err != nil {
			return err
		}
	}
	if err = subscription.Delete(ctx, p, b.Record); err != nil {
		return err
	}
	if !deleting && !u.addUsage(&u.Carried, key, *b.Closing) {
		return errors.New("流量计数异常")
	}
	delete(u.Panels, key)
	return s.save(*c)
}

func monthNow() string { return time.Now().Format("2006-01") }

package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"subandshare/internal/outbound"
)

// Distinguish an accepted edit from a validation error. The UI can dismiss
// the form after an accepted edit without inviting a second create or reset.
var errSaved = errors.New("修改已保存，后台将自动重试")

func (c config) pendingWork() bool {
	return c.LinksPending || slices.ContainsFunc(c.Users, func(u subscriber) bool { return u.Pending != "" })
}

func (c config) hasPending() bool {
	return len(c.PendingApply) > 0 || c.pendingWork()
}

// A previous task may have completed on the panel since the last request.
// A failure here belongs to that task, not to the new, still unsaved form.
func (s *server) beforeEdit(ctx context.Context, c *config) error {
	if c.pendingWork() {
		if len(c.RateChanges) > 0 {
			return errors.New("正在后台同步节点倍率，请稍后再修改")
		}
		if c.Rotation != nil {
			return errors.New("快速轮换尚未完成，后台会自动补齐")
		}
		if err := s.finishWork(ctx, c); err != nil {
			return fmt.Errorf("上次同步尚未完成，本次修改未提交。%v", err)
		}
	}
	return nil
}

// Called under the write lock. A verified template write may still have
// failed to reach the running core. Reapply the latest template, never replay
// the original create, rename or delete request.
func (s *server) applyPanel(ctx context.Context, c *config, id string) error {
	if !slices.Contains(c.PendingApply, id) {
		c.PendingApply = append(c.PendingApply, id)
		if err := s.save(*c); err != nil {
			return err
		}
	}
	p, err := s.verifiedPanel(ctx, *c, id)
	if err == nil {
		err = outbound.ApplyCurrent(ctx, p)
	}
	if err != nil {
		m, _ := c.machine(id)
		return fmt.Errorf("%s：%w应用配置。%w", m.Name, errSaved, err)
	}
	c.PendingApply = slices.DeleteFunc(c.PendingApply, func(v string) bool { return v == id })
	return s.save(*c)
}

// Always work from a fresh snapshot under the same lock as interactive edits.
func (s *server) retryPending(ctx context.Context) {
	s.write.Lock()
	defer s.write.Unlock()
	c, err := s.load()
	if err != nil || !c.hasPending() || ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	_ = s.resumePending(ctx, &c)
}

func (s *server) resumePending(ctx context.Context, c *config) error {
	var failures []error
	// Link writes also apply any outstanding reloads on the same panels.
	// An unrelated offline server must not stall a user's credentials.
	if err := s.finishWork(ctx, c); err != nil {
		failures = append(failures, err)
	}
	for _, id := range slices.Clone(c.PendingApply) {
		if slices.Contains(c.LinkMachines, id) || c.Rotation != nil && c.Rotation.Apply[id] {
			continue
		}
		if err := s.applyPanel(ctx, c, id); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (s *server) finishWork(ctx context.Context, c *config) error {
	if c.Rotation != nil {
		err := s.resumeRotation(ctx, c)
		if err != nil {
			return err
		}
		// An unrelated, fully rotated user may have a quota reset of
		// their own in progress. Resume it without starting a global sync.
		for i, u := range c.Users {
			if u.Pending != "" {
				return s.finishUser(ctx, c, i)
			}
		}
		return nil
	}
	if c.LinksPending {
		return s.finishLinkSync(ctx, c)
	}
	for i, u := range c.Users {
		if u.Pending != "" {
			return s.finishUser(ctx, c, i)
		}
	}
	return nil
}

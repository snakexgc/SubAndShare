package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"sync"

	"subandshare/internal/inbound"
)

type rotationItem struct {
	MachineID string `json:"machineId"`
	ID        int    `json:"id"`
	Version   string `json:"version"`
}

type rotationRequest struct {
	Items []rotationItem `json:"items"`
	Retry bool           `json:"retry,omitempty"`
}

type rotationResult struct {
	MachineID string `json:"machineId"`
	ID        int    `json:"id"`
	Status    string `json:"status"`
	Message   string `json:"message"`
	Expected  string `json:"expected,omitempty"`
}

type rotationReport struct {
	Results      []rotationResult `json:"results"`
	UsersPending bool             `json:"usersPending,omitempty"`
}

func (s *server) rotate(ctx context.Context, c config, raw []byte, verifyOnly bool) (rotationReport, error) {
	var f rotationRequest
	if json.Unmarshal(raw, &f) != nil || len(f.Items) == 0 {
		return rotationReport{}, errors.New("请刷新并确认要轮换的入站")
	}
	// Validate the whole batch before a single write. Keep request order
	// even though unrelated panels can be updated concurrently.
	seen := map[inboundRef]bool{}
	groups := map[string][]int{}
	results := make([]rotationResult, len(f.Items))
	for i, item := range f.Items {
		k := inboundRef{item.MachineID, item.ID}
		if k.MachineID == "" || k.ID <= 0 || seen[k] || len(item.Version) != 64 {
			return rotationReport{}, errors.New("轮换列表无效，请刷新入站")
		}
		if _, err := hex.DecodeString(item.Version); err != nil {
			return rotationReport{}, errors.New("入站版本无效，请刷新入站")
		}
		seen[k] = true
		results[i] = rotationResult{MachineID: k.MachineID, ID: k.ID}
		if _, ok := c.machine(k.MachineID); !ok {
			results[i].Status, results[i].Message = "skipped", "服务器已移除"
			continue
		}
		groups[k.MachineID] = append(groups[k.MachineID], i)
	}
	// The API serializes mutations. Block subscriptions that span a rotation.
	if !verifyOnly {
		if c.LinksPending || slices.ContainsFunc(c.Users, func(u subscriber) bool { return u.Pending != "" }) {
			return rotationReport{}, errors.New("请先完成当前同步任务")
		}
		s.keyEpoch.Add(1)
		defer s.keyEpoch.Add(1)
		if !f.Retry && len(c.Users) > 0 && len(groups) > 0 {
			for i := range c.Users {
				planRotation(&c.Users[i], false)
			}
			c.LinksPending = true
			if err := s.save(c); err != nil {
				return rotationReport{}, err
			}
		}
	}
	var wg sync.WaitGroup
	for machineID, indexes := range groups {
		wg.Go(func() {
			s.rotatePanel(ctx, c, machineID, indexes, f.Items, results, verifyOnly)
		})
	}
	wg.Wait()
	if !verifyOnly {
		if c.LinksPending || slices.ContainsFunc(results, func(r rotationResult) bool { return r.Expected != "" }) {
			if err := s.syncAllLinks(ctx, &c); err != nil {
				for i := range results {
					if results[i].Status == "ok" {
						results[i].Status = "pending"
						results[i].Message = "入站已轮换，用户身份同步待完成，请在链路规则重新同步"
					}
				}
			}
		}
	} else if c.LinksPending {
		for i := range results {
			if results[i].Status == "ok" {
				results[i].Status = "pending"
				results[i].Message = "用户身份同步待完成，请在链路规则重新同步"
			}
		}
	}
	return rotationReport{Results: results, UsersPending: c.LinksPending}, nil
}

func (s *server) rotatePanel(ctx context.Context, c config, machineID string, indexes []int, items []rotationItem, results []rotationResult, verifyOnly bool) {
	p, err := s.verifiedPanel(ctx, c, machineID)
	var list []inbound.Summary
	if err == nil {
		list, err = inbound.List(ctx, p)
	}
	if err != nil {
		for _, i := range indexes {
			x := &results[i]
			if verifyOnly {
				// A failed check must never offer a blind write retry.
				x.Status, x.Message, x.Expected = "pending", "暂时无法核对。"+err.Error(), items[i].Version
			} else {
				x.Status, x.Message = "failed", "未写入。"+err.Error()
			}
		}
		return
	}
	rows := map[int]inbound.Summary{}
	for _, row := range list {
		if row.NodeID == 0 {
			rows[row.ID] = row
		}
	}
	pending := map[int]*rotationResult{}
	for _, i := range indexes {
		x := &results[i]
		row, found := rows[x.ID]
		version := items[i].Version
		switch {
		case !found || !row.CanRotate():
			x.Status, x.Message = "skipped", "本地入站已移除或配置不支持轮换"
		case verifyOnly:
			x.Expected = version
			if row.Rotation == version {
				x.Status, x.Message = "ok", "已核对"
			} else {
				x.Status, x.Message = "pending", "尚未核对到新参数"
			}
		case row.Rotation != version:
			x.Status, x.Message = "skipped", "入站已变化，未重复轮换"
		case ctx.Err() != nil:
			x.Status, x.Message = "failed", "本次任务超时，尚未写入"
		default:
			expected, err := inbound.RotateReality(ctx, p, row)
			if expected == "" {
				x.Status, x.Message = "failed", err.Error()
				continue
			}
			x.Expected, x.Status, x.Message = expected, "pending", "尚未核对到新参数"
			if err != nil {
				x.Message = "写入结果未确认，请先核对"
			}
			pending[x.ID] = x
		}
	}
	if len(pending) == 0 {
		return
	}
	current, err := inbound.List(ctx, p)
	if err != nil {
		return
	}
	for _, row := range current {
		x := pending[row.ID]
		if x == nil || row.NodeID != 0 {
			continue
		}
		old := rows[row.ID]
		if row.Tag == old.Tag && row.Port == old.Port && row.Listen == old.Listen &&
			row.Enable == old.Enable && row.Rotation == x.Expected && row.SameClients(old) {
			x.Status, x.Message = "ok", "已核对"
		}
	}
}

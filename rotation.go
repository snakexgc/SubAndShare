package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"subandshare/internal/inbound"
	"subandshare/internal/panel"
)

type rotationItem struct {
	MachineID string `json:"machineId"`
	ID        int    `json:"id"`
	Version   string `json:"version"`
}
type rotationRequest struct {
	Items   []rotationItem `json:"items"`
	Offline []string       `json:"offline,omitempty"`
	Batch   string         `json:"batch,omitempty"`
	Version string         `json:"version,omitempty"`
	Retry   bool           `json:"retry,omitempty"`
}
type rotationResult struct {
	MachineID string `json:"machineId"`
	ID        int    `json:"id"`
	Status    string `json:"status"`
	Message   string `json:"message"`
	Expected  string `json:"expected,omitempty"`
}
type rotationReport struct {
	Batch           string           `json:"batch,omitempty"`
	Results         []rotationResult `json:"results"`
	UsersPending    bool             `json:"usersPending,omitempty"`
	PendingMachines []string         `json:"pendingMachines,omitempty"`
	Warning         string           `json:"warning,omitempty"`
	Done            bool             `json:"done"`
}

// Only the original and intended revisions are needed to recover an
// interrupted inbound update. Never store a serialized /inbounds/update
// body: it contains client data that could be stale by the next attempt.
type rotationStep struct {
	Original string
	Result   rotationResult
}
type rotationPath struct {
	Entry, Transit bool
	Usage          counter
}
type rotationPlan struct {
	Batch    string
	Steps    []rotationStep
	Discover map[string]bool
	Apply    map[string]bool
	Paths    map[string]*rotationPath
	Started  bool
	Blocked  int
	Errors   map[string]string
}

func (c config) rotationVersion() string {
	if c.LastRotation != nil {
		return c.LastRotation.Batch
	}
	return "initial"
}

func (p *rotationPlan) add(item rotationItem) {
	p.Steps = append(p.Steps, rotationStep{Original: item.Version, Result: rotationResult{
		MachineID: item.MachineID, ID: item.ID, Status: "pending", Message: "等待轮换"}})
}

func (c config) pathRotation(u subscriber, e linkEdge) *rotationPath {
	if c.Rotation == nil {
		return nil
	}
	return c.Rotation.Paths[ruleTag(e, u)]
}

// Don't defer quota resets and account edits on unrelated panels while
// waiting for an offline machine. Topology changes still need a stable graph.
func (c config) independentOfRotation(u subscriber) bool {
	if c.Rotation == nil || !c.Rotation.Started {
		return false
	}
	for _, e := range c.edgesFor(u) {
		if c.pathRotation(u, e) != nil {
			return false
		}
	}
	pending := c.rotationPending()
	for _, b := range u.Panels {
		if b.NextRecord != nil || slices.Contains(pending, b.MachineID) {
			return false
		}
	}
	return true
}

func (c config) rotationPending() []string {
	p := c.Rotation
	if p == nil {
		return nil
	}
	waiting := map[string]bool{}
	for _, step := range p.Steps {
		if step.Result.Status == "pending" {
			waiting[step.Result.MachineID] = true
		}
	}
	for _, u := range c.Users {
		for _, e := range c.edgesFor(u) {
			if path := c.pathRotation(u, e); path != nil {
				if !path.Entry || path.Transit {
					waiting[e.MachineID] = true
				}
				if !path.Transit {
					waiting[e.ExitID] = true
				}
			}
		}
	}
	var ids []string
	for _, m := range c.Machines {
		if waiting[m.ID] || p.Apply[m.ID] || p.Discover[m.ID] {
			ids = append(ids, m.ID)
		}
	}
	return ids
}

func (c config) rotationReport() rotationReport {
	p := c.Rotation
	if p == nil {
		return *c.LastRotation
	}
	ids := c.rotationPending()
	report := rotationReport{Batch: p.Batch, Results: []rotationResult{}, PendingMachines: ids, UsersPending: len(p.Paths) > 0, Done: len(ids) == 0 && len(p.Paths) == 0}
	for _, step := range p.Steps {
		r := step.Result
		if r.Status == "ok" && p.Apply[r.MachineID] {
			r.Status, r.Message = "pending", "参数已更新，等待应用"
		}
		report.Results = append(report.Results, r)
	}
	if p.Blocked > 0 {
		report.Warning = fmt.Sprintf("%d 条中转链路因额度耗尽或到期已暂停，恢复额度或续期后自动更新。", p.Blocked)
	}
	for _, id := range ids {
		if msg := p.Errors[id]; msg != "" {
			m, _ := c.machine(id)
			report.Warning += m.Name + "：" + msg + "。"
		}
	}
	return report
}

type rotationPanel struct {
	p    *panel.Client
	rows []inbound.Summary
	err  error
}

func (v rotationPanel) row(id int) (inbound.Summary, bool) {
	return linkMachine{Rows: v.rows}.row(id)
}

// Probe just the panel(s) still required. In particular an offline exit
// must not serialize connection timeouts for every user on its entry.
func (s *server) rotationPanels(ctx context.Context, c config, ids []string) map[string]*rotationPanel {
	panels := map[string]*rotationPanel{}
	var wg sync.WaitGroup
	for _, id := range ids {
		if panels[id] != nil {
			continue
		}
		v := &rotationPanel{}
		panels[id] = v
		wg.Go(func() {
			sub, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			v.p, v.err = s.verifiedPanel(sub, c, id)
			if v.err == nil {
				v.rows, v.err = inbound.List(sub, v.p)
			}
		})
	}
	wg.Wait()
	return panels
}

func (s *server) rotate(ctx context.Context, c *config, raw []byte, check bool) (rotationReport, error) {
	var f rotationRequest
	invalid := errors.New("轮换列表无效，请刷新入站")
	if json.Unmarshal(raw, &f) != nil {
		return rotationReport{}, invalid
	}
	if f.Batch != "" {
		id, err := hex.DecodeString(f.Batch)
		if err != nil || len(id) != 16 {
			return rotationReport{}, invalid
		}
		f.Batch = strings.ToLower(f.Batch)
		if c.Rotation != nil && c.Rotation.Batch == f.Batch {
			return c.rotationReport(), nil
		}
		if c.LastRotation != nil && c.LastRotation.Batch == f.Batch {
			return *c.LastRotation, nil
		}
		if check || slices.Contains(c.RotationBatches, f.Batch) {
			return rotationReport{}, errors.New("轮换批次已过期，请刷新进度")
		}
	}
	if len(f.Items) == 0 && len(f.Offline) == 0 {
		return rotationReport{}, invalid
	}
	seen := map[inboundRef]bool{}
	ids := []string{}
	for _, item := range f.Items {
		key := inboundRef{item.MachineID, item.ID}
		if _, err := hex.DecodeString(item.Version); err != nil || len(item.Version) != 64 || key.MachineID == "" || key.ID <= 0 || seen[key] {
			return rotationReport{}, invalid
		}
		seen[key] = true
		if !slices.Contains(ids, item.MachineID) {
			ids = append(ids, item.MachineID)
		}
	}
	for _, id := range f.Offline {
		if _, ok := c.machine(id); !ok || slices.Contains(ids, id) || f.Batch == "" {
			return rotationReport{}, invalid
		}
		ids = append(ids, id)
	}
	if check {
		return s.checkRotation(ctx, *c, f.Items, ids), nil
	}
	if c.Rotation != nil {
		return c.rotationReport(), nil
	}
	// Two administrators can open the preview while every panel is
	// disconnected, leaving no inbound versions to compare on reconnect.
	if f.Version != "" && f.Version != c.rotationVersion() {
		return rotationReport{}, errors.New("已有新的轮换批次，请刷新后重新核对")
	}
	if c.pendingWork() {
		return rotationReport{}, errors.New("请先完成当前同步任务")
	}
	if f.Retry {
		return rotationReport{}, errors.New("旧版重试请求已失效，请刷新查看轮换进度")
	}
	if f.Batch == "" {
		// Legacy requests have no offline discovery. A repeated list can
		// only affect inbounds whose exact original version still exists.
		buf, _ := json.Marshal(f.Items)
		sum := sha256.Sum256(buf)
		f.Batch = hex.EncodeToString(sum[:16])
		if c.LastRotation != nil && c.LastRotation.Batch == f.Batch {
			return *c.LastRotation, nil
		}
		if slices.Contains(c.RotationBatches, f.Batch) {
			return rotationReport{}, errors.New("轮换批次已过期，请刷新进度")
		}
	}
	p := &rotationPlan{Batch: f.Batch, Discover: map[string]bool{}, Apply: map[string]bool{}, Paths: map[string]*rotationPath{}}
	for _, item := range f.Items {
		p.add(item)
		if _, ok := c.machine(item.MachineID); !ok {
			r := &p.Steps[len(p.Steps)-1].Result
			r.Status, r.Message = "skipped", "服务器已移除"
		}
	}
	for _, id := range f.Offline {
		p.Discover[id] = true
	}
	c.Rotation, c.LinksPending = p, true
	c.RotationBatches = append(c.RotationBatches, p.Batch)
	// Save consent and scope before any network changes, including when
	// every panel is unreachable at confirmation time.
	if err := s.save(*c); err != nil {
		return rotationReport{}, err
	}
	if err := s.resumeRotation(ctx, c); err != nil {
		return rotationReport{}, err
	}
	return c.rotationReport(), nil
}

// Compatibility for a read-only check opened before the upgrade.
func (s *server) checkRotation(ctx context.Context, c config, items []rotationItem, ids []string) rotationReport {
	panels := s.rotationPanels(ctx, c, ids)
	out := rotationReport{Done: true, UsersPending: c.LinksPending}
	for _, item := range items {
		r := rotationResult{MachineID: item.MachineID, ID: item.ID, Expected: item.Version, Status: "pending", Message: "暂时无法核对"}
		v := panels[item.MachineID]
		if v.err == nil {
			row, ok := v.row(item.ID)
			switch {
			case !ok || !row.CanRotate():
				r.Status, r.Message = "skipped", "入站已移除或不支持轮换"
			case row.Rotation == item.Version && !c.LinksPending:
				r.Status, r.Message = "ok", "已核对"
			default:
				r.Message = "尚未核对到新参数或用户凭据"
			}
		}
		if r.Status == "pending" {
			out.Done = false
		}
		out.Results = append(out.Results, r)
	}
	return out
}

// Re-entered by the reconciler after a timeout, lost reply or restart.
// Each discovery is frozen exactly once. A completed listener is never
// put back into the work list by a subsequent inventory refresh.
func (s *server) resumeRotation(ctx context.Context, c *config) error {
	p := c.Rotation
	p.Errors = map[string]string{}
	ids := c.rotationPending()
	for _, u := range c.Users {
		for _, e := range c.edgesFor(u) {
			if !p.Started || c.pathRotation(u, e) != nil {
				ids = append(ids, e.MachineID, e.ExitID)
			}
		}
	}
	panels := s.rotationPanels(ctx, *c, ids)
	for _, m := range c.Machines {
		if !p.Discover[m.ID] {
			continue
		}
		v := panels[m.ID]
		if v.err != nil {
			continue
		}
		for _, row := range v.rows {
			if row.NodeID != 0 {
				continue
			}
			p.add(rotationItem{m.ID, row.ID, row.Rotation})
			if !row.CanRotate() {
				r := &p.Steps[len(p.Steps)-1].Result
				r.Status, r.Message = "skipped", "不支持的入站类型或加密模式"
			}
		}
		delete(p.Discover, m.ID)
	}
	// All-stale confirmations must not even allocate replacement identities.
	// Don't mark a batch started based only on an unreachable panel.
	for i := range p.Steps {
		step := &p.Steps[i]
		r := &step.Result
		if r.Status != "pending" {
			continue
		}
		v := panels[r.MachineID]
		if v.err != nil {
			r.Message = "服务器暂不可用，恢复后自动继续"
			continue
		}
		row, ok := v.row(r.ID)
		switch {
		case !ok || !row.CanRotate():
			r.Status, r.Message = "skipped", "入站已移除或不支持轮换"
		case r.Expected != "" && row.Rotation == r.Expected:
			r.Status, r.Message = "ok", "已核对"
		case row.Rotation != step.Original:
			r.Status, r.Message = "skipped", "入站已变化，未重复轮换"
		default:
			if !p.Started {
				p.Started = true
				for i := range c.Users {
					u := &c.Users[i]
					for _, e := range c.edgesFor(*u) {
						path := &rotationPath{Transit: !e.cross(), Usage: s.lastUsage(u.Panels[e.ID])}
						p.Paths[ruleTag(e, *u)] = path
						for _, key := range []string{e.ID, e.hop()} {
							b, ok := u.Panels[key]
							if !ok {
								continue
							}
							planIdentity(&b)
							u.Panels[key] = b
						}
					}
				}
			}
		}
	}
	if err := s.save(*c); err != nil {
		return err
	}
	if p.Started {
		if err := s.rotateListeners(ctx, c, panels); err != nil {
			return err
		}
		if err := s.rotatePaths(ctx, c, panels); err != nil {
			return err
		}
	}
	report := c.rotationReport()
	if report.Done {
		c.LastRotation = &report
		c.Rotation = nil
		c.LinksPending, c.LinksError = false, ""
	} else {
		var names []string
		for _, id := range report.PendingMachines {
			m, _ := c.machine(id)
			names = append(names, m.Name)
		}
		c.LinksError = "轮换待完成，后台将自动继续 · " + strings.Join(names, "、")
	}
	return s.save(*c)
}

func (s *server) rotateListeners(ctx context.Context, c *config, panels map[string]*rotationPanel) error {
	p := c.Rotation
	for i := range p.Steps {
		if ctx.Err() != nil {
			break
		}
		step := &p.Steps[i]
		r := &step.Result
		v := panels[r.MachineID]
		if r.Status != "pending" || v.err != nil {
			continue
		}
		// A previous update on this panel refreshed the inventory.
		// Never rotate a replacement that was not in the confirmation.
		row, found := v.row(r.ID)
		if !found || !row.CanRotate() || row.Rotation != step.Original {
			r.Status, r.Message = "skipped", "入站已变化，未重复轮换"
			continue
		}
		var saveErr error
		expected, err := inbound.RotateRealityPrepared(ctx, v.p, row, func(want string) error {
			// Persist the expected revision and need to reload BEFORE the POST.
			// On recovery either the old or the new revision must be observable.
			r.Expected = want
			p.Apply[r.MachineID] = true
			saveErr = s.save(*c)
			return saveErr
		})
		if saveErr != nil {
			return saveErr
		}
		if expected == "" {
			r.Message = "尚未写入，后台将重试"
			if err != nil {
				r.Message = err.Error()
				if errors.Is(err, context.DeadlineExceeded) {
					v.err = err
				}
			}
			continue
		}
		r.Message = "写入结果待核对"
		v.rows, v.err = inbound.List(ctx, v.p)
		if v.err != nil {
			continue
		}
		got, ok := v.row(r.ID)
		if ok && got.Rotation == expected && got.SameClients(row) {
			r.Status, r.Message = "ok", "已核对"
		}
	}
	return s.save(*c)
}

func (p *rotationPlan) waiting(id string, n int) bool {
	if p.Discover[id] {
		return true
	}
	for _, v := range p.Steps {
		if v.Result.MachineID == id && v.Result.ID == n {
			return v.Result.Status == "pending"
		}
	}
	return false
}

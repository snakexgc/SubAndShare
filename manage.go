package main

import (
	"context"
	"crypto/sha256"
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

type status struct {
	GUID    string `json:"panelGuid"`
	Version string `json:"panelVersion"`
	Xray    struct {
		State   string
		Version string
	}
}

func check(ctx context.Context, p *panel.Client, m machine) (status, error) {
	var st status
	err := p.Do(ctx, "GET", "/server/status", nil, &st)
	if err != nil {
		return st, err
	}
	if st.GUID == "" {
		return st, errors.New("面板未返回 panelGuid，请检查 3x-ui 版本和权限")
	}
	if m.GUID != "" && st.GUID != m.GUID {
		return st, errors.New("面板 GUID 已改变，已阻止操作")
	}
	return st, nil
}

type formMachine struct {
	ID, Name, URL, Username, Password, Token, Pin, Mode string
}

func (s *server) saveMachine(ctx context.Context, c *config, f formMachine, test bool) (any, error) {
	u, err := panel.NormalizeURL(f.URL)
	if err != nil {
		return nil, err
	}
	pin, err := panel.NormalizePin(f.Pin)
	if err != nil {
		return nil, err
	}
	old, found := c.machine(f.ID)
	if f.ID != "" && !found {
		return nil, errors.New("找不到服务器")
	}
	name := strings.TrimSpace(f.Name)
	if name == "" || len([]rune(name)) > 64 {
		return nil, errors.New("请填写 1 至 64 个字符的服务器名称")
	}
	m := machine{ID: f.ID, GUID: old.GUID, Name: name, Config: panel.Config{URL: u, Pin: pin}}
	same := found && old.Config.URL == u && old.Config.Pin == pin
	if f.Mode == "token" {
		m.Config.Token = strings.TrimSpace(f.Token)
		if same && m.Config.Token == "" {
			m.Config.Token = old.Config.Token
		}
	} else {
		m.Config.Username = strings.TrimSpace(f.Username)
		m.Config.Password = f.Password
		if same && f.Password == "" && old.Config.Username == m.Config.Username {
			m.Config.Password = old.Config.Password
		}
	}
	if found && !same && (m.Config.Password == "" && m.Config.Token == "") {
		return nil, errors.New("地址或证书变化后需重新输入凭据")
	}
	p, err := s.client(m)
	if err != nil {
		return nil, err
	}
	st, err := check(ctx, p, m)
	if err != nil {
		return nil, err
	}

	m.GUID = st.GUID
	result := jsonObj{"version": st.Version, "guid": st.GUID}
	rows := readInbounds(ctx, p, result)
	if test {
		return result, nil
	}
	m.Traffic, _ = old.Traffic.sample(monthNow(), rows)
	for _, v := range c.Machines {
		if v.ID != m.ID && (v.GUID == m.GUID || v.Config.URL == u || strings.EqualFold(name, v.Name)) {
			return nil, errors.New("服务器名称、地址或 GUID 已存在")
		}
	}
	if found {
		for i := range c.Machines {
			if c.Machines[i].ID == m.ID {
				c.Machines[i] = m
			}
		}
		s.pool.Lock()
		if old.Config != m.Config {
			delete(s.clients, old.Config)
		}
		s.pool.Unlock()
	} else {
		m.ID = random(8)
		c.Machines = append(c.Machines, m)
	}
	result["id"] = m.ID
	return result, s.save(*c)
}

type clientRow struct {
	Email, SubID string
	Traffic      *counter
}

func clientRows(ctx context.Context, p *panel.Client) (map[string]clientRow, error) {
	var rows []clientRow
	if err := p.Do(ctx, "GET", "/clients/list", nil, &rows); err != nil {
		return nil, err
	}
	out := map[string]clientRow{}
	for _, v := range rows {
		out[v.Email] = v
	}
	return out, nil
}

type jsonObj = map[string]any

func readInbounds(ctx context.Context, p *panel.Client, info jsonObj) []inbound.Summary {
	sub, cancel := context.WithTimeout(ctx, 9*time.Second)
	defer cancel()
	rows, err := inbound.List(sub, p)
	if err != nil {
		info["inboundError"] = err.Error()
		return nil
	}
	count := 0
	for _, r := range rows {
		if r.NodeID == 0 {
			count++
		}
	}
	info["localCount"] = count
	return rows
}

type localInbound struct {
	MachineID string `json:"machineId"`
	inbound.Summary
}

func (s *server) verifiedPanel(ctx context.Context, c config, id string) (*panel.Client, error) {
	p, _, err := s.panelStatus(ctx, c, id)
	return p, err
}

func (s *server) panelStatus(ctx context.Context, c config, id string) (*panel.Client, status, error) {
	m, ok := c.machine(id)
	if id == "" || !ok {
		return nil, status{}, errors.New("服务器不存在，请刷新")
	}
	p, err := s.client(m)
	if err != nil {
		return nil, status{}, err
	}
	st, err := check(ctx, p, m)
	if err != nil {
		return nil, status{}, err
	}
	return p, st, nil
}

func (s *server) removeMachine(c *config, id string) error {
	m, ok := c.machine(id)
	if !ok {
		return errors.New("服务器不存在")
	}
	for e := range c.allEdges() {
		if e.MachineID == id || e.ExitID == id {
			return errors.New("请先删除使用此服务器的链路")
		}
	}
	if c.LinksPending || slices.Contains(c.LinkMachines, id) || slices.Contains(c.PendingApply, id) {
		return errors.New("请先完成链路同步")
	}
	for _, u := range c.Users {
		for _, b := range u.Panels {
			if b.MachineID == id {
				return fmt.Errorf("用户「%s」的账号尚未清理", u.Name)
			}
		}
	}
	c.Machines = slices.DeleteFunc(c.Machines, func(m machine) bool { return m.ID == id })
	s.pool.Lock()
	delete(s.clients, m.Config)
	s.pool.Unlock()
	return s.save(*c)
}

// Query panels independently. Never import a remote mirror from /inbounds/list.
func (s *server) state(ctx context.Context, c config) jsonObj {
	machines := make([]jsonObj, len(c.Machines))
	catalogs := make([][]inbound.Summary, len(c.Machines))
	stats := make([]map[string]clientRow, len(c.Machines))
	needClients := make(map[string]bool)
	for _, u := range c.Users {
		for _, b := range u.Panels {
			needClients[b.MachineID] = true
		}
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i, m := range c.Machines {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			mode := "password"
			if m.Config.Token != "" {
				mode = "token"
			}
			row := jsonObj{"id": m.ID, "name": m.Name, "guid": m.GUID, "url": m.Config.URL, "username": m.Config.Username, "pin": m.Config.Pin, "mode": mode, "online": false}
			machines[i] = row
			sub, cancel := context.WithTimeout(ctx, 18*time.Second)
			defer cancel()
			start := time.Now()
			p, err := s.client(m)
			if err != nil {
				row["error"] = err.Error()
				return
			}
			st, err := check(sub, p, m)
			if err != nil {
				row["error"] = err.Error()
				return
			}
			row["latency"] = time.Since(start).Milliseconds()
			row["version"], row["xrayVersion"], row["xray"], row["online"] = st.Version, st.Xray.Version, st.Xray.State, true
			// After GUID validation, neither read depends on the other.
			// Only this goroutine writes the display row.
			var reads sync.WaitGroup
			var clientErr error
			if needClients[m.ID] {
				reads.Go(func() { stats[i], clientErr = clientRows(sub, p) })
			}
			catalogs[i] = readInbounds(sub, p, row)
			reads.Wait()
			if clientErr != nil {
				row["clientError"] = clientErr.Error()
			}
		})
	}
	wg.Wait()
	rows := []localInbound{}
	month := monthNow()
	for i, list := range catalogs {
		machines[i]["monthTraffic"] = c.Machines[i].Traffic.summary(month, list)
		for _, r := range list {
			if r.NodeID == 0 {
				rows = append(rows, localInbound{c.Machines[i].ID, r})
			}
		}
	}
	// Users sharing a profile also share its ordered, unique entry list.
	grants := make(map[string][]inboundRef, len(c.Profiles))
	nodeCounts := make(map[string]int, len(c.Profiles))
	for _, p := range c.Profiles {
		seen := make(map[inboundRef]bool, len(p.Edges))
		grants[p.ID] = []inboundRef{}
		nodeCounts[p.ID] = len(p.Edges)
		for _, e := range p.Edges {
			r := inboundRef{e.MachineID, e.InboundID}
			if !seen[r] {
				seen[r] = true
				grants[p.ID] = append(grants[p.ID], r)
			}
		}
	}
	byID := make(map[string]int, len(c.Machines))
	for i, m := range c.Machines {
		byID[m.ID] = i
	}
	users := make([]jsonObj, 0, len(c.Users))
	for _, u := range c.Users {
		usage := u.Carried
		var unavailable []int
		for key, b := range u.Panels {
			i, known := byID[b.MachineID]
			if !known {
				continue
			}
			r, ok := stats[i][b.Record.Email]
			if ok && !b.Transit && r.SubID == b.Record.SubID && r.Traffic != nil && r.Traffic.Up >= 0 && r.Traffic.Down >= 0 {
				s.rememberUsage(b.Record, *r.Traffic)
			}
			if !ok || r.SubID != b.Record.SubID || r.Traffic == nil || !u.addUsage(&usage, key, *r.Traffic) {
				unavailable = append(unavailable, i)
			}
		}
		issue := u.LastError
		if len(unavailable) > 0 && issue == "" {
			slices.Sort(unavailable)
			names := make([]string, len(unavailable))
			for j, i := range unavailable {
				names[j] = c.Machines[i].Name
			}
			issue = "无法核对用量 · " + strings.Join(names, "、")
		}
		x := u.Desired
		users = append(users, jsonObj{"id": u.ID, "name": u.Name, "enable": x.Enable, "monthly": x.Monthly,
			"total": x.Total, "expiryTime": x.ExpiryTime, "grants": grants[u.ProfileID], "profileId": u.ProfileID, "nodeCount": nodeCounts[u.ProfileID], "up": usage.Up, "down": usage.Down,
			"link": c.subscriptionURL(u.Key), "pending": u.Pending, "resetUnconfirmed": u.ResetInFlight != "", "error": issue, "capped": u.Capped, "account": u.Account.summary()})
	}
	data := c.consoleDetails()
	data["machines"], data["inbounds"], data["users"] = machines, rows, users
	return data
}

// Local edits can reuse the last live traffic sample if its servers,
// paths and subscriber policies still match. This is a display revision,
// never used to authorize a mutation, and contains no panel credentials.
func (c config) consoleDetails() jsonObj {
	hash := sha256.New()
	for _, m := range c.Machines {
		fmt.Fprintf(hash, "m%q%q%q%q%q%q%t\n", m.ID, m.Name, m.GUID, m.Config.URL, m.Config.Username, m.Config.Pin, m.Config.Token != "")
	}
	for _, p := range c.Profiles {
		for _, e := range p.Edges {
			fmt.Fprintf(hash, "e%q%q%q%d%q%d%q%d\n", p.ID, e.ID, e.MachineID, e.InboundID, e.ExitID, e.TransitID, e.OutboundTag, e.rate())
		}
	}
	for _, u := range c.Users {
		fmt.Fprintf(hash, "u%q%q%v%q%q%t%t%v%d\n", u.ID, u.ProfileID, u.Desired, u.Pending, u.LastError, u.ResetInFlight != "", u.Capped, u.Carried, len(u.Panels))
	}
	var batch string
	var pending []string
	if c.Rotation != nil {
		batch, pending = c.Rotation.Batch, c.rotationPending()
	}
	return jsonObj{"catalogVersion": fmt.Sprintf("%x", hash.Sum(nil)), "profiles": c.profileSummaries(), "invites": c.inviteSummaries(),
		"rotationBatch": batch, "rotationPending": pending, "rotationVersion": c.rotationVersion(),
		"publicURL": c.PublicURL, "portalURL": c.PublicURL + "/", "adminUsername": c.AdminUsername, "linksPending": c.LinksPending, "syncPending": c.hasPending(), "syncError": c.LinksError}
}

func (s *server) manage(ctx context.Context, c *config, action string, b []byte) (any, error) {
	if action == "state" {
		var req struct{ DetailsOnly bool }
		if json.Unmarshal(b, &req) == nil && req.DetailsOnly {
			data := c.consoleDetails()
			users := make([]jsonObj, len(c.Users))
			for i, u := range c.Users {
				users[i] = jsonObj{"id": u.ID, "name": u.Name, "account": u.Account.summary(), "link": c.subscriptionURL(u.Key)}
			}
			data["detailsOnly"], data["users"] = true, users
			return data, nil
		}
		return s.state(ctx, *c), nil
	}
	switch action {
	case "machineVersions", "machineVersionApply", "machineVersionStatus":
		return s.manageMachineVersions(ctx, *c, action, b)
	case "machineVersionBatchApply":
		return s.applyMachineVersionBatch(ctx, *c, b)
	case "machineResetPreview", "machineReset":
		return s.manageMachineReset(ctx, c, action, b)
	case "syncStatus":
		return c.hasPending(), nil
	case "syncNow":
		return true, s.resumePending(ctx, c)
	case "inviteCreate", "inviteRevoke":
		return s.manageInvite(c, action, b)
	case "accountSet", "accountRevoke", "accountPassword":
		return s.manageAccount(c, action, b)
	case "machineTest", "machineSave":
		var f formMachine
		if err := json.Unmarshal(b, &f); err != nil {
			return nil, err
		}
		result, err := s.saveMachine(ctx, c, f, action == "machineTest")
		if err == nil && action == "machineSave" && c.hasPending() {
			// Credentials or connectivity may just have been repaired.
			_ = s.resumePending(ctx, c)
		}
		return result, err
	case "publicURL":
		var f struct{ URL string }
		if err := json.Unmarshal(b, &f); err != nil {
			return nil, err
		}
		if f.URL != "" {
			u, err := panel.NormalizeURL(f.URL)
			if err != nil {
				return nil, err
			}
			f.URL = u
		}
		c.PublicURL = f.URL
		return true, s.save(*c)
	case "password":
		var f passwordChange
		if err := json.Unmarshal(b, &f); err != nil {
			return nil, err
		}
		return true, s.changePassword(c, loginSession{role: roleAdmin}, f)
	}

	if strings.HasPrefix(action, "inbound") {
		return s.manageInbound(ctx, c, action, b)
	}
	if strings.HasPrefix(action, "links") {
		return s.manageLinks(ctx, c, action, b)
	}
	if strings.HasPrefix(action, "outboundSource") {
		return s.manageOutboundSources(ctx, c, action, b)
	}
	if strings.HasPrefix(action, "outbound") {
		return s.manageOutbound(ctx, c, action, b)
	}
	if strings.HasPrefix(action, "user") {
		if action != "userRetry" && c.Rotation == nil {
			if err := s.beforeEdit(ctx, c); err != nil {
				return nil, err
			}
		}
		return s.user(ctx, c, action, b)
	}
	if action == "machineDelete" {
		var req struct{ ID string }
		if json.Unmarshal(b, &req) != nil {
			return nil, errors.New("无效参数")
		}
		if err := s.beforeEdit(ctx, c); err != nil {
			return nil, err
		}
		return true, s.removeMachine(c, req.ID)
	}
	return nil, errors.New("未知操作")
}

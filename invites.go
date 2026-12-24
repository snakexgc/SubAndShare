package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
)

// A binding invitation targets an existing subscription. A new invitation
// owns only the administrator's grant, never any client credentials.
type invitation struct {
	ID, Token, UserID string
	Name, ProfileID   string
	Policy            userPolicy
	CreatedAt         int64
}

func (inv invitation) expired() bool {
	return inv.Policy.ExpiryTime > 0 && inv.Policy.ExpiryTime <= time.Now().UnixMilli()
}

func (c *config) removeExpiredInvites() {
	c.Invites = slices.DeleteFunc(c.Invites, invitation.expired)
}

func (c *config) cancelBindingInvite(userID string) {
	c.Invites = slices.DeleteFunc(c.Invites, func(inv invitation) bool {
		return userID != "" && inv.UserID == userID
	})
}

func (inv invitation) summary(c config) jsonObj {
	// Use the URL fragment to keep the registration secret out of HTTP
	// request paths and reverse-proxy access logs.
	return jsonObj{"id": inv.ID, "link": c.PublicURL + "/register#" + inv.Token, "userId": inv.UserID,
		"name": inv.Name, "profileId": inv.ProfileID, "createdAt": inv.CreatedAt, "total": inv.Policy.Total,
		"expiryTime": inv.Policy.ExpiryTime, "monthly": inv.Policy.Monthly}
}

func (c config) inviteSummaries() []jsonObj {
	out := []jsonObj{}
	for _, inv := range c.Invites {
		if !inv.expired() {
			out = append(out, inv.summary(c))
		}
	}
	return out
}

func (s *server) manageInvite(c *config, action string, raw []byte) (any, error) {
	var f struct {
		ID, UserID, Name, ProfileID string
		Input                       *userPolicy
	}
	if json.Unmarshal(raw, &f) != nil {
		return nil, errors.New("邀请参数无效")
	}
	if action == "inviteRevoke" {
		i := slices.IndexFunc(c.Invites, func(inv invitation) bool { return f.ID != "" && inv.ID == f.ID })
		if i < 0 {
			return nil, errors.New("邀请已失效，请刷新")
		}
		c.Invites = slices.Delete(c.Invites, i, i+1)
		return true, s.save(*c)
	}

	c.removeExpiredInvites()
	inv := invitation{ID: random(8), Token: random(32), CreatedAt: time.Now().UnixMilli(), UserID: f.UserID}
	if f.UserID != "" {
		i := slices.IndexFunc(c.Users, func(u subscriber) bool { return u.ID == f.UserID })
		if i < 0 || c.Users[i].Account.Active || c.Users[i].Pending != "" {
			return nil, errors.New("请选择已完成同步且尚未绑定账号的用户")
		}
		if slices.ContainsFunc(c.Invites, func(v invitation) bool { return v.UserID == f.UserID }) {
			return nil, errors.New("此用户已有邀请，请刷新或先撤销原邀请")
		}
		u := c.Users[i]
		inv.Name, inv.ProfileID, inv.Policy = u.Name, u.ProfileID, u.Desired
	} else {
		if f.Input == nil || f.Input.Total < 0 || f.Input.ExpiryTime < 0 {
			return nil, errors.New("请检查流量和到期时间")
		}
		if c.profile(f.ProfileID) == nil {
			return nil, errors.New("请选择有效的链路规则")
		}
		inv.Name, inv.ProfileID, inv.Policy = strings.TrimSpace(f.Name), f.ProfileID, *f.Input
		inv.Policy.Enable = true
		if inv.Name != "" {
			if err := c.checkDisplayName(inv.Name, "", ""); err != nil {
				return nil, err
			}
		}
	}
	if inv.expired() {
		return nil, errors.New("订阅已到期，请设置未来的到期时间")
	}
	c.Invites = append(c.Invites, inv)
	return inv.summary(*c), s.save(*c)
}

type registrationInput struct {
	Token string
	portalCredentials
}

const invalidInvitation = "邀请链接无效、已使用或已过期，请联系管理员"

func (c config) inviteIndex(token string) int {
	if c.AdminUsername == "" || len(token) != 64 {
		return -1
	}
	return slices.IndexFunc(c.Invites, func(inv invitation) bool {
		return subtle.ConstantTimeCompare([]byte(token), []byte(inv.Token)) == 1 && !inv.expired()
	})
}

func (s *server) inviteCheck(w http.ResponseWriter, token string) {
	c, err := s.load()
	if err != nil {
		fail(w, 503, "暂时无法检查邀请，请稍后重试")
		return
	}
	if c.inviteIndex(token) < 0 {
		fail(w, 400, invalidInvitation)
		return
	}
	respond(w, 200, true)
}

func (s *server) register(w http.ResponseWriter, r *http.Request, f registrationInput) {
	// Check the token before spending a password hash or waiting for a
	// panel operation. Only the second, serialized lookup can claim it.
	c, err := s.load()
	if err != nil {
		fail(w, 503, "暂时无法注册，请稍后重试")
		return
	}
	index := c.inviteIndex(f.Token)
	if index < 0 {
		fail(w, 400, invalidInvitation)
		return
	}
	if !s.auth.allow(r.RemoteAddr, "invite:"+c.Invites[index].ID) {
		fail(w, 429, "尝试次数过多，请稍后重试")
		return
	}
	select {
	case s.auth.slots <- struct{}{}:
	default:
		fail(w, 429, "注册服务繁忙，请稍后重试")
		return
	}
	a, err := c.newAccount(accountInput{Username: f.Username, Password: f.Password})
	<-s.auth.slots
	if err != nil {
		fail(w, 400, err.Error())
		return
	}

	s.write.Lock()
	defer s.write.Unlock()
	if r.Context().Err() != nil {
		return
	}
	c, err = s.load()
	if err != nil {
		fail(w, 503, "暂时无法注册，请稍后重试")
		return
	}
	index = c.inviteIndex(f.Token)
	if index < 0 {
		fail(w, 400, invalidInvitation)
		return
	}
	if err := c.checkUsername(a.Username); err != nil {
		fail(w, 400, err.Error())
		return
	}
	inv := c.Invites[index]
	i := len(c.Users)
	if inv.UserID == "" {
		if c.LinksPending || slices.ContainsFunc(c.Users, func(u subscriber) bool { return u.Pending != "" }) {
			fail(w, 503, "订阅正在同步，请稍后重试或联系管理员")
			return
		}
		name := inv.Name
		if name == "" {
			name = a.Username
		}
		if err := c.checkDisplayName(name, "", inv.ID); err != nil {
			fail(w, 400, "显示名称已被使用，请更换用户名或联系管理员")
			return
		}
		c.Users = append(c.Users, newSubscriber(a, name, inv.ProfileID, inv.Policy))
	} else {
		i = slices.IndexFunc(c.Users, func(u subscriber) bool { return u.ID == inv.UserID })
		if i < 0 || c.Users[i].Account.Active || c.Users[i].ProfileID != inv.ProfileID || c.Users[i].Desired != inv.Policy {
			fail(w, 400, invalidInvitation)
			return
		}
		if c.syncing(c.Users[i]) || c.Users[i].Pending != "" {
			fail(w, 503, "订阅正在同步，请稍后重试或联系管理员")
			return
		}
		c.Users[i].Account = a
	}
	// Persist the account, its pending task and token consumption in one
	// transaction. Remote failures must never make a used link valid again.
	c.Invites = slices.Delete(c.Invites, index, index+1)
	if err := s.save(c); err != nil {
		fail(w, 503, "注册未完成，请稍后重试")
		return
	}
	if inv.UserID == "" {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		if err := s.finishUser(ctx, &c, i); err != nil {
			respond(w, http.StatusAccepted, jsonObj{"pending": true})
			return
		}
	}
	u := c.Users[i]
	if !u.Desired.Enable {
		respond(w, 200, jsonObj{"disabled": true})
		return
	}
	s.auth.issue(w, r, loginSession{role: roleUser, userID: u.ID, salt: string(a.Salt)}, a.Username)
}

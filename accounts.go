package main

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode"
)

// The identity is attached to a subscriber ID, never an editable display
// name, a native client email, or a panel-local inbound ID.
type portalAccount struct {
	Username   string
	Salt, Hash []byte
	Active     bool
	// Admin marks the owner's personal subscription, never a login privilege.
	Admin bool
}

func (a portalAccount) summary() jsonObj {
	if !a.Active {
		return jsonObj{"username": "", "status": "none"}
	}
	status := "active"
	if a.Admin {
		status = "admin"
	}
	return jsonObj{"username": a.Username, "status": status}
}

func validUsername(name string) bool {
	return name != "" && len([]rune(name)) <= 64 && name == strings.TrimSpace(name) && strings.IndexFunc(name, unicode.IsControl) < 0
}

func (c config) checkUsername(name string) error {
	if !validUsername(name) {
		return errors.New("用户名需要 1 至 64 个字符，首尾不能有空白，不能包含控制字符")
	}
	if strings.EqualFold(c.AdminUsername, name) {
		return errors.New("用户名已被使用")
	}
	for _, u := range c.Users {
		if u.Account.Active && strings.EqualFold(u.Account.Username, name) {
			return errors.New("用户名已被使用")
		}
	}
	return nil
}

type accountInput struct {
	Username, Password string
	ForAdmin           bool
}

func (c config) newAccount(f accountInput) (portalAccount, error) {
	if f.ForAdmin {
		if c.AdminUsername == "" || f.Username != "" || f.Password != "" {
			return portalAccount{}, errors.New("关联自己的订阅时无需提供账号密码")
		}
		for _, u := range c.Users {
			if u.Account.Admin {
				return portalAccount{}, errors.New("你已有个人订阅，请先解除原订阅的关联")
			}
		}
		return portalAccount{Username: c.AdminUsername, Active: true, Admin: true}, nil
	}
	if err := c.checkUsername(f.Username); err != nil {
		return portalAccount{}, err
	}
	a := portalAccount{Username: f.Username, Active: true}
	if err := setPassword(f.Password, &a.Salt, &a.Hash); err != nil {
		return portalAccount{}, err
	}
	return a, nil
}

func (s *server) manageAccount(c *config, action string, body []byte) (any, error) {
	var f struct {
		ID string
		accountInput
	}
	if json.Unmarshal(body, &f) != nil || f.ID == "" {
		return nil, errors.New("账号参数无效")
	}
	idx := slices.IndexFunc(c.Users, func(u subscriber) bool { return u.ID == f.ID })
	if idx < 0 {
		return nil, errors.New("未找到订阅用户")
	}
	u := &c.Users[idx]
	a := &u.Account
	switch action {
	case "accountRevoke":
		c.cancelBindingInvite(u.ID)
		*a = portalAccount{}
	case "accountSet":
		if !f.ForAdmin {
			return nil, errors.New("请通过邀请链接绑定普通账号")
		}
		if a.Active {
			return nil, errors.New("请先解除已有的账号关联")
		}
		if u.Pending == "删除" {
			return nil, errors.New("订阅正在删除")
		}
		account, err := c.newAccount(f.accountInput)
		if err != nil {
			return nil, err
		}
		c.cancelBindingInvite(u.ID)
		*a = account
	case "accountPassword":
		if !a.Active || a.Admin {
			return nil, errors.New("只能重设已分配的普通用户密码")
		}
		if err := setPassword(f.Password, &a.Salt, &a.Hash); err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("未知账号操作")
	}
	if err := s.save(*c); err != nil {
		return nil, err
	}
	s.auth.revoke(roleUser, u.ID)
	return true, nil
}

type passwordChange struct{ Old, Password string }

// Called under the write lock. A subscriber may only update the credentials
// resolved from this session, even if an administrator has rebound the record.
func (s *server) changePassword(c *config, session loginSession, f passwordChange) error {
	salt, hash := &c.Salt, &c.Hash
	if session.role != roleAdmin {
		u := c.personalSubscription(session)
		if u == nil || u.Account.Admin {
			return errors.New("登录已失效")
		}
		salt, hash = &u.Account.Salt, &u.Account.Hash
	}
	if len(f.Old) > 256 || subtle.ConstantTimeCompare(digest(f.Old, *salt), *hash) != 1 {
		return errors.New("原密码不正确")
	}
	if f.Old == f.Password {
		return errors.New("新密码不能与原密码相同")
	}
	if err := setPassword(f.Password, salt, hash); err != nil {
		return err
	}
	if err := s.save(*c); err != nil {
		return err
	}
	s.auth.revoke(session.role, session.userID)
	return nil
}

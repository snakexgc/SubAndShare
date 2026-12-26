package main

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
)

type portalCredentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (s *server) accountAPI(w http.ResponseWriter, r *http.Request, action string) {
	var f portalCredentials
	var registration registrationInput
	var check struct{ Token string }
	var change passwordChange
	var tutorial struct{ ID string }
	var dst any = &struct{}{}
	switch action {
	case "login", "setup":
		dst = &f
	case "inviteCheck":
		dst = &check
	case "register":
		dst = &registration
	case "member/password":
		dst = &change
	case "member/tutorialRead":
		dst = &tutorial
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if dec.Decode(dst) != nil || dec.Decode(new(any)) != io.EOF {
		fail(w, 400, "请求参数无效")
		return
	}
	switch action {
	case "logout":
		s.auth.logout(w, r)
	case "member/me":
		s.portalMe(w, r)
	case "member/tutorial", "member/tutorialRead", "member/downloads":
		s.readTutorial(w, r, action, tutorial.ID)
	case "member/rotate", "member/password":
		s.personalAction(w, r, action, change)
	case "auth":
		c, err := s.load()
		if err != nil {
			fail(w, 500, "无法读取配置")
			return
		}
		sess, ok := s.auth.session(r)
		if ok && sess.role == roleUser {
			ok = c.personalSubscription(sess) != nil
		}
		role := ""
		if ok {
			role = sess.role
		}
		respond(w, 200, jsonObj{"setup": c.AdminUsername == "", "logged": ok, "role": role})
	case "setup":
		s.firstAdmin(w, r, f)
	case "inviteCheck":
		s.inviteCheck(w, check.Token)
	case "register":
		s.register(w, r, registration)
	case "login":
		s.login(w, r, f)
	}
}

// Read and claim the first account in one critical section.
func (s *server) firstAdmin(w http.ResponseWriter, r *http.Request, f portalCredentials) {
	s.write.Lock()
	defer s.write.Unlock()
	if r.Context().Err() != nil {
		return
	}
	c, err := s.load()
	if err != nil {
		fail(w, 500, "无法读取配置")
		return
	}
	if c.AdminUsername != "" {
		fail(w, 400, "管理员已注册，请登录")
		return
	}
	if err := c.checkUsername(f.Username); err != nil {
		fail(w, 400, err.Error())
		return
	}
	if err := c.password(f.Password); err != nil {
		fail(w, 400, err.Error())
		return
	}
	c.AdminUsername = f.Username
	if err := s.save(c); err != nil {
		fail(w, 500, "注册未完成，请稍后重试")
		return
	}
	s.auth.issue(w, r, loginSession{role: roleAdmin}, f.Username)
}

// Only the administrator credentials stored on config can open the console.
func (f portalCredentials) lookup(c config) (loginSession, []byte) {
	if c.AdminUsername == "" {
		return loginSession{}, nil
	}
	if c.AdminUsername == f.Username {
		return loginSession{role: roleAdmin, salt: string(c.Salt)}, c.Hash
	}
	for _, u := range c.Users {
		if u.Account.Active && !u.Account.Admin && u.Account.Username == f.Username && u.Desired.Enable && u.Pending == "" {
			return loginSession{role: roleUser, userID: u.ID, salt: string(u.Account.Salt)}, u.Account.Hash
		}
	}
	return loginSession{}, nil
}

func (s *server) login(w http.ResponseWriter, r *http.Request, f portalCredentials) {
	denied := func() { fail(w, 400, "用户名或密码不正确，或账号尚未启用") }
	if !validUsername(f.Username) || len(f.Password) > 256 {
		denied()
		return
	}
	if !s.auth.allow(r.RemoteAddr, f.Username) {
		fail(w, 429, "尝试次数过多，请稍后重试")
		return
	}
	select {
	case s.auth.slots <- struct{}{}:
	default:
		fail(w, 429, "登录服务繁忙，请稍后重试")
		return
	}
	c, err := s.load()
	identity, expected := f.lookup(c)
	salt := []byte(identity.salt)
	if len(salt) != 16 {
		salt = make([]byte, 16)
	}
	hash := digest(f.Password, salt)
	<-s.auth.slots
	if err != nil {
		fail(w, 503, "暂时无法登录，请稍后重试")
		return
	}
	if subtle.ConstantTimeCompare(hash, expected) != 1 {
		denied()
		return
	}
	// Recheck after hashing to serialize account reassignment, revocation
	// and password changes without blocking unrelated requests on PBKDF2.
	s.write.Lock()
	defer s.write.Unlock()
	if r.Context().Err() != nil {
		return
	}
	current, err := s.load()
	if err != nil {
		fail(w, 503, "暂时无法登录，请稍后重试")
		return
	}
	fresh, expected := f.lookup(current)
	if fresh != identity || subtle.ConstantTimeCompare(hash, expected) != 1 {
		denied()
		return
	}
	s.auth.issue(w, r, identity, f.Username)
}

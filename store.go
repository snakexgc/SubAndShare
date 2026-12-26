package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	bolt "go.etcd.io/bbolt"
	"subandshare/internal/panel"
	"subandshare/internal/subscription"
)

type machine struct {
	ID, Name, GUID string
	Config         panel.Config
	Traffic        *serverTraffic `json:",omitempty"`
}

// 3x-ui IDs are unique only within a single panel.
type inboundRef struct {
	MachineID string `json:"machineId"`
	ID        int    `json:"id"`
}

type panelBinding struct {
	MachineID      string
	Record         subscription.Record
	UUID           string
	NextRecord     *subscription.Record
	NextUUID       string
	IDs            []int
	Creating       bool
	Closing        *counter
	Transit        bool
	TransitBlocked bool `json:",omitempty"`
	Double         bool
	Multiplier     multiplier      `json:",omitempty"`
	Checkpoint     *rateCheckpoint `json:",omitempty"`
	Outbound       map[string]any
}

type subscriber struct {
	ID, Name, Key string
	ProfileID     string
	Desired       userPolicy
	Pending       string
	Account       portalAccount
	Panels        map[string]panelBinding // one entry per link, plus a private binding for each transit hop
	Carried       counter
	Month         string
	MonthBase     int64 `json:",omitempty"` // charged bytes before this month when the quota carries over
	Capped        bool
	ResetQueue    []string
	ResetInFlight string `json:",omitempty"`
	LastError     string
}

type config struct {
	AdminUsername   string
	Salt, Hash      []byte
	Machines        []machine
	Users           []subscriber
	Profiles        []linkProfile
	LinkDefaults    []linkDefault `json:",omitempty"`
	Invites         []invitation
	LinkMachines    []string            // panels awaiting a routing update, including retired paths
	PendingApply    []string            `json:",omitempty"`
	PendingInbound  *inboundChange      `json:",omitempty"`
	RateChanges     map[string]bool     `json:",omitempty"` // pending per-user limits, keyed by ruleTag
	LinkStages      map[string]bool     `json:",omitempty"` // paths and users prepared for a full link sync
	DetachKeys      map[string][]string `json:",omitempty"` // user ID to confirmed managed grants, never remote inbound IDs
	Rotation        *rotationPlan       `json:",omitempty"`
	LastRotation    *rotationReport     `json:",omitempty"`
	RotationBatches []string            `json:",omitempty"`
	LinksPending    bool
	PendingProfile  string
	LinksError      string
	PublicURL       string
}

func (c config) machine(id string) (machine, bool) {
	for _, m := range c.Machines {
		if m.ID == id {
			return m, true
		}
	}
	return machine{}, false
}

func (c config) granted(machineID string, id int) bool {
	for r := range c.allEdges() {
		if r.MachineID == machineID && r.InboundID == id || r.ExitID == machineID && r.TransitID == id {
			return true
		}
	}
	for _, u := range c.Users {
		for _, b := range u.Panels {
			if b.MachineID == machineID && slices.Contains(b.IDs, id) {
				return true
			}
		}
	}
	return false
}

func random(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func digest(password string, salt []byte) []byte {
	b, err := pbkdf2.Key(sha256.New, password, salt, 600000, 32)
	if err != nil {
		panic(err)
	}
	return b
}

func (c *config) password(p string) error {
	return setPassword(p, &c.Salt, &c.Hash)
}

func setPassword(p string, salt, hash *[]byte) error {
	if len(p) < 10 || len(p) > 256 || strings.TrimSpace(p) == "" {
		return errors.New("密码需要 10 至 256 个字节，不能全为空白")
	}
	*salt = make([]byte, 16)
	rand.Read(*salt)
	*hash = digest(p, *salt)
	return nil
}

type vault struct {
	db      *bolt.DB
	cipher  cipher.AEAD
	pending atomic.Pointer[pendingSnapshot]
}

// Key progress by the actual bbolt snapshot so a reader racing a commit
// cannot publish an older task state.
type pendingSnapshot struct {
	revision  int
	Pending   bool `json:"pending"`
	Total     int  `json:"total"`
	Staged    int  `json:"staged"`
	Completed int  `json:"completed"`
}

func (c config) pendingSnapshot(revision int) pendingSnapshot {
	p := pendingSnapshot{revision: revision, Pending: c.hasPending()}
	if c.LinksPending && c.Rotation == nil && len(c.RateChanges) == 0 && c.PendingInbound == nil && len(c.DetachKeys) == 0 {
		for _, u := range c.Users {
			if !c.syncing(u) {
				continue
			}
			p.Total++
			if u.Pending == "" {
				p.Completed++
			}
			if u.Pending == "" || c.LinkStages[u.ID] {
				p.Staged++
			}
		}
	}
	return p
}

func (v *vault) cachePending(revision int, c config) {
	for {
		prev := v.pending.Load()
		if prev != nil && prev.revision >= revision {
			return
		}
		next := c.pendingSnapshot(revision)
		if v.pending.CompareAndSwap(prev, &next) {
			return
		}
	}
}

func (v *vault) syncStatus() (pendingSnapshot, error) {
	var revision int
	if err := v.db.View(func(tx *bolt.Tx) error {
		revision = tx.ID()
		return nil
	}); err != nil {
		return pendingSnapshot{}, err
	}
	if p := v.pending.Load(); p != nil && p.revision == revision {
		return *p, nil
	}
	c, err := v.load()
	return c.pendingSnapshot(0), err
}

func openVault(dir string) (*vault, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "subandshare.db")
	db, err := bolt.Open(path, 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, fmt.Errorf("打开数据文件失败，请检查目录和是否已启动实例: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			db.Close()
		}
	}()
	keyPath := os.Getenv("SAS_KEY_FILE")
	if keyPath == "" {
		keyPath = filepath.Join(dir, "vault.key")
	}
	key, err := os.ReadFile(keyPath)
	if errors.Is(err, os.ErrNotExist) {
		if err = db.View(func(tx *bolt.Tx) error {
			if tx.Bucket([]byte("sas")) != nil {
				return errors.New("无法找到原来的 vault.key，请恢复密钥")
			}
			return nil
		}); err != nil {
			return nil, err
		}
		key = make([]byte, 32)
		rand.Read(key)
		f, err := os.OpenFile(keyPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return nil, err
		}
		_, err = f.Write(key)
		closeErr := f.Close()
		if err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, closeErr
		}
	} else if err != nil {
		return nil, err
	}
	if len(key) != 32 {
		return nil, errors.New("密钥文件长度不正确")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	a, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	ok = true
	return &vault{db: db, cipher: a}, nil
}

var storageKey = []byte("config-v1")

func (v *vault) load() (config, error) {
	var revision int
	var data struct {
		config
		Links []linkEdge // the original single graph, read only on upgrade
	}
	err := v.db.View(func(tx *bolt.Tx) error {
		revision = tx.ID()
		b := tx.Bucket([]byte("sas"))
		if b == nil {
			return nil
		}
		sealed := b.Get(storageKey)
		if len(sealed) == 0 {
			return errors.New("数据库结构与当前版本不匹配")
		}
		raw, err := v.cipher.Open(nil, nil, sealed, storageKey)
		if err != nil {
			return errors.New("配置解密失败，请检查 vault.key 和数据库是否匹配")
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&data); err != nil {
			return fmt.Errorf("数据库结构与当前版本不匹配: %w", err)
		}
		return nil
	})
	if err != nil {
		return config{}, err
	}
	c := data.config
	if c.Profiles == nil {
		c.Profiles = []linkProfile{{ID: defaultProfile, Name: "默认规则", Edges: data.Links}}
		if !c.LinksPending && !slices.ContainsFunc(c.Users, func(u subscriber) bool { return u.Pending != "" }) {
			c.LinkMachines = nil
		}
		for i := range c.Users {
			if c.Users[i].ProfileID == "" {
				c.Users[i].ProfileID = defaultProfile
			}
		}
	} else if data.Links != nil {
		return config{}, errors.New("数据库结构与当前版本不匹配：存在两份链路配置")
	}
	if err := c.validateProfiles(); err != nil {
		return config{}, fmt.Errorf("数据库结构与当前版本不匹配：%w", err)
	}
	v.cachePending(revision, c)
	return c, nil
}

func (v *vault) save(c config) error {
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	sealed := v.cipher.Seal(nil, nil, raw, storageKey)
	return v.db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists([]byte("sas"))
		if err != nil {
			return err
		}
		revision := tx.ID()
		tx.OnCommit(func() { v.cachePending(revision, c) })
		return b.Put(storageKey, sealed)
	})
}

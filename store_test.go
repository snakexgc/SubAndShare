package main

import (
	"bytes"
	"strings"
	"testing"

	bolt "go.etcd.io/bbolt"
)

func TestVaultRejectsUnsupportedConfig(t *testing.T) {
	for _, tc := range []struct {
		name string
		key  []byte
		raw  string
	}{
		{"unknown field", storageKey, `{"OldConfig":true}`},
		{"missing panels", storageKey, `{"Users":[{"ID":"user"}]}`},
		{"missing rule", storageKey, `{"Profiles":[{"id":"default"}],"Users":[{"ID":"user","ProfileID":"other","Panels":{}}]}`},
		{"ambiguous rules", storageKey, `{"Profiles":[{"id":"default"}],"Links":[]}`},
		{"old storage key", []byte("config-v0"), `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := newSecurityServer(t).vault
			sealed := v.cipher.Seal(nil, nil, []byte(tc.raw), tc.key)
			if err := v.db.Update(func(tx *bolt.Tx) error {
				b, err := tx.CreateBucketIfNotExists([]byte("sas"))
				if err != nil {
					return err
				}
				return b.Put(tc.key, sealed)
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := v.load(); err == nil || !strings.Contains(err.Error(), "数据库结构与当前版本不匹配") {
				t.Fatalf("expected schema error, got %v", err)
			}
			if err := v.db.View(func(tx *bolt.Tx) error {
				b := tx.Bucket([]byte("sas"))
				if !bytes.Equal(b.Get(tc.key), sealed) || (!bytes.Equal(tc.key, storageKey) && b.Get(storageKey) != nil) {
					t.Fatal("unsupported config was modified")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

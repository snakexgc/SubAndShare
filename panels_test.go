package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func setupPanels(t *testing.T, handler http.Handler) (*server, *config, []string) {
	t.Helper()
	t.Setenv("SAS_KEY_FILE", "")
	v, err := openVault(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = v.db.Close() })
	mock := httptest.NewServer(handler)
	t.Cleanup(mock.Close)
	s := newServer(v)
	cfg, err := s.load()
	if err != nil {
		t.Fatal(err)
	}
	c := &cfg
	var ids []string
	for _, key := range []string{"a", "b", "c"} {
		form := formMachine{Name: key, URL: mock.URL + "/" + key, Mode: "token", Token: "test-admin"}
		if _, err := s.saveMachine(t.Context(), c, form, false); err != nil {
			t.Fatalf("save machine %s: %v", key, err)
		}
		ids = append(ids, c.Machines[len(ids)].ID)
	}
	return s, c, ids
}

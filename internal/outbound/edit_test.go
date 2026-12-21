package outbound

import (
	"reflect"
	"slices"
	"testing"
)

func directEntry(name string) object {
	return object{"tag": name, "protocol": "freedom", "settings": object{}}
}

func fixtureTemplate() *snapshot {
	return &snapshot{
		Template: object{
			"outbounds": []any{directEntry("alpha"), object{"tag": "_bl_pool", "protocol": "loopback"}, directEntry("beta"), directEntry("gamma")},
			"routing":   object{"balancers": []any{object{"tag": "pool"}}},
		},
		Subscriptions: []object{directEntry("provider")},
		Reverse:       []string{"reverse"},
		TestURL:       "https://example.com/check?one=1&two=two",
	}
}

func TestConflictingTagsAndImport(t *testing.T) {
	for _, name := range []string{"alpha", "pool", "provider", "reverse", "_bl_pool", "_bl_new", "-alltags-", "", " x", "y ", "a\nb"} {
		if err := fixtureTemplate().change("outboundSave", request{Value: directEntry(name)}); err == nil {
			t.Errorf("accepted invalid or reserved tag %q", name)
		}
	}
	for _, values := range [][]object{
		nil,
		{directEntry("new"), directEntry("new")},
		{directEntry("new"), directEntry("alpha")},
		{{"tag": "missing-protocol"}},
		{{"tag": "bad", "protocol": "freedom", "settings": []any{}}},
	} {
		if err := fixtureTemplate().change("outboundImport", request{Values: values}); err == nil {
			t.Error("accepted invalid import")
		}
	}
	chain := func(name, upstream string) object {
		return object{"tag": name, "protocol": "socks", "streamSettings": object{"sockopt": object{"dialerProxy": upstream}}}
	}
	for _, values := range [][]object{
		{chain("x", "x")},
		{chain("x", "y"), chain("y", "x")},
		{chain("x", "missing")},
	} {
		if err := fixtureTemplate().change("outboundImport", request{Values: values}); err == nil {
			t.Error("accepted a missing or circular upstream")
		}
	}
	s := fixtureTemplate()
	if err := s.change("outboundImport", request{Values: []object{chain("x", "y"), chain("y", "provider")}}); err != nil {
		t.Fatalf("could not reference a later entry in the batch: %v", err)
	}
}

func TestMovePreservesInternalSlots(t *testing.T) {
	s := fixtureTemplate()
	for _, step := range []struct {
		tag, dir string
		want     []string
	}{
		{"gamma", "first", []string{"gamma", "_bl_pool", "alpha", "beta"}},
		{"alpha", "up", []string{"alpha", "_bl_pool", "gamma", "beta"}},
		{"alpha", "down", []string{"gamma", "_bl_pool", "alpha", "beta"}},
	} {
		if err := s.change("outboundMove", request{Tag: step.tag, Direction: step.dir}); err != nil {
			t.Fatal(err)
		}
		var tags []string
		for _, v := range s.list() {
			tags = append(tags, tag(obj(v)))
		}
		if !slices.Equal(tags, step.want) {
			t.Fatalf("got %v, want %v", tags, step.want)
		}
	}
	for _, r := range []request{
		{Tag: "_bl_pool", Direction: "up"}, {Tag: "provider", Direction: "up"}, {Tag: "gamma", Direction: "up"},
		{Tag: "beta", Direction: "down"}, {Tag: "alpha", Direction: "invalid"},
	} {
		if err := s.change("outboundMove", r); err == nil {
			t.Errorf("invalid move accepted for %s", r.Tag)
		}
	}
	for _, name := range []string{"alpha", "beta"} {
		if err := s.change("outboundDelete", request{Tag: name}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.change("outboundDelete", request{Tag: "gamma"}); err == nil {
		t.Fatal("hidden or subscribed entries cannot replace the last manual outbound")
	}
}

func TestReferencedTagRenameAndDeletion(t *testing.T) {
	// Check each reference separately, so one working guard cannot mask a
	// missing guard elsewhere. An unrelated matching string must not change.
	for name, reference := range map[string]func(*snapshot, string){
		"rule": func(s *snapshot, k string) {
			obj(s.Template["routing"])["rules"] = []any{object{"outboundTag": k, "ruleTag": "alpha"}}
		},
		"fallback": func(s *snapshot, k string) { obj(array(obj(s.Template["routing"])["balancers"])[0])["fallbackTag"] = k },
		"selector": func(s *snapshot, k string) {
			obj(array(obj(s.Template["routing"])["balancers"])[0])["selector"] = []any{k, "beta"}
		},
		"observatory": func(s *snapshot, k string) { s.Template["observatory"] = object{"subjectSelector": []any{k}} },
		"burst":       func(s *snapshot, k string) { s.Template["burstObservatory"] = object{"subjectSelector": []any{k}} },
		"dns": func(s *snapshot, k string) {
			s.Template["dns"] = object{"servers": []any{"localhost", object{"outboundTag": k}}}
		},
		"dialer": func(s *snapshot, k string) {
			obj(s.list()[2])["streamSettings"] = object{"sockopt": object{"dialerProxy": k}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, want := fixtureTemplate(), fixtureTemplate()
			reference(s, "alpha")
			reference(want, "renamed")
			want.list()[0] = directEntry("renamed")
			if err := s.change("outboundDelete", request{Tag: "alpha"}); err == nil {
				t.Fatal("deleted a referenced tag")
			}
			if err := s.change("outboundSave", request{Tag: "alpha", Value: directEntry("renamed")}); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(s, want) {
				t.Fatal("exact reference was lost or unrelated data changed")
			}
		})
	}
}

func TestPrefixAndReadOnlyReferences(t *testing.T) {
	for _, ref := range []func(*snapshot){
		func(s *snapshot) { s.Template["observatory"] = object{"subjectSelector": []any{"al"}} },
		func(s *snapshot) {
			s.Template["observatory"] = object{"subjectSelector": []any{"alpha"}}
			s.Template["outbounds"] = append(s.list(), directEntry("alpha-extra"))
		},
		func(s *snapshot) {
			s.Subscriptions[0]["streamSettings"] = object{"sockopt": object{"dialerProxy": "alpha"}}
		},
	} {
		s := fixtureTemplate()
		ref(s)
		if err := s.change("outboundDelete", request{Tag: "alpha"}); err == nil {
			t.Fatal("removed a prefix or subscribed dependency")
		}
		if err := s.change("outboundSave", request{Tag: "alpha", Value: directEntry("new-tag")}); err == nil {
			t.Fatal("broke a prefix or read-only reference")
		}
	}
	s := fixtureTemplate()
	s.Template["observatory"] = object{"subjectSelector": []any{"al"}}
	if err := s.change("outboundSave", request{Tag: "alpha", Value: directEntry("all")}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(obj(s.Template["observatory"])["subjectSelector"], []any{"al"}) {
		t.Fatal("a matching prefix should be preserved")
	}
}

func TestRenameWithAppendedSuffix(t *testing.T) {
	for _, shared := range []bool{false, true} {
		s := fixtureTemplate()
		s.Template["observatory"] = object{"subjectSelector": []any{"alpha"}}
		want := "alpha-new"
		if shared {
			s.Template["outbounds"] = append(s.list(), directEntry("alpha-peer"))
			want = "alpha"
		}
		if err := s.change("outboundSave", request{Tag: "alpha", Value: directEntry("alpha-new")}); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(obj(s.Template["observatory"])["subjectSelector"], []any{want}) {
			t.Errorf("expected selector %q, shared=%v", want, shared)
		}
	}
}

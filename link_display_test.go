package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestLinkNodeNamesAndOrder(t *testing.T) {
	mock := previewPanels()
	var writes atomic.Int32
	s, c, ids := setupPanels(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The panel uses POST /xray/ to read the routing template.
		if r.Method != http.MethodGet && !strings.HasSuffix(r.URL.Path, "/panel/api/xray/") {
			writes.Add(1)
		}
		mock.ServeHTTP(w, r)
	}))
	applyGraph(t, s, c, []linkEdge{
		{MachineID: ids[0], InboundID: 1, ExitID: ids[0], OutboundTag: "direct"},
		{MachineID: ids[0], InboundID: 1, ExitID: ids[1], OutboundTag: "alternate"},
	})
	addMember(t, s, c, "display", true)
	h := s.handler()
	admin := adminCookie(t, h, "login", testAdminPassword)
	member := memberLogin(t, h, nil, c.Users[0])
	before := memberView(t, h, member)
	if len(before.Nodes) != 2 || before.Status != "active" {
		t.Fatal("missing original nodes")
	}
	writes.Store(0)
	direct, relay := c.Profiles[0].Edges[0], c.Profiles[0].Edges[1]
	save := func(version string, edges []linkEdge, status int) {
		t.Helper()
		checkAPI(t, h, admin, "linksSave", jsonObj{"version": version, "profileId": defaultProfile, "edges": edges}, status)
	}
	version := profileVersion(t, h, admin)
	relay.NodeName = "东京 #1 · 50% & +"
	direct.NodeName = strings.Repeat("港", 64)
	edges := []linkEdge{relay, direct}
	edges[0].NodeName = "  " + relay.NodeName + "  "
	// Only the endpoints identify a path in the editor's save request.
	for i := range edges {
		edges[i].ID, edges[i].TransitID = "", 0
	}
	save(version, edges, 200)
	var inventory linkInventory
	rec := checkAPI(t, h, admin, "linksGet", jsonObj{}, 200)
	if !strings.Contains(rec.Body.String(), `"nodeName":`) {
		t.Fatal("missing nodeName field for the link editor")
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &inventory); err != nil || len(inventory.Profiles) != 1 ||
		!slices.Equal(inventory.Profiles[0].Edges, []linkEdge{relay, direct}) {
		t.Fatal("node order, normalized names or path identities did not persist", err)
	}
	after := memberView(t, h, member)
	if len(after.Nodes) != 2 || after.Link != before.Link {
		t.Fatal("display edits changed the subscription grant")
	}
	for i, name := range []string{relay.NodeName, direct.NodeName} {
		n := after.Nodes[i]
		parsed, err := url.Parse(n.Link)
		if err != nil || n.Name != name || parsed.Fragment != name || n.Relay != (i == 0) {
			t.Fatalf("node %d has the wrong name, URI fragment or position", i)
		}
		original, _, _ := strings.Cut(before.Nodes[1-i].Link, "#")
		if current, _, _ := strings.Cut(n.Link, "#"); current != original {
			t.Fatalf("display edits changed the endpoint, credentials or query of node %d", i)
		}
	}

	edges[0].NodeName = "   "
	save(inventory.Version, edges, 200)
	save(inventory.Version, edges, 400) // A name-only change must invalidate stale editors.
	if nodes := memberView(t, h, member).Nodes; len(nodes) != 2 || nodes[0] != before.Nodes[1] || nodes[1] != after.Nodes[1] {
		t.Fatal("clearing one name did not restore just that node's automatic name and URI")
	}
	slices.Reverse(edges)
	save(profileVersion(t, h, admin), edges, 200)
	if nodes := memberView(t, h, member).Nodes; len(nodes) != 2 || nodes[0] != after.Nodes[1] || nodes[1] != before.Nodes[1] {
		t.Fatal("changing just the order must keep each name with its path")
	}
	version = profileVersion(t, h, admin)
	for _, bad := range []string{strings.Repeat("港", 65), "a\nb", "a\x00b", "a\u2028b", "a\u2029b"} {
		edges[0].NodeName = bad
		save(version, edges, 400)
	}
	fresh, err := s.load()
	if err != nil || !reflect.DeepEqual(c.Users, fresh.Users) || fresh.LinksPending {
		t.Fatal("display edits changed user bindings or left a pending task", err)
	}
	if n := writes.Load(); n != 0 {
		t.Fatalf("display edits triggered %d panel writes", n)
	}
}

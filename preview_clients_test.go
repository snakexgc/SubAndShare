package main

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// The preview models the independent panel APIs. It serves non-routable
// example links and does not run a proxy or simulate real usage.
type previewClients map[string]*previewClient

type previewClient struct {
	fields   previewRow
	ids      []any
	up, down int64
}

func (c *previewClient) traffic() previewRow {
	return previewRow{"up": c.up, "down": c.down, "email": c.fields["email"], "subId": c.fields["subId"],
		"enable": c.fields["enable"], "total": c.fields["totalGB"], "expiryTime": c.fields["expiryTime"]}
}

// Match the built-in preview panels' advertised endpoints. Use a separate
// UUID for each client so a subscription from another user is detectable.
func (c *previewClient) previewLink(row previewRow) string {
	settings := row["settings"].(previewRow)
	reality := row["streamSettings"].(previewRow)["realitySettings"].(previewRow)
	client := reality["settings"].(previewRow)
	q := url.Values{
		"encryption": {"none"}, "fp": {"edge"}, "security": {"reality"}, "sni": {"www.example.org"},
		"type": {"tcp"}, "flow": {"xtls-rprx-vision"}, "pbk": {strings.Repeat("A", 43)}, "sid": {"ab"},
	}
	if value, _ := settings["encryption"].(string); value != "" {
		q.Set("encryption", value)
	}
	for param, key := range map[string]string{"pbk": "publicKey", "fp": "fingerprint", "spx": "spiderX", "pqv": "mldsa65Verify"} {
		if value, _ := client[key].(string); value != "" {
			q.Set(param, value)
		}
	}
	if names, _ := reality["serverNames"].([]any); len(names) > 0 {
		q.Set("sni", names[0].(string))
	}
	if ids, _ := reality["shortIds"].([]any); len(ids) > 0 {
		q.Set("sid", ids[0].(string))
	}
	return fmt.Sprintf("vless://%s@%s:%v?%s#preview-%d", c.fields["uuid"], row["shareAddr"], row["port"], q.Encode(), row["id"])
}

func (cs previewClients) withGrants(rows []previewRow) []previewRow {
	for i, row := range rows {
		fields, ok := row["settings"].(previewRow)
		if !ok {
			continue
		}
		clients := []previewRow{}
		for _, c := range cs {
			if slices.Contains(c.ids, any(float64(row["id"].(int)))) {
				client := maps.Clone(c.fields)
				client["id"] = client["uuid"]
				clients = append(clients, client)
			}
		}
		fields = maps.Clone(fields)
		fields["clients"] = clients
		rows[i] = maps.Clone(row)
		rows[i]["settings"] = fields
	}
	return rows
}

func (cs previewClients) request(w http.ResponseWriter, r *http.Request, path string, req previewRow, inbounds map[int]previewRow, reply func(any)) {
	parts := strings.Split(path, "/")
	email := r.URL.Query().Get("email")
	if len(parts) == 3 {
		email = parts[2]
		if parts[2] == "attach" || parts[2] == "detach" {
			email = parts[1]
		}
	}
	ids, _ := req["inboundIds"].([]any)
	missing := func() {
		respond(w, 200, previewRow{"success": false, "msg": "获取失败 (record not found)", "obj": nil})
	}
	switch {
	case path == "clients/list":
		records := []previewRow{}
		for _, name := range slices.Sorted(maps.Keys(cs)) {
			c := cs[name]
			row := maps.Clone(c.fields)
			row["inboundIds"], row["traffic"] = c.ids, c.traffic()
			records = append(records, row)
		}
		reply(records)
		return
	case path == "clients/add":
		fields, _ := req["client"].(previewRow)
		name, _ := fields["email"].(string)
		if name == "" || cs[name] != nil || len(ids) == 0 {
			http.Error(w, "invalid create", 400)
			return
		}
		seed := random(16)
		if id, ok := fields["id"].(string); ok && id != "" {
			fields["uuid"] = id
			delete(fields, "id")
		}
		if fields["uuid"] == nil || fields["uuid"] == "" {
			fields["uuid"] = fmt.Sprintf("%s-%s-4%s-8%s-%s", seed[:8], seed[8:12], seed[13:16], seed[17:20], seed[20:])
		}
		cs[name] = &previewClient{fields: fields, ids: ids}
		reply(nil)
		return
	case strings.HasPrefix(path, "clients/get/subId/"), strings.HasPrefix(path, "clients/subLinks/"):
		for _, c := range cs {
			if c.fields["subId"] != parts[len(parts)-1] {
				continue
			}
			if parts[1] == "get" {
				reply([]previewRow{{"client": c.fields, "inboundIds": c.ids}})
			} else {
				var links []string
				for _, id := range c.ids {
					if row := inbounds[int(id.(float64))]; row != nil {
						links = append(links, c.previewLink(row))
					}
				}
				reply(links)
			}
			return
		}
		missing()
		return
	}
	c := cs[email]
	if c == nil {
		missing()
		return
	}
	switch path {
	case "clients/get":
		reply(previewRow{"client": c.fields, "inboundIds": c.ids})
		return
	case "clients/traffic/" + email:
		reply(c.traffic())
		return
	case "clients/update":
		maps.Copy(c.fields, req)
		if id, ok := req["id"].(string); ok && id != "" {
			c.fields["uuid"] = id
			delete(c.fields, "id")
		}
	case "clients/" + email + "/attach":
		c.ids = append(c.ids, ids...)
	case "clients/" + email + "/detach":
		c.ids = slices.DeleteFunc(c.ids, func(id any) bool { return slices.Contains(ids, id) })
	case "clients/resetTraffic/" + email:
		// Native 3x-ui restores accounts disabled by quota exhaustion
		// when it resets the counters.
		if total, _ := c.fields["totalGB"].(float64); total > 0 && c.up+c.down >= int64(total) {
			c.fields["enable"] = true
		}
		c.up, c.down = 0, 0
	case "clients/updateTraffic/" + email:
		up, okUp := req["upload"].(float64)
		down, okDown := req["download"].(float64)
		if !okUp || !okDown {
			http.Error(w, "invalid counters", 400)
			return
		}
		c.up, c.down = int64(up), int64(down)
	case "clients/del":
		delete(cs, email)
	default:
		http.NotFound(w, r)
		return
	}
	reply(nil)
}

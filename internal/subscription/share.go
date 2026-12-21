package subscription

import (
	"context"
	"errors"
	"strings"
	"unicode"

	"subandshare/internal/panel"
)

// PortalLinks obtains the panel's original URIs for an authorized client.
// A spent or expired grant still has a view, but no import credentials.
func PortalLinks(ctx context.Context, a API, r Record, x Input) (View, []string, error) {
	if !x.Enable || x.Validate() != nil {
		return View{}, nil, ErrDenied
	}
	before, err := authorizedView(ctx, a, r, x)
	if err != nil || !before.CanShare() {
		return before, nil, err
	}
	var links []string
	if err := a.Do(ctx, "GET", "/clients/subLinks/"+r.SubID, nil, &links); err != nil {
		return View{}, nil, err
	}
	for _, link := range links {
		if !validLink(link) {
			return View{}, nil, ErrDenied
		}
	}
	// Link generation can be slow. Verify ownership, quota and grants again.
	v, err := authorizedView(ctx, a, r, x)
	if err != nil || !v.CanShare() {
		return v, nil, err
	}
	return v, links, nil
}

func authorizedView(ctx context.Context, a API, r Record, x Input) (View, error) {
	o, err := lookup(ctx, a, r)
	if errors.Is(err, panel.ErrNotFound) {
		return View{}, ErrDenied
	}
	if err != nil {
		return View{}, err
	}
	// The admin subLinks endpoint cannot authenticate a user's device.
	if o.Client.LimitHwid != 0 || len(o.InboundIDs) == 0 || len(o.ExternalLinks) != 0 {
		return View{}, ErrDenied
	}
	v, err := o.view(ctx, a)
	if err != nil {
		return View{}, err
	}
	if !v.matchesGrant(x) {
		return View{}, ErrDenied
	}
	return v, nil
}

func validLink(s string) bool {
	value, ok := strings.CutPrefix(s, "vless://")
	if !ok || value == "" || strings.IndexFunc(s, unicode.IsControl) >= 0 ||
		strings.ContainsAny(s, "\u2028\u2029") {
		return false
	}
	return true
}

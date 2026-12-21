package main

import (
	"testing"

	"subandshare/internal/inbound"
)

func TestNodeLinkMatching(t *testing.T) {
	address := inbound.Summary{Protocol: "vless", Port: 443, ShareAddrStrategy: "custom", ShareAddr: "A.example", Enable: true}
	ipv6 := inbound.Summary{Protocol: "vless", Port: 443, ShareAddrStrategy: "custom", ShareAddr: "2001:db8::1", Enable: true}
	key := inbound.Summary{Protocol: "vless", Port: 8443, ShareAddrStrategy: "custom", ShareAddr: "internal.example", Enable: true, RealityPublicKey: "key2", Encryption: "kem"}
	excluded := inbound.Summary{Protocol: "vless", Port: 80, Enable: true, ExcludeFromSub: true}
	for _, tc := range []struct {
		name string
		row  inbound.Summary
		link string
		want bool
	}{
		{"custom address", address, "vless://id@a.example:443?type=tcp#%E4%B8%80", true},
		{"wrong address", address, "vless://id@other.example:443", false},
		{"wrong port", address, "vless://id@a.example:80", false},
		{"IPv6", ipv6, "vless://id@[2001:db8:0::1]:443#v6", true},
		{"host override", key, "vless://id@override.example:999?pbk=key2&encryption=kem", true},
		{"wrong public key", key, "vless://id@internal.example:8443?pbk=wrong&encryption=kem", false},
		{"wrong encryption", key, "vless://id@internal.example:8443?pbk=key2&encryption=none", false},
		{"excluded", excluded, "vless://id@a.example:80", false},
		{"unsupported scheme", address, "ss://id@a.example:443", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target, ok := parseTarget(tc.link)
			if (ok && target.matches(tc.row)) != tc.want {
				t.Fatal("wrong share mapping")
			}
		})
	}
}

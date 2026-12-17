package engine

import (
	"errors"
	"net/url"
	"testing"

	"github.com/jedwards1230/anyctl/internal/manifest"
	"github.com/jedwards1230/anyctl/internal/pathdeny"
)

// TestDenyRedirectCheck covers the redirect-hop matcher directly: hops are
// matched by full path and, on the base host, relative to the base_url prefix;
// a hop off the base host is matched by full path only; no rules = no hook; a
// malformed block fails closed.
func TestDenyRedirectCheck(t *testing.T) {
	svc := &manifest.Service{Name: "jf", Deny: []manifest.DenyRule{
		{Methods: []string{"GET"}, Paths: []string{"/Auth/Keys/**"}},
		{Paths: []string{"/"}},
	}}
	hook := denyRedirectCheck(svc, "https://media.example/jf")
	cases := []struct {
		method, hop string
		denied      bool
	}{
		{"GET", "https://media.example/jf/Auth/Keys", true},
		{"GET", "https://MEDIA.example/JF/auth/keys/x", true},
		{"GET", "https://media.example/Auth/Keys", true}, // full path matches too (fail closed)
		{"GET", "https://media.example/jf", true},        // the prefix itself is "/" relative
		{"GET", "https://media.example/jf/", true},
		{"GET", "https://media.example/jfx/Auth/Keys", false},
		{"GET", "https://other.example/jf/Auth/Keys", false}, // off-host: full path only
		{"POST", "https://media.example/jf/Auth/Keys", false},
		{"GET", "https://media.example/jf/System/Info", false},
	}
	for _, tc := range cases {
		u, err := url.Parse(tc.hop)
		if err != nil {
			t.Fatal(err)
		}
		var d *pathdeny.DeniedError
		if got := errors.As(hook(tc.method, u), &d); got != tc.denied {
			t.Errorf("hook(%s %s) denied = %v, want %v", tc.method, tc.hop, got, tc.denied)
		}
	}

	if denyRedirectCheck(&manifest.Service{Name: "x"}, "https://h") != nil {
		t.Error("no deny rules must install no redirect hook")
	}
	bad := denyRedirectCheck(&manifest.Service{Name: "x", Deny: []manifest.DenyRule{{Paths: []string{"nope"}}}}, "https://h")
	var cfg *manifest.ConfigError
	if err := bad("GET", &url.URL{Path: "/anything"}); !errors.As(err, &cfg) {
		t.Errorf("malformed deny hook err = %v, want *manifest.ConfigError", err)
	}
}

package pathdeny

import (
	"errors"
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	cases := []struct{ in, want string }{
		{"/Auth/Keys", "/Auth/Keys"},
		{"Auth/Keys", "/Auth/Keys"},
		{"", "/"},
		{"/", "/"},
		{"/Auth/Keys/", "/Auth/Keys"},
		{"//Auth///Keys//", "/Auth/Keys"},
		{"/Auth/./Keys", "/Auth/Keys"},
		{"/Users/../Auth/Keys", "/Auth/Keys"},
		{"/../../Auth/Keys", "/Auth/Keys"},
		{"/Auth/Keys?api_key=x", "/Auth/Keys"},
		{"/Auth/Keys#frag", "/Auth/Keys"},
		{"/Auth%2FKeys", "/Auth/Keys"},
		{"/Auth%2fKeys", "/Auth/Keys"},
		{"/%41uth/Keys", "/Auth/Keys"},
		{"/Auth%252FKeys", "/Auth/Keys"},
		{"/Auth%25252FKeys", "/Auth/Keys"},
		{"/x/%2e%2e/Auth/Keys", "/Auth/Keys"},
		{"/x/%252e%252e/Auth/Keys", "/Auth/Keys"},
		{`/Auth\Keys`, "/Auth/Keys"},
		{"/Auth%5CKeys", "/Auth/Keys"},
		{"/Auth/Keys%3Fx", "/Auth/Keys?x"}, // an encoded ? is part of the segment, not a query
		{"/bad%zzescape", "/bad%zzescape"},
	}
	for _, tc := range cases {
		if got := Normalize(tc.in); got != tc.want {
			t.Errorf("Normalize(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestCompile(t *testing.T) {
	valid := []string{"/", "/Auth/Keys", "/Auth/Keys/**", "/**", "/Items/*", "/Items/*.json", "/a/**/b", "/System/Restart"}
	for _, p := range valid {
		if _, err := Compile(p); err != nil {
			t.Errorf("Compile(%q) err = %v, want nil", p, err)
		}
	}
	invalid := map[string]string{
		"":               "empty",
		"Auth/Keys":      "must start with /",
		"/Auth/Keys/":    "must not end with /",
		"/Auth//Keys":    "empty segment",
		"/Auth/./Keys":   `"." segment`,
		"/Auth/../Keys":  `".." segment`,
		"/Auth/Keys?x=1": "not allowed",
		"/Auth/Keys#f":   "not allowed",
		"/Auth%2FKeys":   "not allowed",
		`/Auth\Keys`:     "not allowed",
		"/Users/{id}":    "not allowed",
		"/a**":           "whole segment",
		"/a/***":         "whole segment",
		"/a/\tb":         "control character",
	}
	for p, want := range invalid {
		_, err := Compile(p)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Compile(%q) err = %v, want containing %q", p, err, want)
		}
	}
}

func TestMatch(t *testing.T) {
	cases := []struct {
		pattern string
		path    string // raw request path; normalized before matching
		cs      bool
		want    bool
	}{
		// exact
		{"/Auth/Keys", "/Auth/Keys", false, true},
		{"/Auth/Keys", "/Auth/Keys/abc", false, false},
		{"/Auth/Keys", "/Auth", false, false},
		{"/Auth/Keys", "/Auth/KeysX", false, false},
		// bypass attempts that must still match
		{"/Auth/Keys", "/Auth/Keys/", false, true},
		{"/Auth/Keys", "//Auth//Keys", false, true},
		{"/Auth/Keys", "/Auth/./Keys", false, true},
		{"/Auth/Keys", "/Library/../Auth/Keys", false, true},
		{"/Auth/Keys", "/Auth%2FKeys", false, true},
		{"/Auth/Keys", "/Auth%252FKeys", false, true},
		{"/Auth/Keys", "/%61uth/keys", false, true},
		{"/Auth/Keys", "/auth/keys", false, true},
		{"/Auth/Keys", "/AUTH/KEYS?x=1", false, true},
		{"/Auth/Keys", `/Auth\Keys`, false, true},
		// case-sensitive opt-in
		{"/Auth/Keys", "/auth/keys", true, false},
		{"/Auth/Keys", "/Auth/Keys", true, true},
		// * within a segment
		{"/Items/*", "/Items/123", false, true},
		{"/Items/*", "/Items", false, false},
		{"/Items/*", "/Items/1/2", false, false},
		{"/Items/*.json", "/Items/a.json", false, true},
		{"/Items/*.json", "/Items/a.xml", false, false},
		{"/Items/a*b*c", "/Items/axxbyyc", false, true},
		{"/Items/a*b*c", "/Items/axxbyy", false, false},
		// ** any depth
		{"/Auth/Keys/**", "/Auth/Keys", false, true},
		{"/Auth/Keys/**", "/Auth/Keys/abc", false, true},
		{"/Auth/Keys/**", "/Auth/Keys/a/b/c", false, true},
		{"/Auth/Keys/**", "/Auth/KeysX", false, false},
		{"/**", "/", false, true},
		{"/**", "/anything/at/all", false, true},
		{"/a/**/z", "/a/z", false, true},
		{"/a/**/z", "/a/b/c/z", false, true},
		{"/a/**/z", "/a/b/c/y", false, false},
		{"/", "/", false, true},
		{"/", "/a", false, false},
	}
	for _, tc := range cases {
		p, err := Compile(tc.pattern)
		if err != nil {
			t.Fatalf("Compile(%q): %v", tc.pattern, err)
		}
		if got := p.Match(Normalize(tc.path), tc.cs); got != tc.want {
			t.Errorf("%q.Match(%q, cs=%v) = %v, want %v", tc.pattern, tc.path, tc.cs, got, tc.want)
		}
	}
}

func TestCompileMethods(t *testing.T) {
	for _, in := range [][]string{nil, {}, {"*"}, {"GET", "*"}} {
		m, err := CompileMethods(in)
		if err != nil || m != nil {
			t.Errorf("CompileMethods(%v) = %v, %v; want nil (all methods)", in, m, err)
		}
	}
	m, err := CompileMethods([]string{"get", "Post"})
	if err != nil || !m["GET"] || !m["POST"] || len(m) != 2 {
		t.Errorf("CompileMethods(get, Post) = %v, %v", m, err)
	}
	for _, bad := range []string{"", "GE T", "G3T", "/"} {
		if _, err := CompileMethods([]string{bad}); err == nil {
			t.Errorf("CompileMethods(%q) err = nil, want error", bad)
		}
	}
}

func TestCheck(t *testing.T) {
	keys, _ := Compile("/Auth/Keys/**")
	restart, _ := Compile("/System/Restart")
	shutdown, _ := Compile("/System/Shutdown")
	rules := []Rule{
		{Methods: map[string]bool{"GET": true}, Patterns: []Pattern{keys}, Reason: "returns every API key's secret"},
		{Methods: map[string]bool{"POST": true}, Patterns: []Pattern{restart, shutdown}},
	}
	cases := []struct {
		method, path string
		denied       bool
		pattern      string
	}{
		{"GET", "/Auth/Keys", true, "/Auth/Keys/**"},
		{"get", "/auth/keys/", true, "/Auth/Keys/**"},
		{"", "/Auth/Keys", true, "/Auth/Keys/**"}, // empty method = GET
		{"POST", "/Auth/Keys", false, ""},
		{"DELETE", "/Auth/Keys/abc", false, ""},
		{"POST", "/System/Restart", true, "/System/Restart"},
		{"POST", "/system/shutdown?force=true", true, "/System/Shutdown"},
		{"GET", "/System/Restart", false, ""},
		{"GET", "/Library/VirtualFolders", false, ""},
	}
	for _, tc := range cases {
		err := Check(rules, tc.method, tc.path)
		var d *DeniedError
		if got := errors.As(err, &d); got != tc.denied {
			t.Errorf("Check(%s %s) denied = %v (%v), want %v", tc.method, tc.path, got, err, tc.denied)
			continue
		}
		if tc.denied && d.Pattern != tc.pattern {
			t.Errorf("Check(%s %s) pattern = %q, want %q", tc.method, tc.path, d.Pattern, tc.pattern)
		}
	}
	if err := Check(nil, "GET", "/Auth/Keys"); err != nil {
		t.Errorf("Check(no rules) = %v, want nil", err)
	}
	all := []Rule{{Patterns: []Pattern{keys}}}
	if err := Check(all, "PATCH", "/Auth/Keys/x"); err == nil {
		t.Error("rule with no methods must deny every method")
	}
}

func TestDeniedErrorMessage(t *testing.T) {
	e := &DeniedError{Method: "GET", Path: "/Auth/Keys", Pattern: "/Auth/Keys/**", Reason: "returns every API key's secret"}
	msg := e.Error()
	for _, want := range []string{"denied", "GET /Auth/Keys", `"/Auth/Keys/**"`, "nothing was sent", "returns every API key's secret"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q missing %q", msg, want)
		}
	}
	if strings.HasSuffix((&DeniedError{Method: "GET", Path: "/a", Pattern: "/a"}).Error(), ": ") {
		t.Error("message without a reason must not end in a dangling separator")
	}
}

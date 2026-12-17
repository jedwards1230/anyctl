package cli

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jedwards1230/anyctl/internal/agentsafety"
)

// denyManifest is a Jellyfin-shaped manifest: the generic verbs stay available,
// but GET /Auth/Keys (every API key's secret) and the restart/shutdown writes
// are denied. Named commands cover a literal denied path, a templated path that
// resolves to a denied one, an allowed path, and a pipeline step.
const denyManifest = `
name: jellyfin
auth:
  strategy: none
deny:
  - methods: [GET]
    paths: ["/Auth/Keys/**"]
    reason: returns every API key's secret
  - methods: [POST]
    paths: [/System/Restart, /System/Shutdown]
commands:
  keys:
    method: GET
    path: /Auth/Keys
  any:
    method: GET
    path: "/{arg.0}"
  libraries:
    method: GET
    path: /Library/VirtualFolders
  restart-flow:
    steps:
      - id: info
        method: GET
        path: /System/Info
      - id: restart
        method: POST
        path: /System/Restart
`

// TestDenyRulesCLI drives the deny: rules end-to-end through Run() against an
// httptest upstream: every denied request exits 7 with the rule's reason on
// stderr and never reaches the server, for generic verbs, named commands
// (literal and templated paths), pipeline steps and --dry-run alike; allowed
// requests still go through.
func TestDenyRulesCLI(t *testing.T) {
	cases := []struct {
		name       string
		args       []string
		wantCode   int
		wantHits   int32
		wantStderr string
	}{
		{name: "verb get denied", args: []string{"svc", "jellyfin", "get", "/Auth/Keys"}, wantCode: agentsafety.ExitDenied, wantStderr: "returns every API key's secret"},
		{name: "verb get denied below", args: []string{"svc", "jellyfin", "get", "/Auth/Keys/abc"}, wantCode: agentsafety.ExitDenied},
		{name: "verb get lowercase bypass", args: []string{"svc", "jellyfin", "get", "/auth/keys"}, wantCode: agentsafety.ExitDenied},
		{name: "verb get encoded slash bypass", args: []string{"svc", "jellyfin", "get", "/Auth%2FKeys"}, wantCode: agentsafety.ExitDenied},
		{name: "verb get dotdot bypass", args: []string{"svc", "jellyfin", "get", "/Library/../Auth/Keys/"}, wantCode: agentsafety.ExitDenied},
		{name: "verb get query ignored", args: []string{"svc", "jellyfin", "get", "/Auth/Keys?api_key=x"}, wantCode: agentsafety.ExitDenied},
		{name: "verb get dry-run denied", args: []string{"--dry-run", "svc", "jellyfin", "get", "/Auth/Keys"}, wantCode: agentsafety.ExitDenied, wantStderr: "nothing was sent"},
		{name: "verb post restart denied", args: []string{"svc", "jellyfin", "post", "/System/Restart"}, wantCode: agentsafety.ExitDenied},
		{name: "verb post other method allowed path", args: []string{"svc", "jellyfin", "post", "/Auth/Keys"}, wantCode: agentsafety.ExitOK, wantHits: 1},
		{name: "verb get allowed", args: []string{"svc", "jellyfin", "get", "/System/Info"}, wantCode: agentsafety.ExitOK, wantHits: 1},
		{name: "named literal denied", args: []string{"svc", "jellyfin", "keys"}, wantCode: agentsafety.ExitDenied},
		{name: "named templated denied", args: []string{"svc", "jellyfin", "any", "Auth/Keys"}, wantCode: agentsafety.ExitDenied},
		{name: "named allowed", args: []string{"svc", "jellyfin", "libraries"}, wantCode: agentsafety.ExitOK, wantHits: 1},
		{name: "pipeline step denied", args: []string{"svc", "jellyfin", "restart-flow"}, wantCode: agentsafety.ExitDenied, wantHits: 1},
		{name: "pipeline dry-run denied", args: []string{"--dry-run", "svc", "jellyfin", "restart-flow"}, wantCode: agentsafety.ExitDenied},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if strings.Contains(strings.ToLower(r.URL.Path), "auth/keys") && r.Method == http.MethodGet {
					t.Errorf("denied path reached the server: %s %s", r.Method, r.URL.Path)
				}
				_, _ = w.Write([]byte(`{"ok":true}`))
			}))
			defer srv.Close()

			dir := t.TempDir()
			writeService(t, dir, "jellyfin", denyManifest)
			bindBaseURL(t, dir, "jellyfin", srv.URL)
			t.Setenv("ANYCTL_CONFIG_DIR", dir)

			var out, errb bytes.Buffer
			code := Run(tc.args, &out, &errb)
			if code != tc.wantCode {
				t.Fatalf("exit = %d, want %d (stdout %q, stderr %q)", code, tc.wantCode, out.String(), errb.String())
			}
			if hits.Load() != tc.wantHits {
				t.Fatalf("server hits = %d, want %d", hits.Load(), tc.wantHits)
			}
			if tc.wantCode == agentsafety.ExitDenied && !strings.Contains(errb.String(), "denied by manifest deny rule") {
				t.Fatalf("stderr = %q, want the deny refusal", errb.String())
			}
			if tc.wantStderr != "" && !strings.Contains(errb.String(), tc.wantStderr) {
				t.Fatalf("stderr = %q, want containing %q", errb.String(), tc.wantStderr)
			}
		})
	}
}

// TestDenyRulesLint proves `anyctl lint` rejects a malformed deny glob (exit 2)
// and accepts the well-formed Jellyfin-shaped block.
func TestDenyRulesLint(t *testing.T) {
	dir := t.TempDir()
	writeService(t, dir, "jellyfin", denyManifest)
	t.Setenv("ANYCTL_CONFIG_DIR", dir)
	var out, errb bytes.Buffer
	if code := Run([]string{"lint"}, &out, &errb); code != agentsafety.ExitOK {
		t.Fatalf("lint valid deny: exit = %d (stderr %q)", code, errb.String())
	}

	bad := t.TempDir()
	writeService(t, bad, "jellyfin", "name: jellyfin\nauth:\n  strategy: none\ndeny:\n  - paths: [\"/Auth/Key**\"]\n")
	t.Setenv("ANYCTL_CONFIG_DIR", bad)
	out.Reset()
	errb.Reset()
	if code := Run([]string{"lint"}, &out, &errb); code != agentsafety.ExitUsage {
		t.Fatalf("lint bad deny: exit = %d, want 2 (stdout %q, stderr %q)", code, out.String(), errb.String())
	}
	if !strings.Contains(out.String()+errb.String(), "whole segment") {
		t.Fatalf("lint output %q / %q, want the glob error", out.String(), errb.String())
	}
}

// TestDenyRulesMalformedFailsClosed proves a malformed deny: block never
// degrades to "allow": invoking the service (without running lint first) fails
// with a config error (exit 2) and sends nothing.
func TestDenyRulesMalformedFailsClosed(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	dir := t.TempDir()
	writeService(t, dir, "jellyfin", "name: jellyfin\nauth:\n  strategy: none\ndeny:\n  - paths: [\"/Auth/Keys/\"]\n")
	bindBaseURL(t, dir, "jellyfin", srv.URL)
	t.Setenv("ANYCTL_CONFIG_DIR", dir)

	var out, errb bytes.Buffer
	if code := Run([]string{"svc", "jellyfin", "get", "/Auth/Keys"}, &out, &errb); code != agentsafety.ExitUsage {
		t.Fatalf("exit = %d, want 2 (stderr %q)", code, errb.String())
	}
	if hits.Load() != 0 {
		t.Fatalf("server hit %d times, want 0", hits.Load())
	}
}

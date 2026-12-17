package mcpserver_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	mcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/jedwards1230/anyctl/internal/manifest"
	"github.com/jedwards1230/anyctl/internal/mcpserver"
)

// TestToolCallDenied proves the MCP face applies deny: rules exactly like the
// CLI: a denied generic-verb or named-command call (and its dry_run) returns an
// IsError result whose structured class is "denied" and whose text names the
// rule's reason, and nothing reaches the upstream. An allowed call still works.
func TestToolCallDenied(t *testing.T) {
	var hits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer ts.Close()

	loaded := buildTestLoaded(ts.URL)
	svc := loaded.Services["testsvc"]
	svc.Deny = []manifest.DenyRule{
		{Methods: []string{"GET"}, Paths: []string{"/Auth/Keys/**"}, Reason: "returns every API key's secret"},
		{Methods: []string{"POST"}, Paths: []string{"/System/Restart"}},
	}
	svc.Commands["keys"] = manifest.Command{Help: "api keys", Method: "GET", Path: "/auth/keys"}
	srv := mcpserver.BuildServer(loaded, loaded.Config, "v9.9.9", noop.NewTracerProvider().Tracer("test"), io.Discard, mcpserver.Options{})
	session := connectClientServer(t, srv)

	cases := []struct {
		name   string
		tool   string
		args   map[string]any
		denied bool
		reason string
	}{
		{name: "verb get denied", tool: "testsvc_get", args: map[string]any{"path": "/Auth/Keys"}, denied: true, reason: "returns every API key's secret"},
		{name: "verb get encoded bypass", tool: "testsvc_get", args: map[string]any{"path": "/AUTH%2fkeys/"}, denied: true},
		{name: "verb get dry_run denied", tool: "testsvc_get", args: map[string]any{"path": "/Auth/Keys", "dry_run": true}, denied: true},
		{name: "verb post denied", tool: "testsvc_post", args: map[string]any{"path": "/System/Restart"}, denied: true},
		{name: "named denied", tool: "testsvc_keys", args: map[string]any{}, denied: true},
		{name: "allowed", tool: "testsvc_ping", args: map[string]any{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := hits.Load()
			res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tc.tool, Arguments: tc.args})
			if err != nil {
				t.Fatalf("CallTool: %v", err)
			}
			if res.IsError != tc.denied {
				t.Fatalf("IsError = %v, want %v; content %v", res.IsError, tc.denied, res.Content)
			}
			if !tc.denied {
				if hits.Load() != before+1 {
					t.Fatalf("allowed call did not reach upstream")
				}
				return
			}
			if hits.Load() != before {
				t.Fatalf("denied call reached upstream")
			}
			raw, _ := json.Marshal(res.StructuredContent)
			var sc struct {
				Error string `json:"error"`
				Class string `json:"class"`
			}
			if err := json.Unmarshal(raw, &sc); err != nil {
				t.Fatalf("structured content %s: %v", raw, err)
			}
			if sc.Class != "denied" || !strings.Contains(sc.Error, "denied by manifest deny rule") {
				t.Fatalf("structured error = %+v, want class denied", sc)
			}
			if tc.reason != "" && !strings.Contains(sc.Error, tc.reason) {
				t.Fatalf("error %q missing reason %q", sc.Error, tc.reason)
			}
		})
	}
}

package mcpserver_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	mcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/jedwards1230/anyctl/internal/manifest"
	"github.com/jedwards1230/anyctl/internal/mcpserver"
)

// TestNamedToolQueryAndLimitDispatch drives a named tool end to end and checks
// what the upstream receives: query merges with the manifest's own query (the
// CLI's --query), limit is sent as limit=N and caps the paged item count (the
// CLI's --limit), and a filtered arg arrives decoded.
func TestNamedToolQueryAndLimitDispatch(t *testing.T) {
	var seen []url.Values
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.Query())
		w.Header().Set("Content-Type", "application/json")
		// Every page is full and advertises a next cursor, so only the limit
		// can stop the loop early.
		_, _ = fmt.Fprintf(w, `{"data":[1,2,3],"next":"c%d"}`, len(seen))
	}))
	defer ts.Close()

	loaded := &manifest.Loaded{
		Config: manifest.Config{Secret: manifest.SecretResolver{Command: []string{"op", "read", "{ref}"}}},
		Services: map[string]*manifest.Service{"svc": {
			Name: "svc", BaseURL: ts.URL, Transport: "http",
			Commands: map[string]manifest.Command{
				"search": {
					Method: "GET", Path: "/items", Query: "term={arg0|query}",
					Pagination: manifest.Pagination{Style: "cursor", Param: "cursor", Next: ".next", Data: ".data"},
				},
			},
		}},
	}
	srv := mcpserver.BuildServer(loaded, loaded.Config, "v0", noop.NewTracerProvider().Tracer("test"), nil, mcpserver.Options{})
	session := connectClientServer(t, srv)

	cases := []struct {
		name      string
		args      map[string]any
		wantErr   bool
		wantCalls int
		wantQuery map[string]string
	}{
		{
			name:      "query merged and limit caps paging",
			args:      map[string]any{"arg0": "the matrix", "query": "status=active", "limit": 4},
			wantCalls: 2,
			wantQuery: map[string]string{"term": "the matrix", "status": "active", "limit": "4"},
		},
		{
			name:    "invalid limit is a tool error",
			args:    map[string]any{"arg0": "x", "limit": 0},
			wantErr: true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			seen = nil
			res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "svc_search", Arguments: c.args})
			if err != nil {
				t.Fatalf("CallTool: %v", err)
			}
			if res.IsError != c.wantErr {
				t.Fatalf("IsError = %v, want %v (content %v)", res.IsError, c.wantErr, res.Content)
			}
			if c.wantErr {
				if len(seen) != 0 {
					t.Errorf("an invalid limit must not reach the upstream; got %d calls", len(seen))
				}
				return
			}
			if len(seen) != c.wantCalls {
				t.Fatalf("upstream calls = %d, want %d (limit must stop paging)", len(seen), c.wantCalls)
			}
			for k, want := range c.wantQuery {
				if got := seen[0].Get(k); got != want {
					t.Errorf("first request %s = %q, want %q (all: %v)", k, got, want, seen[0])
				}
			}
		})
	}
}

// TestVerbToolDescribesServicePath proves a generic verb tool's path example is
// derived from the service's own commands, not a hardcoded foreign API path.
func TestVerbToolDescribesServicePath(t *testing.T) {
	loaded := &manifest.Loaded{
		Config: manifest.Config{Secret: manifest.SecretResolver{Command: []string{"op", "read", "{ref}"}}},
		Services: map[string]*manifest.Service{"radarr": {
			Name: "radarr", BaseURL: "http://example.invalid", Transport: "http",
			Commands: map[string]manifest.Command{
				"list": {Method: "GET", Path: "/api/v3/movie"},
			},
		}},
	}
	srv := mcpserver.BuildServer(loaded, loaded.Config, "v0", noop.NewTracerProvider().Tracer("test"), nil, mcpserver.Options{})
	session := connectClientServer(t, srv)
	for tool, err := range session.Tools(context.Background(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		if tool.Name != "radarr_get" {
			continue
		}
		want := "e.g. /api/v3/movie"
		if !strings.Contains(tool.Description, want) {
			t.Errorf("radarr_get description %q missing %q", tool.Description, want)
		}
		return
	}
	t.Fatal("radarr_get not registered")
}

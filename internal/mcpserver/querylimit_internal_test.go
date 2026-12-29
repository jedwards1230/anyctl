package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jedwards1230/anyctl/internal/command"
	"github.com/jedwards1230/anyctl/internal/manifest"
)

// TestBuildSchemaQueryAndLimit pins which named tools advertise the optional
// query/limit inputs: query on any single-request http command, limit only
// where the command pages (the styles the engine caps), neither on a pipeline
// or a jsonrpc-ws command (the engine would ignore them there).
func TestBuildSchemaQueryAndLimit(t *testing.T) {
	cases := []struct {
		name               string
		c                  *command.Command
		transport          string
		wantQuery, wantLim bool
	}{
		{"plain http GET", &command.Command{Method: "GET", Path: "/a"}, "http", true, false},
		{"default transport", &command.Command{Method: "GET", Path: "/a"}, "", true, false},
		{"cursor", &command.Command{Method: "GET", Path: "/a", Pagination: manifest.Pagination{Style: "cursor"}}, "http", true, true},
		{"page-number", &command.Command{Method: "GET", Path: "/a", Pagination: manifest.Pagination{Style: "page-number"}}, "http", true, true},
		{"page-until-short", &command.Command{Method: "GET", Path: "/a", Pagination: manifest.Pagination{Style: "page-until-short"}}, "http", true, true},
		{"fixed-query is one call", &command.Command{Method: "GET", Path: "/a", Pagination: manifest.Pagination{Style: "fixed-query", Query: "start=0"}}, "http", true, false},
		{"explicit none", &command.Command{Method: "GET", Path: "/a", Pagination: manifest.Pagination{Style: "none"}}, "http", true, false},
		{"pipeline", &command.Command{Method: "POST", Steps: []manifest.Step{{ID: "s", Path: "/a"}}}, "http", false, false},
		{"jsonrpc-ws", &command.Command{Method: "system.info", Pagination: manifest.Pagination{Style: "cursor"}}, "jsonrpc-ws", false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var schema struct {
				Properties map[string]map[string]any `json:"properties"`
			}
			if err := json.Unmarshal(buildSchema(c.c, c.transport), &schema); err != nil {
				t.Fatal(err)
			}
			q, hasQ := schema.Properties["query"]
			l, hasL := schema.Properties["limit"]
			if hasQ != c.wantQuery {
				t.Errorf("query present = %v, want %v", hasQ, c.wantQuery)
			}
			if hasL != c.wantLim {
				t.Errorf("limit present = %v, want %v", hasL, c.wantLim)
			}
			if hasQ && q["type"] != "string" {
				t.Errorf("query type = %v, want string", q["type"])
			}
			if hasL && l["type"] != "integer" {
				t.Errorf("limit type = %v, want integer", l["type"])
			}
		})
	}
}

func TestLimitArg(t *testing.T) {
	cases := []struct {
		name    string
		raw     map[string]any
		want    int
		wantErr bool
	}{
		{"absent", map[string]any{}, 0, false},
		{"nil map", nil, 0, false},
		{"json null", map[string]any{"limit": nil}, 0, false},
		{"positive integer", map[string]any{"limit": float64(25)}, 25, false},
		{"zero", map[string]any{"limit": float64(0)}, 0, true},
		{"negative", map[string]any{"limit": float64(-3)}, 0, true},
		{"fractional", map[string]any{"limit": 2.5}, 0, true},
		{"string", map[string]any{"limit": "10"}, 0, true},
		{"absurdly large", map[string]any{"limit": 1e12}, 0, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := limitArg(c.raw)
			if (err != nil) != c.wantErr {
				t.Fatalf("limitArg err = %v, wantErr %v", err, c.wantErr)
			}
			if got != c.want {
				t.Errorf("limitArg = %d, want %d", got, c.want)
			}
		})
	}
}

// TestVerbExample pins the service-derived example on the generic-verb tools:
// the first (sorted) literal path for http, the first method for jsonrpc-ws,
// and nothing — rather than a wrong hardcoded path — when no command qualifies.
func TestVerbExample(t *testing.T) {
	cases := []struct {
		name      string
		transport string
		cmds      map[string]*command.Command
		want      string
	}{
		{"first sorted literal path", "http", map[string]*command.Command{
			"zeta":  {Method: "GET", Path: "/api/v3/zeta"},
			"alpha": {Method: "GET", Path: "/api/v3/movie"},
		}, "/api/v3/movie"},
		{"skips templated and passthrough paths", "http", map[string]*command.Command{
			"a": {Method: "GET", Path: "{arg.0}"},
			"b": {Method: "GET", Path: "/zones/{arg0}/dns_records"},
			"c": {Method: "GET", Path: "/zones"},
		}, "/zones"},
		{"skips pipelines", "http", map[string]*command.Command{
			"a": {Method: "POST", Steps: []manifest.Step{{ID: "s", Path: "/lookup"}}},
			"b": {Method: "GET", Path: "/status"},
		}, "/status"},
		{"no qualifying command", "http", map[string]*command.Command{
			"a": {Method: "GET", Path: "{arg.0}"},
		}, ""},
		{"no commands", "", nil, ""},
		{"jsonrpc-ws method", "jsonrpc-ws", map[string]*command.Command{
			"info": {Method: "system.info"},
			"pool": {Method: "pool.query"},
		}, "system.info"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := verbExample(c.transport, c.cmds); got != c.want {
				t.Errorf("verbExample = %q, want %q", got, c.want)
			}
		})
	}
}

// TestVerbDescNoHardcodedPath guards the old bug: every service's generic
// tools advertised authentik's /api/v3/core/users/ path.
func TestVerbDescNoHardcodedPath(t *testing.T) {
	for _, verb := range []string{"get", "post", "put", "patch", "delete", "call"} {
		for _, example := range []string{"", "/api/v1/things"} {
			desc := verbDesc("svc", verb, example)
			schema := string(verbSchema(verb, example))
			for _, s := range []string{desc, schema} {
				if strings.Contains(s, "/api/v3") {
					t.Errorf("verb %s (example %q) still carries a hardcoded /api/v3 path: %s", verb, example, s)
				}
			}
			if example != "" && verb != "call" && !strings.Contains(desc, example) {
				t.Errorf("verb %s description %q missing derived example %q", verb, desc, example)
			}
			if example == "" && strings.Contains(desc, "e.g. /") {
				t.Errorf("verb %s description %q carries a path example with none derived", verb, desc)
			}
		}
	}
}

// TestMaxArgIndexFilteredTokens proves an arg behind an encoding filter
// ({arg1|query}, {arg.2|path|path}) still surfaces as an argN tool input.
func TestMaxArgIndexFilteredTokens(t *testing.T) {
	cases := []struct {
		name string
		c    *command.Command
		want int
	}{
		{"query filter", &command.Command{Path: "/a", Query: "term={arg0|query}"}, 0},
		{"mixed raw and filtered", &command.Command{Path: "/{arg.0}/x", Query: "s={arg.1|query}&e={arg2|query}"}, 2},
		{"chained path filter", &command.Command{Path: "/r/{arg.3|path|path}"}, 3},
		{"step query filter", &command.Command{Steps: []manifest.Step{{ID: "s", Path: "/l", Query: "term=tmdb:{arg1|query}"}}}, 1},
		{"step params", &command.Command{Steps: []manifest.Step{{ID: "s", Method: "pool.query", Params: `["{arg2}"]`}}}, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := maxArgIndex(c.c); got != c.want {
				t.Errorf("maxArgIndex = %d, want %d", got, c.want)
			}
		})
	}
}

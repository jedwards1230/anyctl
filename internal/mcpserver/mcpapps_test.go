package mcpserver_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	mcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/jedwards1230/anyctl/internal/manifest"
	"github.com/jedwards1230/anyctl/internal/mcpserver"
	"github.com/jedwards1230/anyctl/internal/mcpserver/views"
)

const resultResourceURI = "ui://anyctl/result"

// toolMetaResourceURI extracts _meta.ui.resourceUri from a tool's Meta map (a
// map[string]any after the JSON round-trip over the in-memory transport), or
// "" with ok=false when absent/malformed.
func toolMetaResourceURI(t *testing.T, meta mcp.Meta) (string, bool) {
	t.Helper()
	if meta == nil {
		return "", false
	}
	uiAny, ok := meta["ui"]
	if !ok {
		return "", false
	}
	ui, ok := uiAny.(map[string]any)
	if !ok {
		t.Fatalf("_meta.ui type = %T, want map[string]any", uiAny)
	}
	uri, ok := ui["resourceUri"].(string)
	return uri, ok
}

func buildSession(t *testing.T, opts mcpserver.Options, services ...*manifest.Service) *mcp.ClientSession {
	t.Helper()
	loaded := &manifest.Loaded{Services: map[string]*manifest.Service{}}
	for _, svc := range services {
		loaded.Services[svc.Name] = svc
	}
	return connectClientServer(t, mcpserver.BuildServer(loaded, loaded.Config, "v0", noop.NewTracerProvider().Tracer("test"), nil, opts))
}

// showService has one command of every kind the show tool must tell apart.
func showService(baseURL string) *manifest.Service {
	return &manifest.Service{
		Name: "store", BaseURL: baseURL,
		Commands: map[string]manifest.Command{
			"items":  {Help: "list items", Method: "GET", Path: "/items", UI: manifest.UI{Columns: []string{"name"}}},
			"item":   {Method: "GET", Path: "/items/{arg0}"},
			"add":    {Method: "POST", Path: "/items"},
			"hidden": {Method: "GET", Path: "/hidden", MCPIgnore: true},
			"both":   {Steps: []manifest.Step{{ID: "a", Method: "GET", Path: "/items"}}},
			"sneaky": {Steps: []manifest.Step{{ID: "a", Method: "GET", Path: "/items", OnError: &manifest.Step{ID: "b", Method: "POST", Path: "/items"}}}},
		},
	}
}

// TestOnlyShowAndPreviewToolsOpenAnApp: a host opens the linked View on every
// call, so a tool the model uses for its own work must carry no link.
func TestOnlyShowAndPreviewToolsOpenAnApp(t *testing.T) {
	for _, opts := range []mcpserver.Options{{}, {ReadOnly: true}} {
		session := buildSession(t, opts, showService("http://127.0.0.1:1"),
			&manifest.Service{Name: "bare", BaseURL: "http://127.0.0.1:1"},
			&manifest.Service{Name: "taken", BaseURL: "http://127.0.0.1:1", Commands: map[string]manifest.Command{"show": {Method: "GET", Path: "/show"}}})
		linked := map[string]string{}
		for tool, err := range session.Tools(context.Background(), nil) {
			if err != nil {
				t.Fatal(err)
			}
			uri, ok := toolMetaResourceURI(t, tool.Meta)
			if !ok {
				continue
			}
			linked[tool.Name] = uri
			if !tool.Annotations.ReadOnlyHint {
				t.Errorf("%s only reads and must be marked read-only", tool.Name)
			}
			schema, _ := json.Marshal(tool.InputSchema)
			// No generic get: whoever may show could then read any path.
			if want := `"enum":["store_both","store_item","store_items"]`; tool.Name == "store_show" && !strings.Contains(string(schema), want) {
				t.Errorf("%s schema = %s, want %s", tool.Name, schema, want)
			}
		}
		want := map[string]string{"store_show": resultResourceURI}
		if !opts.ReadOnly {
			// Previewing a write is asked for by name too.
			for _, svc := range []string{"store", "bare", "taken"} {
				want[svc+"_preview"] = "ui://anyctl/confirm"
			}
		}
		if !maps.Equal(linked, want) {
			t.Errorf("tools that open an app (%+v) = %v, want %v", opts, linked, want)
		}
	}
}

func TestShowReturnsTheReadToolsResult(t *testing.T) {
	var paths []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		_, _ = w.Write([]byte(`[{"id":7,"name":"Blue mug"}]`))
	}))
	defer api.Close()
	session := buildSession(t, mcpserver.Options{}, showService(api.URL))
	call := func(tool string, args any) *mcp.CallToolResult {
		t.Helper()
		res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatalf("CallTool %s: %v", tool, err)
		}
		return res
	}
	text := func(res *mcp.CallToolResult) string {
		b, err := json.Marshal([]any{res.Content, res.StructuredContent, res.IsError})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	for _, c := range []struct {
		tool string
		args any
	}{
		{"store_items", nil},
		{"store_items", map[string]any{"filter": ".[0].name"}},
		{"store_item", map[string]any{"arg0": "7"}},
		{"store_item", `{"arg0":"7"}`}, // the object as text
	} {
		direct := c.args
		if s, ok := c.args.(string); ok {
			direct = json.RawMessage(s)
		}
		want := text(call(c.tool, direct))
		if got := text(call("store_show", map[string]any{"tool": c.tool, "arguments": c.args})); got != want {
			t.Errorf("show %s %v = %s, want the tool's own result %s", c.tool, c.args, got, want)
		}
	}

	paths = nil
	for _, tool := range []string{"store_add", "store_get", "store_post", "store_hidden", "store_sneaky", "store_show", "other_items", ""} {
		if res := call("store_show", map[string]any{"tool": tool, "arguments": map[string]any{"path": "/items"}}); !res.IsError {
			t.Errorf("show ran %q", tool)
		}
	}
	if len(paths) != 0 {
		t.Errorf("refused tools reached the service: %q", paths)
	}
}

// TestResultResourceRegisteredAndReadable proves the single universal result
// View resource is registered once on the server (independent of how many
// services/commands are loaded) and is readable, returning the embedded HTML
// under the documented MIME type.
func TestResultResourceRegisteredAndReadable(t *testing.T) {
	loaded := filterLoaded()
	tracer := noop.NewTracerProvider().Tracer("test")
	srv := mcpserver.BuildServer(loaded, loaded.Config, "v0", tracer, nil, mcpserver.Options{})

	session := connectClientServer(t, srv)
	ctx := context.Background()

	var found *mcp.Resource
	for res, err := range session.Resources(ctx, nil) {
		if err != nil {
			t.Fatalf("Resources iteration: %v", err)
		}
		if res.URI == resultResourceURI {
			found = res
		}
	}
	if found == nil {
		t.Fatal("ui://anyctl/result not found in resources/list")
	}
	if found.MIMEType != views.ResultMIMEType {
		t.Errorf("resource MIMEType = %q, want %q", found.MIMEType, views.ResultMIMEType)
	}

	read, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: resultResourceURI})
	if err != nil {
		t.Fatalf("ReadResource: %v", err)
	}
	if len(read.Contents) != 1 {
		t.Fatalf("ReadResource contents = %d, want 1", len(read.Contents))
	}
	got := read.Contents[0].Text
	want := string(views.ResultHTML())
	if got != want {
		t.Errorf("resource text = %q, want embedded result.html %q", got, want)
	}
	if read.Contents[0].MIMEType != views.ResultMIMEType {
		t.Errorf("resource content MIMEType = %q, want %q", read.Contents[0].MIMEType, views.ResultMIMEType)
	}
}

// jsonServer starts an httptest server that always responds with body under
// Content-Type: application/json.
func jsonServer(t *testing.T, body string) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, body)
	}))
	t.Cleanup(ts.Close)
	return ts
}

// structuredEnvelope mirrors the wrapper shape for test assertions:
// { "result": ..., "anyctl": { "service", "command", "title", "ui" } }.
type structuredEnvelope struct {
	Result any `json:"result"`
	Anyctl struct {
		Service string `json:"service"`
		Command string `json:"command"`
		Title   string `json:"title"`
		UI      any    `json:"ui"`
	} `json:"anyctl"`
}

// decodeStructured re-marshals a CallToolResult.StructuredContent (an `any`,
// map[string]any after the client-side JSON round-trip) into the typed
// envelope above for assertions.
func decodeStructured(t *testing.T, sc any) structuredEnvelope {
	t.Helper()
	b, err := json.Marshal(sc)
	if err != nil {
		t.Fatalf("marshal StructuredContent: %v", err)
	}
	var env structuredEnvelope
	if err := json.Unmarshal(b, &env); err != nil {
		t.Fatalf("unmarshal StructuredContent into envelope: %v\nraw: %s", err, b)
	}
	return env
}

// TestStructuredContentWrapperShapeOnReadTool proves a read-tool call
// populates StructuredContent with the documented object-root wrapper
// (result + anyctl.service/command/title/ui) ALONGSIDE the unchanged text
// content, and that result is the SAME value the text rendering is derived
// from.
func TestStructuredContentWrapperShapeOnReadTool(t *testing.T) {
	ts := jsonServer(t, `{"status":"ok","n":2}`)
	loaded := buildTestLoaded(ts.URL) // testsvc_ping: GET /ping, help "test ping"
	tracer := noop.NewTracerProvider().Tracer("test")
	srv := mcpserver.BuildServer(loaded, loaded.Config, "v9.9.9", tracer, nil, mcpserver.Options{})
	session := connectClientServer(t, srv)

	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "testsvc_ping",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if result.IsError {
		t.Fatalf("tool returned error: %v", result.Content)
	}
	// Text content is unchanged/still present (additive, not replaced).
	if len(result.Content) == 0 {
		t.Fatal("expected non-empty Content (text fallback) alongside StructuredContent")
	}
	if result.StructuredContent == nil {
		t.Fatal("expected StructuredContent on a read-tool call, got nil")
	}

	env := decodeStructured(t, result.StructuredContent)
	wantResult := map[string]any{"status": "ok", "n": float64(2)}
	gotResult, ok := env.Result.(map[string]any)
	if !ok {
		t.Fatalf("result type = %T, want map[string]any", env.Result)
	}
	if gotResult["status"] != wantResult["status"] || gotResult["n"] != wantResult["n"] {
		t.Errorf("result = %#v, want %#v", gotResult, wantResult)
	}
	if env.Anyctl.Service != "testsvc" {
		t.Errorf("anyctl.service = %q, want testsvc", env.Anyctl.Service)
	}
	if env.Anyctl.Command != "ping" {
		t.Errorf("anyctl.command = %q, want ping", env.Anyctl.Command)
	}
	if env.Anyctl.Title == "" {
		t.Error("anyctl.title must not be empty")
	}
	if env.Anyctl.UI != nil {
		t.Errorf("anyctl.ui = %v, want nil (no manifest ui: block)", env.Anyctl.UI)
	}
}

// TestStructuredContentAbsentOnWriteTool proves a write tool's result stays
// text-only — no StructuredContent — per the Phase 1+2 contract.
func TestStructuredContentAbsentOnWriteTool(t *testing.T) {
	ts := jsonServer(t, `{"created":true}`)
	loaded := &manifest.Loaded{
		Config: manifest.Config{
			Secret: manifest.SecretResolver{Command: []string{"op", "read", "{ref}"}},
		},
		Services: map[string]*manifest.Service{
			"svc": {
				Name:      "svc",
				BaseURL:   ts.URL,
				Transport: "http",
				Commands: map[string]manifest.Command{
					"create": {Help: "create a thing", Method: "POST", Path: "/c"},
				},
			},
		},
	}
	tracer := noop.NewTracerProvider().Tracer("test")
	srv := mcpserver.BuildServer(loaded, loaded.Config, "v0", tracer, nil, mcpserver.Options{})
	session := connectClientServer(t, srv)

	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "svc_create",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if result.IsError {
		t.Fatalf("tool returned error: %v", result.Content)
	}
	if result.StructuredContent != nil {
		t.Errorf("write tool StructuredContent = %v, want nil", result.StructuredContent)
	}
}

// TestStructuredContentRawFlag proves the raw flag's result is the decoded
// raw response body (no double-encoding) rather than the jq-filtered value.
func TestStructuredContentRawFlag(t *testing.T) {
	ts := jsonServer(t, `{"status":"ok","nested":{"a":1}}`)
	loaded := buildTestLoaded(ts.URL)
	tracer := noop.NewTracerProvider().Tracer("test")
	srv := mcpserver.BuildServer(loaded, loaded.Config, "v0", tracer, nil, mcpserver.Options{})
	session := connectClientServer(t, srv)

	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "testsvc_ping",
		Arguments: map[string]any{"raw": true},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if result.IsError {
		t.Fatalf("tool returned error: %v", result.Content)
	}
	env := decodeStructured(t, result.StructuredContent)
	got, ok := env.Result.(map[string]any)
	if !ok {
		t.Fatalf("raw result type = %T, want map[string]any", env.Result)
	}
	nested, ok := got["nested"].(map[string]any)
	if !ok || nested["a"] != float64(1) {
		t.Errorf("raw result = %#v, want the full decoded body (incl. nested)", got)
	}
}

// TestStructuredContentCarriesManifestUIHints proves a command's ui: block
// (threaded through command.FromManifest) ends up verbatim in
// structuredContent.anyctl.ui.
func TestStructuredContentCarriesManifestUIHints(t *testing.T) {
	ts := jsonServer(t, `[{"id":1,"name":"a"},{"id":2,"name":"b"}]`)
	loaded := &manifest.Loaded{
		Config: manifest.Config{
			Secret: manifest.SecretResolver{Command: []string{"op", "read", "{ref}"}},
		},
		Services: map[string]*manifest.Service{
			"svc": {
				Name:      "svc",
				BaseURL:   ts.URL,
				Transport: "http",
				Commands: map[string]manifest.Command{
					"list": {
						Help:   "list things",
						Method: "GET",
						Path:   "/list",
						UI: manifest.UI{
							View:    "table",
							Columns: []string{"id", "name"},
							Sort:    &manifest.UISort{By: "id", Dir: "desc"},
						},
					},
				},
			},
		},
	}
	tracer := noop.NewTracerProvider().Tracer("test")
	srv := mcpserver.BuildServer(loaded, loaded.Config, "v0", tracer, nil, mcpserver.Options{})
	session := connectClientServer(t, srv)

	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "svc_list",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if result.IsError {
		t.Fatalf("tool returned error: %v", result.Content)
	}
	env := decodeStructured(t, result.StructuredContent)
	ui, ok := env.Anyctl.UI.(map[string]any)
	if !ok {
		t.Fatalf("anyctl.ui type = %T, want map[string]any", env.Anyctl.UI)
	}
	if ui["view"] != "table" {
		t.Errorf("anyctl.ui.view = %v, want table", ui["view"])
	}
	cols, ok := ui["columns"].([]any)
	if !ok || len(cols) != 2 || cols[0] != "id" || cols[1] != "name" {
		t.Errorf("anyctl.ui.columns = %v, want [id name]", ui["columns"])
	}
	sort, ok := ui["sort"].(map[string]any)
	if !ok || sort["by"] != "id" || sort["dir"] != "desc" {
		t.Errorf("anyctl.ui.sort = %v, want {by:id dir:desc}", ui["sort"])
	}
}

// loadedWithOutput builds a one-service ("testsvc") / one-command ("ping": GET
// /ping) *manifest.Loaded pointing at baseURL, with the command's Output set to
// out — so a test can exercise a default_filter / mode without touching the
// shared buildTestLoaded fixture.
func loadedWithOutput(baseURL string, out manifest.Output) *manifest.Loaded {
	return &manifest.Loaded{
		Config: manifest.Config{
			Secret: manifest.SecretResolver{Command: []string{"op", "read", "{ref}"}},
		},
		Services: map[string]*manifest.Service{
			"testsvc": {
				Name:      "testsvc",
				BaseURL:   baseURL,
				Transport: "http",
				Commands: map[string]manifest.Command{
					"ping": {Help: "test ping", Method: "GET", Path: "/ping", Output: out},
				},
			},
		},
	}
}

// TestStructuredContentResultMatchesTextRendering is the end-to-end counterpart
// to output_test's TestFilteredMatchesRenderSingleResult: it locks the contract
// (mcpserver.go's buildStructuredContent) that StructuredContent.result is the
// SAME value the human-facing text Content is derived from, all the way through
// a real MCP tool call. It exercises default_filter, a --filter override, scalar
// mode, and --raw — the four flag paths most at risk of Render/Filtered drift —
// and asserts the text output, parsed to JSON, marshals identically to
// StructuredContent.result. Without this, a future refactor could let agents see
// inconsistent text vs structured data without any test failing.
func TestStructuredContentResultMatchesTextRendering(t *testing.T) {
	cases := []struct {
		name string
		body string
		out  manifest.Output
		args map[string]any
	}{
		{"default filter", `{"items":[{"id":1},{"id":2}],"total":2}`, manifest.Output{DefaultFilter: ".items"}, map[string]any{}},
		{"filter override", `{"items":[{"id":1},{"id":2}],"total":2}`, manifest.Output{DefaultFilter: ".items"}, map[string]any{"filter": ".total"}},
		{"scalar mode", `{"version":"6.0.4"}`, manifest.Output{DefaultFilter: ".version", Mode: "scalar"}, map[string]any{}},
		{"raw flag", `{"status":"ok","nested":{"a":1}}`, manifest.Output{DefaultFilter: ".status"}, map[string]any{"raw": true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts := jsonServer(t, tc.body)
			loaded := loadedWithOutput(ts.URL, tc.out)
			tracer := noop.NewTracerProvider().Tracer("test")
			srv := mcpserver.BuildServer(loaded, loaded.Config, "v0", tracer, nil, mcpserver.Options{})
			session := connectClientServer(t, srv)

			result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
				Name:      "testsvc_ping",
				Arguments: tc.args,
			})
			if err != nil {
				t.Fatalf("CallTool: %v", err)
			}
			if result.IsError {
				t.Fatalf("tool returned error: %v", result.Content)
			}
			if result.StructuredContent == nil {
				t.Fatal("expected StructuredContent on a read-tool call, got nil")
			}
			if len(result.Content) == 0 {
				t.Fatal("expected non-empty text Content alongside StructuredContent")
			}
			txt, ok := result.Content[0].(*mcp.TextContent)
			if !ok {
				t.Fatalf("content[0] type = %T, want *mcp.TextContent", result.Content[0])
			}

			// Derive the value the text path represents: parse it as JSON, falling
			// back to the literal string for scalar mode's bare (non-JSON) output —
			// exactly as TestFilteredMatchesRenderSingleResult does.
			wantText := strings.TrimRight(txt.Text, "\n")
			var textVal any
			if jsonErr := json.Unmarshal([]byte(wantText), &textVal); jsonErr != nil {
				textVal = wantText
			}
			textJSON, err := json.Marshal(textVal)
			if err != nil {
				t.Fatalf("marshal text-derived value: %v", err)
			}

			env := decodeStructured(t, result.StructuredContent)
			resultJSON, err := json.Marshal(env.Result)
			if err != nil {
				t.Fatalf("marshal StructuredContent.result: %v", err)
			}
			if string(textJSON) != string(resultJSON) {
				t.Errorf("StructuredContent.result = %s, want (derived from text Content) %s", resultJSON, textJSON)
			}
		})
	}
}

// TestDrilldownHintResolvesToCallableTool proves ui.drilldown, a command id in
// the manifest, reaches the View as a tool that is really registered plus the
// argument that takes the row id — and that a target a row click couldn't or
// mustn't call is dropped with a diagnostic, leaving the other hints alone.
func TestDrilldownHintResolvesToCallableTool(t *testing.T) {
	cases := []struct {
		name      string
		drilldown string
		opts      mcpserver.Options
		want      map[string]any // nil = no drilldown sent
	}{
		{"read command with one arg", "item", mcpserver.Options{}, map[string]any{"tool": "svc_item", "arg": "arg0"}},
		{"still resolved under read-only", "item", mcpserver.Options{ReadOnly: true}, map[string]any{"tool": "svc_item", "arg": "arg0"}},
		{"write command", "remove", mcpserver.Options{}, nil},
		{"pipeline whose step writes", "pipeline", mcpserver.Options{}, nil},
		{"command without args", "list", mcpserver.Options{}, nil},
		{"command with two args", "pair", mcpserver.Options{}, nil},
		{"mcp_ignore command", "hidden", mcpserver.Options{}, nil},
		{"unknown command", "nope", mcpserver.Options{}, nil},
		{"tool name instead of command id", "svc_item", mcpserver.Options{}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotPath string
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprint(w, `[{"id":7}]`)
			}))
			t.Cleanup(ts.Close)
			loaded := &manifest.Loaded{Services: map[string]*manifest.Service{
				"svc": {
					Name:      "svc",
					BaseURL:   ts.URL,
					Transport: "http",
					Commands: map[string]manifest.Command{
						"list":     {Method: "GET", Path: "/items", UI: manifest.UI{Primary: "id", Drilldown: tc.drilldown}},
						"item":     {Method: "GET", Path: "/items/{arg0}"},
						"pair":     {Method: "GET", Path: "/items/{arg0}/{arg1}"},
						"remove":   {Method: "DELETE", Path: "/items/{arg0}"},
						"hidden":   {Method: "GET", Path: "/hidden/{arg0}", MCPIgnore: true},
						"pipeline": {Steps: []manifest.Step{{ID: "s", Method: "POST", Path: "/items/{arg0}"}}},
					},
				},
			}}
			var stderr strings.Builder
			tracer := noop.NewTracerProvider().Tracer("test")
			srv := mcpserver.BuildServer(loaded, loaded.Config, "v0", tracer, &stderr, tc.opts)
			session := connectClientServer(t, srv)

			call := func(name string, args map[string]any) *mcp.CallToolResult {
				t.Helper()
				res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
				if err != nil {
					t.Fatalf("CallTool %s: %v", name, err)
				}
				if res.IsError {
					t.Fatalf("%s returned an error: %v", name, res.Content)
				}
				return res
			}

			ui, ok := decodeStructured(t, call("svc_list", map[string]any{}).StructuredContent).Anyctl.UI.(map[string]any)
			if !ok || ui["primary"] != "id" {
				t.Fatalf("anyctl.ui = %v, want the primary hint kept", ui)
			}
			warned := strings.Contains(stderr.String(), fmt.Sprintf("svc_list: ignoring ui.drilldown %q", tc.drilldown))
			if tc.want == nil {
				if got, present := ui["drilldown"]; present {
					t.Errorf("drilldown = %v, want it left out", got)
				}
				if !warned {
					t.Errorf("stderr = %q, want a diagnostic naming the ignored hint", stderr.String())
				}
				return
			}
			if warned {
				t.Errorf("unexpected diagnostic for a usable drilldown: %q", stderr.String())
			}
			got, _ := ui["drilldown"].(map[string]any)
			if got["tool"] != tc.want["tool"] || got["arg"] != tc.want["arg"] {
				t.Fatalf("drilldown = %v, want %v", ui["drilldown"], tc.want)
			}
			// Do what the View does with it: the id has to reach the request.
			call(got["tool"].(string), map[string]any{got["arg"].(string): "7"})
			if gotPath != "/items/7" {
				t.Errorf("drilldown call hit %q, want /items/7", gotPath)
			}
		})
	}
}

// TestUIHintsWireForm pins the ui value a View receives. A manifest written
// before rows/summary/drilldown_by existed must produce exactly the same JSON
// as it did then, and drilldown_by travels only inside the drilldown it is for.
func TestUIHintsWireForm(t *testing.T) {
	cases := []struct {
		name string
		ui   manifest.UI
		want string
	}{
		{"no hints", manifest.UI{}, `null`},
		{
			"hints from before",
			manifest.UI{View: "table", Columns: []string{"id"}, Primary: "id", Sort: &manifest.UISort{By: "id"}, Drilldown: "item"},
			`{"view":"table","columns":["id"],"primary":"id","sort":{"by":"id"},"drilldown":{"tool":"svc_item","arg":"arg0"}}`,
		},
		{
			"drilldown by another field",
			manifest.UI{Drilldown: "item", DrilldownBy: "sku"},
			`{"drilldown":{"tool":"svc_item","arg":"arg0","field":"sku"}}`,
		},
		{"unusable drilldown takes its field with it", manifest.UI{Drilldown: "nope", DrilldownBy: "sku"}, `{}`},
		{
			"nested list with a summary",
			manifest.UI{Rows: "items", Summary: &manifest.UISummary{By: "kind", Sum: "cost"}},
			`{"rows":"items","summary":{"by":"kind","sum":"cost"}}`,
		},
		{
			"grid carries the hosts its pictures may come from",
			manifest.UI{View: "grid", Image: "poster", DimUnless: "has_file"},
			`{"view":"grid","image":"poster","dim_unless":"has_file","image_hosts":["images.example.com"]}`,
		},
		{
			"capacity",
			manifest.UI{View: "capacity", Total: "size", Free: "free", WarnAbove: new(float64(90))},
			`{"view":"capacity","total":"size","free":"free","warn_above":90}`,
		},
		{
			"a threshold of 0 is not the default",
			manifest.UI{View: "capacity", Total: "size", Free: "free", WarnAbove: new(float64(0))},
			`{"view":"capacity","total":"size","free":"free","warn_above":0}`,
		},
		{"presence", manifest.UI{View: "presence", Online: "up", Since: "seen"}, `{"view":"presence","online":"up","since":"seen"}`},
		{"summary alone counts as a hint", manifest.UI{Summary: &manifest.UISummary{}}, `{"summary":{}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprint(w, `[{"id":7,"sku":"A-7"}]`)
			}))
			t.Cleanup(ts.Close)
			loaded := &manifest.Loaded{Services: map[string]*manifest.Service{
				"svc": {
					Name: "svc", BaseURL: ts.URL, Transport: "http", ImageHosts: []string{"images.example.com"},
					Commands: map[string]manifest.Command{
						"list": {Method: "GET", Path: "/items", UI: tc.ui},
						"item": {Method: "GET", Path: "/items/{arg0}"},
					},
				},
			}}
			tracer := noop.NewTracerProvider().Tracer("test")
			srv := mcpserver.BuildServer(loaded, loaded.Config, "v0", tracer, io.Discard, mcpserver.Options{})
			res, err := connectClientServer(t, srv).CallTool(context.Background(), &mcp.CallToolParams{Name: "svc_list"})
			if err != nil {
				t.Fatalf("CallTool: %v", err)
			}
			// Compared decoded, since the client side re-orders object keys.
			var want any
			if err := json.Unmarshal([]byte(tc.want), &want); err != nil {
				t.Fatalf("bad want: %v", err)
			}
			if got := decodeStructured(t, res.StructuredContent).Anyctl.UI; !reflect.DeepEqual(got, want) {
				t.Errorf("anyctl.ui = %v, want %v", got, want)
			}
		})
	}
}

// TestResultResourceDeclaresImageHosts pins which outside hosts the shared
// View may load from: those of the registered services that show pictures, once
// each, as exact https origins. Without any, the resource declares nothing.
func TestResultResourceDeclaresImageHosts(t *testing.T) {
	grid := manifest.UI{View: "grid", Image: "poster"}
	svc := func(name string, ui manifest.UI, ignored bool, hosts ...string) *manifest.Service {
		return &manifest.Service{Name: name, BaseURL: "http://127.0.0.1:1", Transport: "http", ImageHosts: hosts, Commands: map[string]manifest.Command{
			"list": {Method: "GET", Path: "/list", UI: ui, MCPIgnore: ignored},
		}}
	}
	loaded := &manifest.Loaded{Services: map[string]*manifest.Service{
		"films":  svc("films", grid, false, "b.example.com", "a.example.com"),
		"books":  svc("books", grid, false, "b.example.com"),
		"plain":  svc("plain", manifest.UI{}, false, "unused.example.com"),
		"hidden": svc("hidden", grid, true, "hidden.example.com"),
	}}
	cases := []struct {
		name     string
		services []string
		want     any
	}{
		{"every service", nil, []any{"https://a.example.com", "https://b.example.com"}},
		{"only the served ones", []string{"books"}, []any{"https://b.example.com"}},
		{"no pictures", []string{"plain", "hidden"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := mcpserver.BuildServer(loaded, loaded.Config, "v0", noop.NewTracerProvider().Tracer("test"), io.Discard, mcpserver.Options{Services: tc.services})
			session := connectClientServer(t, srv)
			read, err := session.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: resultResourceURI})
			if err != nil {
				t.Fatalf("ReadResource: %v", err)
			}
			metas := map[string]mcp.Meta{"resources/read": read.Contents[0].Meta}
			for res, err := range session.Resources(context.Background(), nil) {
				if err != nil {
					t.Fatalf("Resources: %v", err)
				}
				if res.URI == resultResourceURI {
					metas["resources/list"] = res.Meta
				}
			}
			var want mcp.Meta
			if tc.want != nil {
				want = mcp.Meta{"ui": map[string]any{"csp": map[string]any{"resourceDomains": tc.want}}}
			}
			for where, got := range metas {
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s: _meta = %v, want %v", where, got, want)
				}
			}
		})
	}
}

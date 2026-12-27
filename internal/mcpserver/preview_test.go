package mcpserver_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jedwards1230/anyctl/internal/manifest"
	"github.com/jedwards1230/anyctl/internal/mcpserver"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/trace/noop"
)

const previewSecret = "S3CR3T-VALUE"

// recorder is a fake API that remembers every request it gets.
type recorder struct {
	*httptest.Server
	mu   sync.Mutex
	seen []string
}

func newRecorder(t *testing.T, answers map[string]string) *recorder {
	t.Helper()
	r := &recorder{}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.seen = append(r.seen, req.Method+" "+req.URL.RequestURI())
		r.mu.Unlock()
		if req.Header.Get("X-HTTP-Method-Override") != "" && req.Method == http.MethodGet {
			t.Error("the read carries the write's headers")
		}
		if req.Method != http.MethodGet {
			_, _ = io.WriteString(w, `{}`)
			return
		}
		body, ok := answers[req.URL.Path]
		if !ok {
			http.NotFound(w, req)
			return
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(r.Close)
	return r
}

func (r *recorder) requests() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.seen)
}

func previewService(baseURL string) *manifest.Service {
	return &manifest.Service{
		Name:    "store",
		BaseURL: baseURL,
		Auth:    manifest.Auth{Strategy: "header-key", Header: "X-Api-Key", Value: "{secret.api_key}"},
		Secrets: map[string]manifest.Secret{"api_key": {Env: "STORE_TEST_KEY"}},
		Deny:    []manifest.DenyRule{{Methods: []string{"DELETE"}, Paths: []string{"/items/locked"}, Reason: "kept on purpose"}, {Methods: []string{"GET"}, Paths: []string{"/hidden/**"}}},
		Commands: map[string]manifest.Command{
			"list":    {Method: "GET", Path: "/items"},
			"rename":  {Method: "PATCH", Path: "/items/{arg0|path}", Body: `{"name":"{arg1}","key":"{secret.api_key}"}`, Headers: map[string]string{"X-Extra": "{secret.api_key}", "X-Env": "{env.STORE_TEST_KEY}"}},
			"wrapped": {Method: "PUT", Path: "/wrapped/1", Body: `{"name":"b"}`, Preview: manifest.Preview{Unwrap: "result"}},
			"zap":     {Method: "DELETE", Path: "{arg0}", Headers: map[string]string{"X-HTTP-Method-Override": "DELETE"}},
			"steps":   {Method: "POST", Steps: []manifest.Step{{ID: "a", Method: "POST", Path: "/a"}}},
		},
	}
}

func previewSession(t *testing.T, opts mcpserver.Options, svcs ...*manifest.Service) *mcp.ClientSession {
	t.Helper()
	t.Setenv("STORE_TEST_KEY", previewSecret)
	loaded := &manifest.Loaded{Services: map[string]*manifest.Service{}}
	for _, s := range svcs {
		loaded.Services[s.Name] = s
	}
	srv := mcpserver.BuildServer(loaded, manifest.Config{}, "test", noop.NewTracerProvider().Tracer("t"), io.Discard, opts)
	return connectClientServer(t, srv)
}

type previewWire struct {
	Preview struct {
		PreviewTool string         `json:"preview_tool"`
		Tool        string         `json:"tool"`
		Arguments   map[string]any `json:"arguments"`
		Request     struct {
			Method  string            `json:"method"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
			Body    string            `json:"body"`
		} `json:"request"`
		Current struct {
			Known   bool   `json:"known"`
			Reason  string `json:"reason"`
			Missing bool   `json:"missing"`
			Label   string `json:"label"`
			Note    string `json:"note"`
			Changes []struct {
				Field    string
				From, To any
				New      bool
			} `json:"changes"`
			LeftOut []string `json:"left_out"`
			Fields  []struct {
				Field string
				Value any
			} `json:"fields"`
			Version string `json:"version"`
		} `json:"current"`
		Warnings []string `json:"warnings"`
	} `json:"preview"`
	Error string `json:"error"`
	Class string `json:"class"`
}

func callPreview(t *testing.T, s *mcp.ClientSession, tool string, args any) (*mcp.CallToolResult, previewWire, string) {
	t.Helper()
	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "store_preview", Arguments: map[string]any{"tool": tool, "arguments": args}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	sc, _ := json.Marshal(res.StructuredContent)
	var w previewWire
	if err := json.Unmarshal(sc, &w); err != nil {
		t.Fatalf("structured content %s: %v", sc, err)
	}
	return res, w, string(b)
}

func toolsByName(t *testing.T, s *mcp.ClientSession) map[string]*mcp.Tool {
	t.Helper()
	res, err := s.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*mcp.Tool{}
	for _, tool := range res.Tools {
		out[tool.Name] = tool
	}
	return out
}

func TestPreviewToolRegistration(t *testing.T) {
	store := previewService("http://127.0.0.1:1")
	readsOnly := &manifest.Service{Name: "taken", BaseURL: "http://127.0.0.1:1", Commands: map[string]manifest.Command{"preview": {Method: "GET", Path: "/preview"}}}

	tools := toolsByName(t, previewSession(t, mcpserver.Options{}, store, readsOnly))
	p := tools["store_preview"]
	if p == nil {
		t.Fatal("store_preview is not registered")
	}
	if !p.Annotations.ReadOnlyHint {
		t.Error("the preview tool sends nothing and must be marked read-only")
	}
	if ui, _ := p.Meta["ui"].(map[string]any); ui["resourceUri"] != "ui://anyctl/confirm" {
		t.Errorf("meta = %v, want the confirm View", p.Meta)
	}
	// Each previewable write says where its preview is, and nothing else does.
	for name, tool := range tools {
		_, verb, _ := strings.Cut(name, "_")
		want := strings.HasPrefix(name, "store_") && !slices.Contains([]string{"preview", "list", "get", "steps"}, verb)
		if got := strings.Contains(tool.Description, "store_preview"); got != want {
			t.Errorf("%s: description %q mentions the preview: %v, want %v", name, tool.Description, got, want)
		}
	}
	schema, _ := json.Marshal(p.InputSchema)
	for _, want := range []string{"store_rename", "store_put", "store_delete"} {
		if !strings.Contains(string(schema), `"`+want+`"`) {
			t.Errorf("schema doesn't offer %s: %s", want, schema)
		}
	}
	for _, no := range []string{"store_list", "store_get", "store_steps", "taken_"} {
		if strings.Contains(string(schema), no) {
			t.Errorf("schema offers %s: %s", no, schema)
		}
	}
	// Previewing doesn't soften the write tools.
	for _, w := range []string{"store_rename", "store_put", "store_delete"} {
		if tools[w].Annotations.ReadOnlyHint || tools[w].Meta["ui"] != nil {
			t.Errorf("%s must stay a write tool without a View", w)
		}
	}
	// A manifest command of the same id wins.
	if ui, _ := tools["taken_preview"].Meta["ui"].(map[string]any); ui["resourceUri"] != "ui://anyctl/result" {
		t.Errorf("taken_preview = %v, want the manifest's own command", tools["taken_preview"].Meta)
	}

	if _, ok := toolsByName(t, previewSession(t, mcpserver.Options{ReadOnly: true}, store))["store_preview"]; ok {
		t.Error("store_preview is registered under --read-only")
	}
}

// TestPreviewNeverSendsTheWrite is the contract of the tool: whatever it is
// asked to preview, the service sees plain GETs of the bare path at most.
func TestPreviewNeverSendsTheWrite(t *testing.T) {
	api := newRecorder(t, map[string]string{"/items/1": `{"id":1,"name":"a"}`})
	s := previewSession(t, mcpserver.Options{}, previewService(api.URL))
	calls := []struct {
		tool string
		args map[string]any
	}{
		{"store_put", map[string]any{"path": "/items/1", "body": `{"name":"b"}`}},
		{"store_patch", map[string]any{"path": "/items/1", "body": `{"name":"b"}`, "dry_run": false}},
		{"store_delete", map[string]any{"path": "/items/1?_method=DELETE"}},
		{"store_post", map[string]any{"path": "/items", "body": `{"name":"b"}`}},
		{"store_rename", map[string]any{"arg0": "1", "arg1": "b", "query": "force=true"}},
		{"store_zap", map[string]any{"arg0": "/items/1?_method=DELETE"}},
	}
	for _, c := range calls {
		res, w, _ := callPreview(t, s, c.tool, c.args)
		if res.IsError {
			t.Errorf("%s: %s", c.tool, w.Error)
		}
		// The read drops the query, so what it found may not be what is written.
		if asked := strings.Contains(w.Preview.Request.URL, "?"); asked != strings.Contains(w.Preview.Current.Note, "another record") {
			t.Errorf("%s: note = %q for %s", c.tool, w.Preview.Current.Note, w.Preview.Request.URL)
		}
	}
	got := api.requests()
	if len(got) != 5 {
		t.Errorf("requests = %q, want one read per PUT, PATCH and DELETE", got)
	}
	for _, r := range got {
		if r != "GET /items/1" {
			t.Errorf("the service got %q", r)
		}
	}
}

func TestPreviewScrubsSecrets(t *testing.T) {
	api := newRecorder(t, map[string]string{
		"/items/1": `{"id":1,"name":"a","key":"old-key","echo":"` + previewSecret + `","admin_password":"hunter2","nested":{"token":"t0k"}}`,
	})
	s := previewSession(t, mcpserver.Options{}, previewService(api.URL))

	_, w, wire := callPreview(t, s, "store_rename", map[string]any{"arg0": "1", "arg1": "b"})
	if strings.Contains(wire, previewSecret) {
		t.Errorf("the preview leaks the credential: %s", wire)
	}
	h := w.Preview.Request.Headers
	if h["X-Api-Key"] != "<redacted>" || h["X-Extra"] != "<redacted>" || h["X-Env"] != "{env.STORE_TEST_KEY}" {
		t.Errorf("headers = %v", h)
	}
	if want := `{"name":"b","key":"<redacted>"}`; w.Preview.Request.Body != want {
		t.Errorf("body = %s, want %s", w.Preview.Request.Body, want)
	}

	// A caller can name a secret or an environment variable in a generic call.
	_, _, wire = callPreview(t, s, "store_post", map[string]any{"path": "/items/{env.STORE_TEST_KEY}?k={secret.api_key}", "body": `{"a":"{env.STORE_TEST_KEY}","b":"{secret.api_key}"}`})
	if strings.Contains(wire, previewSecret) {
		t.Errorf("the preview leaks the credential: %s", wire)
	}

	// Current values hold credentials of their own.
	for _, tool := range []string{"store_delete", "store_put"} {
		args := map[string]any{"path": "/items/1"}
		if tool == "store_put" {
			args["body"] = `{"name":"a","admin_password":"new","nested":{"token":"new"},"echo":"x"}`
		}
		_, w, wire = callPreview(t, s, tool, args)
		if !w.Preview.Current.Known {
			t.Fatalf("%s: %s", tool, w.Preview.Current.Reason)
		}
		for _, leak := range []string{previewSecret, "hunter2", "t0k"} {
			if strings.Contains(wire, leak) {
				t.Errorf("%s leaks %q: %s", tool, leak, wire)
			}
		}
	}
}

func TestPreviewHonoursDenyRules(t *testing.T) {
	api := newRecorder(t, map[string]string{"/items/locked": `{"id":1}`, "/hidden/1": `{"name":"x"}`})
	s := previewSession(t, mcpserver.Options{}, previewService(api.URL))

	res, w, _ := callPreview(t, s, "store_delete", map[string]any{"path": "/items/locked"})
	if !res.IsError || w.Class != "denied" {
		t.Errorf("denied write: isError=%v class=%q, want a denied error", res.IsError, w.Class)
	}
	// A write that is allowed on a path that must not be read.
	// The app says so plainly, the text says why.
	res, w, wire := callPreview(t, s, "store_put", map[string]any{"path": "/hidden/1", "body": `{"name":"y"}`})
	if res.IsError || w.Preview.Current.Known || strings.Contains(w.Preview.Current.Reason, "deny rule") || !strings.Contains(wire, "deny rule") {
		t.Errorf("denied read = %+v", w.Preview.Current)
	}
	if got := api.requests(); len(got) != 0 {
		t.Errorf("the service got %q", got)
	}
}

func TestPreviewEchoesTheExactCall(t *testing.T) {
	api := newRecorder(t, map[string]string{"/wrapped/1": `{"ok":true,"result":{"name":"a","tags":[1]}}`})
	s := previewSession(t, mcpserver.Options{}, previewService(api.URL))

	_, w, _ := callPreview(t, s, "store_put", map[string]any{"path": "/items/1", "body": `{"a":1}`, "dry_run": true, "raw": true})
	want := map[string]any{"path": "/items/1", "body": `{"a":1}`, "raw": true}
	if b, _ := json.Marshal(w.Preview.Arguments); string(b) != mustJSON(t, want) || w.Preview.Tool != "store_put" || w.Preview.PreviewTool != "store_preview" {
		t.Errorf("tool %q arguments %s, want store_put %s", w.Preview.Tool, b, mustJSON(t, want))
	}
	if !w.Preview.Current.Missing {
		t.Errorf("current = %+v, want missing after a 404", w.Preview.Current)
	}

	_, w, _ = callPreview(t, s, "store_wrapped", map[string]any{})
	c := w.Preview.Current
	if len(c.Changes) != 1 || c.Changes[0].Field != "name" || !slices.Equal(c.LeftOut, []string{"tags"}) {
		t.Errorf("unwrapped record: %+v", c)
	}
}

func TestPreviewRefusesBadInput(t *testing.T) {
	s := previewSession(t, mcpserver.Options{}, previewService("http://127.0.0.1:1"))
	cases := []struct {
		name, tool string
		args       any
		want       string
	}{
		{"read tool", "store_list", map[string]any{}, "not a write tool"},
		{"other service", "other_put", map[string]any{"path": "/x"}, "not a write tool"},
		{"multi-step", "store_steps", map[string]any{}, "not a write tool"},
		{"unknown argument", "store_put", map[string]any{"path": "/x", "data": "{}"}, `no argument "data"`},
		{"body as an object", "store_put", map[string]any{"path": "/x", "body": map[string]any{"a": 1}}, "body must be a string"},
		{"no path", "store_put", map[string]any{}, "usage"},
		{"broken filter", "store_put", map[string]any{"path": "/x", "filter": ".["}, "filter"},
		{"no arguments", "store_put", nil, "must be an object"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, w, _ := callPreview(t, s, c.tool, c.args)
			if !res.IsError || w.Class != "usage" || !strings.Contains(w.Error, c.want) {
				t.Errorf("isError=%v class=%q error=%q, want a usage error with %q", res.IsError, w.Class, w.Error, c.want)
			}
		})
	}

	_, w, wire := callPreview(t, s, "store_post", `{"path":"/x","body":"{nope"}`)
	if w.Preview.Tool != "store_post" || len(w.Preview.Warnings) != 1 || !strings.Contains(w.Preview.Warnings[0], "well formed") || !strings.Contains(wire, "valid JSON") {
		t.Errorf("arguments sent as text with a broken body: %+v", w.Preview)
	}
	_, w, wire = callPreview(t, s, "store_rename", map[string]any{"arg1": "b"})
	if len(w.Preview.Warnings) != 1 || !strings.Contains(w.Preview.Warnings[0], "address is empty") || !strings.Contains(wire, "arg0 is empty") {
		t.Errorf("warnings = %q, want one for the empty arg0", w.Preview.Warnings)
	}
}

func TestPreviewJSONRPC(t *testing.T) {
	s := previewSession(t, mcpserver.Options{}, &manifest.Service{
		Name: "store", BaseURL: "ws://127.0.0.1:1/api", Transport: "jsonrpc-ws",
	})
	_, w, _ := callPreview(t, s, "store_call", map[string]any{"method": "job.run", "params": `["{secret.x}",2]`})
	// The call sends its params as typed, so the preview shows them as typed.
	if r := w.Preview.Request; r.Method != "job.run" || r.Body != `["{secret.x}",2]` || w.Preview.Current.Known {
		t.Errorf("preview = %+v", w.Preview)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

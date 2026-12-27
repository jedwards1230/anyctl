package mcpserver_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/coder/websocket"
	mcp "github.com/modelcontextprotocol/go-sdk/mcp"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/jedwards1230/anyctl/internal/manifest"
	"github.com/jedwards1230/anyctl/internal/mcpserver"
)

// Fake values planted where a leaking template or file read would find them.
const (
	sentinelEnvName = "ANYCTL_TEST_SENTINEL"
	sentinelEnv     = "sentinel-env-value"
	sentinelSecret  = "sentinel-secret-value"
	sentinelFile    = "sentinel-file-value"
)

// upstream records everything a request carried, so a test can assert on what
// left the process rather than on what the engine meant to send.
type upstream struct {
	mu   sync.Mutex
	seen []string // decoded path, decoded query, headers and body per request
}

func (u *upstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	q, _ := url.QueryUnescape(r.URL.RawQuery)
	u.mu.Lock()
	u.seen = append(u.seen, fmt.Sprintf("path=%s\nquery=%s\nheaders=%v\nbody=%s", r.URL.Path, q, r.Header, body))
	u.mu.Unlock()
	_, _ = w.Write([]byte(`{"ok":true}`))
}

func (u *upstream) take() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := strings.Join(u.seen, "\n---\n")
	u.seen = nil
	return out
}

// plantSentinels sets the env sentinel and the env-backed secret, writes the
// file sentinel, and returns the file's path.
func plantSentinels(t *testing.T) string {
	t.Helper()
	t.Setenv(sentinelEnvName, sentinelEnv)
	t.Setenv("ANYCTL_TEST_SECRET", sentinelSecret)
	file := filepath.Join(t.TempDir(), "server-file")
	if err := os.WriteFile(file, []byte(sentinelFile), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func sentinelLoaded(baseURL string) *manifest.Loaded {
	loaded := buildTestLoaded(baseURL)
	svc := loaded.Services["testsvc"]
	svc.Secrets = map[string]manifest.Secret{"tok": {Ref: "op://v/i/f", Env: "ANYCTL_TEST_SECRET"}}
	svc.Vars = map[string]string{"region": "sentinel-var-value"}
	return loaded
}

func assertNoSentinel(t *testing.T, where, s string) {
	t.Helper()
	for _, bad := range []string{sentinelEnv, sentinelSecret, sentinelFile, "sentinel-var-value"} {
		if strings.Contains(s, bad) {
			t.Errorf("%s leaked %q:\n%s", where, bad, s)
		}
	}
}

// resultText flattens a tool result's text and structured content.
func resultText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			sb.WriteString(tc.Text)
		}
	}
	return sb.String() + "\n" + string(b)
}

// TestVerbInputIsLiteral proves no generic-verb argument is a template or a
// file reference: each token form in each field reaches the upstream byte for
// byte, and neither the upstream, the tool result nor the audit log carries
// what the token or file name points at. dry_run previews the same literal text
// without sending it.
func TestVerbInputIsLiteral(t *testing.T) {
	file := plantSentinels(t)
	up := &upstream{}
	ts := httptest.NewServer(up)
	defer ts.Close()

	payloads := map[string]string{
		"env":           "{env." + sentinelEnvName + "}",
		"env filtered":  "{env." + sentinelEnvName + "|query}",
		"secret":        "{secret.tok}",
		"var":           "{region}",
		"unknown token": "${d.alpha}",
	}
	fields := []struct{ tool, field string }{
		{"testsvc_get", "path"}, {"testsvc_get", "query"},
		{"testsvc_post", "path"}, {"testsvc_post", "body"},
		{"testsvc_put", "body"}, {"testsvc_patch", "body"},
		{"testsvc_delete", "path"},
	}
	for _, readOnly := range []bool{false, true} {
		stderr := &syncBuffer{}
		loaded := sentinelLoaded(ts.URL)
		srv := mcpserver.BuildServer(loaded, loaded.Config, "v0", noop.NewTracerProvider().Tracer("test"), stderr, mcpserver.Options{ReadOnly: readOnly})
		session := connectClientServer(t, srv)
		for _, f := range fields {
			if readOnly && f.tool != "testsvc_get" {
				continue
			}
			for name, payload := range payloads {
				for _, dry := range []bool{false, true} {
					t.Run(fmt.Sprintf("readonly=%v/%s/%s/%s/dry=%v", readOnly, f.tool, f.field, name, dry), func(t *testing.T) {
						args := map[string]any{"path": "/x", "dry_run": dry}
						switch f.field {
						case "path":
							args["path"] = "/x/" + payload
						case "query":
							args["query"] = "q=" + payload
						default:
							args[f.field] = `{"v":"` + payload + `"}`
						}
						res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: f.tool, Arguments: args})
						if err != nil {
							t.Fatal(err)
						}
						out, sent := resultText(t, res), up.take()
						assertNoSentinel(t, "tool result", out)
						assertNoSentinel(t, "upstream request", sent)
						assertNoSentinel(t, "audit log", stderr.String())
						if res.IsError {
							t.Fatalf("call failed: %s", out)
						}
						if dry {
							if sent != "" {
								t.Errorf("dry_run reached the upstream: %s", sent)
							}
							if !strings.Contains(out, payload) {
								t.Errorf("preview should show the literal %q:\n%s", payload, out)
							}
						} else if !strings.Contains(sent, payload) {
							t.Errorf("upstream should receive the literal %q:\n%s", payload, sent)
						}
					})
				}
			}
		}
	}

	// A leading @ is body text, not a file on the server.
	loaded := sentinelLoaded(ts.URL)
	session := connectClientServer(t, mcpserver.BuildServer(loaded, loaded.Config, "v0", noop.NewTracerProvider().Tracer("test"), io.Discard, mcpserver.Options{}))
	for _, tool := range []string{"testsvc_post", "testsvc_put", "testsvc_patch"} {
		t.Run(tool+"/at file", func(t *testing.T) {
			res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: map[string]any{"path": "/x", "body": "@" + file}})
			if err != nil {
				t.Fatal(err)
			}
			sent := up.take()
			assertNoSentinel(t, "upstream request", sent)
			assertNoSentinel(t, "tool result", resultText(t, res))
			if !strings.Contains(sent, "body=@"+file) {
				t.Errorf("body should be sent as typed: %s", sent)
			}

			// Nor may an error reveal whether a server path exists.
			res, err = session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: map[string]any{"path": "/x", "body": "@/no/such/file"}})
			if err != nil {
				t.Fatal(err)
			}
			up.take()
			if res.IsError {
				t.Errorf("missing file must not be an error: %s", resultText(t, res))
			}
		})
	}
}

// TestNamedCommandInputIsLiteral proves an argument substituted into a
// manifest-authored template is not expanded a second time and cannot turn the
// body into a file read, while the manifest's own tokens still resolve.
func TestNamedCommandInputIsLiteral(t *testing.T) {
	file := plantSentinels(t)
	up := &upstream{}
	ts := httptest.NewServer(up)
	defer ts.Close()

	loaded := sentinelLoaded(ts.URL)
	svc := loaded.Services["testsvc"]
	svc.Commands["echo"] = manifest.Command{
		Method: "POST", Path: "/echo/{arg0}", Query: "q={arg0}",
		Headers: map[string]string{"X-Arg": "{arg0}"}, Body: "{arg0}",
	}
	// The filter matters: without one a pipeline returns all of its vars.
	svc.Commands["pipe"] = manifest.Command{Output: manifest.Output{Filter: ".ok"}, Steps: []manifest.Step{{
		ID: "one", Method: "POST", Path: "/pipe/{arg0}", Query: "q={arg0}",
		Headers: map[string]string{"X-Arg": "{arg0}"}, Body: "{arg0}",
		Extract: map[string]string{"ok": ".ok"},
	}}}
	svc.Commands["own"] = manifest.Command{Method: "POST", Path: "/own", Body: `{"t":"{secret.tok}","r":"{region}"}`}
	session := connectClientServer(t, mcpserver.BuildServer(loaded, loaded.Config, "v0", noop.NewTracerProvider().Tracer("test"), io.Discard, mcpserver.Options{}))

	for _, tool := range []string{"testsvc_echo", "testsvc_pipe"} {
		for _, payload := range []string{"{env." + sentinelEnvName + "}", "{secret.tok}", "{region}", "{arg0}", "@" + file} {
			for _, dry := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/dry=%v", tool, payload[:4], dry), func(t *testing.T) {
					res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: map[string]any{
						"arg0": payload, "query": "extra=" + payload, "dry_run": dry,
					}})
					if err != nil {
						t.Fatal(err)
					}
					sent := up.take()
					assertNoSentinel(t, "upstream request", sent)
					assertNoSentinel(t, "tool result", resultText(t, res))
					if !dry && !strings.Contains(sent, "body="+payload) {
						t.Errorf("argument should arrive as typed: %s", sent)
					}
				})
			}
		}
	}

	t.Run("manifest tokens still expand", func(t *testing.T) {
		if _, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "testsvc_own", Arguments: map[string]any{}}); err != nil {
			t.Fatal(err)
		}
		if sent := up.take(); !strings.Contains(sent, `{"t":"`+sentinelSecret+`","r":"sentinel-var-value"}`) {
			t.Errorf("manifest-authored body did not expand: %s", sent)
		}
	})
}

// TestJQFilterCannotReadEnvironment pins that a caller-supplied jq filter has no
// view of the server's environment or files.
func TestJQFilterCannotReadEnvironment(t *testing.T) {
	plantSentinels(t)
	ts := httptest.NewServer(&upstream{})
	defer ts.Close()
	loaded := sentinelLoaded(ts.URL)
	session := connectClientServer(t, mcpserver.BuildServer(loaded, loaded.Config, "v0", noop.NewTracerProvider().Tracer("test"), io.Discard, mcpserver.Options{}))
	for _, f := range []string{"env", "$ENV", "$ENV." + sentinelEnvName, `import "x" as x; .`} {
		res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "testsvc_ping", Arguments: map[string]any{"filter": f}})
		if err != nil {
			t.Fatal(err)
		}
		assertNoSentinel(t, "filter "+f, resultText(t, res))
	}
}

// TestJSONRPCCallInputIsLiteral covers the jsonrpc-ws `call` tool: method and
// params go out as typed, while the manifest's auth params still resolve.
func TestJSONRPCCallInputIsLiteral(t *testing.T) {
	plantSentinels(t)
	calls := make(chan wsFrame, 1)
	wsURL := engineWSServer(t, func(conn *websocket.Conn) {
		defer conn.Close(websocket.StatusNormalClosure, "") //nolint:errcheck
		login := wsRead(t, conn)
		if !strings.Contains(string(login.Params), sentinelSecret) {
			t.Errorf("auth params should resolve, got %s", login.Params)
		}
		wsWrite(t, conn, map[string]any{"id": login.ID, "result": true})
		call := wsRead(t, conn)
		calls <- call
		wsWrite(t, conn, map[string]any{"id": call.ID, "result": "ok"})
	})
	loaded := sentinelLoaded(wsURL)
	svc := loaded.Services["testsvc"]
	svc.Transport, svc.Timeout, svc.Commands = "jsonrpc-ws", "5s", nil
	svc.Auth = manifest.Auth{Strategy: "ws-login", Method: "login", Params: []string{"{secret.tok}"}}
	session := connectClientServer(t, mcpserver.BuildServer(loaded, loaded.Config, "v0", noop.NewTracerProvider().Tracer("test"), io.Discard, mcpserver.Options{}))

	params := `["{env.` + sentinelEnvName + `}","{secret.tok}","{region}"]`
	for _, dry := range []bool{true, false} {
		res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "testsvc_call", Arguments: map[string]any{
			"method": "m.{region}", "params": params, "dry_run": dry,
		}})
		if err != nil {
			t.Fatal(err)
		}
		out := resultText(t, res)
		assertNoSentinel(t, "tool result", out)
		if res.IsError {
			t.Fatalf("dry=%v: %s", dry, out)
		}
		if dry {
			if !strings.Contains(out, "call: m.{region} "+params) {
				t.Errorf("preview should show the literal call: %s", out)
			}
			continue
		}
		call := <-calls
		if call.Method != "m.{region}" || string(call.Params) != params {
			t.Errorf("sent %s %s, want the literal call", call.Method, call.Params)
		}
	}
}

// TestDenyRunsOnLiteralPath proves deny rules see the exact path a verb sends:
// braces neither hide a denied path nor resolve to something else.
func TestDenyRunsOnLiteralPath(t *testing.T) {
	plantSentinels(t)
	up := &upstream{}
	ts := httptest.NewServer(up)
	defer ts.Close()
	loaded := sentinelLoaded(ts.URL)
	loaded.Services["testsvc"].Deny = []manifest.DenyRule{{Paths: []string{"/admin/**"}}}
	session := connectClientServer(t, mcpserver.BuildServer(loaded, loaded.Config, "v0", noop.NewTracerProvider().Tracer("test"), io.Discard, mcpserver.Options{}))
	for _, dry := range []bool{false, true} {
		for _, p := range []string{"/admin/{env." + sentinelEnvName + "}", "/{region}/../admin/x", "/%61dmin/{secret.tok}"} {
			res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "testsvc_get", Arguments: map[string]any{"path": p, "dry_run": dry}})
			if err != nil {
				t.Fatal(err)
			}
			out := resultText(t, res)
			assertNoSentinel(t, "denial", out)
			if !res.IsError || !strings.Contains(out, "denied by manifest deny rule") {
				t.Errorf("path %q dry=%v was not denied: %s", p, dry, out)
			}
			if sent := up.take(); sent != "" {
				t.Errorf("denied path %q was sent: %s", p, sent)
			}
		}
	}
}

// TestNetworkErrorKeepsSecretOut proves a connection failure on a URL carrying a
// manifest secret reaches neither the MCP error nor the trace span.
func TestNetworkErrorKeepsSecretOut(t *testing.T) {
	plantSentinels(t)
	ts := httptest.NewServer(http.NotFoundHandler())
	base := ts.URL
	ts.Close() // nothing listens here any more

	loaded := sentinelLoaded(base)
	svc := loaded.Services["testsvc"]
	svc.Commands["q"] = manifest.Command{Method: "GET", Path: "/q", Query: "key={secret.tok}"}
	svc.Commands["steps"] = manifest.Command{Steps: []manifest.Step{{ID: "s", Path: "/q", Query: "key={secret.tok}"}}}
	spans := tracetest.NewSpanRecorder()
	tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)).Tracer("test")
	stderr := &syncBuffer{}
	session := connectClientServer(t, mcpserver.BuildServer(loaded, loaded.Config, "v0", tracer, stderr, mcpserver.Options{}))
	for _, tool := range []string{"testsvc_q", "testsvc_steps"} {
		res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: map[string]any{}})
		if err != nil {
			t.Fatal(err)
		}
		out := resultText(t, res)
		assertNoSentinel(t, tool+" error", out)
		if !res.IsError || !strings.Contains(out, `"class":"network"`) || !strings.Contains(out, "key=<redacted>") {
			t.Errorf("%s: want a redacted network error, got %s", tool, out)
		}
	}
	assertNoSentinel(t, "stderr", stderr.String())
	if len(spans.Ended()) == 0 {
		t.Fatal("no spans recorded")
	}
	for _, s := range spans.Ended() {
		assertNoSentinel(t, "span", fmt.Sprintf("%v %v %v", s.Status(), s.Attributes(), s.Events()))
	}
}

// TestPreviewInputIsLiteral proves the preview tool treats a generic write's
// arguments as the write itself does: the request shown is the literal text, and
// the read-back it really sends carries no expanded value either.
func TestPreviewInputIsLiteral(t *testing.T) {
	file := plantSentinels(t)
	up := &upstream{}
	ts := httptest.NewServer(up)
	defer ts.Close()
	loaded := sentinelLoaded(ts.URL)
	session := connectClientServer(t, mcpserver.BuildServer(loaded, loaded.Config, "v0", noop.NewTracerProvider().Tracer("test"), io.Discard, mcpserver.Options{}))

	for _, tool := range []string{"testsvc_post", "testsvc_put", "testsvc_patch", "testsvc_delete"} {
		for _, payload := range []string{"{env." + sentinelEnvName + "}", "{secret.tok}", "{region}", "${d.alpha}", "@" + file} {
			t.Run(tool+"/"+payload, func(t *testing.T) {
				path := "/x/" + strings.TrimPrefix(payload, "@")
				args := map[string]any{"path": path}
				if tool != "testsvc_delete" {
					args["body"] = payload
				}
				res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "testsvc_preview", Arguments: map[string]any{"tool": tool, "arguments": args}})
				if err != nil {
					t.Fatal(err)
				}
				out, sent := resultText(t, res), up.take()
				assertNoSentinel(t, "preview result", out)
				assertNoSentinel(t, "read-back request", sent)
				if res.IsError {
					t.Fatalf("preview failed: %s", out)
				}
				if tool != "testsvc_post" && !strings.Contains(sent, "path="+path+"\n") {
					t.Errorf("read-back should use the literal path %q:\n%s", path, sent)
				}
				b, err := json.Marshal(res.StructuredContent)
				if err != nil {
					t.Fatal(err)
				}
				var got struct {
					Preview struct {
						Request struct {
							URL      string `json:"url"`
							Body     string `json:"body"`
							BodyFile string `json:"body_file"`
						} `json:"request"`
					} `json:"preview"`
				}
				if err := json.Unmarshal(b, &got); err != nil {
					t.Fatal(err)
				}
				r := got.Preview.Request
				if _, hasBody := args["body"]; hasBody != strings.Contains(out, "isn't valid JSON") {
					t.Errorf("body %v is sent as typed, so the preview should say it isn't JSON: %s", args["body"], out)
				}
				if want, _ := args["body"].(string); r.Body != want || r.BodyFile != "" || r.URL != ts.URL+path {
					t.Errorf("request = %+v, want url %s and body %q", r, ts.URL+path, want)
				}
			})
		}
	}
}

// TestPreviewDeniedPathHidesSecret proves a refusal of either the previewed
// write or its read-back names the path without the credential in it.
func TestPreviewDeniedPathHidesSecret(t *testing.T) {
	plantSentinels(t)
	up := &upstream{}
	ts := httptest.NewServer(up)
	defer ts.Close()
	for _, method := range []string{"DELETE", "GET"} {
		t.Run(method, func(t *testing.T) {
			loaded := sentinelLoaded(ts.URL)
			svc := loaded.Services["testsvc"]
			svc.Commands["wipe"] = manifest.Command{Method: "DELETE", Path: "/locked/{secret.tok}/{env." + sentinelEnvName + "}"}
			svc.Deny = []manifest.DenyRule{{Methods: []string{method}, Paths: []string{"/locked/**"}, Reason: "kept"}}
			session := connectClientServer(t, mcpserver.BuildServer(loaded, loaded.Config, "v0", noop.NewTracerProvider().Tracer("test"), io.Discard, mcpserver.Options{}))
			res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "testsvc_preview", Arguments: map[string]any{"tool": "testsvc_wipe", "arguments": map[string]any{}}})
			if err != nil {
				t.Fatal(err)
			}
			out := resultText(t, res)
			assertNoSentinel(t, "denied preview", out)
			if res.IsError != (method == "DELETE") || !strings.Contains(out, "deny rule") && !strings.Contains(out, "denied") {
				t.Errorf("isError=%v, want the deny rule reported: %s", res.IsError, out)
			}
			if sent := up.take(); sent != "" {
				t.Errorf("a denied path was requested: %s", sent)
			}
		})
	}
}

// TestShowInputIsLiteral proves the show tool adds no way around the literal
// input rule: whatever is passed through it reaches the upstream exactly as if
// the read tool itself had been called, and never as a template or a file.
func TestShowInputIsLiteral(t *testing.T) {
	file := plantSentinels(t)
	up := &upstream{}
	ts := httptest.NewServer(up)
	defer ts.Close()

	loaded := sentinelLoaded(ts.URL)
	svc := loaded.Services["testsvc"]
	svc.Commands["find"] = manifest.Command{
		Method: "GET", Path: "/find/{arg0}", Query: "q={arg0}",
		Headers: map[string]string{"X-Arg": "{arg0}"}, Body: "{arg0}",
	}
	// The filter matters: without one a pipeline returns all of its vars.
	svc.Commands["steps"] = manifest.Command{Output: manifest.Output{Filter: ".ok"}, Steps: []manifest.Step{{
		ID: "one", Method: "GET", Path: "/steps/{arg0}", Query: "q={arg0}",
		Headers: map[string]string{"X-Arg": "{arg0}"}, Body: "{arg0}",
		Extract: map[string]string{"ok": ".ok"},
	}}}
	for _, readOnly := range []bool{false, true} {
		stderr := &syncBuffer{}
		session := connectClientServer(t, mcpserver.BuildServer(loaded, loaded.Config, "v0", noop.NewTracerProvider().Tracer("test"), stderr, mcpserver.Options{ReadOnly: readOnly}))
		call := func(t *testing.T, name string, args any) (*mcp.CallToolResult, string) {
			t.Helper()
			res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
			if err != nil {
				t.Fatal(err)
			}
			sent := up.take()
			assertNoSentinel(t, name+" result", resultText(t, res))
			assertNoSentinel(t, name+" upstream request", sent)
			return res, sent
		}
		for _, tool := range []string{"testsvc_find", "testsvc_steps"} {
			for _, payload := range []string{"{env." + sentinelEnvName + "}", "{env." + sentinelEnvName + "|query}", "{secret.tok}", "{region}", "{arg0}", "${d.alpha}", "@" + file} {
				for _, dry := range []bool{false, true} {
					t.Run(fmt.Sprintf("readonly=%v/%s/%s/dry=%v", readOnly, tool, strings.ReplaceAll(payload, "/", "_"), dry), func(t *testing.T) {
						args := map[string]any{"arg0": payload, "query": "extra=" + payload, "dry_run": dry}
						direct, directSent := call(t, tool, args)
						asText, err := json.Marshal(args)
						if err != nil {
							t.Fatal(err)
						}
						// Some models send the arguments as a JSON string.
						for form, arguments := range map[string]any{"object": args, "string": string(asText)} {
							shown, sent := call(t, "testsvc_show", map[string]any{"tool": tool, "arguments": arguments})
							if sent != directSent {
								t.Errorf("%s: show sent\n%s\nthe read tool sent\n%s", form, sent, directSent)
							}
							if got, want := resultText(t, shown), resultText(t, direct); got != want {
								t.Errorf("%s: show returned\n%s\nthe read tool returned\n%s", form, got, want)
							}
							if dry != (sent == "") {
								t.Errorf("%s: dry=%v but sent %q", form, dry, sent)
							}
							// A pipeline takes no extra query.
							if !dry && (!strings.Contains(sent, "body="+payload) || tool == "testsvc_find" && !strings.Contains(sent, "extra="+payload)) {
								t.Errorf("%s: arguments should arrive as typed: %s", form, sent)
							}
						}
					})
				}
			}
		}
		// The show tool's own errors repeat the caller's text, not its value.
		for _, args := range []any{
			map[string]any{"tool": "{secret.tok}{env." + sentinelEnvName + "}@" + file},
			map[string]any{"tool": "testsvc_get", "arguments": map[string]any{"path": "/{secret.tok}"}},
			map[string]any{"tool": "testsvc_find", "arguments": "@" + file},
		} {
			if res, sent := call(t, "testsvc_show", args); !res.IsError || sent != "" {
				t.Errorf("%v: isError=%v sent=%q, want a refusal", args, res.IsError, sent)
			}
		}
		assertNoSentinel(t, "stderr", stderr.String())
	}
}

// TestShowAndPreviewErrorsKeepSecretsOut proves both app tools redact like the
// tools behind them when a manifest secret is in the failing request: a network
// error, a server that echoes the secret in its answer, and a deny refusal.
func TestShowAndPreviewErrorsKeepSecretsOut(t *testing.T) {
	plantSentinels(t)
	echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
		_, _ = fmt.Fprintf(w, `{"error":"no access for %s"}`, r.URL.RawQuery+r.URL.EscapedPath())
	}))
	defer echo.Close()
	closed := httptest.NewServer(http.NotFoundHandler())
	gone := closed.URL
	closed.Close() // nothing listens here any more

	for _, tt := range []struct {
		name, base, class string
		deny              bool
	}{
		{"network", gone, "network", false},
		{"echoed by the server", echo.URL, "http", false},
		{"denied", echo.URL, "denied", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			loaded := sentinelLoaded(tt.base)
			svc := loaded.Services["testsvc"]
			svc.Commands["q"] = manifest.Command{Method: "GET", Path: "/locked/{secret.tok}", Query: "key={secret.tok}"}
			svc.Commands["steps"] = manifest.Command{Steps: []manifest.Step{{ID: "s", Path: "/locked/{secret.tok}", Query: "key={secret.tok}"}}}
			svc.Commands["wipe"] = manifest.Command{Method: "DELETE", Path: "/locked/{secret.tok}"}
			if tt.deny {
				svc.Deny = []manifest.DenyRule{{Methods: []string{"GET"}, Paths: []string{"/locked/**"}, Reason: "kept"}}
			}
			spans := tracetest.NewSpanRecorder()
			tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)).Tracer("test")
			stderr := &syncBuffer{}
			session := connectClientServer(t, mcpserver.BuildServer(loaded, loaded.Config, "v0", tracer, stderr, mcpserver.Options{}))
			call := func(name string, args map[string]any) (*mcp.CallToolResult, string) {
				res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
				if err != nil {
					t.Fatal(err)
				}
				out := resultText(t, res)
				assertNoSentinel(t, name, out)
				return res, out
			}
			for _, tool := range []string{"testsvc_q", "testsvc_steps"} {
				_, direct := call(tool, map[string]any{})
				res, out := call("testsvc_show", map[string]any{"tool": tool})
				if out != direct {
					t.Errorf("show returned\n%s\nthe read tool returned\n%s", out, direct)
				}
				if !res.IsError || !strings.Contains(out, `"class":"`+tt.class+`"`) || !strings.Contains(out, "<redacted>") {
					t.Errorf("%s: want a redacted %s error, got %s", tool, tt.class, out)
				}
			}
			// A preview whose read-back fails still answers, and says why.
			if res, out := call("testsvc_preview", map[string]any{"tool": "testsvc_wipe", "arguments": map[string]any{}}); res.IsError || !strings.Contains(out, "<redacted>") {
				t.Errorf("want a preview with the secret redacted, got %s", out)
			}
			assertNoSentinel(t, "stderr", stderr.String())
			if len(spans.Ended()) == 0 {
				t.Fatal("no spans recorded")
			}
			for _, s := range spans.Ended() {
				assertNoSentinel(t, "span", fmt.Sprintf("%v %v %v", s.Status(), s.Attributes(), s.Events()))
			}
		})
	}
}

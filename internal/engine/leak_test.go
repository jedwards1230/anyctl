package engine

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coder/websocket"
	"github.com/jedwards1230/anyctl/internal/agentsafety"
	"github.com/jedwards1230/anyctl/internal/command"
	"github.com/jedwards1230/anyctl/internal/manifest"
	"github.com/jedwards1230/anyctl/internal/pathdeny"
)

// leakSecret is a fake credential whose bytes change shape in every encoding a
// URL, a quoted string or a filter applies.
const leakSecret = `s3cr/t "v+l%41 é&=\end`

func leakService(baseURL string, cmd manifest.Command) *manifest.Service {
	return &manifest.Service{
		Name: "leak", BaseURL: baseURL, Timeout: "5s",
		Auth:     manifest.Auth{Strategy: "none"},
		Vars:     map[string]string{"region": "eu"},
		Secrets:  map[string]manifest.Secret{"tok": {Ref: "op://v/i/tok"}},
		Commands: map[string]manifest.Command{"c": cmd},
	}
}

// runLeak executes svc's "c" command with a resolver that returns secret.
func runLeak(svc *manifest.Service, secret string, flags Flags, stderr *bytes.Buffer, args ...string) (*Result, int, error) {
	resolved := 0
	res, err := Execute(context.Background(), Request{
		Service: svc, Command: command.FromManifest(svc)["c"], Args: args, Flags: flags,
		Runner: func([]string) (string, error) { resolved++; return secret, nil },
		Getenv: func(k string) string {
			if k == "SENTINEL" {
				return "env-sentinel"
			}
			return ""
		},
	}, stderr)
	return res, resolved, err
}

// assertNoSecret fails if s carries secret verbatim, URL-encoded in any of the
// ways net/url writes it, or as a quoted string.
func assertNoSecret(t *testing.T, where, secret, s string) {
	t.Helper()
	forms := []string{
		secret, url.QueryEscape(secret), url.PathEscape(secret),
		(&url.URL{Path: secret}).EscapedPath(), strings.ToLower(url.QueryEscape(secret)),
	}
	for _, f := range forms {
		if strings.Contains(s, f) {
			t.Errorf("%s leaked the secret as %q:\n%s", where, f, s)
		}
	}
}

// TestDryRunResolvesNoSecretInURL proves an http dry-run runs no resolver for a
// secret in the base URL, path or query, shows <redacted> in its place, leaves
// {env.X} unexpanded, and still shows args and vars.
func TestDryRunResolvesNoSecretInURL(t *testing.T) {
	svc := leakService("https://{secret.tok}.example.com/{env.SENTINEL}", manifest.Command{
		Method: "GET", Path: "/bot{secret.tok}/{arg0|path}/{region}/{env.SENTINEL}",
		Query: "key={secret.tok|query}&e={env.SENTINEL}&r={region}",
	})
	res, resolved, err := runLeak(svc, "S3NTINEL", Flags{DryRun: true}, nil, "a b")
	if err != nil {
		t.Fatal(err)
	}
	if resolved != 0 {
		t.Errorf("dry-run ran the secret resolver %d times", resolved)
	}
	want := "GET https://<redacted>.example.com/{env.SENTINEL}/bot<redacted>/a%20b/eu/{env.SENTINEL}?key=<redacted>&e={env.SENTINEL}&r=eu\n"
	if !strings.HasPrefix(res.DryRunMsg, want) {
		t.Errorf("preview =\n%s\nwant prefix\n%s", res.DryRunMsg, want)
	}
	for _, bad := range []string{"S3NTINEL", "env-sentinel"} {
		if strings.Contains(res.DryRunMsg, bad) {
			t.Errorf("preview leaked %q: %s", bad, res.DryRunMsg)
		}
	}
}

// TestDryRunWSResolvesNoSecretInURL is the jsonrpc-ws counterpart.
func TestDryRunWSResolvesNoSecretInURL(t *testing.T) {
	svc := leakService("wss://h.example.com/ws?key={secret.tok}&e={env.SENTINEL}", manifest.Command{Method: "core.ping"})
	svc.Transport = "jsonrpc-ws"
	res, resolved, err := runLeak(svc, "S3NTINEL", Flags{DryRun: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resolved != 0 || !strings.Contains(res.DryRunMsg, "WS wss://h.example.com/ws?key=<redacted>&e={env.SENTINEL}\n") {
		t.Errorf("resolved=%d preview=%s", resolved, res.DryRunMsg)
	}
}

// TestDryRunPipelineHidesSecretTokens keeps the pipeline preview consistent with
// the single-request one.
func TestDryRunPipelineHidesSecretTokens(t *testing.T) {
	svc := leakService("https://h/{secret.tok}", manifest.Command{Steps: []manifest.Step{{ID: "a", Path: "/x/{secret.tok}"}}})
	res, resolved, err := runLeak(svc, "S3NTINEL", Flags{DryRun: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resolved != 0 || !strings.Contains(res.DryRunMsg, "GET https://h/<redacted>/x/<redacted>") {
		t.Errorf("resolved=%d preview=%s", resolved, res.DryRunMsg)
	}
}

// TestDryRunStillDenies proves deny rules apply to a previewed path built from
// args, env vars and secrets, and that no refusal echoes a resolved value.
func TestDryRunStillDenies(t *testing.T) {
	cases := []struct{ name, path, deny, arg string }{
		{"arg", "/{arg0}", "/admin/**", "admin/keys"},
		{"env", "/x/{env.SENTINEL}", "/x/env-sentinel", ""},
		{"secret segment", "/bot{secret.tok}/send", "/bot*/send", ""},
		{"encoded secret segment", "/bot{secret.tok|path}/send", "/bot*/**", ""},
	}
	for _, tc := range cases {
		for _, dry := range []bool{true, false} {
			t.Run(tc.name, func(t *testing.T) {
				svc := leakService("https://h.invalid", manifest.Command{Method: "GET", Path: tc.path})
				svc.Deny = []manifest.DenyRule{{Paths: []string{tc.deny}}}
				_, resolved, err := runLeak(svc, "S3NTINEL", Flags{DryRun: dry}, nil, tc.arg)
				var d *pathdeny.DeniedError
				if !errors.As(err, &d) {
					t.Fatalf("dry=%v err = %v, want a deny refusal", dry, err)
				}
				if strings.Contains(err.Error(), "S3NTINEL") {
					t.Errorf("dry=%v refusal leaked the secret: %v", dry, err)
				}
				if dry && resolved != 0 {
					t.Errorf("dry-run ran the resolver %d times", resolved)
				}
			})
		}
	}
}

// TestDenyRefusalHidesSecretEverywhere covers the two other places a refusal is
// built: a pipeline step, and a redirect hop echoing the credential.
func TestDenyRefusalHidesSecretEverywhere(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/admin/"+r.URL.Query().Get("key"), http.StatusFound)
	}))
	defer srv.Close()
	for name, cmd := range map[string]manifest.Command{
		"pipeline": {Steps: []manifest.Step{{ID: "a", Path: "/admin/{secret.tok|path}"}}},
		"redirect": {Method: "GET", Path: "/go", Query: "key={secret.tok|query}"},
	} {
		t.Run(name, func(t *testing.T) {
			svc := leakService(srv.URL, cmd)
			svc.Deny = []manifest.DenyRule{{Paths: []string{"/admin/**"}}}
			_, _, err := runLeak(svc, leakSecret, Flags{}, nil)
			var d *pathdeny.DeniedError
			if !errors.As(err, &d) {
				t.Fatalf("err = %v, want a deny refusal", err)
			}
			// Checked by fragment: decoding the path rewrites the rest of the value.
			if strings.Contains(err.Error(), "s3cr") || strings.Contains(err.Error(), "end ") {
				t.Errorf("refusal leaked the secret: %v", err)
			}
			if !strings.Contains(err.Error(), "/admin/**") {
				t.Errorf("refusal should name the rule: %v", err)
			}
		})
	}
}

// TestNetworkErrorRedactsURL proves a connection failure never carries a secret
// from the URL, however net/http re-encoded it, on every pagination style and in
// pipelines, and that the error keeps its class and cause.
func TestNetworkErrorRedactsURL(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	base := srv.URL
	srv.Close()
	cases := map[string]manifest.Command{
		"query raw":     {Method: "GET", Path: "/a", Query: "k={secret.tok}"},
		"query encoded": {Method: "GET", Path: "/a", Query: "k={secret.tok|query}"},
		"path raw":      {Method: "GET", Path: "/a/{secret.tok}/b"},
		"path encoded":  {Method: "GET", Path: "/a/{secret.tok|path}/b"},
		"cursor":        {Method: "GET", Path: "/a", Query: "k={secret.tok|query}", Pagination: manifest.Pagination{Style: "cursor", Param: "c", Next: ".next"}},
		"page-number":   {Method: "GET", Path: "/a", Query: "k={secret.tok|query}", Pagination: manifest.Pagination{Style: "page-number", Param: "p"}},
		"until-short":   {Method: "GET", Path: "/a", Query: "k={secret.tok|query}", Pagination: manifest.Pagination{Style: "page-until-short", Param: "p"}},
		"pipeline":      {Steps: []manifest.Step{{ID: "a", Path: "/a", Query: "k={secret.tok|query}"}}},
		"on_error": {Steps: []manifest.Step{{ID: "a", Path: "/a", Query: "k={secret.tok|query}",
			OnError: &manifest.Step{Path: "/b", Query: "k={secret.tok|query}"}}}},
	}
	for name, cmd := range cases {
		for _, secret := range []string{"plain-s3ntinel", `a/b c;d"é`} {
			t.Run(name, func(t *testing.T) {
				var stderr bytes.Buffer
				_, _, err := runLeak(leakService(base, cmd), secret, Flags{Verbose: true}, &stderr)
				assertNoSecret(t, "stderr", secret, stderr.String())
				if name == "on_error" { // the handler's failure is logged and the pipeline continues
					if !strings.Contains(stderr.String(), "<redacted>") {
						t.Errorf("stderr = %s", stderr.String())
					}
					return
				}
				if agentsafety.Classify(err) != agentsafety.ExitNetwork {
					t.Fatalf("err = %v, want a network error", err)
				}
				assertNoSecret(t, "error", secret, err.Error())
				if !strings.Contains(err.Error(), "<redacted>") || !strings.Contains(err.Error(), "connection refused") {
					t.Errorf("error should keep its cause and mark the redaction: %v", err)
				}
			})
		}
	}
}

// TestNetworkErrorKeepsCause proves redaction does not cost errors.Is.
func TestNetworkErrorKeepsCause(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	svc := leakService(srv.URL, manifest.Command{Method: "GET", Path: "/a", Query: "k={secret.tok}"})
	ctx, cancel := context.WithCancel(context.Background())
	_, err := Execute(ctx, Request{
		Service: svc, Command: command.FromManifest(svc)["c"],
		Runner: func([]string) (string, error) { cancel(); return "S3NTINEL", nil },
	}, nil)
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "S3NTINEL") {
		t.Fatalf("err = %v, want a redacted error matching context.Canceled", err)
	}
}

// TestAuthErrorRedactsTokenURL covers the oauth2 token request, which fails
// inside auth.Apply with a *url.Error of its own.
func TestAuthErrorRedactsTokenURL(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	srv := httptest.NewServer(http.NotFoundHandler())
	base := srv.URL
	srv.Close()
	svc := leakService(base, manifest.Command{Method: "GET", Path: "/a"})
	svc.Auth = manifest.Auth{Strategy: "oauth2-client-credentials", TokenURL: base + "/token?k={secret.tok}", ClientID: "id", ClientSecret: "{secret.tok}"}
	_, _, err := runLeak(svc, "S3NTINEL", Flags{}, nil)
	if agentsafety.Classify(err) != agentsafety.ExitAuth {
		t.Fatalf("err = %v, want an auth error", err)
	}
	if strings.Contains(err.Error(), "S3NTINEL") {
		t.Errorf("auth error leaked the secret: %v", err)
	}
}

// TestWSErrorsRedact covers the jsonrpc-ws error strings: the dial failure, a
// refused login and an RPC error that echo the credential.
func TestWSErrorsRedact(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := strings.Replace(dead.URL, "http://", "ws://", 1)
	dead.Close()
	badLogin := engineWSServer(t, func(conn *websocket.Conn) {
		defer conn.Close(websocket.StatusNormalClosure, "") //nolint:errcheck
		_ = wsRead(t, conn)
		wsWrite(t, conn, map[string]any{"id": 1, "result": "bad key S3NTINEL"})
	})
	rpcErr := engineWSServer(t, func(conn *websocket.Conn) {
		defer conn.Close(websocket.StatusNormalClosure, "") //nolint:errcheck
		_ = wsRead(t, conn)
		wsWrite(t, conn, map[string]any{"id": 1, "result": true})
		_ = wsRead(t, conn)
		wsWrite(t, conn, map[string]any{"id": 2, "error": map[string]any{"code": 1, "message": "bad S3NTINEL"}})
	})
	for name, tc := range map[string]struct {
		base string
		code int
	}{
		"dial":  {deadURL + "/ws?k={secret.tok}", agentsafety.ExitNetwork},
		"login": {badLogin, agentsafety.ExitAuth},
		"rpc":   {rpcErr, agentsafety.ExitHTTP},
	} {
		t.Run(name, func(t *testing.T) {
			svc := leakService(tc.base, manifest.Command{Method: "core.ping"})
			svc.Transport = "jsonrpc-ws"
			svc.Auth = manifest.Auth{Strategy: "ws-login", Method: "login", Params: []string{"{secret.tok}"}}
			_, _, err := runLeak(svc, "S3NTINEL", Flags{}, nil)
			if agentsafety.Classify(err) != tc.code {
				t.Fatalf("err = %v, class %d, want %d", err, agentsafety.Classify(err), tc.code)
			}
			if strings.Contains(err.Error(), "S3NTINEL") || !strings.Contains(err.Error(), "<redacted>") {
				t.Errorf("error should be redacted: %v", err)
			}
		})
	}
}

// TestVerboseRedactsSecretInCustomHeader covers a manifest header that carries a
// secret without being the auth strategy's own header.
func TestVerboseRedactsSecretInCustomHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) }))
	defer srv.Close()
	svc := leakService(srv.URL, manifest.Command{Method: "GET", Path: "/a", Headers: map[string]string{"X-Token": "t={secret.tok}", "X-Plain": "shown"}})
	var stderr bytes.Buffer
	if _, _, err := runLeak(svc, "S3NTINEL", Flags{Verbose: true}, &stderr); err != nil {
		t.Fatal(err)
	}
	out := stderr.String()
	if strings.Contains(out, "S3NTINEL") || !strings.Contains(out, "X-Token: t=<redacted>") || !strings.Contains(out, "X-Plain: shown") {
		t.Errorf("verbose output:\n%s", out)
	}
}

// TestLiteralCommand contrasts a caller-data command with a template one: only
// Literal suppresses expansion and @file, so the CLI keeps both.
func TestLiteralCommand(t *testing.T) {
	file := filepath.Join(t.TempDir(), "body")
	if err := os.WriteFile(file, []byte("file-sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b bytes.Buffer
		_, _ = b.ReadFrom(r.Body)
		q, _ := url.QueryUnescape(r.URL.RawQuery)
		got = r.URL.Path + "?" + q + " " + b.String()
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	for _, tc := range []struct {
		name, path, body string
		literal          bool
		want             string
	}{
		{"template", "/p/{env.SENTINEL}?q={secret.tok}", "b={region}", false, "/p/env-sentinel?q=S3NTINEL b=eu"},
		{"literal", "/p/{env.SENTINEL}?q={secret.tok}", "b={region}", true, "/p/{env.SENTINEL}?q={secret.tok} b={region}"},
		{"template file", "/p", "@" + file, false, "/p? file-sentinel"},
		{"literal file", "/p", "@" + file, true, "/p? @" + file},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd, err := command.Verb("http", "post", []string{tc.path, tc.body})
			if err != nil {
				t.Fatal(err)
			}
			cmd.Literal = tc.literal
			_, err = Execute(context.Background(), Request{
				Service: leakService(srv.URL, manifest.Command{}), Command: cmd,
				Runner: func([]string) (string, error) { return "S3NTINEL", nil },
				Getenv: func(k string) string { return map[string]string{"SENTINEL": "env-sentinel"}[k] },
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("sent %q, want %q", got, tc.want)
			}
		})
	}
}

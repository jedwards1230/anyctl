package transport

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jedwards1230/anyctl/internal/auth"
	"github.com/jedwards1230/anyctl/internal/manifest"
	"github.com/jedwards1230/anyctl/internal/template"
)

func noAuthApplier() auth.Applier {
	return auth.New(manifest.Auth{Strategy: "none"}, template.Env{})
}

func TestDoHTTPSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "application/json" {
			t.Errorf("missing Accept header")
		}
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	body, err := DoHTTP(HTTPRequest{Method: "GET", URL: srv.URL, Timeout: 5 * time.Second, Auth: noAuthApplier()})
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != `{"ok":true}` {
		t.Fatalf("body = %s", body)
	}
}

func TestDoHTTPErrorExtraction(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(422)
		_, _ = w.Write([]byte(`{"message":"bad thing"}`))
	}))
	defer srv.Close()

	_, err := DoHTTP(HTTPRequest{Method: "POST", URL: srv.URL, Timeout: 5 * time.Second, Auth: noAuthApplier()})
	var he *HTTPError
	if !errors.As(err, &he) {
		t.Fatalf("want *HTTPError, got %T", err)
	}
	if he.Status != 422 || he.Detail != "bad thing" {
		t.Fatalf("got status=%d detail=%q", he.Status, he.Detail)
	}
}

func TestDoHTTPHeaderKeyAuth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "k3y" {
			w.WriteHeader(401)
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	applier := auth.New(
		manifest.Auth{Strategy: "header-key", Header: "X-Api-Key", Value: "{secret.api_key}"},
		template.Env{Secrets: stubResolver{"api_key": "k3y"}},
	)
	if _, err := DoHTTP(HTTPRequest{Method: "GET", URL: srv.URL, Timeout: 5 * time.Second, Auth: applier}); err != nil {
		t.Fatal(err)
	}
}

func TestNetworkError(t *testing.T) {
	_, err := DoHTTP(HTTPRequest{Method: "GET", URL: "http://127.0.0.1:1", Timeout: time.Second, Auth: noAuthApplier()})
	var ne *NetworkError
	if !errors.As(err, &ne) {
		t.Fatalf("want *NetworkError, got %T: %v", err, err)
	}
}

// TestDoHTTPResponseSizeLimit proves a body larger than MaxResponseBytes fails
// with a *NetworkError, while a body at/under the limit succeeds.
func TestDoHTTPResponseSizeLimit(t *testing.T) {
	const limit = 16
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Echo the requested size from the query.
		n := 0
		_, _ = fmt.Sscanf(r.URL.Query().Get("n"), "%d", &n)
		_, _ = w.Write(bytes.Repeat([]byte("x"), n))
	}))
	defer srv.Close()

	// Over the limit → NetworkError.
	_, err := DoHTTP(HTTPRequest{
		Method: "GET", URL: srv.URL + "?n=64", Timeout: 5 * time.Second,
		Auth: noAuthApplier(), MaxResponseBytes: limit,
	})
	var ne *NetworkError
	if !errors.As(err, &ne) {
		t.Fatalf("over-limit: want *NetworkError, got %T: %v", err, err)
	}
	if !strings.Contains(err.Error(), "exceeded") {
		t.Fatalf("over-limit error = %q, want an 'exceeded' message", err.Error())
	}

	// Exactly at the limit → success.
	body, err := DoHTTP(HTTPRequest{
		Method: "GET", URL: srv.URL + "?n=16", Timeout: 5 * time.Second,
		Auth: noAuthApplier(), MaxResponseBytes: limit,
	})
	if err != nil {
		t.Fatalf("at-limit: unexpected error: %v", err)
	}
	if len(body) != limit {
		t.Fatalf("at-limit: body len = %d, want %d", len(body), limit)
	}
}

func TestRedactHeader(t *testing.T) {
	// The always-redact set: authorization, cookie, proxy-authorization (no args).
	for _, k := range []string{"Authorization", "Cookie", "Proxy-Authorization"} {
		if RedactHeader(k, "secret-value") != "<redacted>" {
			t.Errorf("%s not redacted with zero extra args", k)
		}
	}
	if RedactHeader("Accept", "application/json") != "application/json" {
		t.Error("Accept should not be redacted")
	}
	// A header is redacted only when named as a secretHeader.
	if RedactHeader("X-Plex-Token", "tok") != "tok" {
		t.Error("X-Plex-Token should print when not named as a credential header")
	}
	if RedactHeader("X-Plex-Token", "tok", "X-Plex-Token") != "<redacted>" {
		t.Error("named secret header should redact (case-sensitive match)")
	}
	if RedactHeader("x-plex-token", "tok", "X-Plex-Token") != "<redacted>" {
		t.Error("named secret header should redact case-insensitively")
	}
	// An empty secretHeader name must not redact everything.
	if RedactHeader("X-Custom", "val", "") != "val" {
		t.Error("empty secretHeader name should not redact")
	}
	// x-api-key is no longer auto-redacted (dropped from the static list).
	if RedactHeader("X-Api-Key", "k3y") != "k3y" {
		t.Error("X-Api-Key should print when not the active credential (no longer in static list)")
	}
}

// TestVerboseRedactsAuthHeaderKey proves -v redacts exactly the header the
// header-key strategy wrote (an arbitrary name like X-Plex-Token), while a
// manually-declared header carrying a value still prints in full.
func TestVerboseRedactsAuthHeaderKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	applier := auth.New(
		manifest.Auth{Strategy: "header-key", Header: "X-Plex-Token", Value: "{secret.token}"},
		template.Env{Secrets: stubResolver{"token": "PLEX-SECRET"}},
	)
	var verbose bytes.Buffer
	_, err := DoHTTP(HTTPRequest{
		Method:  "GET",
		URL:     srv.URL,
		Headers: map[string]string{"X-Custom": "plain-visible"},
		Timeout: 5 * time.Second,
		Auth:    applier,
		Verbose: &verbose,
	})
	if err != nil {
		t.Fatal(err)
	}
	out := verbose.String()
	if strings.Contains(out, "PLEX-SECRET") {
		t.Fatalf("verbose output leaked the token:\n%s", out)
	}
	if !strings.Contains(out, "X-Plex-Token: <redacted>") {
		t.Fatalf("auth credential header not redacted:\n%s", out)
	}
	// A manually-declared header that is not the credential still prints.
	if !strings.Contains(out, "X-Custom: plain-visible") {
		t.Fatalf("non-credential header should print in full:\n%s", out)
	}
}

type stubResolver map[string]string

func (s stubResolver) Secret(name string) (string, error) { return s[name], nil }

// errRefused is the sentinel a test CheckRedirect hook returns.
var errRefused = errors.New("hop refused")

// TestDoHTTPCheckRedirect proves the CheckRedirect hook vets every redirect hop
// BEFORE it is sent: a refused hop never reaches the server and its error is
// returned unwrapped (not folded into a NetworkError), while an approved hop is
// followed and sees the hop's method and path.
func TestDoHTTPCheckRedirect(t *testing.T) {
	var hits []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, r.Method+" "+r.URL.Path)
		switch r.URL.Path {
		case "/start":
			http.Redirect(w, r, "/next", http.StatusFound)
		case "/next":
			http.Redirect(w, r, "/final", http.StatusTemporaryRedirect)
		default:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer srv.Close()

	var seen []string
	hook := func(refuse string) func(string, *url.URL) error {
		return func(method string, u *url.URL) error {
			seen = append(seen, method+" "+u.Path)
			if u.Path == refuse {
				return errRefused
			}
			return nil
		}
	}

	hits, seen = nil, nil
	body, err := DoHTTP(HTTPRequest{Method: "GET", URL: srv.URL + "/start", Timeout: 5 * time.Second, Auth: noAuthApplier(), CheckRedirect: hook("")})
	if err != nil || !strings.Contains(string(body), "ok") {
		t.Fatalf("allowed chain: body %q err %v", body, err)
	}
	if strings.Join(seen, ",") != "GET /next,GET /final" {
		t.Fatalf("hook saw %v, want both hops", seen)
	}

	hits, seen = nil, nil
	_, err = DoHTTP(HTTPRequest{Method: "GET", URL: srv.URL + "/start", Timeout: 5 * time.Second, Auth: noAuthApplier(), CheckRedirect: hook("/final")})
	if !errors.Is(err, errRefused) {
		t.Fatalf("refused hop err = %v (%T), want the hook's error unwrapped", err, err)
	}
	var ne *NetworkError
	if errors.As(err, &ne) {
		t.Fatalf("refused hop folded into NetworkError: %v", err)
	}
	for _, h := range hits {
		if strings.HasSuffix(h, "/final") {
			t.Fatalf("refused hop reached the server: %v", hits)
		}
	}
}

// TestDoHTTPRedirectLimit keeps net/http's default 10-redirect cap now that the
// client sets its own CheckRedirect.
func TestDoHTTPRedirectLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/loop", http.StatusFound)
	}))
	defer srv.Close()
	_, err := DoHTTP(HTTPRequest{Method: "GET", URL: srv.URL + "/loop", Timeout: 5 * time.Second, Auth: noAuthApplier()})
	var ne *NetworkError
	if !errors.As(err, &ne) || !strings.Contains(err.Error(), "stopped after 10 redirects") {
		t.Fatalf("err = %v, want a NetworkError stopping after 10 redirects", err)
	}
}

// TestDoHTTPRedirectCrossHostStripsCredentials proves a redirect to another
// host drops the header-key credential header and any header carrying a
// resolved secret (net/http only drops Authorization/Cookie on its own), while
// a same-host redirect keeps them.
func TestDoHTTPRedirectCrossHostStripsCredentials(t *testing.T) {
	type got struct{ key, extra, plain string }
	var other got
	otherSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		other = got{r.Header.Get("X-Api-Key"), r.Header.Get("X-Extra-Token"), r.Header.Get("X-Plain")}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer otherSrv.Close()

	var same got
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/away":
			http.Redirect(w, r, otherSrv.URL+"/landing", http.StatusFound)
		case "/here":
			http.Redirect(w, r, "/landing", http.StatusFound)
		default:
			same = got{r.Header.Get("X-Api-Key"), r.Header.Get("X-Extra-Token"), r.Header.Get("X-Plain")}
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	res := stubResolver{"api_key": "k3y", "extra": "s3cret"}
	applier := auth.New(
		manifest.Auth{Strategy: "header-key", Header: "X-Api-Key", Value: "{secret.api_key}"},
		template.Env{Secrets: res},
	)
	redact := func(s string) string {
		return strings.NewReplacer("k3y", "<redacted>", "s3cret", "<redacted>").Replace(s)
	}
	req := func(path string) HTTPRequest {
		return HTTPRequest{
			Method: "GET", URL: srv.URL + path, Timeout: 5 * time.Second, Auth: applier, Redact: redact,
			Headers: map[string]string{"X-Extra-Token": "s3cret", "X-Plain": "visible"},
		}
	}

	if _, err := DoHTTP(req("/here")); err != nil {
		t.Fatal(err)
	}
	if same != (got{"k3y", "s3cret", "visible"}) {
		t.Fatalf("same-host redirect headers = %+v, want credentials kept", same)
	}
	if _, err := DoHTTP(req("/away")); err != nil {
		t.Fatal(err)
	}
	if other != (got{"", "", "visible"}) {
		t.Fatalf("cross-host redirect headers = %+v, want credentials stripped and X-Plain kept", other)
	}
}

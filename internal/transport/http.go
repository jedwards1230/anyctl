// Package transport carries a resolved request over the wire. It implements two
// transports — http (curl-equivalent) and jsonrpc-ws. The transport is
// dumb on purpose — template expansion, auth, and pagination happen above it.
package transport

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jedwards1230/anyctl/internal/auth"
)

// HTTPRequest is a fully-resolved HTTP call (no templates remain).
type HTTPRequest struct {
	Ctx         context.Context // nil → context.Background()
	Method      string
	URL         string // includes any query string
	Headers     map[string]string
	Body        []byte // nil for no body
	ContentType string
	Accept      string
	TLSInsecure bool
	Timeout     time.Duration
	Auth        auth.Applier
	NoAuth      bool
	Verbose     io.Writer           // non-nil → write request/response diagnostics (secrets redacted)
	Redact      func(string) string // nil = identity; strips resolved secret values from diagnostics
	// MaxResponseBytes bounds the response body read; <=0 uses the default
	// (defaultMaxResponseBytes). A larger body fails with a *NetworkError so a
	// hostile/broken endpoint cannot exhaust memory.
	MaxResponseBytes int64
	// CheckRedirect, when non-nil, vets every redirect hop before it is sent:
	// it gets the hop's method and URL, and a non-nil error stops the redirect
	// and is returned as-is from the call (the engine uses it to apply manifest
	// deny: rules to each hop). nil = follow redirects (up to maxRedirects).
	CheckRedirect func(method string, u *url.URL) error
}

// maxRedirects matches net/http's default redirect limit.
const maxRedirects = 10

// defaultMaxResponseBytes caps the response body when a request leaves
// MaxResponseBytes unset. 64 MiB is generous for typical API JSON and >= the
// jsonrpc-ws per-frame cap (16 MiB).
const defaultMaxResponseBytes int64 = 64 << 20

// applyRedact runs f over s when f is non-nil, else returns s unchanged. It lets
// the transport scrub resolved secret values out of any diagnostic string (URL,
// error detail) without each call site nil-checking the redactor.
func applyRedact(f func(string) string, s string) string {
	if f == nil {
		return s
	}
	return f(s)
}

// redactedError is an error whose message was scrubbed. Unwrap keeps errors.Is/As
// and exit-code classification working, so the cause still holds the original
// message: print this error, never its cause.
type redactedError struct {
	msg   string
	cause error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.cause }

// redactError scrubs err's message, returning err itself when nothing matched.
// Errors from net/http and the websocket dialer embed the full request URL,
// which may carry a secret in its path or query.
func redactError(f func(string) string, err error) error {
	orig := err.Error()
	if msg := applyRedact(f, orig); msg != orig {
		return &redactedError{msg: msg, cause: err}
	}
	return err
}

// HTTPError is a ≥400 response; Detail is the extracted server message.
type HTTPError struct {
	Status int
	Detail string
	Method string
	URL    string
}

func (e *HTTPError) Error() string {
	if e.Detail != "" {
		return fmt.Sprintf("HTTP %d on %s %s: %s", e.Status, e.Method, e.URL, e.Detail)
	}
	return fmt.Sprintf("HTTP %d on %s %s", e.Status, e.Method, e.URL)
}

// DoHTTPWithHeaders executes the request and returns the response body and
// headers, or an *HTTPError on a ≥400 status, or a transport error.
func DoHTTPWithHeaders(r HTTPRequest) ([]byte, http.Header, error) {
	accept := r.Accept
	if accept == "" {
		accept = "application/json"
	}

	var bodyReader io.Reader
	if r.Body != nil {
		bodyReader = bytes.NewReader(r.Body)
	}
	ctx := r.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	req, err := http.NewRequestWithContext(ctx, strings.ToUpper(r.Method), r.URL, bodyReader)
	if err != nil {
		// err embeds the URL, which may carry a query-param secret; scrub the
		// whole message. Keep it a plain error (exit 1) — a malformed request is
		// neither auth nor a live-network failure.
		return nil, nil, fmt.Errorf("build request: %s", applyRedact(r.Redact, err.Error()))
	}
	req.Header.Set("Accept", accept)
	if r.Body != nil {
		ct := r.ContentType
		if ct == "" {
			ct = "application/json"
		}
		req.Header.Set("Content-Type", ct)
	}
	for k, v := range r.Headers {
		req.Header.Set(k, v)
	}
	if err := r.Auth.Apply(req, r.NoAuth); err != nil {
		return nil, nil, &AuthError{redactError(r.Redact, err)}
	}

	if r.Verbose != nil {
		// Redact exactly the header the auth strategy just wrote the credential
		// into (header-key allows an arbitrary header name like X-Plex-Token).
		secretHeader := ""
		if !r.NoAuth {
			secretHeader = r.Auth.CredentialHeader()
		}
		writeVerboseRequest(r.Verbose, req, r.Body, secretHeader, r.Redact)
	}

	// redirectErr carries a CheckRedirect refusal out of client.Do unwrapped,
	// so its type (e.g. a deny-rule refusal) survives instead of being folded
	// into a *url.Error / NetworkError.
	var redirectErr error
	client := &http.Client{Timeout: r.Timeout, CheckRedirect: func(next *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return fmt.Errorf("stopped after %d redirects", maxRedirects)
		}
		if r.CheckRedirect != nil {
			if err := r.CheckRedirect(next.Method, next.URL); err != nil {
				redirectErr = err
				return err
			}
		}
		if !strings.EqualFold(next.URL.Host, via[0].URL.Host) {
			stripCredentialsCrossHost(next, r)
		}
		return nil
	}}
	if r.TLSInsecure {
		client.Transport = &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}} //nolint:gosec // opt-in per manifest
	}

	resp, err := client.Do(req)
	if err != nil {
		if redirectErr != nil {
			return nil, nil, redirectErr
		}
		return nil, nil, &NetworkError{redactError(r.Redact, err)}
	}
	defer func() { _ = resp.Body.Close() }()
	maxBytes := r.MaxResponseBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxResponseBytes
	}
	// Read at most maxBytes+1 so we can detect an over-limit body without
	// buffering it all.
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, nil, &NetworkError{redactError(r.Redact, err)}
	}
	if int64(len(body)) > maxBytes {
		return nil, nil, &NetworkError{fmt.Errorf("response exceeded %d bytes", maxBytes)}
	}

	if r.Verbose != nil {
		_, _ = fmt.Fprintf(r.Verbose, "< %s\n", resp.Status)
	}

	if resp.StatusCode >= 400 {
		return nil, nil, &HTTPError{
			Status: resp.StatusCode,
			Detail: applyRedact(r.Redact, extractError(body)),
			Method: strings.ToUpper(r.Method),
			URL:    applyRedact(r.Redact, r.URL),
		}
	}
	return body, resp.Header, nil
}

// stripCredentialsCrossHost removes credentials from a redirect hop that leaves
// the original host. net/http already drops Authorization, Cookie and
// WWW-Authenticate there, but copies every other header — including a
// header-key strategy's custom credential header (X-Api-Key, X-Emby-Token) and
// any manifest header carrying a resolved secret — so those would leak to the
// redirect target. Detected secrets are the active auth header plus any header
// whose value the redactor changes (i.e. contains a resolved secret value).
func stripCredentialsCrossHost(next *http.Request, r HTTPRequest) {
	if !r.NoAuth {
		if h := r.Auth.CredentialHeader(); h != "" {
			next.Header.Del(h)
		}
	}
	if r.Redact == nil {
		return
	}
	for k, vals := range next.Header {
		for _, v := range vals {
			if r.Redact(v) != v {
				next.Header.Del(k)
				break
			}
		}
	}
}

// DoHTTP executes the request and returns the response body, or an *HTTPError on
// a ≥400 status (after extracting a server message), or a transport error.
func DoHTTP(r HTTPRequest) ([]byte, error) {
	body, _, err := DoHTTPWithHeaders(r)
	return body, err
}

// AuthError wraps a credential/auth-apply failure (exit code 3).
type AuthError struct{ Err error }

func (e *AuthError) Error() string { return e.Err.Error() }
func (e *AuthError) Unwrap() error { return e.Err }

// NetworkError wraps a transport/connection failure (exit code 5).
type NetworkError struct{ Err error }

func (e *NetworkError) Error() string { return e.Err.Error() }
func (e *NetworkError) Unwrap() error { return e.Err }

// extractError mirrors the wrappers' `.message // .detail // .error // .`.
func extractError(body []byte) string {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal(trimmed, &obj); err == nil {
		for _, key := range []string{"message", "detail", "error"} {
			if v, ok := obj[key]; ok {
				if s, ok := v.(string); ok && s != "" {
					return s
				}
			}
		}
	}
	return string(trimmed)
}

func writeVerboseRequest(w io.Writer, req *http.Request, body []byte, secretHeader string, redact func(string) string) {
	_, _ = fmt.Fprintf(w, "> %s %s\n", req.Method, applyRedact(redact, req.URL.String()))
	for k, vals := range req.Header {
		for _, v := range vals {
			_, _ = fmt.Fprintf(w, "> %s: %s\n", k, applyRedact(redact, RedactHeader(k, v, secretHeader)))
		}
	}
	if len(body) > 0 {
		_, _ = fmt.Fprintf(w, "> (body %d bytes)\n", len(body))
	}
}

// RedactHeader hides credential-bearing header values in verbose/dry-run output.
// It always redacts the standard credential-bearing headers (authorization,
// cookie, proxy-authorization), plus any secretHeaders the caller names — used to
// redact the exact header the active auth strategy wrote (header-key's header may
// be arbitrary, e.g. X-Plex-Token). A manually-declared header that is not the
// active credential prints as-is — the unopinionated executor does not guess at
// which custom headers carry secrets.
func RedactHeader(key, val string, secretHeaders ...string) string {
	switch strings.ToLower(key) {
	case "authorization", "cookie", "proxy-authorization":
		return "<redacted>"
	}
	for _, h := range secretHeaders {
		if h != "" && strings.EqualFold(key, h) {
			return "<redacted>"
		}
	}
	return val
}

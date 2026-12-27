package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jedwards1230/anyctl/internal/agentsafety"
	"github.com/jedwards1230/anyctl/internal/auth"
	"github.com/jedwards1230/anyctl/internal/manifest"
	"github.com/jedwards1230/anyctl/internal/secret"
	"github.com/jedwards1230/anyctl/internal/template"
	"github.com/jedwards1230/anyctl/internal/transport"
)

// Limits on ReadCurrent. A preview is shown while someone waits, and one record
// is small.
const (
	readCurrentTimeout  = 10 * time.Second
	readCurrentMaxBytes = 1 << 20
)

const redacted = "<redacted>"

// Preview is a request described as fields: what --dry-run prints as text, with
// the caller's arguments filled in. It holds no credential.
type Preview struct {
	Method  string            // HTTP verb or jsonrpc method
	URL     string            // full URL (http) or socket URL (jsonrpc-ws)
	Headers map[string]string // http only, credentials redacted
	Body    string            // http body, or the jsonrpc params
	// BodyFile is set when the body is read from a file at send time. Body is
	// empty then: the file is not read for a preview.
	BodyFile string
	JSONRPC  bool
}

// ErrMultiStep is returned for a steps: command, whose later requests depend on
// earlier answers and so can't be described in advance.
var ErrMultiStep = errors.New("multi-step commands can't be previewed")

// PreviewRequest describes the request req would send. It sends nothing and
// resolves no secret: every {secret.X} reads as <redacted>, and {env.X} stays as
// written, since it may name a credential too. Deny rules apply, so a request
// anyctl would refuse is refused here too.
func PreviewRequest(req Request) (*Preview, error) {
	svc, cmd := req.Service, req.Command
	if len(cmd.Steps) > 0 {
		return nil, ErrMultiStep
	}
	if err := manifest.ValidateComplete(svc); err != nil {
		return nil, err
	}
	ep, err := resolveEndpoint(svc, cmd, req.Flags.Endpoint)
	if err != nil {
		return nil, err
	}
	getenv := requestGetenv(req)
	env := template.Env{Vars: envOverrideVars(svc, getenv), Args: req.Args, Secrets: redactedSecrets{}, Getenv: getenv}
	base, err := resolveBaseURL(ep.BaseURL, svc, env, getenv)
	if err != nil {
		return nil, err
	}
	authSpec := svc.Auth
	if ep.Auth != nil {
		authSpec = *ep.Auth
	}

	shown := env
	shown.Getenv = func(name string) string { return "{env." + name + "}" }

	if svc.Transport == "jsonrpc-ws" {
		params, err := shown.Expand(cmd.Params)
		if err != nil {
			return nil, fmt.Errorf("expand params: %w", err)
		}
		if params == "" {
			params = "[]"
		}
		return &Preview{Method: cmd.Method, URL: base, Body: params, JSONRPC: true}, nil
	}

	// The rules see the real path, the caller sees the one without env values.
	realPath, err := env.Expand(cmd.Path)
	if err != nil {
		return nil, fmt.Errorf("expand path: %w", err)
	}
	if err := checkDeny(svc, cmd.Method, applyPathRules(svc, realPath)); err != nil {
		return nil, err
	}
	path, err := shown.Expand(cmd.Path)
	if err != nil {
		return nil, fmt.Errorf("expand path: %w", err)
	}
	url := joinURL(base, applyPathRules(svc, path))
	query, err := buildQuery(cmd, shown, req.Flags)
	if err != nil {
		return nil, err
	}
	if query != "" {
		url += "?" + query
	}
	// The |query and |path filters escape the placeholder along with the value.
	url = strings.ReplaceAll(url, "%3Credacted%3E", redacted)

	headers, err := expandHeaders(cmd.Headers, shown)
	if err != nil {
		return nil, err
	}
	headers = agentsafety.MergeAuthPreview(headers, authSpec, cmd.NoAuth)
	for k, v := range headers {
		headers[k] = transport.RedactHeader(k, v)
	}
	p := &Preview{Method: strings.ToUpper(cmd.Method), URL: url, Headers: headers}
	if file, ok := strings.CutPrefix(cmd.Body, "@"); ok {
		p.BodyFile = file
		return p, nil
	}
	if p.Body, err = shown.Expand(cmd.Body); err != nil {
		return nil, fmt.Errorf("expand body: %w", err)
	}
	return p, nil
}

// ReadCurrent reads what is at req's path now, with a plain GET: the same
// address and credentials, but none of the command's query, headers or body, so
// nothing in the command can turn the read into something else. Deny rules apply
// to the GET as well. The answer is returned undecoded, with any credential
// anyctl itself resolved for this request scrubbed out.
func ReadCurrent(ctx context.Context, req Request) ([]byte, error) {
	svc, cmd := req.Service, req.Command
	if len(cmd.Steps) > 0 {
		return nil, ErrMultiStep
	}
	if svc.Transport == "jsonrpc-ws" {
		return nil, errors.New("jsonrpc methods have no address to read back")
	}
	if err := manifest.ValidateComplete(svc); err != nil {
		return nil, err
	}
	ep, err := resolveEndpoint(svc, cmd, req.Flags.Endpoint)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, readCurrentTimeout)
	defer cancel()

	getenv := requestGetenv(req)
	env := template.Env{
		Vars:    envOverrideVars(svc, getenv),
		Args:    req.Args,
		Secrets: secret.New(ctx, req.Config, svc.Secrets, svc.EnvPrefix, req.Runner),
		Getenv:  getenv,
	}
	base, err := resolveBaseURL(ep.BaseURL, svc, env, getenv)
	if err != nil {
		return nil, err
	}
	path, err := env.Expand(cmd.Path)
	if err != nil {
		return nil, fmt.Errorf("expand path: %w", err)
	}
	// An argument can bring its own query string along.
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	path = applyPathRules(svc, path)
	if err := checkDeny(svc, "GET", path); err != nil {
		return nil, err
	}
	authSpec := svc.Auth
	if ep.Auth != nil {
		authSpec = *ep.Auth
	}
	redact := scrubFromEnv(env)
	body, err := transport.DoHTTP(transport.HTTPRequest{
		Ctx:              ctx,
		Method:           "GET",
		URL:              joinURL(base, path),
		TLSInsecure:      ep.TLSInsecure || svc.TLSInsecure,
		Timeout:          min(svc.TimeoutDuration(), readCurrentTimeout),
		Auth:             auth.New(authSpec, env),
		NoAuth:           cmd.NoAuth,
		Redact:           redact,
		MaxResponseBytes: readCurrentMaxBytes,
		CheckRedirect:    denyRedirectCheck(svc, base),
	})
	if err != nil {
		return nil, err
	}
	return []byte(redact(string(body))), nil
}

// redactedSecrets is a template resolver that never looks a secret up.
type redactedSecrets struct{}

func (redactedSecrets) Secret(string) (string, error) { return redacted, nil }

func requestGetenv(req Request) func(string) string {
	if req.Getenv != nil {
		return req.Getenv
	}
	return os.Getenv
}

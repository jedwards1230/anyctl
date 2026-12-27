// Package engine resolves a Command against a Service into a concrete request,
// dispatches it over the service's transport, and returns the raw body plus the
// resolved output spec for rendering. It owns template expansion, endpoint
// selection, auth wiring, and pagination (none/fixed-query/cursor/page-number/
// page-until-short).
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/jedwards1230/anyctl/internal/agentsafety"
	"github.com/jedwards1230/anyctl/internal/auth"
	"github.com/jedwards1230/anyctl/internal/command"
	"github.com/jedwards1230/anyctl/internal/filter"
	"github.com/jedwards1230/anyctl/internal/manifest"
	"github.com/jedwards1230/anyctl/internal/output"
	"github.com/jedwards1230/anyctl/internal/pathdeny"
	"github.com/jedwards1230/anyctl/internal/secret"
	"github.com/jedwards1230/anyctl/internal/template"
	"github.com/jedwards1230/anyctl/internal/transport"
)

// maxPages guards against infinite loops in cursor/page-number pagination.
const maxPages = 1000

// Flags are the universal CLI flags that influence a request.
type Flags struct {
	Filter   string
	Raw      bool
	Query    string
	Limit    int
	Output   string
	Endpoint string
	DryRun   bool
	Verbose  bool
	Yes      bool // skip confirm gates on pipeline steps
}

// Request bundles everything needed to execute one command.
type Request struct {
	Config  manifest.Config
	Service *manifest.Service
	Command *command.Command
	Args    []string // positional args after the command selector
	Flags   Flags
	Runner  secret.Runner // nil = real `op`
	Getenv  func(string) string
}

// Result is the outcome of an execution.
type Result struct {
	Body          []byte          // response body (nil on dry-run)
	Output        manifest.Output // resolved filter/mode for rendering
	ResponseCodec string          // "xml", "json", or "" (empty = json default)
	DryRunMsg     string          // populated when Flags.DryRun
}

// Execute runs the command. ctx carries cancellation/trace context; stderr
// receives verbose diagnostics.
func Execute(ctx context.Context, req Request, stderr io.Writer) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	getenv := req.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	svc := req.Service
	cmd := req.Command

	// Completeness gate: a portable manifest is structurally valid but cannot
	// execute until a profile (or the manifest) supplies a base_url and binds
	// every declared secret. This is config validation, not a safety/policy gate
	// (the engine couldn't build a request without a base_url anyway). It returns
	// *manifest.ConfigError, which classify() maps to exit 2 for both the CLI and
	// the MCP server. It runs for dry-run too — an incomplete service can't
	// preview a meaningful request.
	if err := manifest.ValidateComplete(svc); err != nil {
		return nil, err
	}

	transportKind := svc.Transport
	if transportKind == "" {
		transportKind = "http"
	}

	// Resolve the target endpoint (default or named).
	ep, err := resolveEndpoint(svc, cmd, req.Flags.Endpoint)
	if err != nil {
		return nil, err
	}

	// Template env: vars (env-overridable) + args + secret resolver.
	vars := envOverrideVars(svc, getenv)
	res := secret.New(ctx, req.Config, svc.Secrets, svc.EnvPrefix, req.Runner)
	tmplEnv := template.Env{Vars: vars, Args: req.Args, Secrets: res, Getenv: getenv}

	// Composed pipeline takes precedence over the transport switch.
	var result *Result
	if len(cmd.Steps) > 0 {
		result, err = executePipeline(ctx, req, svc, cmd, vars, tmplEnv, stderr)
	} else {
		// Dispatch based on transport kind.
		switch transportKind {
		case "", "http":
			result, err = executeHTTP(ctx, req, svc, cmd, ep, tmplEnv, stderr)
		case "jsonrpc-ws":
			result, err = executeJSONRPCWS(ctx, req, svc, cmd, ep, tmplEnv, stderr)
		default:
			return nil, fmt.Errorf("transport %q is not yet implemented", transportKind)
		}
	}
	if err != nil {
		return nil, err
	}

	// --dry-run audit visibility: append which secrets-resolver binary (e.g.
	// "op") would be trusted with credentials, resolved via exec.LookPath only
	// (no invocation, no secret resolution — see ResolvedSecretBinaries). Only
	// meaningful when the dry-run preview was actually produced.
	if req.Flags.DryRun && result != nil && result.DryRunMsg != "" {
		result.DryRunMsg += secretResolverDiagnostic(res)
	}
	return result, nil
}

// secretResolverDiagnostic renders the --dry-run audit lines for every
// secrets-provider binary the service's declared secrets could shell out to.
// Empty when the resolver exposes none (no secrets configured, or no provider
// implements the optional lookup). Deterministic ordering (sorted by scheme)
// so dry-run output is stable across runs.
func secretResolverDiagnostic(res *secret.Resolver) string {
	binaries := res.ResolvedSecretBinaries()
	if len(binaries) == 0 {
		return ""
	}
	schemes := make([]string, 0, len(binaries))
	for scheme := range binaries {
		schemes = append(schemes, scheme)
	}
	sort.Strings(schemes)
	var b strings.Builder
	for _, scheme := range schemes {
		fmt.Fprintf(&b, "# secrets resolver (%s): %s\n", scheme, binaries[scheme])
	}
	return b.String()
}

// executeHTTP handles the http transport path.
func executeHTTP(ctx context.Context, req Request, svc *manifest.Service, cmd *command.Command, ep resolvedEndpoint, tmplEnv template.Env, stderr io.Writer) (*Result, error) {
	authSpec := svc.Auth
	if ep.Auth != nil {
		authSpec = *ep.Auth
	}

	// Resolve the response codec: command-level overrides endpoint-level.
	responseCodec := resolveResponseCodec(cmd, ep)

	// Dry-run resolves no secret, so it never reaches the expansions below.
	if req.Flags.DryRun {
		msg, err := previewHTTP(req.Flags, svc, cmd, ep, authSpec, tmplEnv)
		if err != nil {
			return nil, err
		}
		return &Result{DryRunMsg: msg, Output: cmd.Output, ResponseCodec: responseCodec}, nil
	}

	base, err := resolveBaseURL(ep.BaseURL, svc, tmplEnv)
	if err != nil {
		return nil, err
	}

	expand := fieldExpander(cmd, tmplEnv.Expand)
	path, err := expand(cmd.Path)
	if err != nil {
		return nil, fmt.Errorf("expand path: %w", err)
	}
	shownPath, err := fieldExpander(cmd, tmplEnv.Preview)(cmd.Path)
	if err != nil {
		return nil, fmt.Errorf("expand path: %w", err)
	}

	// Apply trailing-slash rule BEFORE appending query string.
	path = applyPathRules(svc, path)

	// Deny rules run on the final path, before anything is sent.
	if err := checkDeny(svc, cmd.Method, path, shownPath); err != nil {
		return nil, err
	}

	url := joinURL(base, path)

	query, err := buildQuery(cmd, expand, req.Flags)
	if err != nil {
		return nil, err
	}
	if query != "" {
		url += "?" + query
	}

	headers, err := expandHeaders(cmd.Headers, expand)
	if err != nil {
		return nil, err
	}

	body, contentType, err := resolveBody(cmd, tmplEnv)
	if err != nil {
		return nil, err
	}

	applier := auth.New(authSpec, tmplEnv)

	var verbose io.Writer
	if req.Flags.Verbose {
		verbose = stderr
	}

	// Build the per-page HTTP request template (captures all resolved fields).
	httpReq := transport.HTTPRequest{
		Ctx:              ctx,
		Method:           cmd.Method,
		Headers:          headers,
		Body:             body,
		ContentType:      contentType,
		TLSInsecure:      ep.TLSInsecure || svc.TLSInsecure,
		Timeout:          svc.TimeoutDuration(),
		Auth:             applier,
		NoAuth:           cmd.NoAuth,
		Verbose:          verbose,
		Redact:           scrubFromEnv(tmplEnv),
		MaxResponseBytes: req.Config.Defaults.MaxResponseBytes,
		CheckRedirect:    denyRedirectCheck(svc, base),
	}

	pg := cmd.Pagination
	// Pass the bare URL (without query) as baseURL; executePaginated reconstructs
	// the full URL for each page so cursor/page-number styles don't double the query.
	baseURLForPaging := url
	if query != "" {
		// url was built as baseURL+"?"+query; strip the query back off.
		baseURLForPaging = url[:len(url)-len(query)-1]
	}
	respBody, err := executePaginated(ctx, httpReq, baseURLForPaging, query, pg, req.Flags)
	if err != nil {
		return nil, err
	}

	return &Result{Body: respBody, Output: cmd.Output, ResponseCodec: responseCodec}, nil
}

// fieldExpander returns how a command's own fields are expanded: through expand
// for a template command, verbatim for a Literal one. Every read of a command
// field that may hold caller data goes through it (or checks Literal itself, as
// resolveBody does), so caller input is never treated as a template.
func fieldExpander(cmd *command.Command, expand func(string) (string, error)) func(string) (string, error) {
	if cmd.Literal {
		return func(s string) (string, error) { return s, nil }
	}
	return expand
}

// noSecrets is the resolver a dry-run uses: every secret is a placeholder.
type noSecrets struct{}

func (noSecrets) Secret(string) (string, error) { return template.Redacted, nil }

// previewHTTP renders the --dry-run message for an http request without
// resolving any secret. Headers and body show their templates.
func previewHTTP(flags Flags, svc *manifest.Service, cmd *command.Command, ep resolvedEndpoint, authSpec manifest.Auth, env template.Env) (string, error) {
	url, err := previewURL(flags, svc, cmd, ep, env)
	if err != nil {
		return "", err
	}
	headers := agentsafety.MergeAuthPreview(cmd.Headers, authSpec, cmd.NoAuth)
	return agentsafety.DryRun(cmd.Method, url, headers, []byte(cmd.Body), cmd.Literal), nil
}

// previewURL returns the full URL an http request would use, with args and vars
// expanded, {secret.X} as <redacted> and {env.X} as written.
//
// Deny rules still apply. They run on the real path except that a {secret.X} in
// it is a placeholder, so a rule that depends on a secret's own value is only
// decided when the request is made.
func previewURL(flags Flags, svc *manifest.Service, cmd *command.Command, ep resolvedEndpoint, env template.Env) (string, error) {
	show := fieldExpander(cmd, env.Preview)
	shownPath, err := show(cmd.Path)
	if err != nil {
		return "", fmt.Errorf("expand path: %w", err)
	}

	denyEnv := env
	denyEnv.Secrets = noSecrets{}
	path, err := fieldExpander(cmd, denyEnv.Expand)(cmd.Path)
	if err != nil {
		return "", fmt.Errorf("expand path: %w", err)
	}
	if err := checkDeny(svc, cmd.Method, applyPathRules(svc, path), shownPath); err != nil {
		return "", err
	}

	base, err := env.Preview(baseURLTemplate(ep.BaseURL, svc, env.Getenv))
	if err != nil {
		return "", err
	}
	url := joinURL(base, applyPathRules(svc, shownPath))
	query, err := buildQuery(cmd, show, flags)
	if err != nil {
		return "", err
	}
	if query != "" {
		url += "?" + query
	}
	return url, nil
}

// applyPathRules applies the service's path_rules to an expanded request path.
func applyPathRules(svc *manifest.Service, path string) string {
	if svc.PathRules.TrailingSlash == "before-query" && !strings.HasSuffix(path, "/") {
		return path + "/"
	}
	return path
}

// checkDeny applies the service's deny: rules to one request. rawPath is the
// request path relative to the base URL after template expansion; pathdeny
// strips any query, decodes and normalizes it. A rule that fails to compile is
// a config error (exit 2) — never a silent allow. A match is a
// *pathdeny.DeniedError (exit 7).
//
// shownPath is the same path expanded with template.Env.Preview. A refusal
// reports that one, because matching decodes and cleans rawPath, after which a
// secret in it may no longer be recognizable to the value scrubber.
func checkDeny(svc *manifest.Service, method, rawPath, shownPath string) error {
	if len(svc.Deny) == 0 {
		return nil
	}
	rules, err := manifest.CompileDeny(svc)
	if err != nil {
		return &manifest.ConfigError{Err: &denyConfigError{fmt.Errorf("service %q: %w", svc.Name, err)}}
	}
	err = pathdeny.Check(rules, method, rawPath)
	var d *pathdeny.DeniedError
	if errors.As(err, &d) {
		d.Path = pathdeny.Normalize(shownPath)
	}
	return err
}

// denyConfigError marks a malformed deny: block found at execute time, so a
// pipeline can tell it apart from step failures its on_error may handle.
type denyConfigError struct{ err error }

func (e *denyConfigError) Error() string { return e.err.Error() }
func (e *denyConfigError) Unwrap() error { return e.err }

// executeJSONRPCWS handles the jsonrpc-ws transport path.
func executeJSONRPCWS(ctx context.Context, req Request, svc *manifest.Service, cmd *command.Command, ep resolvedEndpoint, tmplEnv template.Env, stderr io.Writer) (*Result, error) {
	authSpec := svc.Auth
	if ep.Auth != nil {
		authSpec = *ep.Auth
	}

	// Dry-run must resolve NO secrets: return before expanding the base URL, the
	// auth params (which carry {secret.X}) and the command params. The preview
	// shows the raw templated command params; auth stays redacted.
	if req.Flags.DryRun {
		wsURL, err := tmplEnv.Preview(baseURLTemplate(ep.BaseURL, svc, tmplEnv.Getenv))
		if err != nil {
			return nil, err
		}
		params := cmd.Params
		if params == "" {
			params = "[]"
		}
		if !cmd.Literal {
			params = agentsafety.RedactSecretTokens(params)
		}
		var b strings.Builder
		fmt.Fprintf(&b, "WS %s\n", wsURL)
		if !cmd.NoAuth {
			fmt.Fprintf(&b, "auth: %s [\"<redacted>\"]\n", authSpec.Method)
		}
		fmt.Fprintf(&b, "call: %s %s\n", cmd.Method, params)
		return &Result{DryRunMsg: b.String(), Output: cmd.Output}, nil
	}

	wsURL, err := resolveBaseURL(ep.BaseURL, svc, tmplEnv)
	if err != nil {
		return nil, err
	}

	// Resolve auth params by expanding each template in the auth spec.
	var resolvedAuthParams []string
	if !cmd.NoAuth {
		for _, p := range authSpec.Params {
			val, err := tmplEnv.Expand(p)
			if err != nil {
				return nil, fmt.Errorf("expand auth param: %w", err)
			}
			resolvedAuthParams = append(resolvedAuthParams, val)
		}
	}

	// Resolve command params (must be a valid JSON array or empty → default []).
	var resolvedParams []byte
	if cmd.Params != "" {
		expanded, err := fieldExpander(cmd, tmplEnv.Expand)(cmd.Params)
		if err != nil {
			return nil, fmt.Errorf("expand params: %w", err)
		}
		resolvedParams = []byte(expanded)
	}

	var verbose io.Writer
	if req.Flags.Verbose {
		verbose = stderr
	}

	wsReq := transport.JSONRPCWSRequest{
		Ctx:         ctx,
		URL:         wsURL,
		TLSInsecure: ep.TLSInsecure || svc.TLSInsecure,
		Timeout:     svc.TimeoutDuration(),
		AuthMethod:  authSpec.Method,
		AuthParams:  resolvedAuthParams,
		NoAuth:      cmd.NoAuth,
		Method:      cmd.Method,
		Params:      resolvedParams,
		Verbose:     verbose,
		Redact:      scrubFromEnv(tmplEnv),
	}

	result, err := transport.DoJSONRPCWS(wsReq)
	if err != nil {
		return nil, err
	}

	return &Result{Body: result, Output: cmd.Output}, nil
}

// scrubFromEnv builds a live secret-value redactor from a template env's
// resolver, or nil if the env carries no *secret.Resolver. It is threaded into
// the transport so resolved secret values are stripped from verbose output and
// error strings (and, transitively, span errors) — covering secrets that land
// in the URL/query, not just redactable headers. The closure reads the
// resolver's cache on each call, so a credential resolved later in the request
// (e.g. an auth value applied inside the transport) is covered too, and across
// pipeline steps the shared resolver's accumulated values are all redacted.
func scrubFromEnv(env template.Env) func(string) string {
	r, ok := env.Secrets.(*secret.Resolver)
	if !ok || r == nil {
		return nil
	}
	return func(s string) string {
		return agentsafety.NewScrubber(r.ResolvedValues()).Scrub(s)
	}
}

// resolveResponseCodec returns the effective response codec: command wins, then
// endpoint, then "" (which callers treat as JSON).
func resolveResponseCodec(cmd *command.Command, ep resolvedEndpoint) string {
	if cmd.Codec.Response != "" {
		return cmd.Codec.Response
	}
	return ep.Codec.Response
}

// executePaginated issues one or more HTTP requests depending on the pagination
// style and returns the accumulated body. For none/fixed-query it is a single
// call; for cursor/page-number/page-until-short it accumulates across pages and
// synthesizes a merged JSON body.
func executePaginated(
	ctx context.Context,
	base transport.HTTPRequest,
	baseURL, baseQuery string,
	pg manifest.Pagination,
	flags Flags,
) ([]byte, error) {
	_ = ctx // ctx is already embedded in base.Ctx

	switch pg.Style {
	case "", "none", "fixed-query":
		// Single call — reconstruct the full URL from bare baseURL + baseQuery.
		base.URL = buildPageURL(baseURL, baseQuery, "", "")
		return transport.DoHTTP(base)

	case "cursor":
		return fetchCursor(base, baseURL, baseQuery, pg, flags)

	case "page-number":
		return fetchPageNumber(base, baseURL, baseQuery, pg, flags)

	case "page-until-short":
		return fetchPageUntilShort(base, baseURL, baseQuery, pg, flags)

	default:
		// Should not reach here after validation, but be safe.
		base.URL = baseURL
		return transport.DoHTTP(base)
	}
}

// fetchCursor implements cursor-based pagination.
// First request uses no cursor param; subsequent requests set Param=<cursor value>.
// Stops when the Next jq path returns null/empty/absent.
// Returns a synthesized body: {"data": [... all items ...]}
func fetchCursor(
	base transport.HTTPRequest,
	baseURL, baseQuery string,
	pg manifest.Pagination,
	flags Flags,
) ([]byte, error) {
	var allItems []any
	cursor := ""
	// Track cursors already requested so a server that repeats a cursor (or never
	// advances it) terminates the loop instead of spinning to maxPages.
	seen := map[string]bool{}

	for page := 0; page < maxPages; page++ {
		url := buildPageURL(baseURL, baseQuery, pg.Param, cursor)
		base.URL = url

		respBody, err := transport.DoHTTP(base)
		if err != nil {
			return nil, err
		}

		items, err := extractData(respBody, pg.Data)
		if err != nil {
			return nil, fmt.Errorf("cursor page %d: extract data: %w", page+1, err)
		}
		allItems = append(allItems, items...)

		if flags.Limit > 0 && len(allItems) >= flags.Limit {
			allItems = allItems[:flags.Limit]
			break
		}

		next, err := extractScalar(respBody, pg.Next)
		if err != nil {
			return nil, fmt.Errorf("cursor page %d: extract next cursor: %w", page+1, err)
		}
		// Stop on end-of-cursors, no advance (next == current), or a repeat
		// (cursor cycle / no progress).
		if next == "" || next == cursor || seen[next] {
			break
		}
		seen[next] = true
		cursor = next
	}

	return synthesizeDataBody(allItems, pg.Data)
}

// fetchPageNumber implements page-number pagination (1-based).
// Increments the page param by 1 each call.
// Stops when a page returns fewer items than the previous page (or empty).
func fetchPageNumber(
	base transport.HTTPRequest,
	baseURL, baseQuery string,
	pg manifest.Pagination,
	flags Flags,
) ([]byte, error) {
	var allItems []any
	pageNum := 1
	var prevLen int

	for page := 0; page < maxPages; page++ {
		url := buildPageURL(baseURL, baseQuery, pg.Param, strconv.Itoa(pageNum))
		base.URL = url

		respBody, err := transport.DoHTTP(base)
		if err != nil {
			return nil, err
		}

		items, err := extractData(respBody, pg.Data)
		if err != nil {
			return nil, fmt.Errorf("page-number page %d: extract data: %w", pageNum, err)
		}

		if len(items) == 0 {
			break
		}
		if page > 0 && len(items) < prevLen {
			allItems = append(allItems, items...)
			break
		}

		allItems = append(allItems, items...)
		prevLen = len(items)

		if flags.Limit > 0 && len(allItems) >= flags.Limit {
			allItems = allItems[:flags.Limit]
			break
		}

		pageNum++
	}

	return synthesizeDataBody(allItems, pg.Data)
}

// fetchPageUntilShort implements page-until-short pagination.
// Like page-number but the stop condition is "page is shorter than the first full page".
func fetchPageUntilShort(
	base transport.HTTPRequest,
	baseURL, baseQuery string,
	pg manifest.Pagination,
	flags Flags,
) ([]byte, error) {
	var allItems []any
	pageNum := 1
	fullPageLen := -1

	for page := 0; page < maxPages; page++ {
		url := buildPageURL(baseURL, baseQuery, pg.Param, strconv.Itoa(pageNum))
		base.URL = url

		respBody, err := transport.DoHTTP(base)
		if err != nil {
			return nil, err
		}

		items, err := extractData(respBody, pg.Data)
		if err != nil {
			return nil, fmt.Errorf("page-until-short page %d: extract data: %w", pageNum, err)
		}

		if len(items) == 0 {
			break
		}

		// Record the first full page's length as the reference.
		if fullPageLen < 0 {
			fullPageLen = len(items)
		}

		allItems = append(allItems, items...)

		if flags.Limit > 0 && len(allItems) >= flags.Limit {
			allItems = allItems[:flags.Limit]
			break
		}

		// A short page means this is the last page.
		if len(items) < fullPageLen {
			break
		}

		pageNum++
	}

	return synthesizeDataBody(allItems, pg.Data)
}

// buildPageURL appends paramName=value to the base query string (if non-empty).
// If paramName or value is empty, returns baseURL+?+baseQuery unchanged.
func buildPageURL(baseURL, baseQuery, paramName, value string) string {
	parts := []string{}
	if baseQuery != "" {
		parts = append(parts, baseQuery)
	}
	if paramName != "" && value != "" {
		parts = append(parts, paramName+"="+value)
	}
	if len(parts) == 0 {
		return baseURL
	}
	return baseURL + "?" + strings.Join(parts, "&")
}

// extractData runs the jq path against the response body and returns the items
// as []any. If dataPath is empty, the entire decoded body is treated as the array.
func extractData(body []byte, dataPath string) ([]any, error) {
	// An empty page body (204 No Content, or an empty 200) carries no items:
	// it ends pagination like an empty array instead of failing to decode.
	if output.IsEmptyBody(body) {
		return nil, nil
	}
	var parsed any
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("unmarshal response: %w", err)
	}

	filterExpr := "."
	if dataPath != "" {
		filterExpr = dataPath
	}

	q, err := filter.Compile(filterExpr)
	if err != nil {
		return nil, fmt.Errorf("parse data filter %q: %w", filterExpr, err)
	}

	v, ferr, ok := q.Run(parsed).Next()
	if !ok {
		return nil, nil
	}
	if ferr != nil {
		return nil, ferr
	}

	switch tv := v.(type) {
	case []any:
		return tv, nil
	case nil:
		// Path matched but value is JSON null.  When a non-trivial dataPath is
		// configured and the value is explicitly null (e.g. {"data":null}), that
		// is almost certainly a server bug — returning empty would silently stop
		// pagination instead of surfacing the problem.
		if filterExpr != "." {
			return nil, fmt.Errorf("data path %q: value is null (expected array)", filterExpr)
		}
		return nil, nil
	default:
		return nil, fmt.Errorf("data path %q: expected array, got %T", filterExpr, v)
	}
}

// extractScalar runs the jq path and returns the first result as a string.
// Returns "" if the result is null/nil/absent.
func extractScalar(body []byte, jqPath string) (string, error) {
	if jqPath == "" || output.IsEmptyBody(body) {
		return "", nil
	}

	var parsed any
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Errorf("unmarshal response: %w", err)
	}

	q, err := filter.Compile(jqPath)
	if err != nil {
		return "", fmt.Errorf("parse next-cursor filter %q: %w", jqPath, err)
	}

	v, ferr, ok := q.Run(parsed).Next()
	if !ok {
		return "", nil
	}
	if ferr != nil {
		return "", ferr
	}

	switch tv := v.(type) {
	case nil:
		return "", nil
	case string:
		return tv, nil
	default:
		return fmt.Sprintf("%v", tv), nil
	}
}

// synthesizeDataBody builds {"data": allItems} using the same key as the dataPath
// so the command's existing output filter (e.g. "(.data // .) | map(...)") still works.
// If dataPath is empty or ".", the key defaults to "data".
func synthesizeDataBody(items []any, dataPath string) ([]byte, error) {
	// Derive the key name from the jq path (e.g. ".data" → "data", ".results" → "results").
	key := "data"
	if dataPath != "" && dataPath != "." {
		// Strip leading "." for simple single-key paths like ".data" or ".results".
		candidate := strings.TrimPrefix(dataPath, ".")
		if candidate != "" && !strings.ContainsAny(candidate, " |.[]{}") {
			key = candidate
		}
	}

	out := map[string]any{key: items}
	return json.Marshal(out)
}

// resolvedEndpoint is the flattened connection target for a command.
type resolvedEndpoint struct {
	BaseURL     string
	Auth        *manifest.Auth
	TLSInsecure bool
	Codec       manifest.Codec
}

func resolveEndpoint(svc *manifest.Service, cmd *command.Command, flagEndpoint string) (resolvedEndpoint, error) {
	name := flagEndpoint
	if name == "" {
		name = cmd.Endpoint
	}
	if name == "" {
		return resolvedEndpoint{BaseURL: svc.BaseURL}, nil
	}
	ep, ok := svc.Endpoints[name]
	if !ok {
		return resolvedEndpoint{}, fmt.Errorf("unknown endpoint %q", name)
	}
	return resolvedEndpoint{
		BaseURL:     ep.BaseURL,
		Auth:        ep.Auth,
		TLSInsecure: ep.TLSInsecure,
		Codec:       ep.Codec,
	}, nil
}

// envOverrideVars copies svc.Vars, letting <PREFIX>_<VAR> env override each.
func envOverrideVars(svc *manifest.Service, getenv func(string) string) map[string]string {
	vars := make(map[string]string, len(svc.Vars))
	for k, v := range svc.Vars {
		vars[k] = v
		if svc.EnvPrefix != "" {
			if ov := getenv(strings.ToUpper(svc.EnvPrefix + "_" + k)); ov != "" {
				vars[k] = ov
			}
		}
	}
	return vars
}

// resolveBaseURL expands the endpoint's base URL template.
func resolveBaseURL(epBase string, svc *manifest.Service, env template.Env) (string, error) {
	return env.Expand(baseURLTemplate(epBase, svc, env.Getenv))
}

// baseURLTemplate honors a <PREFIX>_URL whole-base override, else returns the
// templated base_url.
func baseURLTemplate(epBase string, svc *manifest.Service, getenv func(string) string) string {
	// A named endpoint's base_url is not overridden by <PREFIX>_URL (that targets
	// the default base).
	if epBase == svc.BaseURL && svc.EnvPrefix != "" {
		if ov := getenv(strings.ToUpper(svc.EnvPrefix) + "_URL"); ov != "" {
			return ov
		}
	}
	return epBase
}

func buildQuery(cmd *command.Command, expand func(string) (string, error), flags Flags) (string, error) {
	var parts []string
	if cmd.Query != "" {
		q, err := expand(cmd.Query)
		if err != nil {
			return "", fmt.Errorf("expand query: %w", err)
		}
		parts = append(parts, strings.TrimPrefix(q, "?"))
	}
	// Pagination: fixed-query appends its static string; other styles are handled
	// in the pagination loop (executePaginated), not here.
	if cmd.Pagination.Style == "fixed-query" && cmd.Pagination.Query != "" {
		parts = append(parts, strings.TrimPrefix(cmd.Pagination.Query, "?"))
	}
	if flags.Query != "" {
		parts = append(parts, strings.TrimPrefix(flags.Query, "?"))
	}
	if flags.Limit > 0 {
		parts = append(parts, "limit="+strconv.Itoa(flags.Limit))
	}
	return strings.Join(filterEmpty(parts), "&"), nil
}

func expandHeaders(in map[string]string, expand func(string) (string, error)) (map[string]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		ev, err := expand(v)
		if err != nil {
			return nil, fmt.Errorf("expand header %q: %w", k, err)
		}
		out[k] = ev
	}
	return out, nil
}

func resolveBody(cmd *command.Command, env template.Env) ([]byte, string, error) {
	if cmd.Body == "" {
		return nil, "", nil
	}
	if cmd.Literal {
		return []byte(cmd.Body), contentTypeFor(cmd.Codec), nil
	}
	if strings.HasPrefix(cmd.Body, "@") {
		path := cmd.Body[1:]
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, "", fmt.Errorf("read body file %q: %w", path, err)
		}
		return b, contentTypeFor(cmd.Codec), nil
	}
	expanded, err := env.Expand(cmd.Body)
	if err != nil {
		return nil, "", fmt.Errorf("expand body: %w", err)
	}
	return []byte(expanded), contentTypeFor(cmd.Codec), nil
}

func contentTypeFor(c manifest.Codec) string {
	switch c.Request {
	case "form":
		return "application/x-www-form-urlencoded"
	default:
		return "application/json"
	}
}

func joinURL(base, path string) string {
	if path == "" {
		return base
	}
	return strings.TrimRight(base, "/") + "/" + strings.TrimLeft(path, "/")
}

func filterEmpty(in []string) []string {
	out := in[:0]
	for _, s := range in {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

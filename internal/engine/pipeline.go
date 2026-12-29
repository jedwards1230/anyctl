// pipeline.go implements the composed-command (steps:) executor for Phase 3.
//
// Pipeline context (accVars map[string]any):
//   - Seeded from service vars (string → any) at pipeline start
//   - Each step's extract adds varName → jq result (any)
//   - Each step's capture_header adds varName → header value (string)
//   - Template expansion uses accVars merged into Env.Vars (any→string via fmt.Sprintf)
//   - Final output.filter runs jq against accVars directly
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/jedwards1230/anyctl/internal/agentsafety"
	"github.com/jedwards1230/anyctl/internal/auth"
	"github.com/jedwards1230/anyctl/internal/brand"
	"github.com/jedwards1230/anyctl/internal/command"
	"github.com/jedwards1230/anyctl/internal/filter"
	"github.com/jedwards1230/anyctl/internal/manifest"
	"github.com/jedwards1230/anyctl/internal/output"
	"github.com/jedwards1230/anyctl/internal/pathdeny"
	"github.com/jedwards1230/anyctl/internal/secret"
	"github.com/jedwards1230/anyctl/internal/template"
	"github.com/jedwards1230/anyctl/internal/transport"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// executePipeline runs cmd.Steps sequentially, accumulating extracted vars,
// then applies the command's output.filter against the final accumulated var map.
func executePipeline(
	ctx context.Context,
	req Request,
	svc *manifest.Service,
	cmd *command.Command,
	baseVars map[string]string,
	baseTmplEnv template.Env,
	stderr io.Writer,
) (*Result, error) {
	span := trace.SpanFromContext(ctx)

	getenv := req.Getenv
	if getenv == nil {
		getenv = func(string) string { return "" }
	}

	// Dry-run: preview the step sequence without resolving secrets or sending.
	if req.Flags.DryRun {
		return dryRunPipeline(svc, cmd)
	}

	// Seed accVars from service vars (string → any).
	// Also add an "env" sub-key with the same service vars so jq filters can
	// reference them as env.host, env.port, etc. (see the sunshine status filter).
	accVars := make(map[string]any, len(baseVars)+1)
	for k, v := range baseVars {
		accVars[k] = v
	}
	envMap := make(map[string]any, len(baseVars))
	for k, v := range baseVars {
		envMap[k] = v
	}
	accVars["env"] = envMap

	// One resolver for the whole pipeline: shares the secret cache across steps
	// and carries ctx into the op subprocess once.
	res := secret.New(ctx, req.Config, svc.Secrets, svc.EnvPrefix, req.Runner)

	for i, step := range cmd.Steps {
		stepID := step.ID
		if stepID == "" {
			stepID = fmt.Sprintf("step[%d]", i)
		}

		span.AddEvent("step", trace.WithAttributes(
			attribute.String("step.id", stepID),
			attribute.String("step.method", step.Method),
		))

		// Build merged vars for this step: accVars (as strings) overlay base service vars.
		mergedVars := accVarsToStrings(baseVars, accVars)
		stepEnv := template.Env{
			Vars:    mergedVars,
			Args:    baseTmplEnv.Args,
			Secrets: res,
			Getenv:  getenv,
		}

		// When condition: evaluate jq against accVars; skip step if falsy.
		if step.When != "" {
			result, err := pipelineJQFirst(step.When, accVars)
			if err != nil {
				return nil, fmt.Errorf("step %s: when: %w", stepID, err)
			}
			if !pipelineTruthy(result) {
				continue
			}
		}

		// Confirm gate: if the step requires confirmation and --yes/-y was not given, abort.
		if step.Confirm != "" && !req.Flags.Yes {
			return nil, fmt.Errorf("step %q requires confirmation: %s (re-run with --yes/-y)", stepID, step.Confirm)
		}

		// Resolve endpoint for this step.
		ep, err := resolveStepEndpoint(svc, step)
		if err != nil {
			return nil, fmt.Errorf("step %s: %w", stepID, err)
		}

		// Execute the step's HTTP request.
		stepErr := runStep(ctx, req, svc, step, ep, stepEnv, accVars, stderr)
		if stepErr != nil {
			// A deny-rule refusal (or a malformed deny block) is policy, not a
			// runtime failure: on_error must not turn it into a silent continue.
			if isDenyRefusal(stepErr) {
				return nil, fmt.Errorf("step %s: %w", stepID, stepErr)
			}
			if step.OnError != nil {
				// Execute the on_error step then continue the pipeline.
				onErrEnv := template.Env{
					Vars:    accVarsToStrings(baseVars, accVars),
					Args:    baseTmplEnv.Args,
					Secrets: res,
					Getenv:  getenv,
				}
				onErrEp, epErr := resolveStepEndpoint(svc, *step.OnError)
				if epErr != nil {
					// The on_error handler can't run (its endpoint won't resolve).
					// Log that and surface the ORIGINAL step failure rather than
					// silently continuing — a failed pipeline must not exit 0.
					_, _ = fmt.Fprintf(stderr, "%s: on_error step %q: resolve endpoint: %v\n", brand.Name, stepID, epErr)
					return nil, fmt.Errorf("step %s: %w", stepID, stepErr)
				}
				if err := runStep(ctx, req, svc, *step.OnError, onErrEp, onErrEnv, accVars, stderr); err != nil {
					if isDenyRefusal(err) {
						return nil, fmt.Errorf("step %s: on_error: %w", stepID, err)
					}
					_, _ = fmt.Fprintf(stderr, "%s: on_error step %q failed: %v (continuing)\n", brand.Name, stepID, err)
				}
				continue
			}
			return nil, fmt.Errorf("step %s: %w", stepID, stepErr)
		}
	}

	// Apply the command's output.filter against the accumulated var map.
	filter := pipelineFirstNonEmpty(cmd.Output.Filter, cmd.Output.DefaultFilter, ".")
	finalVal, err := pipelineJQFirst(filter, accVars)
	if err != nil {
		return nil, fmt.Errorf("pipeline output filter: %w", err)
	}
	body, err := json.Marshal(finalVal)
	if err != nil {
		return nil, fmt.Errorf("pipeline: marshal result: %w", err)
	}

	// The pipeline has already applied the output filter; return the body
	// with an empty filter so the render layer uses "." (pass-through) and
	// does not re-run the same filter against the already-assembled JSON.
	renderedOutput := manifest.Output{Mode: cmd.Output.Mode}
	return &Result{Body: body, Output: renderedOutput}, nil
}

// runStep issues the request for one pipeline step and updates accVars with any
// extracted vars and captured headers.
func runStep(
	ctx context.Context,
	req Request,
	svc *manifest.Service,
	step manifest.Step,
	ep resolvedEndpoint,
	stepEnv template.Env,
	accVars map[string]any,
	stderr io.Writer,
) error {
	if svc.Transport == "jsonrpc-ws" {
		return runStepJSONRPCWS(ctx, req, svc, step, ep, stepEnv, accVars, stderr)
	}

	base, err := resolveBaseURL(ep.BaseURL, svc, stepEnv)
	if err != nil {
		return fmt.Errorf("resolve base URL: %w", err)
	}

	path, err := stepEnv.Expand(step.Path)
	if err != nil {
		return fmt.Errorf("expand path: %w", err)
	}
	shownPath, err := stepEnv.Preview(step.Path)
	if err != nil {
		return fmt.Errorf("expand path: %w", err)
	}
	method := step.Method
	if method == "" {
		method = "GET"
	}
	if err := checkDeny(svc, method, path, shownPath); err != nil {
		return err
	}
	url := joinURL(base, path)

	if step.Query != "" {
		q, err := stepEnv.Expand(step.Query)
		if err != nil {
			return fmt.Errorf("expand query: %w", err)
		}
		url += "?" + strings.TrimPrefix(q, "?")
	}

	headers, err := expandHeaders(step.Headers, stepEnv.Expand)
	if err != nil {
		return err
	}

	// Build request body: body_transform (jq against accVars) or literal body.
	var body []byte
	var contentType string
	if step.BodyTransform != "" {
		transformed, err := pipelineJQFirst(step.BodyTransform, accVars)
		if err != nil {
			return fmt.Errorf("body_transform: %w", err)
		}
		body, err = json.Marshal(transformed)
		if err != nil {
			return fmt.Errorf("body_transform marshal: %w", err)
		}
		contentType = "application/json"
	} else if step.Body != "" {
		expanded, err := stepEnv.Expand(step.Body)
		if err != nil {
			return fmt.Errorf("expand body: %w", err)
		}
		body = []byte(expanded)
		contentType = "application/json"
	}

	authSpec := svc.Auth
	if ep.Auth != nil {
		authSpec = *ep.Auth
	}
	applier := auth.New(authSpec, stepEnv)

	var verbose io.Writer
	if req.Flags.Verbose {
		verbose = stderr
	}

	httpReq := transport.HTTPRequest{
		Ctx:              ctx,
		Method:           method,
		URL:              url,
		Headers:          headers,
		Body:             body,
		ContentType:      contentType,
		TLSInsecure:      ep.TLSInsecure || svc.TLSInsecure,
		Timeout:          svc.TimeoutDuration(),
		Auth:             applier,
		Verbose:          verbose,
		Redact:           scrubFromEnv(stepEnv),
		MaxResponseBytes: req.Config.Defaults.MaxResponseBytes,
		CheckRedirect:    denyRedirectCheck(svc, base),
	}

	respBody, respHeaders, err := transport.DoHTTPWithHeaders(httpReq)
	if err != nil {
		return err
	}

	// Decode response for extract: xml or json.
	var decoded any
	codec := step.Decode
	if codec == "" {
		codec = ep.Codec.Response
	}
	switch {
	case output.IsEmptyBody(respBody):
		// An empty success body (e.g. 204 No Content from a write step) has no
		// document: extract expressions see null instead of failing the step.
	case codec == "xml":
		decoded, err = output.DecodeXML(respBody)
		if err != nil {
			return fmt.Errorf("decode xml: %w", err)
		}
	default:
		if err := json.Unmarshal(respBody, &decoded); err != nil {
			return fmt.Errorf("decode json: %w", err)
		}
	}

	if err := extractVars(step, decoded, accVars); err != nil {
		return err
	}

	// CaptureHeader: store response header values in accVars.
	for varName, headerName := range step.CaptureHeader {
		accVars[varName] = respHeaders.Get(headerName)
	}

	return nil
}

// runStepJSONRPCWS is runStep for a jsonrpc-ws service: it calls the step's
// method with its params, exactly as a single command would, and extracts from
// the result. Login is connection-scoped and each step opens its own connection,
// so every step logs in again.
func runStepJSONRPCWS(
	ctx context.Context,
	req Request,
	svc *manifest.Service,
	step manifest.Step,
	ep resolvedEndpoint,
	stepEnv template.Env,
	accVars map[string]any,
	stderr io.Writer,
) error {
	cmd := &command.Command{ID: step.ID, Method: step.Method, Params: step.Params}
	res, err := executeJSONRPCWS(ctx, req, svc, cmd, ep, stepEnv, stderr)
	if err != nil {
		return err
	}
	var decoded any
	if err := json.Unmarshal(res.Body, &decoded); err != nil {
		return fmt.Errorf("decode json: %w", err)
	}
	return extractVars(step, decoded, accVars)
}

// extractVars runs a step's extract: expressions against its decoded response
// and stores the results in accVars.
func extractVars(step manifest.Step, decoded any, accVars map[string]any) error {
	for varName, jqExpr := range step.Extract {
		val, err := pipelineJQFirst(jqExpr, decoded)
		if err != nil {
			return fmt.Errorf("extract %q: %w", varName, err)
		}
		accVars[varName] = val
	}
	return nil
}

// isDenyRefusal reports whether err is a deny-rule refusal or a deny-rule
// config error — both of which must abort a pipeline rather than trigger its
// on_error fallback.
func isDenyRefusal(err error) bool {
	var denied *pathdeny.DeniedError
	if errors.As(err, &denied) {
		return true
	}
	var bad *denyConfigError
	return errors.As(err, &bad)
}

// resolveStepEndpoint resolves a step's named endpoint, defaulting to the
// service's base URL and auth when step.Endpoint is empty.
func resolveStepEndpoint(svc *manifest.Service, step manifest.Step) (resolvedEndpoint, error) {
	if step.Endpoint == "" {
		return resolvedEndpoint{BaseURL: svc.BaseURL}, nil
	}
	ep, ok := svc.Endpoints[step.Endpoint]
	if !ok {
		return resolvedEndpoint{}, fmt.Errorf("unknown endpoint %q", step.Endpoint)
	}
	return resolvedEndpoint{
		BaseURL:     ep.BaseURL,
		Auth:        ep.Auth,
		TLSInsecure: ep.TLSInsecure,
		Codec:       ep.Codec,
	}, nil
}

// dryRunPipeline produces a preview of the step sequence without resolving
// secrets or making any network requests.
func dryRunPipeline(svc *manifest.Service, cmd *command.Command) (*Result, error) {
	var b strings.Builder
	_, _ = fmt.Fprintf(&b, "pipeline: %d step(s)\n", len(cmd.Steps))
	for i, step := range cmd.Steps {
		stepID := step.ID
		if stepID == "" {
			stepID = fmt.Sprintf("step[%d]", i)
		}

		ep, err := resolveStepEndpoint(svc, step)
		if err != nil {
			return nil, fmt.Errorf("step %s: %w", stepID, err)
		}
		baseURL := ep.BaseURL
		if baseURL == "" {
			baseURL = svc.BaseURL
		}

		if svc.Transport == "jsonrpc-ws" {
			params := pipelineFirstNonEmpty(step.Params, "[]")
			_, _ = fmt.Fprintf(&b, "  step %s: WS %s call %s %s\n", stepID,
				agentsafety.RedactSecretTokens(baseURL), step.Method, agentsafety.RedactSecretTokens(params))
		} else {
			method := pipelineFirstNonEmpty(step.Method, "GET")

			// A step path with no template tokens is fully known without running
			// the pipeline, so --dry-run can report its refusal; a templated path
			// is checked when the step executes (its vars come from earlier steps).
			if !strings.ContainsAny(step.Path, "{}") {
				if err := checkDeny(svc, method, step.Path, step.Path); err != nil {
					return nil, fmt.Errorf("step %s: %w", stepID, err)
				}
			}

			_, _ = fmt.Fprintf(&b, "  step %s: %s %s%s\n", stepID, strings.ToUpper(method),
				agentsafety.RedactSecretTokens(baseURL), agentsafety.RedactSecretTokens(step.Path))
		}
		if step.Endpoint != "" {
			_, _ = fmt.Fprintf(&b, "    endpoint: %s\n", step.Endpoint)
		}
		if step.Decode != "" {
			_, _ = fmt.Fprintf(&b, "    decode: %s\n", step.Decode)
		}
		for varName, jqExpr := range step.Extract {
			_, _ = fmt.Fprintf(&b, "    extract %s: %s\n", varName, jqExpr)
		}
		if step.When != "" {
			_, _ = fmt.Fprintf(&b, "    when: %s\n", step.When)
		}
		if step.Confirm != "" {
			_, _ = fmt.Fprintf(&b, "    confirm: %s (requires --yes/-y)\n", step.Confirm)
		}
	}
	filter := pipelineFirstNonEmpty(cmd.Output.Filter, cmd.Output.DefaultFilter)
	if filter != "" {
		_, _ = fmt.Fprintf(&b, "  output filter: %s\n", filter)
	}
	return &Result{DryRunMsg: b.String(), Output: cmd.Output}, nil
}

// accVarsToStrings builds a merged string map: base service vars are the
// foundation; accVars (any→string via fmt.Sprintf) overlay them so later
// steps can reference vars extracted by earlier steps via {varname} templates.
func accVarsToStrings(base map[string]string, accVars map[string]any) map[string]string {
	out := make(map[string]string, len(base)+len(accVars))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range accVars {
		out[k] = accVarToString(v)
	}
	return out
}

// accVarToString renders a pipeline var for {var} template substitution. Scalars
// stringify naturally; a map/slice is JSON-encoded so {var} of an object yields
// valid JSON instead of Go's map[...] syntax.
func accVarToString(v any) string {
	switch s := v.(type) {
	case string:
		return s
	case nil:
		return ""
	case bool, int, int64, float64, json.Number:
		return fmt.Sprintf("%v", s)
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return fmt.Sprintf("%v", v)
		}
		return string(b)
	}
}

// pipelineJQFirst parses and runs a jq expression, returning the first result.
func pipelineJQFirst(expr string, input any) (any, error) {
	f, err := filter.Compile(expr)
	if err != nil {
		return nil, fmt.Errorf("parse jq %q: %w", expr, err)
	}
	return f.First(input)
}

// pipelineTruthy mirrors jq's truthiness: false and null are falsy; everything else truthy.
func pipelineTruthy(v any) bool {
	if v == nil {
		return false
	}
	if b, ok := v.(bool); ok {
		return b
	}
	return true
}

// pipelineFirstNonEmpty returns the first non-empty string in the list.
func pipelineFirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

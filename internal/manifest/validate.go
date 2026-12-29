package manifest

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/jedwards1230/anyctl/internal/filter"
	"github.com/jedwards1230/anyctl/internal/pathdeny"
	"github.com/jedwards1230/anyctl/internal/template"
)

var validTransports = map[string]bool{
	"http":       true,
	"jsonrpc-ws": true,
}

var validStrategies = map[string]bool{
	"":                          true, // inherits/none
	"none":                      true,
	"header-key":                true,
	"bearer":                    true,
	"basic":                     true,
	"oauth2-client-credentials": true,
	"ws-login":                  true,
	"login-flow":                true,
	"external-tool":             true,
}

var validOutputModes = map[string]bool{
	"":       true,
	"json":   true,
	"raw":    true,
	"scalar": true,
	"table":  true, // accepted in schema; render deferred
}

// validPaginationStyles is the exhaustive set of styles the engine can execute.
// Any other value is a typo that would silently return only page 1.
var validPaginationStyles = map[string]bool{
	"":                 true, // same as none
	"none":             true,
	"cursor":           true,
	"page-number":      true,
	"page-until-short": true,
	"fixed-query":      true,
}

// validUIViews is the exhaustive set of renderers the View understands.
// Empty means "auto-detect by result shape".
var validUIViews = map[string]bool{
	"":         true,
	"table":    true,
	"record":   true,
	"tree":     true,
	"grid":     true,
	"capacity": true,
	"presence": true,
}

// imageHost matches a lower-case DNS name and nothing else: no scheme, port,
// path or wildcard, and no IP address (the last label starts with a letter).
var imageHost = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]([a-z0-9-]*[a-z0-9])?$`)

// validUISortDirs is the exhaustive set of ui.sort.dir values.
var validUISortDirs = map[string]bool{
	"":     true,
	"asc":  true,
	"desc": true,
}

// Validate checks a service manifest for internal consistency. It does not touch
// the network or resolve secrets — purely structural (used by `anyctl lint`). Any
// failure is wrapped in *ConfigError so callers classify it to the usage exit
// code (2), regardless of entry point.
//
// Note: when spec: is set, this function validates the field value's syntax but
// does NOT load the document (that happens at load time via InferredCommands). A
// manifest with an unreachable spec: passes lint but fails at load/use time.
func Validate(s *Service) error {
	if err := validate(s); err != nil {
		return &ConfigError{Err: err}
	}
	return nil
}

// validate is the unwrapped structural check. Validate wraps its result in
// *ConfigError; keeping the body separate avoids double-wrapping at the many
// internal fmt.Errorf call sites.
func validate(s *Service) error {
	if err := validateNoInManifestBinding(s); err != nil {
		return err
	}
	if err := validateSpec(s); err != nil {
		return err
	}
	if !validTransports[transportOf(s.Transport)] {
		return fmt.Errorf("unknown transport %q (want http|jsonrpc-ws)", s.Transport)
	}
	if !validStrategies[s.Auth.Strategy] {
		return fmt.Errorf("unknown auth strategy %q", s.Auth.Strategy)
	}
	if err := validateAuth(s.Auth, s.Secrets); err != nil {
		return err
	}
	if !validOutputModes[s.Output.Mode] {
		return fmt.Errorf("unknown output mode %q (want json|raw|scalar)", s.Output.Mode)
	}
	if !validPaginationStyles[s.Pagination.Style] {
		return fmt.Errorf("unknown pagination style %q (want none|cursor|page-number|page-until-short|fixed-query)", s.Pagination.Style)
	}
	for name, sec := range s.Secrets {
		// ref/env are completeness concerns (a portable manifest declares the slot
		// and a profile binds it) — checked by ValidateComplete, not here. The
		// idiom is structural, so it stays.
		if sec.Idiom != "" && sec.Idiom != "read" && sec.Idiom != "item-get" && sec.Idiom != "item-json" {
			return fmt.Errorf("secret %q: unknown idiom %q (want read|item-get|item-json)", name, sec.Idiom)
		}
	}
	if _, err := CompileDeny(s); err != nil {
		return err
	}
	if err := validatePreview(s.Preview); err != nil {
		return err
	}
	for _, host := range s.ImageHosts {
		if !imageHost.MatchString(host) {
			return fmt.Errorf("image_hosts: %q must be one exact host name in lower case, like images.example.com (no https://, port, path or *)", host)
		}
	}
	for id, c := range s.Commands {
		if err := validateCommand(id, c, s); err != nil {
			return err
		}
	}
	return nil
}

// CompileDeny validates and compiles a service's deny: rules. It is the single
// check shared by Validate (lint, catalog validate/add) and the engine, so a
// malformed rule can never be skipped at execute time — it fails closed.
// deny: is http-only: a jsonrpc-ws service has no request paths to match.
func CompileDeny(s *Service) ([]pathdeny.Rule, error) {
	if len(s.Deny) == 0 {
		return nil, nil
	}
	if transportOf(s.Transport) != "http" {
		return nil, fmt.Errorf("deny: is only supported on the http transport (service uses %q)", s.Transport)
	}
	rules := make([]pathdeny.Rule, 0, len(s.Deny))
	for i, r := range s.Deny {
		if len(r.Paths) == 0 {
			return nil, fmt.Errorf("deny[%d]: paths must list at least one path pattern", i)
		}
		methods, err := pathdeny.CompileMethods(r.Methods)
		if err != nil {
			return nil, fmt.Errorf("deny[%d]: %w", i, err)
		}
		pats := make([]pathdeny.Pattern, 0, len(r.Paths))
		for _, raw := range r.Paths {
			p, err := pathdeny.Compile(raw)
			if err != nil {
				return nil, fmt.Errorf("deny[%d]: %w", i, err)
			}
			pats = append(pats, p)
		}
		rules = append(rules, pathdeny.Rule{Methods: methods, Patterns: pats, Reason: r.Reason, CaseSensitive: r.CaseSensitive})
	}
	return rules, nil
}

// ValidateComplete checks that a service is fully specified to execute — run it
// AFTER the profile merge. A portable manifest is structurally valid (passes
// Validate) but incomplete until a profile (or the manifest itself) supplies a
// base_url/endpoint and binds every declared secret. This is the completeness
// counterpart to the structural Validate: Validate answers "is this a
// well-formed manifest?", ValidateComplete answers "can THIS user's resolved
// config actually run it?". Any failure is wrapped in *ConfigError so callers
// classify it to the usage exit code (2), regardless of entry point.
//
// Completeness is WHOLE-SERVICE by design: every declared secret must be bound,
// even ones a given command doesn't reference — a service is "ready" only when
// all of its slots are resolvable, not per-command.
func ValidateComplete(s *Service) error {
	if s.BaseURL == "" && len(s.Endpoints) == 0 {
		return &ConfigError{Err: fmt.Errorf("service %q has no base_url and no endpoints: set one in profile.yaml or the manifest", s.Name)}
	}
	for name, ep := range s.Endpoints {
		if ep.BaseURL == "" {
			return &ConfigError{Err: fmt.Errorf("endpoint %q has no base_url: set it in profile.yaml or the manifest", name)}
		}
	}
	for name, sec := range s.Secrets {
		if sec.Ref == "" && sec.Env == "" {
			return &ConfigError{Err: fmt.Errorf("secret %q is unbound: set ref or env (bind it in profile.yaml)", name)}
		}
	}
	return nil
}

// validateNoInManifestBinding enforces the single rule that makes profile.yaml
// the sole binding mechanism: a manifest carries the portable SHAPE of a service
// only — never THIS user's endpoints or credentials. Those bind exclusively via
// profile.yaml (or an env override). Concretely, a raw manifest may NOT carry:
//
//   - a service base_url,
//   - an endpoint base_url, or
//   - a secret ref:.
//
// Each is environment/identity config (a LAN host, a vault path) that the
// validator cannot tell apart from a public SaaS root, so there is NO exception
// — not even for a fixed public API. Permitting any in-manifest base_url would
// re-open the all-in-one door for everyone and defeat the decoupling; a base_url
// is environment config anyway (point it at a staging/proxy/mock). A secret env:
// stays allowed (a CI/devcontainer override convention, not vault-specific), as
// do endpoint auth:/codec:. This runs on the RAW, pre-merge manifest; once the
// profile merge supplies base_url/refs, ValidateComplete takes over.
func validateNoInManifestBinding(s *Service) error {
	name := s.Name
	if name == "" {
		name = "<name>"
	}
	if s.BaseURL != "" {
		return fmt.Errorf("base_url is not allowed in a manifest; bind it in profile.yaml (services.%s.base_url)", name)
	}
	for epName, ep := range s.Endpoints {
		if ep.BaseURL != "" {
			return fmt.Errorf("endpoint %q: base_url is not allowed in a manifest; bind it in profile.yaml (services.%s.endpoints.%s.base_url)", epName, name, epName)
		}
	}
	for secName, sec := range s.Secrets {
		if sec.Ref != "" {
			return fmt.Errorf("secret %q: ref is not allowed in a manifest; bind it in profile.yaml (services.%s.secrets.%s.ref)", secName, name, secName)
		}
	}
	return nil
}

func validateCommand(id string, c Command, s *Service) error {
	// ui: is a sibling of output: at the command level and applies regardless
	// of whether the command is a single request or a steps pipeline.
	if err := validateUI(id, c.UI); err != nil {
		return err
	}
	if err := validatePreview(c.Preview); err != nil {
		return fmt.Errorf("command %q: %w", id, err)
	}
	if err := checkTemplateFilters(c.Headers, c.Path, c.Query, c.Body, c.Params); err != nil {
		return fmt.Errorf("command %q: %w", id, err)
	}
	if len(c.Steps) > 0 {
		return validateSteps(id, c, s)
	}
	if c.Method == "" {
		return fmt.Errorf("command %q must set method", id)
	}
	if transportOf(s.Transport) == "http" && c.Path == "" && c.Endpoint == "" {
		return fmt.Errorf("command %q must set path", id)
	}
	if c.Endpoint != "" {
		if _, ok := s.Endpoints[c.Endpoint]; !ok {
			return fmt.Errorf("command %q references unknown endpoint %q", id, c.Endpoint)
		}
	}
	if !validPaginationStyles[c.Pagination.Style] {
		return fmt.Errorf("command %q: unknown pagination style %q (want none|cursor|page-number|page-until-short|fixed-query)", id, c.Pagination.Style)
	}
	// A jsonrpc-ws command's params must be a JSON array (template-tolerant).
	if transportOf(s.Transport) == "jsonrpc-ws" && c.Params != "" {
		if err := validateJSONRPCParams(id, c.Params); err != nil {
			return err
		}
	}
	return nil
}

// validateUI validates the optional ui: hint block (Phase 2). Presentation
// data only — no base_url, no secret ref, no HTML/URLs — so it raises no
// portability concern and is allowed in a portable manifest like output:/
// pagination:. drilldown is intentionally NOT validated against the
// service's command set: it SHOULD name a sibling command, but commands can be
// declared in any order or inferred later from spec:, so a hard fail here
// would be a false positive — any non-empty string is accepted. The MCP server
// drops an unusable one at startup with a note on stderr
// (mcpserver.warnUnusableDrilldowns).
func validateUI(id string, ui UI) error {
	if !validUIViews[ui.View] {
		return fmt.Errorf("command %q: ui.view must be one of table|record|tree|grid|capacity|presence, got %q", id, ui.View)
	}
	if ui.Sort != nil && !validUISortDirs[ui.Sort.Dir] {
		return fmt.Errorf("command %q: ui.sort.dir must be asc|desc, got %q", id, ui.Sort.Dir)
	}
	if ui.DrilldownBy != "" && ui.Drilldown == "" {
		return fmt.Errorf("command %q: ui.drilldown_by needs ui.drilldown, the command to call with that field", id)
	}
	return validateUILayout(id, ui)
}

// validateUILayout checks the hints that belong to one layout: a layout needs
// its fields to draw anything, and a hint for another layout would do nothing.
func validateUILayout(id string, ui UI) error {
	for _, h := range []struct {
		name, view string
		set        bool
	}{
		{"image", "grid", ui.Image != ""},
		{"dim_unless", "grid", ui.DimUnless != ""},
		{"total", "capacity", ui.Total != ""},
		{"free", "capacity", ui.Free != ""},
		{"used", "capacity", ui.Used != ""},
		{"warn_above", "capacity", ui.WarnAbove != nil},
		{"online", "presence", ui.Online != ""},
		{"since", "presence", ui.Since != ""},
	} {
		if h.set && ui.View != h.view {
			return fmt.Errorf("command %q: ui.%s only works with ui.view: %s", id, h.name, h.view)
		}
	}
	switch {
	case ui.View == "grid" && ui.Image == "":
		return fmt.Errorf("command %q: ui.view grid needs ui.image, the field with the picture's address", id)
	case ui.View == "capacity" && (ui.Total == "" || (ui.Free == "") == (ui.Used == "")):
		return fmt.Errorf("command %q: ui.view capacity needs ui.total and either ui.free or ui.used", id)
	case ui.View == "presence" && ui.Online == "":
		return fmt.Errorf("command %q: ui.view presence needs ui.online, the field that says a row is online", id)
	case ui.WarnAbove != nil && !(*ui.WarnAbove >= 0 && *ui.WarnAbove < 100): // also catches .nan
		return fmt.Errorf("command %q: ui.warn_above must be a percentage between 0 and 100, got %v", id, *ui.WarnAbove)
	}
	return nil
}

// dottedPath is a path of field names, without the leading dot of a jq filter.
var dottedPath = regexp.MustCompile(`^[^.\s]+(\.[^.\s]+)*$`)

func validatePreview(p Preview) error {
	if p.Unwrap != "" && !dottedPath.MatchString(p.Unwrap) {
		return fmt.Errorf("preview.unwrap must be a dotted path of field names like data.item, got %q", p.Unwrap)
	}
	return nil
}

// templateToken matches a well-formed template token (the grammar of
// internal/template's tokenRe) so JSON-array shape checks can tolerate [{arg.0}].
// A JSON object is not a token, so nested objects are checked as the JSON they are.
var templateToken = regexp.MustCompile(`\{[A-Za-z_][A-Za-z0-9_.-]*(\|[A-Za-z_][A-Za-z0-9_]*)*\}`)

// validateJSONRPCParams checks that a jsonrpc-ws command's params is a JSON
// array. Template tokens are replaced with a placeholder first, so [{arg.0}]
// (valid per the template grammar but not valid JSON) passes, while a non-array
// like "{not an array}" fails.
func validateJSONRPCParams(id, params string) error {
	normalized := templateToken.ReplaceAllString(params, "0")
	var arr []any
	if err := json.Unmarshal([]byte(normalized), &arr); err != nil {
		return &ConfigError{Err: fmt.Errorf("command %q: params must be a JSON array: %w", id, err)}
	}
	return nil
}

// validateSteps validates each step of a composed (pipeline) command.
func validateSteps(id string, c Command, s *Service) error {
	for i, step := range c.Steps {
		stepID := step.ID
		if stepID == "" {
			stepID = fmt.Sprintf("step[%d]", i)
		}
		if err := validateStep(id, stepID, step, s); err != nil {
			return err
		}
	}
	return nil
}

// validateStep validates one pipeline step (and recursively its on_error step):
// a named endpoint must exist, the step must say what to call (a path or endpoint,
// or a method on a jsonrpc-ws service), and every jq expression (extract/when/body_transform) must parse.
func validateStep(cmdID, stepID string, step Step, s *Service) error {
	if step.Endpoint != "" {
		if _, ok := s.Endpoints[step.Endpoint]; !ok {
			return &ConfigError{Err: fmt.Errorf("command %q %s: references unknown endpoint %q", cmdID, stepID, step.Endpoint)}
		}
	}
	if transportOf(s.Transport) == "jsonrpc-ws" {
		if err := validateJSONRPCStep(cmdID, stepID, step); err != nil {
			return err
		}
	} else {
		if step.Path == "" && step.Endpoint == "" {
			return &ConfigError{Err: fmt.Errorf("command %q %s: must set path or endpoint", cmdID, stepID)}
		}
		if step.Params != "" {
			return &ConfigError{Err: fmt.Errorf("command %q %s: params is for jsonrpc-ws services; use query or body", cmdID, stepID)}
		}
	}
	if err := checkTemplateFilters(step.Headers, step.Path, step.Query, step.Body, step.Params); err != nil {
		return &ConfigError{Err: fmt.Errorf("command %q %s: %w", cmdID, stepID, err)}
	}
	for varName, expr := range step.Extract {
		if _, err := filter.Compile(expr); err != nil {
			return &ConfigError{Err: fmt.Errorf("command %q %s: extract %q: invalid jq %q: %w", cmdID, stepID, varName, expr, err)}
		}
	}
	if step.When != "" {
		if _, err := filter.Compile(step.When); err != nil {
			return &ConfigError{Err: fmt.Errorf("command %q %s: when: invalid jq %q: %w", cmdID, stepID, step.When, err)}
		}
	}
	if step.BodyTransform != "" {
		if _, err := filter.Compile(step.BodyTransform); err != nil {
			return &ConfigError{Err: fmt.Errorf("command %q %s: body_transform: invalid jq %q: %w", cmdID, stepID, step.BodyTransform, err)}
		}
	}
	if step.OnError != nil {
		if err := validateStep(cmdID, stepID+".on_error", *step.OnError, s); err != nil {
			return err
		}
	}
	return nil
}

// validateJSONRPCStep checks a step of a jsonrpc-ws service: it calls a method
// with params, so the fields that describe an HTTP request or its response would
// be silently ignored and are refused instead.
func validateJSONRPCStep(cmdID, stepID string, step Step) error {
	if step.Method == "" {
		return &ConfigError{Err: fmt.Errorf("command %q %s: must set method (the jsonrpc method to call)", cmdID, stepID)}
	}
	for _, f := range []struct {
		name string
		set  bool
	}{
		{"path", step.Path != ""},
		{"query", step.Query != ""},
		{"headers", len(step.Headers) > 0},
		{"body", step.Body != ""},
		{"body_transform", step.BodyTransform != ""},
		{"decode", step.Decode != ""},
		{"capture_header", len(step.CaptureHeader) > 0},
	} {
		if f.set {
			return &ConfigError{Err: fmt.Errorf("command %q %s: %s is for http services; a jsonrpc-ws step takes method and params", cmdID, stepID, f.name)}
		}
	}
	if step.Params != "" {
		return validateJSONRPCParams(cmdID+" "+stepID, step.Params)
	}
	return nil
}

func validateAuth(a Auth, secrets map[string]Secret) error {
	switch a.Strategy {
	case "header-key":
		if a.Header == "" {
			return fmt.Errorf("auth header-key requires a header name")
		}
		if a.Value == "" {
			return fmt.Errorf("auth header-key requires a value template")
		}
	case "bearer":
		if a.Value == "" {
			return fmt.Errorf("auth bearer requires a value template")
		}
	case "basic":
		if a.Username == "" || a.Password == "" {
			return fmt.Errorf("auth basic requires username and password templates")
		}
	case "oauth2-client-credentials":
		// Validate whichever field is set per pair: prefer the intent-revealing
		// token_url/client_id/client_secret, fall back to the overloaded
		// value/username/password (back-compat). Don't require both forms.
		if a.OAuth2TokenURL() == "" {
			return fmt.Errorf("auth oauth2-client-credentials requires token_url (the token endpoint)")
		}
		if a.OAuth2ClientID() == "" || a.OAuth2ClientSecret() == "" {
			return fmt.Errorf("auth oauth2-client-credentials requires client_id and client_secret templates")
		}
	}
	// Verify {secret.X} references resolve to a declared secret. Covers every
	// credential-bearing field across strategies: the overloaded value/username/
	// password, the oauth2 token_url/client_id/client_secret aliases, and the
	// ws-login params templates (e.g. truenas: params: ["{secret.api_key}"]).
	tmpls := []string{a.Value, a.Username, a.Password, a.TokenURL, a.ClientID, a.ClientSecret}
	tmpls = append(tmpls, a.Params...)
	for _, tmpl := range tmpls {
		if err := template.CheckFilters(tmpl); err != nil {
			return fmt.Errorf("auth: %w", err)
		}
		for _, ref := range secretRefs(tmpl) {
			if _, ok := secrets[ref]; !ok {
				return fmt.Errorf("auth references undeclared secret %q", ref)
			}
		}
	}
	return nil
}

// validateSpec checks that spec: (if set) is a non-empty string and that any
// SpecFilter patterns are non-empty strings. It does NOT load the document.
func validateSpec(s *Service) error {
	if s.Spec == "" {
		if len(s.SpecFilter.Include) > 0 || len(s.SpecFilter.Exclude) > 0 {
			return fmt.Errorf("spec_filter requires spec to be set")
		}
		return nil
	}
	// Must be either an http(s):// URL or a relative/absolute file path (non-empty).
	if strings.TrimSpace(s.Spec) == "" {
		return fmt.Errorf("spec must be a non-empty file path or http(s):// URL")
	}
	for i, p := range s.SpecFilter.Include {
		if strings.TrimSpace(p) == "" {
			return fmt.Errorf("spec_filter.include[%d] must be a non-empty string", i)
		}
	}
	for i, p := range s.SpecFilter.Exclude {
		if strings.TrimSpace(p) == "" {
			return fmt.Errorf("spec_filter.exclude[%d] must be a non-empty string", i)
		}
	}
	return nil
}

// uriSchemeRe is RFC 3986's scheme grammar: ALPHA *( ALPHA / DIGIT / "+" / "-" / "." ).
// A ref is dispatched on the text before "://", so a provider scheme outside it
// could never match a ref.
var uriSchemeRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*$`)

// ConfigError marks a global-config validation problem (exit 2). It mirrors
// secret.ConfigError on the resolve path so that load-time config-validation
// failures classify to the same usage exit code, regardless of entry point.
type ConfigError struct{ Err error }

func (e *ConfigError) Error() string { return e.Err.Error() }
func (e *ConfigError) Unwrap() error { return e.Err }

// DecodeError marks a spec/response decode failure (exit 6). It mirrors the
// transport-layer decode classification so that load-time decode failures (a
// non-200 spec fetch, an unparseable OpenAPI document) classify to the same exit
// code as a runtime decode error.
type DecodeError struct{ Err error }

func (e *DecodeError) Error() string { return e.Err.Error() }
func (e *DecodeError) Unwrap() error { return e.Err }

// ValidateConfig checks the global config's secrets providers for consistency:
// each provider's kind must be one manifest.ProviderKinds lists (the same list
// secret.NewRegistry dispatches on), its scheme must be a URI scheme no other
// provider claims, an exec provider must name a command, and a
// service_account_token (onepassword only) must name exactly one of
// file|value|env. Structural only — it runs no tools and reads no token files.
// Safe to call on a normalized or raw Config.
func ValidateConfig(c *Config) error {
	owners := map[string]string{} // scheme → first provider name serving it
	// Sorted for a deterministic first error and duplicate-scheme owner.
	for _, name := range slices.Sorted(maps.Keys(c.Secrets.Providers)) {
		p := c.Secrets.Providers[name]
		scheme := ProviderScheme(name, p)
		if err := validateProvider(p, scheme); err != nil {
			return &ConfigError{Err: fmt.Errorf("secrets provider %q: %w", name, err)}
		}
		if prev, ok := owners[scheme]; ok {
			return &ConfigError{Err: fmt.Errorf("secrets providers %q and %q both serve scheme %q", prev, name, scheme)}
		}
		owners[scheme] = name
	}
	return nil
}

// validateProvider checks one provider against the kind it resolves to.
func validateProvider(p ProviderConfig, scheme string) error {
	kind := ProviderKind(p.Type, scheme)
	if !slices.Contains(ProviderKinds, kind) {
		return fmt.Errorf("unknown type %q (want %s)", p.Type, strings.Join(ProviderKinds, "|"))
	}
	if !uriSchemeRe.MatchString(scheme) {
		return fmt.Errorf("invalid scheme %q (want a URI scheme: a letter, then letters, digits, +, - or .)", scheme)
	}
	switch kind {
	case ProviderKindOnePassword:
		// The op provider always registers under op://; any other scheme would
		// silently route nothing to it.
		if scheme != "op" {
			return fmt.Errorf("type %s serves only scheme op, not %q", kind, scheme)
		}
	case ProviderKindFile:
		// A file provider on op:// would read every op ref as a local path.
		if scheme == "op" {
			return fmt.Errorf("type %s cannot serve scheme op (that is the onepassword provider's)", kind)
		}
	case ProviderKindExec:
		if len(p.Command) == 0 || p.Command[0] == "" {
			return fmt.Errorf("type exec needs a command, e.g. [\"pass\", \"show\", \"{ref}\"]")
		}
	}
	if tok := p.Auth.ServiceAccountToken; tok != nil {
		if kind != ProviderKindOnePassword {
			return fmt.Errorf("auth.service_account_token applies only to type %s, not %s", ProviderKindOnePassword, kind)
		}
		if err := validateSecretSource(*tok); err != nil {
			return fmt.Errorf("service_account_token: %w", err)
		}
	}
	return nil
}

func validateSecretSource(s SecretSource) error {
	n := 0
	if s.File != "" {
		n++
	}
	if s.Value != "" {
		n++
	}
	if s.Env != "" {
		n++
	}
	if n != 1 {
		return fmt.Errorf("set exactly one of file|value|env (found %d)", n)
	}
	return nil
}

func transportOf(t string) string {
	if t == "" {
		return "http"
	}
	return t
}

// checkTemplateFilters rejects an unknown encoding filter ({arg0|qurey}) in any
// request template field, so lint catches it instead of the first call.
func checkTemplateFilters(headers map[string]string, fields ...string) error {
	for _, f := range fields {
		if err := template.CheckFilters(f); err != nil {
			return err
		}
	}
	for k, v := range headers {
		if err := template.CheckFilters(v); err != nil {
			return fmt.Errorf("header %q: %w", k, err)
		}
	}
	return nil
}

// secretRefs extracts the X from each {secret.X} token in a template. An
// encoding filter suffix ({secret.X|query}) is not part of the secret name.
func secretRefs(tmpl string) []string {
	var out []string
	rest := tmpl
	for {
		i := strings.Index(rest, "{secret.")
		if i < 0 {
			break
		}
		rest = rest[i+len("{secret."):]
		j := strings.IndexByte(rest, '}')
		if j < 0 {
			break
		}
		name, _, _ := strings.Cut(rest[:j], "|")
		out = append(out, name)
		rest = rest[j+1:]
	}
	return out
}

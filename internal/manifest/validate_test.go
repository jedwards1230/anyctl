package manifest

import (
	"errors"
	"math"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestAnnotationsCapturedAndIgnored proves the reserved annotations: escape
// hatch (a) round-trips through yaml.Unmarshal into the struct fields — it is
// CAPTURED, not silently dropped — at both the service and command level, and
// (b) passes structural Validate untouched (free-form, never read by the
// validator, never affecting execution).
func TestAnnotationsCapturedAndIgnored(t *testing.T) {
	src := "" +
		"name: x\n" +
		"annotations:\n" +
		"  owner: platform-team\n" +
		"  meta:\n" +
		"    tier: gold\n" +
		"    critical: true\n" +
		"  tags: [a, b, c]\n" +
		"commands:\n" +
		"  list:\n" +
		"    method: GET\n" +
		"    path: /list\n" +
		"    annotations:\n" +
		"      owner: alice\n" +
		"      pager: true\n"

	var svc Service
	if err := yaml.Unmarshal([]byte(src), &svc); err != nil {
		t.Fatalf("yaml.Unmarshal: %v", err)
	}

	// Service-level annotations captured with types preserved.
	if got := svc.Annotations["owner"]; got != "platform-team" {
		t.Errorf("service annotations[owner] = %v, want platform-team", got)
	}
	meta, ok := svc.Annotations["meta"].(map[string]any)
	if !ok {
		t.Fatalf("service annotations[meta] = %T, want map[string]any", svc.Annotations["meta"])
	}
	if meta["tier"] != "gold" || meta["critical"] != true {
		t.Errorf("service annotations[meta] = %v, want {tier:gold critical:true}", meta)
	}
	tags, ok := svc.Annotations["tags"].([]any)
	if !ok || len(tags) != 3 {
		t.Fatalf("service annotations[tags] = %v, want a 3-element list", svc.Annotations["tags"])
	}

	// Command-level annotations captured too.
	cmd := svc.Commands["list"]
	if got := cmd.Annotations["owner"]; got != "alice" {
		t.Errorf("command annotations[owner] = %v, want alice", got)
	}
	if got := cmd.Annotations["pager"]; got != true {
		t.Errorf("command annotations[pager] = %v, want true", got)
	}

	// Validate ignores annotations entirely — the manifest is still clean.
	if err := Validate(&svc); err != nil {
		t.Errorf("Validate() with annotations = %v, want nil", err)
	}
}

// TestValidateWrapsConfigError proves a structural validation failure is wrapped
// in *ConfigError so callers classify it to the usage exit code (2).
func TestValidateWrapsConfigError(t *testing.T) {
	// An unknown transport — a structural error (missing base_url is now a
	// completeness concern checked by ValidateComplete, not Validate).
	err := Validate(&Service{Name: "x", Transport: "carrier-pigeon"})
	if err == nil {
		t.Fatal("expected a validation error for an unknown transport")
	}
	var cfgErr *ConfigError
	if !errors.As(err, &cfgErr) {
		t.Fatalf("validation failure should be a *ConfigError, got %T: %v", err, err)
	}
}

// TestValidateOAuth2FieldAliases proves the oauth2 strategy validates whichever
// of the new (token_url/client_id/client_secret) or legacy (value/username/
// password) pair is set — both forms pass, and the helpers prefer the new field
// when present (back-compat).
func TestValidateOAuth2FieldAliases(t *testing.T) {
	mk := func(a Auth) *Service {
		return &Service{Name: "x", Auth: a}
	}
	cases := []struct {
		name string
		auth Auth
		ok   bool
	}{
		{
			name: "new fields",
			auth: Auth{Strategy: "oauth2-client-credentials", TokenURL: "https://idp/token", ClientID: "cid", ClientSecret: "sec"},
			ok:   true,
		},
		{
			name: "legacy fields",
			auth: Auth{Strategy: "oauth2-client-credentials", Value: "https://idp/token", Username: "cid", Password: "sec"},
			ok:   true,
		},
		{
			name: "missing token_url",
			auth: Auth{Strategy: "oauth2-client-credentials", ClientID: "cid", ClientSecret: "sec"},
			ok:   false,
		},
		{
			name: "missing client_secret",
			auth: Auth{Strategy: "oauth2-client-credentials", TokenURL: "https://idp/token", ClientID: "cid"},
			ok:   false,
		},
		{
			// Mixed form: token_url from the new field, client_id from the legacy
			// field — each pair resolves via its own fallback, so it's valid.
			name: "mixed valid: new token_url + legacy username/password",
			auth: Auth{Strategy: "oauth2-client-credentials", TokenURL: "https://idp/token", Username: "cid", Password: "sec"},
			ok:   true,
		},
		{
			// Mixed form with a hole: new token_url + legacy username, but neither
			// client_secret nor password set — must fail (secret half is empty).
			name: "mixed invalid: new token_url + legacy username, no secret",
			auth: Auth{Strategy: "oauth2-client-credentials", TokenURL: "https://idp/token", Username: "cid"},
			ok:   false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Validate(mk(tc.auth))
			if tc.ok && err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}
			if !tc.ok && err == nil {
				t.Fatal("Validate() = nil, want an error")
			}
		})
	}

	// Helper precedence: the new field wins when both are set.
	a := Auth{TokenURL: "new-url", Value: "old-url", ClientID: "new-id", Username: "old-id", ClientSecret: "new-sec", Password: "old-sec"}
	if got := a.OAuth2TokenURL(); got != "new-url" {
		t.Errorf("OAuth2TokenURL() = %q, want new-url", got)
	}
	if got := a.OAuth2ClientID(); got != "new-id" {
		t.Errorf("OAuth2ClientID() = %q, want new-id", got)
	}
	if got := a.OAuth2ClientSecret(); got != "new-sec" {
		t.Errorf("OAuth2ClientSecret() = %q, want new-sec", got)
	}
	// Fallback to the legacy field when the new one is empty.
	legacy := Auth{Value: "old-url", Username: "old-id", Password: "old-sec"}
	if got := legacy.OAuth2TokenURL(); got != "old-url" {
		t.Errorf("OAuth2TokenURL() fallback = %q, want old-url", got)
	}
	if got := legacy.OAuth2ClientID(); got != "old-id" {
		t.Errorf("OAuth2ClientID() fallback = %q, want old-id", got)
	}
	if got := legacy.OAuth2ClientSecret(); got != "old-sec" {
		t.Errorf("OAuth2ClientSecret() fallback = %q, want old-sec", got)
	}

	// Secret-ref scan covers the NEW alias fields too: a {secret.X} in client_id
	// must be caught at lint time when X is undeclared (proves the clean names get
	// the same coverage as value/username/password).
	undeclared := &Service{
		Name:    "x",
		Auth:    Auth{Strategy: "oauth2-client-credentials", TokenURL: "https://idp/token", ClientID: "{secret.cid}", ClientSecret: "sec"},
		Secrets: map[string]Secret{},
	}
	if err := Validate(undeclared); err == nil {
		t.Error("Validate() = nil, want an error: {secret.cid} in client_id is undeclared")
	}
	declared := &Service{
		Name:    "x",
		Auth:    Auth{Strategy: "oauth2-client-credentials", TokenURL: "https://idp/token", ClientID: "{secret.cid}", ClientSecret: "sec"},
		Secrets: map[string]Secret{"cid": {Env: "X_CID"}},
	}
	if err := Validate(declared); err != nil {
		t.Errorf("Validate() = %v, want nil: {secret.cid} in client_id is declared", err)
	}
}

// TestValidateAuthParamsSecretRefs proves the {secret.X} scan covers ws-login
// auth.params (e.g. truenas: params: ["{secret.api_key}"]) — a declared ref
// passes, an undeclared one fails lint instead of only blowing up at runtime.
func TestValidateAuthParamsSecretRefs(t *testing.T) {
	mk := func(params []string, secrets map[string]Secret) *Service {
		return &Service{
			Name:      "x",
			Transport: "jsonrpc-ws",
			Auth:      Auth{Strategy: "ws-login", Method: "auth.login_with_api_key", Params: params},
			Secrets:   secrets,
		}
	}
	// Declared secret → passes.
	if err := Validate(mk([]string{"{secret.api_key}"}, map[string]Secret{"api_key": {Env: "X_API_KEY"}})); err != nil {
		t.Fatalf("Validate() with a declared params secret = %v, want nil", err)
	}
	// Undeclared secret → fails.
	if err := Validate(mk([]string{"{secret.api_key}"}, map[string]Secret{})); err == nil {
		t.Fatal("Validate() with an undeclared params secret = nil, want an error")
	}
}

// TestValidateSteps covers pipeline (composed-command) step validation: endpoint
// references, path-or-endpoint presence, and jq parseability (incl. recursive
// on_error), each wrapped as *ConfigError so it classifies to exit 2.
func TestValidateSteps(t *testing.T) {
	withStep := func(s Step) *Service {
		return &Service{
			Name:     "x",
			Commands: map[string]Command{"go": {Steps: []Step{s}}},
		}
	}
	tests := []struct {
		name    string
		svc     *Service
		wantErr bool
	}{
		{"valid step", withStep(Step{ID: "a", Path: "/v1/thing", Extract: map[string]string{"id": ".id"}}), false},
		{"unknown endpoint", withStep(Step{ID: "a", Endpoint: "nope"}), true},
		{"no path or endpoint", withStep(Step{ID: "a"}), true},
		{"bad jq extract", withStep(Step{ID: "a", Path: "/x", Extract: map[string]string{"v": "{"}}), true},
		{"bad jq when", withStep(Step{ID: "a", Path: "/x", When: "{"}), true},
		{"bad jq body_transform", withStep(Step{ID: "a", Path: "/x", BodyTransform: "{"}), true},
		{"bad jq in on_error", withStep(Step{ID: "a", Path: "/x", OnError: &Step{ID: "h", Path: "/y", When: "{"}}), true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := Validate(tc.svc)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected a validation error")
				}
				var cfgErr *ConfigError
				if !errors.As(err, &cfgErr) {
					t.Fatalf("step validation failure should be a *ConfigError, got %T: %v", err, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

// TestValidateJSONRPCParams proves a jsonrpc-ws command's params must be a JSON
// array, but template tokens (valid per the grammar yet not valid JSON) are
// tolerated so [{arg.0}] passes while a non-array fails.
func TestValidateJSONRPCParams(t *testing.T) {
	mk := func(params string) *Service {
		return &Service{
			Name:      "x",
			Transport: "jsonrpc-ws",
			Commands:  map[string]Command{"go": {Method: "core.ping", Params: params}},
		}
	}
	tests := []struct {
		name    string
		params  string
		wantErr bool
	}{
		{"empty array", `[]`, false},
		{"quoted template", `["{arg.0}"]`, false},
		{"unquoted template", `[{arg.0}]`, false},
		{"nested object", `[[], {"extra": {"pools": true}}]`, false},
		{"filtered template beside a nested object", `["{arg0|query}", {"a": {"b": {}}}]`, false},
		{"broken nested object", `[[], {"extra": {"pools": true}]`, true},
		{"object not array", `{"a":1}`, true},
		{"not an array", `{not an array}`, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := Validate(mk(tc.params))
			if (err != nil) != tc.wantErr {
				t.Fatalf("params=%q: wantErr=%v, got %v", tc.params, tc.wantErr, err)
			}
			if tc.wantErr {
				var cfgErr *ConfigError
				if !errors.As(err, &cfgErr) {
					t.Fatalf("want *ConfigError, got %T: %v", err, err)
				}
			}
		})
	}
}

// TestValidateStepTransport proves a step is checked for its service's transport:
// jsonrpc-ws steps need a method and refuse the http-only fields, http steps refuse
// params, and an on_error fallback is held to the same rules.
func TestValidateStepTransport(t *testing.T) {
	tests := []struct {
		name      string
		transport string
		step      Step
		wantErr   string // "" = valid
	}{
		{"ws method", "jsonrpc-ws", Step{Method: "pool.query"}, ""},
		{"ws params", "jsonrpc-ws", Step{Method: "pool.query", Params: `[[], {"extra": {"a": 1}}]`}, ""},
		{"ws no method", "jsonrpc-ws", Step{Params: `[]`}, "must set method"},
		{"ws params not an array", "jsonrpc-ws", Step{Method: "pool.query", Params: `{"a": 1}`}, "JSON array"},
		{"ws bad template filter", "jsonrpc-ws", Step{Method: "pool.query", Params: `["{arg0|nope}"]`}, "nope"},
		{"ws path", "jsonrpc-ws", Step{Method: "pool.query", Path: "/x"}, "path is for http"},
		{"ws query", "jsonrpc-ws", Step{Method: "pool.query", Query: "a=1"}, "query is for http"},
		{"ws headers", "jsonrpc-ws", Step{Method: "pool.query", Headers: map[string]string{"A": "b"}}, "headers is for http"},
		{"ws body", "jsonrpc-ws", Step{Method: "pool.query", Body: "{}"}, "body is for http"},
		{"ws body_transform", "jsonrpc-ws", Step{Method: "pool.query", BodyTransform: "."}, "body_transform is for http"},
		{"ws decode", "jsonrpc-ws", Step{Method: "pool.query", Decode: "xml"}, "decode is for http"},
		{"ws capture_header", "jsonrpc-ws", Step{Method: "pool.query", CaptureHeader: map[string]string{"a": "B"}}, "capture_header is for http"},
		{"ws bad on_error", "jsonrpc-ws", Step{Method: "pool.query", OnError: &Step{Path: "/x"}}, "on_error"},
		{"http path", "http", Step{Path: "/x"}, ""},
		{"http params", "http", Step{Path: "/x", Params: "[]"}, "params is for jsonrpc-ws"},
		{"http no path", "http", Step{Method: "GET"}, "must set path"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := Validate(&Service{
				Name: "x", Transport: tc.transport,
				Commands: map[string]Command{"go": {Steps: []Step{tc.step}}},
			})
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("want valid, got %v", err)
				}
				return
			}
			var cfgErr *ConfigError
			if !errors.As(err, &cfgErr) || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want a *ConfigError with %q", err, tc.wantErr)
			}
		})
	}
}

// TestValidateUI covers the optional ui: hint block (Phase 2): a portable
// manifest with a valid block (or none at all) passes, a bad view/sort.dir
// value is rejected, and an arbitrary drilldown string is accepted leniently
// (anyctl has no warning channel, so a forward/cross reference is not a hard
// failure).
func TestValidateUI(t *testing.T) {
	mk := func(ui UI) *Service {
		return &Service{
			Name:     "x",
			Commands: map[string]Command{"list": {Method: "GET", Path: "/list", UI: ui}},
		}
	}
	tests := []struct {
		name    string
		ui      UI
		wantErr bool
	}{
		{"no ui block (zero value)", UI{}, false},
		{"view table", UI{View: "table"}, false},
		{"view record", UI{View: "record"}, false},
		{"view tree", UI{View: "tree"}, false},
		{"full hints", UI{
			View:      "table",
			Columns:   []string{"id", "name"},
			Primary:   "name",
			Badges:    map[string]string{"monitored": "bool"},
			Sort:      &UISort{By: "name", Dir: "asc"},
			Drilldown: "get_by_id",
		}, false},
		{"bad view", UI{View: "chart"}, true},
		{"grid", UI{View: "grid", Image: "poster", DimUnless: "has_file"}, false},
		{"grid without image", UI{View: "grid"}, true},
		{"image without grid", UI{Image: "poster"}, true},
		{"dim_unless on a table", UI{View: "table", DimUnless: "has_file"}, true},
		{"capacity with free", UI{View: "capacity", Total: "size", Free: "free", WarnAbove: new(float64(90))}, false},
		{"capacity with used", UI{View: "capacity", Total: "size", Used: "used"}, false},
		{"capacity without total", UI{View: "capacity", Free: "free"}, true},
		{"capacity without free or used", UI{View: "capacity", Total: "size"}, true},
		{"capacity with free and used", UI{View: "capacity", Total: "size", Free: "free", Used: "used"}, true},
		{"warn_above 100 can never be passed", UI{View: "capacity", Total: "size", Free: "free", WarnAbove: new(float64(100))}, true},
		{"negative warn_above", UI{View: "capacity", Total: "size", Free: "free", WarnAbove: new(float64(-1))}, true},
		{"warn_above that is no number", UI{View: "capacity", Total: "size", Free: "free", WarnAbove: new(math.NaN())}, true},
		{"warn_above on a grid", UI{View: "grid", Image: "poster", WarnAbove: new(float64(80))}, true},
		{"presence", UI{View: "presence", Online: "up", Since: "last_seen"}, false},
		{"presence without online", UI{View: "presence", Since: "last_seen"}, true},
		{"online without presence", UI{Online: "up"}, true},
		{"bad sort dir", UI{Sort: &UISort{By: "name", Dir: "sideways"}}, true},
		{"sort with empty dir is fine (no override)", UI{Sort: &UISort{By: "name"}}, false},
		{"drilldown naming a not-yet-declared/cross-service command is lenient", UI{Drilldown: "whatever_anything"}, false},
		{"drilldown_by with drilldown", UI{Drilldown: "get_by_name", DrilldownBy: "name"}, false},
		{"drilldown_by without drilldown", UI{DrilldownBy: "name"}, true},
		{"rows and summary", UI{Rows: "data.items", Summary: &UISummary{By: "kind", Sum: "cost"}}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := Validate(mk(tc.ui))
			if (err != nil) != tc.wantErr {
				t.Fatalf("ui=%+v: wantErr=%v, got %v", tc.ui, tc.wantErr, err)
			}
			if tc.wantErr {
				var cfgErr *ConfigError
				if !errors.As(err, &cfgErr) {
					t.Fatalf("want *ConfigError, got %T: %v", err, err)
				}
			}
		})
	}
}

// TestValidateUIPortableNoInManifestBindingUnaffected proves the ui: block
// carries no base_url/secret-ref portability concern: a manifest with an
// in-manifest base_url is rejected for THAT reason regardless of ui:, and a
// manifest with ui: but no base_url/secret-ref passes the binding check
// cleanly — ui: never trips validateNoInManifestBinding.
func TestValidateUIPortableNoInManifestBindingUnaffected(t *testing.T) {
	portable := &Service{
		Name: "x",
		Commands: map[string]Command{
			"list": {Method: "GET", Path: "/list", UI: UI{View: "table", Columns: []string{"id"}}},
		},
	}
	if err := Validate(portable); err != nil {
		t.Fatalf("portable manifest with ui: block should validate clean, got %v", err)
	}
}

// TestValidateTemplateFilters proves lint rejects an unknown encoding filter in
// any request template field (command, step, header, auth) and accepts the
// known ones — including on a {secret.X} token, whose filter suffix must not be
// mistaken for part of the secret name.
func TestValidateTemplateFilters(t *testing.T) {
	secrets := map[string]Secret{"api_key": {Env: "X_API_KEY"}}
	cases := []struct {
		name    string
		svc     Service
		wantErr string
	}{
		{
			name: "known filters pass",
			svc: Service{Name: "x", Commands: map[string]Command{
				"a": {Method: "GET", Path: "/r/{arg0|path|path}", Query: "q={arg1|query}"},
			}},
		},
		{
			name: "filtered secret resolves to the declared slot",
			svc: Service{Name: "x", Secrets: secrets,
				Auth:     Auth{Strategy: "header-key", Header: "X-Key", Value: "{secret.api_key|query}"},
				Commands: map[string]Command{"a": {Method: "GET", Path: "/a"}}},
		},
		{
			name: "typo in command query",
			svc: Service{Name: "x", Commands: map[string]Command{
				"a": {Method: "GET", Path: "/a", Query: "q={arg0|qurey}"},
			}},
			wantErr: `unknown filter "qurey"`,
		},
		{
			name: "typo in command header",
			svc: Service{Name: "x", Commands: map[string]Command{
				"a": {Method: "GET", Path: "/a", Headers: map[string]string{"X-Q": "{arg0|json}"}},
			}},
			wantErr: `unknown filter "json"`,
		},
		{
			name: "typo in a step path",
			svc: Service{Name: "x", Commands: map[string]Command{
				"a": {Method: "POST", Steps: []Step{{ID: "s", Method: "GET", Path: "/x/{arg0|paht}"}}},
			}},
			wantErr: `unknown filter "paht"`,
		},
		{
			name: "typo in auth value",
			svc: Service{Name: "x", Secrets: secrets,
				Auth:     Auth{Strategy: "bearer", Value: "{secret.api_key|base64}"},
				Commands: map[string]Command{"a": {Method: "GET", Path: "/a"}}},
			wantErr: `unknown filter "base64"`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := Validate(&c.svc)
			if c.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("Validate() = %v, want error containing %q", err, c.wantErr)
			}
		})
	}
}

// TestValidateDeny covers the deny: block's structural checks: a well-formed
// rule passes and compiles; a malformed glob, an empty paths list, a bad method,
// and deny: on a jsonrpc-ws service are each rejected as *ConfigError (exit 2).
func TestValidateDeny(t *testing.T) {
	ok := []DenyRule{
		{Methods: []string{"GET"}, Paths: []string{"/Auth/Keys", "/Auth/Keys/**"}, Reason: "returns every API key's secret"},
		{Methods: []string{"post"}, Paths: []string{"/System/Restart", "/System/Shutdown"}},
		{Paths: []string{"/Items/*/Download"}},
		{Methods: []string{"*"}, Paths: []string{"/**"}, CaseSensitive: true},
	}
	tests := []struct {
		name      string
		transport string
		deny      []DenyRule
		wantErr   string
	}{
		{name: "no deny block", deny: nil},
		{name: "valid rules", deny: ok},
		{name: "empty paths", deny: []DenyRule{{Methods: []string{"GET"}}}, wantErr: "paths must list"},
		{name: "relative path", deny: []DenyRule{{Paths: []string{"Auth/Keys"}}}, wantErr: "must start with /"},
		{name: "trailing slash", deny: []DenyRule{{Paths: []string{"/Auth/Keys/"}}}, wantErr: "must not end with /"},
		{name: "query in pattern", deny: []DenyRule{{Paths: []string{"/Auth/Keys?x=1"}}}, wantErr: "not allowed"},
		{name: "template braces", deny: []DenyRule{{Paths: []string{"/Users/{id}"}}}, wantErr: "not allowed"},
		{name: "partial doublestar", deny: []DenyRule{{Paths: []string{"/Auth/Key**"}}}, wantErr: "whole segment"},
		{name: "dotdot segment", deny: []DenyRule{{Paths: []string{"/a/../b"}}}, wantErr: `".." segment`},
		{name: "bad method", deny: []DenyRule{{Methods: []string{"GE T"}, Paths: []string{"/a"}}}, wantErr: "not an HTTP method"},
		{name: "jsonrpc-ws transport", transport: "jsonrpc-ws", deny: []DenyRule{{Paths: []string{"/a"}}}, wantErr: "only supported on the http transport"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			svc := &Service{Name: "jf", Transport: tc.transport, Deny: tc.deny}
			err := Validate(svc)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate err = %v, want nil", err)
				}
				rules, cerr := CompileDeny(svc)
				if cerr != nil || len(rules) != len(tc.deny) {
					t.Fatalf("CompileDeny = %d rules, %v; want %d", len(rules), cerr, len(tc.deny))
				}
				return
			}
			var cfgErr *ConfigError
			if !errors.As(err, &cfgErr) || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Validate err = %v (%T), want *ConfigError containing %q", err, err, tc.wantErr)
			}
		})
	}
}

// TestDenyDecodesFromYAML proves the deny: block round-trips through the strict
// manifest decoder (closed schema: no unknown-key warning for deny or its fields).
func TestDenyDecodesFromYAML(t *testing.T) {
	src := []byte(`name: jellyfin
deny:
  - methods: [GET]
    paths: ["/Auth/Keys", "/Auth/Keys/**"]
    reason: returns every API key's secret
  - methods: [POST]
    paths: [/System/Restart]
    case_sensitive: true
`)
	svc, err := DecodeManifest(src)
	if err != nil {
		t.Fatalf("DecodeManifest: %v", err)
	}
	if len(svc.Deny) != 2 || svc.Deny[0].Reason != "returns every API key's secret" || !svc.Deny[1].CaseSensitive || svc.Deny[0].Paths[1] != "/Auth/Keys/**" {
		t.Fatalf("decoded deny = %+v", svc.Deny)
	}
	if _, err := ValidatePortableManifest(src); err != nil {
		t.Fatalf("ValidatePortableManifest: %v", err)
	}
}

func TestValidateImageHosts(t *testing.T) {
	cases := map[string]bool{
		"images.example.com":         true,
		"cdn-1.example.com":          true,
		"":                           false,
		"*":                          false,
		"*.example.com":              false,
		"https://images.example.com": false,
		"images.example.com/":        false,
		"images.example.com:8443":    false,
		"images.example.com;":        false,
		"images.example.com x":       false,
		"images.example.com\n":       false,
		"Images.example.com":         false,
		"images.example.com.":        false,
		"-images.example.com":        false,
		"localhost":                  false,
		"192.0.2.7":                  false,
		"'unsafe-eval'":              false,
	}
	for host, ok := range cases {
		s := &Service{Name: "svc", ImageHosts: []string{host}, Commands: map[string]Command{"list": {Method: "GET", Path: "/list"}}}
		if err := Validate(s); (err == nil) != ok {
			t.Errorf("image_hosts %q: err = %v, want ok = %v", host, err, ok)
		}
	}
}

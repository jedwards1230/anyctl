package schema_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/jedwards1230/anyctl/internal/manifest"
	"github.com/jedwards1230/anyctl/schema"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"
)

const schemaURL = "https://raw.githubusercontent.com/jedwards1230/anyctl/main/schema/manifest.schema.json"

// compileSchema compiles the embedded draft-07 schema once per test. The schema
// JSON is added as a resource under its $id so $ref/#/definitions resolve.
func compileSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schema.Manifest))
	if err != nil {
		t.Fatalf("unmarshal embedded schema: %v", err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource(schemaURL, doc); err != nil {
		t.Fatalf("add schema resource: %v", err)
	}
	sch, err := c.Compile(schemaURL)
	if err != nil {
		t.Fatalf("compile schema: %v", err)
	}
	return sch
}

// schemaValidate YAML-unmarshals a manifest into a generic value (yaml.v3 yields
// map[string]interface{} keys, which the validator accepts) and validates it
// against the compiled schema.
func schemaValidate(sch *jsonschema.Schema, src []byte) error {
	var v interface{}
	if err := yaml.Unmarshal(src, &v); err != nil {
		return err
	}
	return sch.Validate(v)
}

// goValidate decodes a manifest into manifest.Service and runs the structural
// Validate — the Go-side counterpart of the schema check, used by the agreement
// test. It decodes strictly (KnownFields) via manifest.DecodeManifest, the same
// decoder lint and catalog ingest use.
func goValidate(src []byte) error {
	svc, err := manifest.DecodeManifest(src)
	if err != nil {
		return err
	}
	return manifest.Validate(svc)
}

// TestCatalogManifestsConformToSchema is the no-false-positives guarantee: every
// manifest in the in-repo reference catalog (examples/catalog/) must validate
// clean against the schema AND pass the Go structural Validate. anyctl ships no
// embedded catalog anymore, so the reference catalog is the real corpus this
// guards. (internal/manifest/testdata/petstore.yaml is excluded on purpose — it
// is an OpenAPI 3.0 document used as a spec: inference fixture, not a anyctl
// manifest, so it would correctly fail this schema.)
func TestCatalogManifestsConformToSchema(t *testing.T) {
	sch := compileSchema(t)
	dir := filepath.Join("..", "examples", "catalog")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	var count int
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || (filepath.Ext(name) != ".yaml" && filepath.Ext(name) != ".yml") {
			continue // skip README and any non-YAML
		}
		if name == manifest.CatalogIndexFile {
			continue // the anyctl-catalog.yaml index is not a service manifest
		}
		count++
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatalf("read %s: %v", name, err)
			}
			if err := schemaValidate(sch, data); err != nil {
				t.Errorf("schema rejected reference manifest %q: %v", name, err)
			}
			var svc manifest.Service
			if err := yaml.Unmarshal(data, &svc); err != nil {
				t.Fatalf("yaml decode %q: %v", name, err)
			}
			if err := manifest.Validate(&svc); err != nil {
				t.Errorf("manifest.Validate rejected reference manifest %q: %v", name, err)
			}
		})
	}
	if count == 0 {
		t.Fatalf("no reference manifests found in %s", dir)
	}
	t.Logf("conformance corpus: %d reference manifests", count)
}

// TestKnownInvalidManifestsFailSchema asserts the schema catches the structural
// rules it is responsible for: forbidden in-manifest bindings, bad enums,
// conditional required auth fields, unknown keys, and type mismatches.
func TestKnownInvalidManifestsFailSchema(t *testing.T) {
	sch := compileSchema(t)
	cases := []struct {
		name string
		yaml string
	}{
		{
			name: "service base_url forbidden",
			yaml: "name: x\nbase_url: https://example.test\n",
		},
		{
			name: "secret ref forbidden",
			yaml: "name: x\nsecrets:\n  token:\n    ref: op://vault/item/field\n",
		},
		{
			name: "unknown auth strategy",
			yaml: "name: x\nauth:\n  strategy: magic\n",
		},
		{
			name: "unknown pagination style",
			yaml: "name: x\npagination:\n  style: infinite\n",
		},
		{
			name: "header-key missing header",
			yaml: "name: x\nauth:\n  strategy: header-key\n  value: \"{secret.k}\"\n",
		},
		{
			name: "bearer missing value",
			yaml: "name: x\nauth:\n  strategy: bearer\n",
		},
		{
			name: "basic missing username",
			yaml: "name: x\nauth:\n  strategy: basic\n  password: p\n",
		},
		{
			name: "basic missing password",
			yaml: "name: x\nauth:\n  strategy: basic\n  username: u\n",
		},
		{
			name: "oauth2-client-credentials missing token_url and value",
			yaml: "name: x\nauth:\n  strategy: oauth2-client-credentials\n  client_id: c\n  client_secret: s\n",
		},
		{
			name: "oauth2-client-credentials missing client_id and username",
			yaml: "name: x\nauth:\n  strategy: oauth2-client-credentials\n  token_url: t\n  client_secret: s\n",
		},
		{
			name: "oauth2-client-credentials missing client_secret and password",
			yaml: "name: x\nauth:\n  strategy: oauth2-client-credentials\n  token_url: t\n  client_id: c\n",
		},
		{
			name: "unknown top-level key",
			yaml: "name: x\nbaseurl: https://example.test\n",
		},
		{
			name: "tls_insecure wrong type",
			yaml: "name: x\ntls_insecure: notabool\n",
		},
		{
			name: "endpoint base_url forbidden",
			yaml: "name: x\nendpoints:\n  alt:\n    base_url: https://example.test\n",
		},
		{
			name: "ui.view bad enum",
			yaml: "name: x\ncommands:\n  list:\n    method: GET\n    path: /list\n    ui:\n      view: chart\n",
		},
		{
			name: "ui.sort.dir bad enum",
			yaml: "name: x\ncommands:\n  list:\n    method: GET\n    path: /list\n    ui:\n      sort:\n        dir: sideways\n",
		},
		{
			name: "ui unknown key",
			yaml: "name: x\ncommands:\n  list:\n    method: GET\n    path: /list\n    ui:\n      bogus: true\n",
		},
		// annotations must be an object — a scalar is a type mismatch the schema
		// catches (the block is free-form INSIDE, but it is still typed object).
		{
			name: "annotations scalar (not an object)",
			yaml: "name: x\nannotations: nope\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := schemaValidate(sch, []byte(tc.yaml)); err == nil {
				t.Errorf("schema accepted known-invalid manifest %q; want rejection", tc.name)
			}
		})
	}
}

// TestSchemaAndValidateAgree exercises ONLY the structural rules that both the
// JSON Schema and the Go Validate enforce, asserting both engines reach the same
// verdict. This catches drift between the hand-authored schema and the Go model
// on the overlapping rules.
//
// Known, intentional divergences NOT covered here (the test would flap on them):
//   - The schema is additively stricter on values: it rejects bad codec values
//     and some type mismatches the Go model accepts. Unknown KEYS are in the
//     overlap, though: Go decodes with KnownFields (manifest.DecodeManifest), so
//     both engines close every object except annotations:.
//   - Validate is stricter on semantic rules the schema cannot express:
//     undeclared secret references, jq validity, spec reachability, and the
//     transport-dependent path requirement.
//
// Every fixture below uses only rules in the overlap, and declares any referenced
// secret so the undeclared-secret rule never causes divergence.
func TestSchemaAndValidateAgree(t *testing.T) {
	sch := compileSchema(t)
	cases := []struct {
		name      string
		yaml      string
		wantValid bool
	}{
		{
			name:      "service base_url present (both reject)",
			yaml:      "name: x\nbase_url: https://example.test\n",
			wantValid: false,
		},
		{
			name:      "secret ref present (both reject)",
			yaml:      "name: x\nsecrets:\n  token:\n    ref: op://v/i/f\n",
			wantValid: false,
		},
		{
			name:      "unknown auth strategy (both reject)",
			yaml:      "name: x\nauth:\n  strategy: nope\n",
			wantValid: false,
		},
		{
			name:      "unknown pagination style (both reject)",
			yaml:      "name: x\npagination:\n  style: infinite\n",
			wantValid: false,
		},
		{
			name:      "header-key missing header (both reject)",
			yaml:      "name: x\nauth:\n  strategy: header-key\n  value: \"{secret.k}\"\nsecrets:\n  k:\n    env: X_K\n",
			wantValid: false,
		},
		{
			name: "clean bearer manifest (both accept)",
			yaml: "name: x\nenv_prefix: X\nauth:\n  strategy: bearer\n  value: \"{secret.token}\"\n" +
				"secrets:\n  token:\n    env: X_TOKEN\ncommands:\n  ping:\n    method: GET\n    path: /ping\n",
			wantValid: true,
		},
		{
			name: "clean header-key manifest (both accept)",
			yaml: "name: y\nauth:\n  strategy: header-key\n  header: X-API-KEY\n  value: \"{secret.api_key}\"\n" +
				"secrets:\n  api_key:\n    env: Y_API_KEY\ncommands:\n  list:\n    method: GET\n    path: /list\n",
			wantValid: true,
		},
		{
			name: "jsonrpc-ws pipeline (both accept)",
			yaml: "name: x\ntransport: jsonrpc-ws\ncommands:\n  overview:\n    steps:\n      - method: system.info\n" +
				"      - method: disk.query\n        params: '[[], {\"extra\": {\"pools\": true}}]'\n",
			wantValid: true,
		},
		{
			name:      "http step with only a method (both reject)",
			yaml:      "name: x\ncommands:\n  go:\n    steps:\n      - method: GET\n",
			wantValid: false,
		},
		{
			name:      "http on_error step with only a method (both reject)",
			yaml:      "name: x\ntransport: http\ncommands:\n  go:\n    steps:\n      - path: /a\n        on_error:\n          method: GET\n",
			wantValid: false,
		},
		{
			name:      "step with nothing to call (both reject)",
			yaml:      "name: x\ncommands:\n  go:\n    steps:\n      - id: a\n",
			wantValid: false,
		},
		// deny: rules. The schema's path/method patterns and minItems must
		// agree with pathdeny.Compile/CompileMethods on these shapes.
		{
			name:      "deny valid rule (both accept)",
			yaml:      "name: x\ndeny:\n  - methods: [GET]\n    paths: [/Auth/Keys, \"/Auth/Keys/**\"]\n    reason: secrets\n    case_sensitive: false\n",
			wantValid: true,
		},
		{
			name:      "deny without paths (both reject)",
			yaml:      "name: x\ndeny:\n  - methods: [GET]\n",
			wantValid: false,
		},
		{
			name:      "deny empty paths (both reject)",
			yaml:      "name: x\ndeny:\n  - paths: []\n",
			wantValid: false,
		},
		{
			name:      "deny relative path (both reject)",
			yaml:      "name: x\ndeny:\n  - paths: [Auth/Keys]\n",
			wantValid: false,
		},
		{
			name:      "deny path with query (both reject)",
			yaml:      "name: x\ndeny:\n  - paths: [\"/Auth/Keys?x=1\"]\n",
			wantValid: false,
		},
		{
			name:      "deny path with percent-escape (both reject)",
			yaml:      "name: x\ndeny:\n  - paths: [\"/Auth%2FKeys\"]\n",
			wantValid: false,
		},
		{
			name:      "deny bad method (both reject)",
			yaml:      "name: x\ndeny:\n  - methods: [\"GE T\"]\n    paths: [/a]\n",
			wantValid: false,
		},
		{
			name:      "deny unknown rule key (both reject)",
			yaml:      "name: x\ndeny:\n  - paths: [/a]\n    verbs: [get]\n",
			wantValid: false,
		},
		// Empty-string conditional auth fields: validateAuth rejects an empty
		// required field, and the schema's minLength:1 (inside the then-clause)
		// must agree. These lock the minLength against drift.
		{
			name:      "bearer empty value (both reject)",
			yaml:      "name: x\nauth:\n  strategy: bearer\n  value: \"\"\n",
			wantValid: false,
		},
		{
			name:      "basic empty password (both reject)",
			yaml:      "name: x\nauth:\n  strategy: basic\n  username: u\n  password: \"\"\n",
			wantValid: false,
		},
		// basic conditional required fields.
		{
			name:      "basic complete (both accept)",
			yaml:      "name: x\nauth:\n  strategy: basic\n  username: u\n  password: p\n",
			wantValid: true,
		},
		{
			name:      "basic missing password (both reject)",
			yaml:      "name: x\nauth:\n  strategy: basic\n  username: u\n",
			wantValid: false,
		},
		// oauth2-client-credentials: the allOf/anyOf fallback pairs are the
		// likeliest to drift, so cover both the intent-revealing fields and the
		// overloaded value/username/password fallback, plus a missing field.
		{
			name:      "oauth2 intent fields (both accept)",
			yaml:      "name: x\nauth:\n  strategy: oauth2-client-credentials\n  token_url: https://t/token\n  client_id: id\n  client_secret: shh\n",
			wantValid: true,
		},
		{
			name:      "oauth2 overloaded fallback fields (both accept)",
			yaml:      "name: x\nauth:\n  strategy: oauth2-client-credentials\n  value: https://t/token\n  username: id\n  password: shh\n",
			wantValid: true,
		},
		{
			name:      "oauth2 missing client_secret (both reject)",
			yaml:      "name: x\nauth:\n  strategy: oauth2-client-credentials\n  token_url: https://t/token\n  client_id: id\n",
			wantValid: false,
		},
		// transport enum.
		{
			name:      "unknown transport (both reject)",
			yaml:      "name: x\ntransport: ftp\n",
			wantValid: false,
		},
		{
			name:      "jsonrpc-ws transport (both accept)",
			yaml:      "name: x\ntransport: jsonrpc-ws\ncommands:\n  ping:\n    method: core.ping\n",
			wantValid: true,
		},
		// output mode enum.
		{
			name:      "unknown output mode (both reject)",
			yaml:      "name: x\noutput:\n  mode: fancy\n",
			wantValid: false,
		},
		// secret idiom enum.
		{
			name:      "unknown secret idiom (both reject)",
			yaml:      "name: x\nsecrets:\n  k:\n    idiom: weird\n    env: X_K\n",
			wantValid: false,
		},
		{
			name: "valid secret idiom (both accept)",
			yaml: "name: x\nauth:\n  strategy: bearer\n  value: \"{secret.token}\"\n" +
				"secrets:\n  token:\n    idiom: item-get\n    env: X_TOKEN\ncommands:\n  ping:\n    method: GET\n    path: /p\n",
			wantValid: true,
		},
		// endpoint base_url is forbidden in a manifest (both reject).
		{
			name:      "endpoint base_url present (both reject)",
			yaml:      "name: x\nendpoints:\n  alt:\n    base_url: https://example.test\n",
			wantValid: false,
		},
		// ui: hint block (Phase 2): clean block accepted, bad view enum rejected.
		{
			name: "clean ui block (both accept)",
			yaml: "name: x\ncommands:\n  list:\n    method: GET\n    path: /list\n" +
				"    ui:\n      view: table\n      columns: [id, name]\n      primary: name\n" +
				"      sort:\n        by: name\n        dir: asc\n      drilldown: get\n",
			wantValid: true,
		},
		{
			name: "ui rows, summary and drilldown_by (both accept)",
			yaml: "name: x\ncommands:\n  list:\n    method: GET\n    path: /list\n" +
				"    ui:\n      rows: data.items\n      summary: { by: kind, sum: cost }\n" +
				"      drilldown: get\n      drilldown_by: sku\n",
			wantValid: true,
		},
		{
			name: "preview for the service and a command (both accept)",
			yaml: "name: x\npreview: { unwrap: data.item }\ncommands:\n  run:\n    method: POST\n    path: /run\n" +
				"    preview: { read_back: true, unwrap: result }\n",
			wantValid: true,
		},
		{
			name:      "preview.unwrap as a jq filter (both reject)",
			yaml:      "name: x\npreview: { unwrap: .data }\n",
			wantValid: false,
		},
		{
			name:      "preview.unwrap of a command with a space (both reject)",
			yaml:      "name: x\ncommands:\n  run:\n    method: POST\n    path: /run\n    preview: { unwrap: a b }\n",
			wantValid: false,
		},
		{
			name:      "preview unknown key (both reject)",
			yaml:      "name: x\npreview: { url: x }\n",
			wantValid: false,
		},
		{
			name:      "ui.drilldown_by without drilldown (both reject)",
			yaml:      "name: x\ncommands:\n  list:\n    method: GET\n    path: /list\n    ui:\n      drilldown_by: sku\n",
			wantValid: false,
		},
		{
			name:      "unknown ui.summary key (both reject)",
			yaml:      "name: x\ncommands:\n  list:\n    method: GET\n    path: /list\n    ui:\n      summary: { chart: bar }\n",
			wantValid: false,
		},
		{
			name:      "ui.view bad enum (both reject)",
			yaml:      "name: x\ncommands:\n  list:\n    method: GET\n    path: /list\n    ui:\n      view: chart\n",
			wantValid: false,
		},
		{
			name:      "ui grid (both accept)",
			yaml:      "name: x\ncommands:\n  list:\n    method: GET\n    path: /list\n    ui: { view: grid, image: poster, dim_unless: has_file }\n",
			wantValid: true,
		},
		{
			name:      "ui capacity (both accept)",
			yaml:      "name: x\ncommands:\n  list:\n    method: GET\n    path: /list\n    ui: { view: capacity, total: size, used: used, warn_above: 90 }\n",
			wantValid: true,
		},
		{
			name:      "ui presence (both accept)",
			yaml:      "name: x\ncommands:\n  list:\n    method: GET\n    path: /list\n    ui: { view: presence, online: up, since: seen }\n",
			wantValid: true,
		},
		{
			name:      "ui grid without image (both reject)",
			yaml:      "name: x\ncommands:\n  list:\n    method: GET\n    path: /list\n    ui: { view: grid }\n",
			wantValid: false,
		},
		{
			name:      "ui.image without grid (both reject)",
			yaml:      "name: x\ncommands:\n  list:\n    method: GET\n    path: /list\n    ui: { image: poster }\n",
			wantValid: false,
		},
		{
			name:      "ui capacity with free and used (both reject)",
			yaml:      "name: x\ncommands:\n  list:\n    method: GET\n    path: /list\n    ui: { view: capacity, total: size, used: used, free: free }\n",
			wantValid: false,
		},
		{
			name:      "ui capacity without total (both reject)",
			yaml:      "name: x\ncommands:\n  list:\n    method: GET\n    path: /list\n    ui: { view: capacity, free: free }\n",
			wantValid: false,
		},
		{
			name:      "ui.warn_above out of range (both reject)",
			yaml:      "name: x\ncommands:\n  list:\n    method: GET\n    path: /list\n    ui: { view: capacity, total: size, free: free, warn_above: 100 }\n",
			wantValid: false,
		},
		{
			name:      "ui presence without online (both reject)",
			yaml:      "name: x\ncommands:\n  list:\n    method: GET\n    path: /list\n    ui: { view: presence }\n",
			wantValid: false,
		},
		{
			name:      "ui.since on a table (both reject)",
			yaml:      "name: x\ncommands:\n  list:\n    method: GET\n    path: /list\n    ui: { view: table, since: seen }\n",
			wantValid: false,
		},
		{
			name:      "image_hosts (both accept)",
			yaml:      "name: x\nimage_hosts: [images.example.com, a-b.example.net]\n",
			wantValid: true,
		},
		{
			name:      "image_hosts wildcard (both reject)",
			yaml:      "name: x\nimage_hosts: [\"*.example.com\"]\n",
			wantValid: false,
		},
		{
			name:      "image_hosts with a scheme (both reject)",
			yaml:      "name: x\nimage_hosts: [\"https://images.example.com\"]\n",
			wantValid: false,
		},
		// annotations: the reserved free-form escape hatch (both accept). Mixed
		// value types (string, nested map, list) must pass since the block is
		// additionalProperties: true, and Go's captured map field is never read.
		{
			name: "top-level annotations mixed value types (both accept)",
			yaml: "name: x\nannotations:\n  owner: platform-team\n  meta:\n    tier: gold\n    critical: true\n" +
				"  tags: [a, b, c]\ncommands:\n  list:\n    method: GET\n    path: /list\n",
			wantValid: true,
		},
		// Unknown keys at every depth: the schema's additionalProperties: false
		// and Go's KnownFields decode must close the same objects.
		{
			name:      "unknown top-level key (both reject)",
			yaml:      "name: x\npaginaton:\n  style: cursor\n",
			wantValid: false,
		},
		{
			name:      "unknown command key (both reject)",
			yaml:      "name: x\ncommands:\n  list:\n    method: GET\n    path: /l\n    ouput:\n      mode: json\n",
			wantValid: false,
		},
		{
			name:      "unknown step key (both reject)",
			yaml:      "name: x\ncommands:\n  list:\n    method: GET\n    steps:\n      - path: /a\n        extrct:\n          v: .v\n",
			wantValid: false,
		},
		{
			name:      "unknown on_error key (both reject)",
			yaml:      "name: x\ncommands:\n  list:\n    method: GET\n    steps:\n      - path: /a\n        on_error:\n          path: /b\n          methd: POST\n",
			wantValid: false,
		},
		{
			name:      "unknown auth key (both reject)",
			yaml:      "name: x\nauth:\n  strategy: none\n  hedaer: X\n",
			wantValid: false,
		},
		{
			name:      "unknown endpoint key (both reject)",
			yaml:      "name: x\nendpoints:\n  alt:\n    descripton: typo\n",
			wantValid: false,
		},
		{
			name:      "unknown secret key (both reject)",
			yaml:      "name: x\nsecrets:\n  k:\n    env: X_K\n    idom: item-get\n",
			wantValid: false,
		},
		{
			name:      "unknown pagination key (both reject)",
			yaml:      "name: x\npagination:\n  style: cursor\n  nxt: .next\n",
			wantValid: false,
		},
		{
			name:      "unknown output key (both reject)",
			yaml:      "name: x\noutput:\n  mode: json\n  fitler: .\n",
			wantValid: false,
		},
		{
			name:      "unknown ui key (both reject)",
			yaml:      "name: x\ncommands:\n  list:\n    method: GET\n    path: /l\n    ui:\n      veiw: table\n",
			wantValid: false,
		},
		{
			name: "command-level annotations (both accept)",
			yaml: "name: x\ncommands:\n  list:\n    method: GET\n    path: /list\n" +
				"    annotations:\n      owner: alice\n      pager: true\n",
			wantValid: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			schemaErr := schemaValidate(sch, []byte(tc.yaml))
			if (schemaErr == nil) != tc.wantValid {
				t.Errorf("schema valid=%v, want %v (err=%v)", schemaErr == nil, tc.wantValid, schemaErr)
			}
			goErr := goValidate([]byte(tc.yaml))
			if (goErr == nil) != tc.wantValid {
				t.Errorf("Validate valid=%v, want %v (err=%v)", goErr == nil, tc.wantValid, goErr)
			}
		})
	}
}

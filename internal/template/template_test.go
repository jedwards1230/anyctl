package template

import (
	"strings"
	"testing"
)

type fakeResolver map[string]string

func (f fakeResolver) Secret(name string) (string, error) {
	if v, ok := f[name]; ok {
		return v, nil
	}
	return "", errNotFound{name}
}

type errNotFound struct{ name string }

func (e errNotFound) Error() string { return "no secret " + e.name }

func TestExpand(t *testing.T) {
	env := Env{
		Vars:    map[string]string{"host": "192.0.2.10"},
		Args:    []string{"abc", "42"},
		Secrets: fakeResolver{"api_key": "s3cr3t"},
		Getenv:  func(k string) string { return map[string]string{"FOO": "bar"}[k] },
	}
	cases := []struct {
		in, want string
	}{
		{"https://{host}:47990/api", "https://192.0.2.10:47990/api"},
		{"{secret.api_key}", "s3cr3t"},
		{"X-{env.FOO}-Y", "X-bar-Y"},
		{"/movie/{arg.0}", "/movie/abc"},
		{"/movie/{arg.1}", "/movie/42"},
		{"plain text", "plain text"},
		// JSON bodies must pass through untouched (the brace-overload fix).
		{`{"data":{"collection":"X","mode":"getAll"}}`, `{"data":{"collection":"X","mode":"getAll"}}`},
		{`{"k":"{secret.api_key}"}`, `{"k":"s3cr3t"}`},
	}
	for _, c := range cases {
		got, err := env.Expand(c.in)
		if err != nil {
			t.Errorf("Expand(%q) error: %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("Expand(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestExpandErrors(t *testing.T) {
	env := Env{Vars: map[string]string{}, Secrets: fakeResolver{}}
	for _, in := range []string{"{unknownvar}", "{secret.missing}", "{arg.5}"} {
		if _, err := env.Expand(in); err == nil {
			t.Errorf("Expand(%q) expected error, got nil", in)
		}
	}
}

func TestExpandNoSecretResolver(t *testing.T) {
	env := Env{Vars: map[string]string{}}
	if _, err := env.Expand("{secret.x}"); err == nil {
		t.Error("expected error when no resolver configured")
	}
}

// TestArgPrefixedVarsResolve proves a var whose name merely starts with "arg"
// (args, argument, arg_region) resolves as a var, while genuine positional-arg
// tokens (arg0, arg.1) still resolve as args.
func TestArgPrefixedVarsResolve(t *testing.T) {
	env := Env{
		Vars: map[string]string{"args": "A", "argument": "B", "arg_region": "us"},
		Args: []string{"zero", "one"},
	}
	cases := map[string]string{
		"{args}":       "A",
		"{argument}":   "B",
		"{arg_region}": "us",
		"{arg0}":       "zero", // genuine arg tokens still work
		"{arg.1}":      "one",
	}
	for in, want := range cases {
		got, err := env.Expand(in)
		if err != nil {
			t.Fatalf("Expand(%q) error: %v", in, err)
		}
		if got != want {
			t.Errorf("Expand(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestExpandFilters(t *testing.T) {
	env := Env{
		Vars:    map[string]string{"region": "us east/1"},
		Args:    []string{"the matrix", "2026-12-08 00:00:00", "library/nginx", "/api/v3/movie"},
		Secrets: fakeResolver{"api_key": "a&b=c"},
		Getenv:  func(k string) string { return map[string]string{"TAG": "x y"}[k] },
	}
	cases := []struct {
		name, in, want string
	}{
		{"raw stays the default (passthrough path)", "{arg.3}", "/api/v3/movie"},
		{"raw stays the default (spaces untouched)", "term={arg0}", "term=the matrix"},
		{"query escapes space", "term={arg0|query}", "term=the+matrix"},
		{"query escapes colon", "start_date={arg.1|query}", "start_date=2026-12-08+00%3A00%3A00"},
		{"path escapes slash", "/repositories/{arg2|path}/artifacts", "/repositories/library%2Fnginx/artifacts"},
		{"path escapes space as %20", "/x/{arg0|path}", "/x/the%20matrix"},
		{"chained path double-encodes", "/r/{arg2|path|path}", "/r/library%252Fnginx"},
		{"filter on a var", "/r/{region|path}", "/r/us%20east%2F1"},
		{"filter on a secret", "key={secret.api_key|query}", "key=a%26b%3Dc"},
		{"filter on env", "tag={env.TAG|query}", "tag=x+y"},
		{"JSON with a pipe passes through", `{"a":"b|c"}`, `{"a":"b|c"}`},
		{"mixed filtered and raw tokens", "a={arg0|query}&b={arg0}", "a=the+matrix&b=the matrix"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := env.Expand(c.in)
			if err != nil {
				t.Fatalf("Expand(%q) error: %v", c.in, err)
			}
			if got != c.want {
				t.Errorf("Expand(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

func TestExpandFilterErrors(t *testing.T) {
	env := Env{Args: []string{"x"}, Vars: map[string]string{}}
	cases := []struct {
		name, in, wantSub string
	}{
		{"unknown filter", "{arg0|qurey}", `unknown filter "qurey"`},
		{"unknown filter after a good one", "{arg0|path|json}", `unknown filter "json"`},
		{"missing arg still errors", "{arg3|query}", "only 1 args"},
		{"unknown var still errors", "{nope|path}", "unknown template token {nope}"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := env.Expand(c.in)
			if err == nil {
				t.Fatalf("Expand(%q) expected error, got nil", c.in)
			}
			if !strings.Contains(err.Error(), c.wantSub) {
				t.Errorf("Expand(%q) error = %q, want substring %q", c.in, err, c.wantSub)
			}
		})
	}
}

func TestCheckFilters(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		wantErr bool
	}{
		{"no tokens", "/api/v3/movie", false},
		{"raw token", "/movie/{arg.0}", false},
		{"query filter", "term={arg0|query}", false},
		{"chained filters", "/r/{arg0|path|path}", false},
		{"JSON body", `{"a":"{arg0|query}","b":{"c":1}}`, false},
		{"unclosed brace", "{arg0|query", false},
		{"typo filter", "term={arg0|qurey}", true},
		{"typo after a valid token", "{arg0|path}/{arg1|paht}", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := CheckFilters(c.in)
			if (err != nil) != c.wantErr {
				t.Errorf("CheckFilters(%q) err = %v, wantErr %v", c.in, err, c.wantErr)
			}
		})
	}
}

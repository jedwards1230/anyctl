// Package template expands the small {token} grammar used in manifests for
// requests: {secret.X} resolves a credential, {env.X} reads an env var, {arg.N}
// and {argN} read a positional arg, and a bare {name} reads a service var.
//
// Substitution is raw by default. A token may carry one or more encoding
// filters after a "|": {arg0|query} query-escapes the value (url.QueryEscape —
// space→"+", "&"/"="/":" percent-encoded) for a query-string value, and
// {arg0|path} path-escapes it (url.PathEscape — "/"→"%2F") for a single path
// segment. Filters apply left to right, so {arg0|path|path} double-encodes.
// Raw stays the default because passthrough commands rely on it (a
// path: "{arg.0}" that takes a whole multi-segment API path, a query: "{arg1}"
// that takes a whole query string).
//
// This is deliberately NOT a programming language — it is one-level substitution
// only (the plan's "one templating grammar for requests"; jq is the separate
// data grammar). The filter set is closed: an unknown token or filter is an
// error so typos surface loudly.
package template

import (
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// filters is the closed set of encoding filters a token may carry after "|".
var filters = map[string]func(string) string{
	"query": url.QueryEscape,
	"path":  url.PathEscape,
}

// FilterNames returns the supported filter names, sorted (for docs/errors).
func FilterNames() []string {
	names := make([]string, 0, len(filters))
	for n := range filters {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Resolver lazily resolves a named secret to its value. Implemented by the
// secret package; injected so template stays dependency-free.
type Resolver interface {
	Secret(name string) (string, error)
}

// Env is the substitution context for one command invocation.
type Env struct {
	Vars    map[string]string   // service vars (host, …)
	Args    []string            // positional CLI args
	Secrets Resolver            // may be nil if the template uses no secrets
	Getenv  func(string) string // env lookup; defaults to os.Getenv when nil
}

// tokenRe matches a well-formed template token: an identifier with optional
// dotted/dashed segments (secret.api_key, env.HOST, arg.0, host), optionally
// followed by "|filter" segments (arg0|query). JSON object braces never match
// (they contain quotes, colons, or nested braces), so a JSON body passes
// through untouched without escaping.
var tokenRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*(\|[A-Za-z_][A-Za-z0-9_]*)*$`)

// argTokenRe matches exactly a positional-arg token: arg<digits> or arg.<digits>
// (e.g. arg0, arg.12). A var named "args", "argument", or "arg_region" does NOT
// match, so it resolves as a service var instead of erroring as a bad arg index.
var argTokenRe = regexp.MustCompile(`^arg\.?(\d+)$`)

// Expand replaces every {token} in s where the content is a well-formed token.
// A "{" that does not open a valid token (e.g. a JSON brace) is emitted
// literally. It returns an error on an unknown well-formed token or a failed
// secret resolution.
func (e Env) Expand(s string) (string, error) {
	getenv := e.Getenv
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	return replaceTokens(s, func(token string) (string, error) {
		name, chain, _ := strings.Cut(token, "|")
		val, err := e.resolveToken(name, getenv)
		if err != nil {
			return "", err
		}
		return filterToken(token, chain, val)
	})
}

// Redacted stands in for a secret value in previews and diagnostics.
const Redacted = "<redacted>"

// Preview expands s for display, resolving no credential: {arg.N} and {var}
// expand as in Expand, {secret.X} becomes Redacted without consulting the
// resolver, and {env.X} stays as written, since an env var may hold a credential
// and nothing marks which ones do.
func (e Env) Preview(s string) (string, error) {
	return replaceTokens(s, func(token string) (string, error) {
		name, chain, _ := strings.Cut(token, "|")
		shown := ""
		switch {
		case strings.HasPrefix(name, "secret."):
			shown = Redacted
		case strings.HasPrefix(name, "env."):
			shown = "{" + token + "}"
		default:
			val, err := e.resolveToken(name, nil)
			if err != nil {
				return "", err
			}
			return filterToken(token, chain, val)
		}
		// Shown unfiltered, but a bad filter still errors as it would for real.
		if _, err := filterToken(token, chain, ""); err != nil {
			return "", err
		}
		return shown, nil
	})
}

// replaceTokens rewrites every well-formed {token} in s with resolve(token) and
// copies everything else through. It makes one pass: a replacement value is
// never scanned for tokens itself.
func replaceTokens(s string, resolve func(token string) (string, error)) (string, error) {
	var b strings.Builder
	for i := 0; i < len(s); {
		c := s[i]
		if c != '{' {
			b.WriteByte(c)
			i++
			continue
		}
		j := strings.IndexByte(s[i:], '}')
		if j < 0 {
			// No closing brace at all — rest is literal.
			b.WriteString(s[i:])
			break
		}
		token := s[i+1 : i+j]
		if !tokenRe.MatchString(token) {
			// Not a template token (JSON brace, etc.) — emit "{" literally and
			// rescan from the next char so nested braces are handled.
			b.WriteByte('{')
			i++
			continue
		}
		val, err := resolve(token)
		if err != nil {
			return "", err
		}
		b.WriteString(val)
		i += j + 1
	}
	return b.String(), nil
}

// filterToken applies a token's "|"-separated filter chain ("" = none) to val.
func filterToken(token, chain, val string) (string, error) {
	if chain == "" {
		return val, nil
	}
	val, err := applyFilters(val, strings.Split(chain, "|"))
	if err != nil {
		return "", fmt.Errorf("template token {%s}: %w", token, err)
	}
	return val, nil
}

// applyFilters runs val through each named filter, left to right.
func applyFilters(val string, names []string) (string, error) {
	for _, n := range names {
		f, ok := filters[n]
		if !ok {
			return "", fmt.Errorf("unknown filter %q (supported: %s)", n, strings.Join(FilterNames(), ", "))
		}
		val = f(val)
	}
	return val, nil
}

// CheckFilters statically validates every filter used in s's well-formed
// tokens, without resolving anything — so `anyctl lint` rejects a typo like
// {arg0|qurey} before it fails at call time.
func CheckFilters(s string) error {
	for i := 0; i < len(s); i++ {
		if s[i] != '{' {
			continue
		}
		j := strings.IndexByte(s[i:], '}')
		if j < 0 {
			return nil
		}
		token := s[i+1 : i+j]
		if !tokenRe.MatchString(token) {
			continue
		}
		if _, chain, ok := strings.Cut(token, "|"); ok {
			if _, err := applyFilters("", strings.Split(chain, "|")); err != nil {
				return fmt.Errorf("template token {%s}: %w", token, err)
			}
		}
		i += j
	}
	return nil
}

func (e Env) resolveToken(token string, getenv func(string) string) (string, error) {
	switch {
	case strings.HasPrefix(token, "secret."):
		name := token[len("secret."):]
		if e.Secrets == nil {
			return "", fmt.Errorf("template references {secret.%s} but no secret resolver is configured", name)
		}
		return e.Secrets.Secret(name)
	case strings.HasPrefix(token, "env."):
		return getenv(token[len("env."):]), nil
	default:
		// Positional arg: arg<digits> or arg.<digits> only. Anything else with an
		// "arg" prefix (args, argument, arg_region) falls through to var lookup.
		if m := argTokenRe.FindStringSubmatch(token); m != nil {
			return e.arg(m[1])
		}
		if v, ok := e.Vars[token]; ok {
			return v, nil
		}
		return "", fmt.Errorf("unknown template token {%s}", token)
	}
}

func (e Env) arg(idx string) (string, error) {
	n, err := strconv.Atoi(idx)
	if err != nil {
		return "", fmt.Errorf("invalid arg index in {arg%s}", idx)
	}
	if n < 0 || n >= len(e.Args) {
		return "", fmt.Errorf("template references {arg%d} but only %d args were given", n, len(e.Args))
	}
	return e.Args[n], nil
}

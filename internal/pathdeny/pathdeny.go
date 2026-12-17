// Package pathdeny implements the manifest `deny:` rules: glob patterns over
// request paths that anyctl refuses to send. It is a leaf package (no manifest
// import) so the manifest validator, the engine and the exit-code classifier can
// all share one matcher and one error type.
//
// Matching is done on a NORMALIZED request path, so the obvious spellings of a
// denied path cannot slip past a rule:
//
//   - the query string and fragment are dropped (cut at the first raw ? or #);
//   - percent-encoding is decoded repeatedly until stable (so %2F, %2e%2e and a
//     double-encoded %252F all collapse to the bytes a server would route on);
//   - a backslash is treated as a slash;
//   - duplicate slashes collapse, . and .. segments resolve (.. clamps at the
//     root), and a trailing slash is removed.
//
// Patterns are written in that normalized form and are matched segment by
// segment: a literal segment matches itself, `*` inside a segment matches any
// run of characters within that one segment (`/Auth/*`, `/Items/*.json`), and a
// segment that is exactly `**` matches zero or more whole segments
// (`/Auth/Keys/**` matches /Auth/Keys and everything below it).
//
// Matching is case-INSENSITIVE by default: many backends (ASP.NET, so Jellyfin,
// Emby and the *arr apps) route case-insensitively, and a deny rule a client can
// bypass by asking for /auth/keys is no rule at all. Over-matching a case variant
// on a case-sensitive server only refuses a path the author already named. A
// rule can opt into exact-case matching with CaseSensitive.
package pathdeny

import (
	"fmt"
	"net/url"
	"path"
	"strings"
)

// maxDecodeRounds bounds the repeated percent-decoding. Real paths are decoded
// once by a server; a few extra rounds defeat double/triple encoding without
// looping on adversarial input.
const maxDecodeRounds = 8

// Normalize returns the canonical form of a request path used for matching (see
// the package doc). It never fails: an invalid percent-escape stops decoding
// and is matched literally, since the HTTP client would refuse to build such a
// URL anyway.
func Normalize(p string) string {
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	for range maxDecodeRounds {
		d, err := url.PathUnescape(p)
		if err != nil || d == p {
			break
		}
		p = d
	}
	p = strings.ReplaceAll(p, `\`, "/")
	return path.Clean("/" + p)
}

// Pattern is one compiled deny path glob.
type Pattern struct {
	raw      string
	segments []string // pattern segments; nil for the root pattern "/"
}

// String returns the pattern as written.
func (p Pattern) String() string { return p.raw }

// Compile validates a deny path pattern and compiles it. A pattern must be an
// absolute path in normalized form (leading /, no empty, . or .. segments, no
// trailing slash), must not carry a query string, fragment, percent-escape,
// backslash or template braces (matching runs on the decoded, query-less path,
// so any of those could never match), and may use `*` within a segment or `**`
// as a whole segment.
func Compile(raw string) (Pattern, error) {
	if raw == "" {
		return Pattern{}, fmt.Errorf("empty path pattern")
	}
	if !strings.HasPrefix(raw, "/") {
		return Pattern{}, fmt.Errorf("path pattern %q must start with /", raw)
	}
	if i := strings.IndexAny(raw, "?#%\\{}"); i >= 0 {
		return Pattern{}, fmt.Errorf("path pattern %q: character %q is not allowed (patterns match the decoded path without its query string; use * for a variable segment)", raw, raw[i])
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return Pattern{}, fmt.Errorf("path pattern %q contains a control character", raw)
		}
	}
	if raw == "/" {
		return Pattern{raw: raw}, nil
	}
	if strings.HasSuffix(raw, "/") {
		return Pattern{}, fmt.Errorf("path pattern %q must not end with / (write %q; use %q to also match everything below it)", raw, strings.TrimRight(raw, "/"), strings.TrimRight(raw, "/")+"/**")
	}
	segs := strings.Split(raw[1:], "/")
	for _, s := range segs {
		switch {
		case s == "":
			return Pattern{}, fmt.Errorf("path pattern %q has an empty segment (//)", raw)
		case s == "." || s == "..":
			return Pattern{}, fmt.Errorf("path pattern %q has a %q segment; write the resolved path", raw, s)
		case strings.Contains(s, "**") && s != "**":
			return Pattern{}, fmt.Errorf("path pattern %q: ** must be a whole segment (use * to match within a segment)", raw)
		}
	}
	return Pattern{raw: raw, segments: segs}, nil
}

// Match reports whether the NORMALIZED path p (see Normalize) matches the
// pattern. caseSensitive selects exact-case comparison.
func (pt Pattern) Match(p string, caseSensitive bool) bool {
	pat := pt.segments
	var subj []string
	if p != "/" {
		subj = strings.Split(strings.TrimPrefix(p, "/"), "/")
	}
	if !caseSensitive {
		pat = lowerAll(pat)
		subj = lowerAll(subj)
	}
	return matchSegments(pat, subj)
}

func lowerAll(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = strings.ToLower(s)
	}
	return out
}

// matchSegments matches pattern segments against path segments, with ** as
// zero-or-more whole segments.
func matchSegments(pat, subj []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			rest := pat[1:]
			for i := 0; i <= len(subj); i++ {
				if matchSegments(rest, subj[i:]) {
					return true
				}
			}
			return false
		}
		if len(subj) == 0 || !matchSegment(pat[0], subj[0]) {
			return false
		}
		pat, subj = pat[1:], subj[1:]
	}
	return len(subj) == 0
}

// matchSegment matches one segment where * is any (possibly empty) run of
// characters. Classic greedy wildcard match with single backtrack point.
func matchSegment(pat, s string) bool {
	pi, si := 0, 0
	star, mark := -1, 0
	for si < len(s) {
		switch {
		case pi < len(pat) && pat[pi] == '*':
			star, mark = pi, si
			pi++
		case pi < len(pat) && pat[pi] == s[si]:
			pi++
			si++
		case star >= 0:
			pi = star + 1
			mark++
			si = mark
		default:
			return false
		}
	}
	for pi < len(pat) && pat[pi] == '*' {
		pi++
	}
	return pi == len(pat)
}

// Rule is one compiled deny rule: a request is refused when its method is in
// Methods (empty = every method) and its normalized path matches any Pattern.
type Rule struct {
	Methods       map[string]bool // upper-case; nil/empty = all methods
	Patterns      []Pattern
	Reason        string
	CaseSensitive bool
}

// CompileMethods validates and upper-cases a rule's method list. An empty list
// or one containing "*" means every method (nil map). A method must be an HTTP
// token of letters only.
func CompileMethods(methods []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, m := range methods {
		if m == "*" {
			return nil, nil
		}
		if m == "" {
			return nil, fmt.Errorf("empty method")
		}
		for _, r := range m {
			if (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') {
				return nil, fmt.Errorf("method %q is not an HTTP method name", m)
			}
		}
		out[strings.ToUpper(m)] = true
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// Check returns a *DeniedError for the first rule that refuses method + rawPath,
// or nil when the request is allowed. rawPath is the request path relative to
// the service's base URL, after template expansion; it is normalized here.
func Check(rules []Rule, method, rawPath string) error {
	if len(rules) == 0 {
		return nil
	}
	m := strings.ToUpper(method)
	if m == "" {
		m = "GET"
	}
	norm := Normalize(rawPath)
	for _, r := range rules {
		if len(r.Methods) > 0 && !r.Methods[m] {
			continue
		}
		for _, p := range r.Patterns {
			if p.Match(norm, r.CaseSensitive) {
				return &DeniedError{Method: m, Path: norm, Pattern: p.String(), Reason: r.Reason}
			}
		}
	}
	return nil
}

// DeniedError reports a request refused by a manifest deny rule. It is a
// distinct error class (exit 7, MCP class "denied") so a caller can tell a
// policy refusal from an upstream failure: nothing was sent.
type DeniedError struct {
	Method  string // upper-case HTTP method
	Path    string // normalized request path
	Pattern string // the matching pattern, as written
	Reason  string // the rule's reason (may be empty)
}

func (e *DeniedError) Error() string {
	msg := fmt.Sprintf("request denied by manifest deny rule: %s %s matches %q (nothing was sent)", e.Method, e.Path, e.Pattern)
	if e.Reason != "" {
		msg += ": " + e.Reason
	}
	return msg
}

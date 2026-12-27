// Package agentsafety consolidates anyctl's agent-safety machinery — secret
// scrubbing, dry-run preview rendering, the exit-code taxonomy + classifier,
// the tool-annotation policy, and mutation audit logging — into one SDK-light
// package shared by the engine, the CLI, and the MCP server.
//
// It is deliberately unopinionated: it renders, classifies, and records, but it
// gates nothing. Write-confirmation, elicitation, and read-only enforcement are
// NOT part of this package (see AGENTS.md's "unopinionated executor" principle).
//
// Import layering: agentsafety may import transport/secret/manifest/command and
// the MCP SDK, but none of engine/cli/mcpserver — those import agentsafety.
package agentsafety

import (
	"strings"

	"github.com/jedwards1230/anyctl/internal/template"
)

// Scrubber replaces known secret values with <redacted> anywhere they appear in
// a diagnostic string. It is built from a snapshot of resolved secret values and
// threaded into the transport layer so verbose output, error strings, and (via
// those) span errors never echo a live credential — even when the secret lands
// in a URL query param (e.g. ?apikey={secret.X}), not just a redactable header.
//
// Field-position-agnostic by design: it matches on the value, so it does not
// matter which part of the request carried the secret.
type Scrubber struct {
	values []string // deduped, non-empty
}

// NewScrubber builds a Scrubber from secret values. It dedupes and drops
// empties. A scrubber built from no usable values is the identity transform.
func NewScrubber(values []string) *Scrubber {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, v := range values {
		if v == "" {
			continue // never blanket-replace on an empty value
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return &Scrubber{values: out}
}

// Scrub replaces every occurrence of a known secret value with <redacted>,
// however the value was escaped (see matchEscaped). Occurrences that overlap,
// of one secret or of several, collapse into one placeholder, so no fragment of
// either survives. A nil/empty scrubber (or empty text) returns the input
// unchanged. Never panics.
func (s *Scrubber) Scrub(text string) string {
	if s == nil || len(s.values) == 0 || text == "" {
		return text
	}
	var b strings.Builder
	pos := 0 // text[:pos] has been written or redacted
	for i := range len(text) {
		end := s.longestMatch(text, i)
		if end < 0 {
			continue
		}
		if i >= pos {
			b.WriteString(text[pos:i])
			b.WriteString(template.Redacted)
		}
		pos = max(pos, end)
	}
	if pos == 0 {
		return text
	}
	b.WriteString(text[pos:])
	return b.String()
}

// longestMatch returns the furthest end of any secret occurring at text[i], or
// -1. An error body can be megabytes, so it first rules out bytes that can't
// start an occurrence.
func (s *Scrubber) longestMatch(text string, i int) int {
	end := -1
	t := text[i]
	for _, v := range s.values {
		if t == v[0] || t == '%' || t == '\\' || (t == '+' && v[0] == ' ') {
			end = max(end, matchEscaped(text, i, v))
		}
	}
	return end
}

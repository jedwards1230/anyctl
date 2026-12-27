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
	"sort"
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
	type span struct{ start, end int }
	var spans []span
	for _, v := range s.values {
		for i := range len(text) {
			if end := matchEscaped(text, i, v); end > 0 {
				spans = append(spans, span{i, end})
			}
		}
	}
	if len(spans) == 0 {
		return text
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })

	var b strings.Builder
	pos, cur := 0, spans[0]
	flush := func() {
		b.WriteString(text[pos:cur.start])
		b.WriteString(template.Redacted)
		pos = cur.end
	}
	for _, sp := range spans[1:] {
		if sp.start < cur.end {
			cur.end = max(cur.end, sp.end)
			continue
		}
		flush()
		cur = sp
	}
	flush()
	b.WriteString(text[pos:])
	return b.String()
}

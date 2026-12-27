package agentsafety

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// matchEscaped reports where an occurrence of secret starting at text[start]
// ends, or -1 when there is none. Each character may appear verbatim or escaped,
// independently of its neighbours:
//
//   - percent-encoded, in either hex case and nested to any depth (%2F, %252f),
//     with a space also written as "+", or as %2B once that "+" is encoded again;
//   - backslash-escaped, as strconv.Quote and JSON write it (\", \n, \u00e9),
//     including a quoted string quoted again (\\\", \\n).
//
// Matching per character instead of comparing against a list of encoded copies
// matters because the text's escaping is not ours to choose: net/url escapes
// only some characters when it prints a URL, *url.Error quotes the result, and a
// server may echo a credential back in its own style.
func matchEscaped(text string, start int, secret string) int {
	// Anything but "%" and "\\" has a single reading, so walk it without tracking
	// candidates. This keeps large bodies cheap.
	for len(secret) > 0 && start < len(text) && text[start] != '%' && text[start] != '\\' {
		if text[start] != secret[0] && (text[start] != '+' || secret[0] != ' ') {
			return -1
		}
		start, secret = start+1, secret[1:]
	}
	// More than one end is possible (%2541 is both "%41" and, decoded twice,
	// "A"), so track every candidate. In practice there is one.
	ends := []int{start}
	for len(secret) > 0 {
		r, size := utf8.DecodeRuneInString(secret)
		var next []int
		for _, p := range ends {
			next = appendRuneEnds(next, text, p, r, secret[:size])
		}
		if len(next) == 0 {
			return -1
		}
		slices.Sort(next)
		ends = slices.Compact(next)
		secret = secret[size:]
	}
	return ends[len(ends)-1]
}

// appendRuneEnds appends every position where an escaped form of one character
// starting at text[p] ends. raw is the character's bytes, which percent-encoding
// treats one by one; r is the whole character, which \u escapes treat as one.
func appendRuneEnds(dst []int, text string, p int, r rune, raw string) []int {
	if p >= len(text) {
		return dst
	}
	if text[p] == '\\' && (r != utf8.RuneError || len(raw) > 1) {
		if end := matchUnicodeEscape(text, p, r); end > 0 {
			dst = append(dst, end)
		}
	}
	ends := []int{p}
	for i := range len(raw) {
		var next []int
		for _, q := range ends {
			next = appendByteEnds(next, text, q, raw[i])
		}
		ends = next
	}
	return append(dst, ends...)
}

// appendByteEnds is appendRuneEnds for a single byte.
func appendByteEnds(dst []int, text string, p int, c byte) []int {
	if p >= len(text) {
		return dst
	}
	if text[p] == c || (c == ' ' && text[p] == '+') {
		dst = append(dst, p+1)
	}
	switch text[p] {
	case '%':
		// Each "25" is an encoded "%", i.e. one more level of nesting.
		for q := p + 1; ; q += 2 {
			if b, ok := hexValue(text, q, 2); ok && (b == uint64(c) || (c == ' ' && b == '+')) {
				dst = append(dst, q+2)
			}
			if !strings.HasPrefix(text[min(q, len(text)):], "25") {
				break
			}
		}
	case '\\':
		run := backslashRun(text, p)
		if c == '\\' {
			for end := p + 2; end <= p+run; end++ {
				dst = append(dst, end)
			}
		}
		q := p + run
		if q >= len(text) {
			break
		}
		n := text[q]
		if i := strings.IndexByte("abfnrtv", n); i >= 0 && "\a\b\f\n\r\t\v"[i] == c {
			dst = append(dst, q+1)
		}
		if n == c && strings.IndexByte("\"'/", c) >= 0 {
			dst = append(dst, q+1)
		}
		if b, ok := hexValue(text, q+1, 2); ok && n == 'x' && b == uint64(c) {
			dst = append(dst, q+3)
		}
	}
	return dst
}

// maxBackslashRun covers three levels of quoting, and bounds the work done on a
// long run of backslashes.
const maxBackslashRun = 8

// backslashRun counts the backslashes at text[p:], up to maxBackslashRun. Quoting
// an already quoted string doubles them, so an escape may start with several.
func backslashRun(text string, p int) int {
	n := 0
	for n < maxBackslashRun && p+n < len(text) && text[p+n] == '\\' {
		n++
	}
	return n
}

// matchUnicodeEscape matches r written as \uXXXX, a \uXXXX\uXXXX surrogate pair,
// or \UXXXXXXXX at text[p], returning the end or -1.
func matchUnicodeEscape(text string, p int, r rune) int {
	if q := p + backslashRun(text, p); q > p && strings.HasPrefix(text[q:], "U") {
		if v, ok := hexValue(text, q+1, 8); ok && v == uint64(r) { //nolint:gosec // G115: r is a decoded, non-negative rune
			return q + 9
		}
		return -1
	}
	for _, u := range utf16.AppendRune(nil, r) {
		q := p + backslashRun(text, p)
		if q == p || !strings.HasPrefix(text[q:], "u") {
			return -1
		}
		if v, ok := hexValue(text, q+1, 4); !ok || v != uint64(u) {
			return -1
		}
		p = q + 5
	}
	return p
}

// hexValue parses the n hex digits at text[p:].
func hexValue(text string, p, n int) (uint64, bool) {
	if p+n > len(text) {
		return 0, false
	}
	v, err := strconv.ParseUint(text[p:p+n], 16, 32)
	return v, err == nil
}

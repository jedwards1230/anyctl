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
//     with a space also written as "+";
//   - backslash-escaped, as strconv.Quote and JSON write it (\", \n, \u00e9).
//
// Matching per character instead of comparing against a list of encoded copies
// matters because the text's escaping is not ours to choose: net/url escapes
// only some characters when it prints a URL, *url.Error quotes the result, and a
// server may echo a credential back in its own style.
func matchEscaped(text string, start int, secret string) int {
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
		if p+1 >= len(text) {
			break
		}
		n := text[p+1]
		if i := strings.IndexByte("abfnrtv", n); i >= 0 && "\a\b\f\n\r\t\v"[i] == c {
			dst = append(dst, p+2)
		}
		if n == c && strings.IndexByte("\"'\\/", c) >= 0 {
			dst = append(dst, p+2)
		}
		if b, ok := hexValue(text, p+2, 2); ok && n == 'x' && b == uint64(c) {
			dst = append(dst, p+4)
		}
	}
	return dst
}

// matchUnicodeEscape matches r written as \uXXXX, a \uXXXX\uXXXX surrogate pair,
// or \UXXXXXXXX at text[p], returning the end or -1.
func matchUnicodeEscape(text string, p int, r rune) int {
	if strings.HasPrefix(text[p:], `\U`) {
		if v, ok := hexValue(text, p+2, 8); ok && v == uint64(r) { //nolint:gosec // G115: r is a decoded, non-negative rune
			return p + 10
		}
		return -1
	}
	units := utf16.AppendRune(nil, r)
	for _, u := range units {
		if !strings.HasPrefix(text[min(p, len(text)):], `\u`) {
			return -1
		}
		if v, ok := hexValue(text, p+2, 4); !ok || v != uint64(u) {
			return -1
		}
		p += 6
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

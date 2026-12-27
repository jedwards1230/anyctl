package agentsafety

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func TestScrubberLongestFirst(t *testing.T) {
	// "abc" is a substring of "abcdef"; longest-first ordering must redact the
	// long value before the short one can fragment it.
	s := NewScrubber([]string{"abc", "abcdef"})
	got := s.Scrub("x abcdef y abc z")
	want := "x <redacted> y <redacted> z"
	if got != want {
		t.Fatalf("Scrub = %q, want %q", got, want)
	}
}

func TestScrubberSubstringNotPreempted(t *testing.T) {
	// The short secret must not pre-empt the longer one mid-string.
	s := NewScrubber([]string{"key", "supersecretkey"})
	if got := s.Scrub("token=supersecretkey"); got != "token=<redacted>" {
		t.Fatalf("Scrub = %q, want token=<redacted>", got)
	}
}

func TestScrubberInURLAndJSON(t *testing.T) {
	s := NewScrubber([]string{"S3CR3T"})
	url := s.Scrub("https://h/api?apikey=S3CR3T&x=1")
	if url != "https://h/api?apikey=<redacted>&x=1" {
		t.Fatalf("url scrub = %q", url)
	}
	js := s.Scrub(`{"token":"S3CR3T"}`)
	if js != `{"token":"<redacted>"}` {
		t.Fatalf("json scrub = %q", js)
	}
}

func TestScrubberEmptyAndNilIdentity(t *testing.T) {
	if got := (*Scrubber)(nil).Scrub("hello"); got != "hello" {
		t.Fatalf("nil scrubber changed text: %q", got)
	}
	if got := NewScrubber(nil).Scrub("hello"); got != "hello" {
		t.Fatalf("empty scrubber changed text: %q", got)
	}
	if got := NewScrubber([]string{"", ""}).Scrub("hello"); got != "hello" {
		t.Fatalf("scrubber built from empty values changed text: %q", got)
	}
}

func TestScrubberEmptyValueNeverBlanketReplaces(t *testing.T) {
	// A "" value must never cause a blanket replacement between every character.
	s := NewScrubber([]string{"", "real"})
	if got := s.Scrub("a real b"); got != "a <redacted> b" {
		t.Fatalf("Scrub = %q, want a <redacted> b", got)
	}
}

func TestScrubberDedupe(t *testing.T) {
	s := NewScrubber([]string{"dup", "dup", "dup"})
	if len(s.values) != 1 {
		t.Fatalf("values = %v, want one deduped entry", s.values)
	}
	if got := s.Scrub("dup dup"); got != "<redacted> <redacted>" {
		t.Fatalf("Scrub = %q", got)
	}
}

// TestScrubberEncodedForms proves a secret templated through an encoding filter
// ({secret.X|query}, {secret.X|path}, chained) is still scrubbed from a logged
// URL, where it appears percent-encoded rather than verbatim.
func TestScrubberEncodedForms(t *testing.T) {
	s := NewScrubber([]string{"a b/c&d"})
	cases := []struct {
		name, in, want string
	}{
		{"verbatim", "x=a b/c&d", "x=<redacted>"},
		{"query-escaped", "https://h/api?key=a+b%2Fc%26d&x=1", "https://h/api?key=<redacted>&x=1"},
		{"path-escaped", "https://h/t/a%20b%2Fc&d/x", "https://h/t/<redacted>/x"},
		{"double path-escaped", "https://h/t/a%2520b%252Fc&d/x", "https://h/t/<redacted>/x"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := s.Scrub(c.in); got != c.want {
				t.Errorf("Scrub(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

// TestScrubberReencodedForms covers encodings nobody asked for: net/url escapes
// a raw value when it prints a URL (keeping "/" in a path), a server may use
// lowercase hex, and %q or JSON escapes quotes and backslashes.
func TestScrubberReencodedForms(t *testing.T) {
	const secret = `a/b "c"\d+é😀%41`
	s := NewScrubber([]string{secret})
	u := &url.URL{Scheme: "https", Host: "h", Path: "/t/" + secret}
	j, _ := json.Marshal(map[string]string{"k": secret})
	for name, in := range map[string]string{
		"url path":      u.String(),
		"lowercase hex": "x=" + strings.ToLower(url.QueryEscape(secret)),
		"triple":        "x=" + url.QueryEscape(url.QueryEscape(url.QueryEscape(secret))),
		"quoted":        fmt.Sprintf("Get %q: refused", "https://h/?k="+secret),
		"json":          string(j),
		"ascii quoted":  strconv.QuoteToASCII(secret),
		"json in json":  strconv.Quote(string(j)),
		"quoted thrice": strconv.Quote(strconv.Quote(strconv.QuoteToASCII(secret))),
		"\\u in json":   strconv.Quote(`a/b \"c\"\\d+\u00e9\ud83d\ude00%41`),
	} {
		got := s.Scrub(in)
		if !strings.Contains(got, "<redacted>") || strings.Contains(got, "41") {
			t.Errorf("%s: Scrub(%q) = %q", name, in, got)
		}
	}
	// A space form-encoded as "+", then encoded again inside another URL.
	if got := NewScrubber([]string{"p q"}).Scrub("next=%3Fk%3Dp%2Bq"); got != "next=%3Fk%3D<redacted>" {
		t.Errorf("nested form encoding: %q", got)
	}
	if got := s.Scrub("a/b unrelated %41"); got != "a/b unrelated %41" {
		t.Errorf("partial match was scrubbed: %q", got)
	}
}

// TestScrubberOverlappingSecrets proves neither of two overlapping secrets
// leaves a fragment behind, and a secret never matches inside a placeholder.
func TestScrubberOverlappingSecrets(t *testing.T) {
	if got := NewScrubber([]string{"abcd", "cdefg"}).Scrub("x abcdefg y"); got != "x <redacted> y" {
		t.Errorf("overlap = %q", got)
	}
	if got := NewScrubber([]string{"longsecret", "red"}).Scrub("longsecret"); got != "<redacted>" {
		t.Errorf("placeholder rewritten: %q", got)
	}
}

// BenchmarkScrubberLargeBody covers the worst realistic input: a large error
// body made of the secret's own first character, and one full of matches.
func BenchmarkScrubberLargeBody(b *testing.B) {
	s := NewScrubber([]string{"aab1", "s3cret/value"})
	for name, in := range map[string]string{
		"near misses": strings.Repeat("a", 1<<20),
		"plain text":  strings.Repeat("lorem ipsum ", 1<<20/12),
		"all matches": strings.Repeat("aab1", 1<<18),
	} {
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(in)))
			b.ReportAllocs()
			for b.Loop() {
				s.Scrub(in)
			}
		})
	}
}

package views

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestResultHTMLEmbeddedDefault proves the embedded copy is served when
// ANYCTL_VIEWS_DIR is unset, and that it is non-empty, well-formed-enough
// stub HTML.
func TestResultHTMLEmbeddedDefault(t *testing.T) {
	t.Setenv("ANYCTL_VIEWS_DIR", "")
	got := string(ResultHTML())
	if got == "" {
		t.Fatal("ResultHTML() returned empty bytes")
	}
	if !strings.Contains(got, "<html") {
		t.Errorf("ResultHTML() = %q, want it to contain <html", got)
	}
}

// TestResultHTMLViewsDirOverride proves ANYCTL_VIEWS_DIR, when set and
// readable, overrides the embedded copy — the dev loop for iterating on
// views/ without a Go rebuild.
func TestResultHTMLViewsDirOverride(t *testing.T) {
	dir := t.TempDir()
	want := "<!doctype html><html><body>override</body></html>"
	if err := os.WriteFile(filepath.Join(dir, "result.html"), []byte(want), 0o644); err != nil {
		t.Fatalf("write override result.html: %v", err)
	}
	t.Setenv("ANYCTL_VIEWS_DIR", dir)

	got := string(ResultHTML())
	if got != want {
		t.Errorf("ResultHTML() = %q, want override %q", got, want)
	}
}

// TestResultHTMLViewsDirMissingFileFallsBack proves an unreadable override
// (dir set but no result.html in it) falls back to the embedded copy rather
// than erroring or serving an empty body.
func TestResultHTMLViewsDirMissingFileFallsBack(t *testing.T) {
	t.Setenv("ANYCTL_VIEWS_DIR", t.TempDir()) // empty dir, no result.html
	got := string(ResultHTML())
	if got != string(embeddedResultHTML) {
		t.Errorf("ResultHTML() with missing override file = %q, want embedded fallback", got)
	}
}

// TestResultHTMLLayoutIndependentOfFrame guards the shipped CSS against sizing
// the View from its own iframe. Hosts size the frame to the content, so a
// viewport-height unit clips the content to the frame's starting height, and a
// safe-area inset used as the whole padding removes it when the host reports 0.
func TestResultHTMLLayoutIndependentOfFrame(t *testing.T) {
	var css strings.Builder
	for _, m := range regexp.MustCompile(`(?s)<style[^>]*>(.*?)</style>`).FindAllSubmatch(embeddedResultHTML, -1) {
		css.Write(m[1])
	}
	if css.Len() == 0 {
		t.Fatal("no <style> block found in embedded result.html")
	}

	if got := regexp.MustCompile(`[\d.]+(?:[sld]?v(?:h|b|min|max))\b`).FindAllString(css.String(), -1); len(got) > 0 {
		t.Errorf("CSS uses viewport-height units %q, want heights that do not depend on the frame", got)
	}

	for _, side := range []string{"top", "right", "bottom", "left"} {
		t.Run("safe area "+side, func(t *testing.T) {
			added := regexp.MustCompile(`calc\([1-9]\d*px \+ var\(--lc-safe-` + side + `,\s*0(?:px)?\)\)`)
			if !added.MatchString(css.String()) {
				t.Errorf("--lc-safe-%s is not added to a base padding", side)
			}
		})
	}
}

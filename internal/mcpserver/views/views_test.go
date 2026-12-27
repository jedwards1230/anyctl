package views

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// pages are the built Views and what serves them.
var pages = map[string]struct {
	embedded []byte
	serve    func() []byte
}{
	"result.html":  {embeddedResultHTML, ResultHTML},
	"confirm.html": {embeddedConfirmHTML, ConfirmHTML},
}

// TestEmbeddedDefault proves the embedded copy is served when ANYCTL_VIEWS_DIR
// is unset, or set to a directory without the page.
func TestEmbeddedDefault(t *testing.T) {
	for name, page := range pages {
		for _, dir := range []string{"", t.TempDir()} {
			t.Setenv("ANYCTL_VIEWS_DIR", dir)
			got := string(page.serve())
			if !strings.Contains(got, "<html") || got != string(page.embedded) {
				t.Errorf("%s with ANYCTL_VIEWS_DIR=%q isn't the embedded page", name, dir)
			}
		}
	}
}

// TestViewsDirOverride proves ANYCTL_VIEWS_DIR, when set and readable,
// overrides the embedded copy — the dev loop for iterating on views/ without a
// Go rebuild.
func TestViewsDirOverride(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ANYCTL_VIEWS_DIR", dir)
	for name, page := range pages {
		want := "<!doctype html><html><body>override " + name + "</body></html>"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(want), 0o644); err != nil {
			t.Fatalf("write override: %v", err)
		}
		if got := string(page.serve()); got != want {
			t.Errorf("%s = %q, want override %q", name, got, want)
		}
	}
}

func pageCSS(t *testing.T, html []byte) string {
	t.Helper()
	var css strings.Builder
	for _, m := range regexp.MustCompile(`(?s)<style[^>]*>(.*?)</style>`).FindAllSubmatch(html, -1) {
		css.Write(m[1])
	}
	if css.Len() == 0 {
		t.Fatal("no <style> block found")
	}
	return css.String()
}

// TestFallbackColoursFollowTheTheme guards the build's cssTarget: for older
// browsers the minifier rewrites light-dark() into variables that follow the
// computer's setting, so a light chat on a dark computer got dark colours.
func TestFallbackColoursFollowTheTheme(t *testing.T) {
	for name, page := range pages {
		css := pageCSS(t, page.embedded)
		if !strings.Contains(css, "light-dark(") || strings.Contains(css, "lightningcss-") {
			t.Errorf("%s: light-dark() was rewritten by the build, check build.cssTarget in views/vite.config.ts", name)
		}
	}
}

// TestLayoutIndependentOfFrame guards the shipped CSS against sizing the View
// from its own iframe. Hosts size the frame to the content, so a
// viewport-height unit clips the content to the frame's starting height, and a
// safe-area inset used as the whole padding removes it when the host reports 0.
func TestLayoutIndependentOfFrame(t *testing.T) {
	for name, page := range pages {
		css := pageCSS(t, page.embedded)
		if got := regexp.MustCompile(`[\d.]+(?:[sld]?v(?:h|b|min|max))\b`).FindAllString(css, -1); len(got) > 0 {
			t.Errorf("%s: CSS uses viewport-height units %q, want heights that do not depend on the frame", name, got)
		}
		for _, side := range []string{"top", "right", "bottom", "left"} {
			added := regexp.MustCompile(`calc\([1-9]\d*px \+ var\(--lc-safe-` + side + `,\s*0(?:px)?\)\)`)
			if !added.MatchString(css) {
				t.Errorf("%s: --lc-safe-%s is not added to a base padding", name, side)
			}
		}
	}
}

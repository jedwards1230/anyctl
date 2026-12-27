// Package views serves the MCP Apps Views, each a small built single-file
// HTML/JS bundle: result.html renders any read-tool's StructuredContent
// (table/record/tree, shape-adaptive), confirm.html shows a write before it is
// sent. The Go side never knows HTML/CSS/JS — it just embeds and serves the
// files, mirroring catalog/catalog.go's //go:embed pattern: the package is
// dependency-free so it can be imported by mcpserver without pulling anything
// else in.
//
// The HTML is built from the separate views/ TS/Vite project at the repo
// root (see views/README.md) and committed here so `go build` never needs
// npm. ANYCTL_VIEWS_DIR overrides the embedded copy with a live file from disk
// — mirrors ANYCTL_CONFIG_DIR — for iterating on views/ without a Go rebuild.
package views

import (
	_ "embed"
	"os"
	"path/filepath"

	"github.com/jedwards1230/anyctl/internal/brand"
)

// ResultMIMEType is the MIME type advertised for the ui://anyctl/result
// resource: the ext-apps SDK's RESOURCE_MIME_TYPE constant
// (@modelcontextprotocol/ext-apps/server, see views/README.md), confirmed
// against the cloned SDK source. An MCP Apps host gates UI rendering on this
// exact value.
const ResultMIMEType = "text/html;profile=mcp-app"

//go:embed result.html
var embeddedResultHTML []byte

//go:embed confirm.html
var embeddedConfirmHTML []byte

// ResultHTML returns the built single-file result-View HTML: the contents of
// ANYCTL_VIEWS_DIR/result.html when that env var is set and the file is
// readable, otherwise the embedded copy. Read once per call so a server rebuilt
// with the override set always picks up the latest build on disk without a Go
// rebuild; BuildServer calls this once at server-construction time, matching
// "read at server-build time" in the dev-loop contract.
func ResultHTML() []byte { return html("result.html", embeddedResultHTML) }

// ConfirmHTML returns the built confirm View, with the same override.
func ConfirmHTML() []byte { return html("confirm.html", embeddedConfirmHTML) }

func html(name string, embedded []byte) []byte {
	if dir := os.Getenv(brand.EnvPrefix + "VIEWS_DIR"); dir != "" {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err == nil { //nolint:gosec // G703: dir is the operator-set ANYCTL_VIEWS_DIR dev-loop override, fixed filenames
			return b
		}
	}
	return embedded
}

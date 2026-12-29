package command

import (
	"reflect"
	"testing"

	"github.com/jedwards1230/anyctl/internal/manifest"
)

// TestFromManifestCarriesUI proves FromManifest threads a command's ui: block
// through verbatim (like MCPIgnore/Output), and that a command with no ui:
// block produces the zero value (manifest.UI{}), not a non-nil/non-zero one.
func TestFromManifestCarriesUI(t *testing.T) {
	ui := manifest.UI{
		View:      "table",
		Columns:   []string{"id", "name"},
		Primary:   "name",
		Badges:    map[string]string{"monitored": "bool"},
		Sort:      &manifest.UISort{By: "name", Dir: "desc"},
		Drilldown: "get_by_id",
	}
	svc := &manifest.Service{
		Name: "svc",
		Commands: map[string]manifest.Command{
			"list":  {Method: "GET", Path: "/list", UI: ui},
			"other": {Method: "GET", Path: "/other"}, // no ui: block
		},
	}

	cmds := FromManifest(svc)

	got := cmds["list"]
	if got == nil {
		t.Fatal("command \"list\" missing")
		return // ends the nil branch for staticcheck SA5011
	}
	if !reflect.DeepEqual(got.UI, ui) {
		t.Errorf("UI = %+v, want %+v", got.UI, ui)
	}

	other := cmds["other"]
	if other == nil {
		t.Fatal("command \"other\" missing")
		return // ends the nil branch for staticcheck SA5011
	}
	if !other.UI.IsZero() {
		t.Errorf("command with no ui: block should carry the zero value, got %+v", other.UI)
	}
}

// TestFromManifestPipelineWrite proves how a steps: command is classified. On
// jsonrpc-ws any step that writes makes it a write; an http pipeline keeps reading
// its own method only.
func TestFromManifestPipelineWrite(t *testing.T) {
	read, write := manifest.Step{Method: "pool.query"}, manifest.Step{Method: "pool.create"}
	fallback := manifest.Step{Method: "pool.query", OnError: &write}
	tests := []struct {
		name      string
		transport string
		cmd       manifest.Command
		want      bool
	}{
		{"ws reads", "jsonrpc-ws", manifest.Command{Steps: []manifest.Step{read, read}}, false},
		{"ws one write", "jsonrpc-ws", manifest.Command{Steps: []manifest.Step{read, write}}, true},
		{"ws write in on_error", "jsonrpc-ws", manifest.Command{Steps: []manifest.Step{fallback}}, true},
		{"ws read method can't hide a write", "jsonrpc-ws", manifest.Command{Method: "pool.query", Steps: []manifest.Step{write}}, true},
		{"ws read method, read steps", "jsonrpc-ws", manifest.Command{Method: "pool.query", Steps: []manifest.Step{read}}, false},
		{"ws write method marks a write", "jsonrpc-ws", manifest.Command{Method: "pool.create", Steps: []manifest.Step{read}}, true},
		{"http no method", "http", manifest.Command{Steps: []manifest.Step{{Method: "POST", Path: "/x"}}}, false},
		{"http method", "http", manifest.Command{Method: "POST", Steps: []manifest.Step{{Path: "/x"}}}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			svc := &manifest.Service{Transport: tc.transport, Commands: map[string]manifest.Command{"go": tc.cmd}}
			if got := FromManifest(svc)["go"].Write; got != tc.want {
				t.Errorf("Write = %v, want %v", got, tc.want)
			}
		})
	}
}

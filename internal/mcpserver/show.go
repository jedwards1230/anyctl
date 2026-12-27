package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jedwards1230/anyctl/internal/agentsafety"
	"github.com/jedwards1230/anyctl/internal/command"
	"github.com/jedwards1230/anyctl/internal/manifest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// showTools maps the read tools of one service that its show tool can run to
// their handlers.
type showTools map[string]mcp.ToolHandler

// onlyReads reports whether a command never changes anything. Write is no guide
// for a pipeline: one without a command-level method counts as a read even when
// its steps POST.
func onlyReads(c *command.Command) bool {
	if c.Write {
		return false
	}
	for i := range c.Steps {
		for s := &c.Steps[i]; s != nil; s = s.OnError {
			switch strings.ToUpper(s.Method) {
			case "", http.MethodGet, http.MethodHead:
			default:
				return false
			}
		}
	}
	return true
}

// registerShowTool adds <prefix>_show, the only tool that opens the result
// View. A host opens a linked View on every call, and the model calls the read
// tools for its own work, so those carry no link.
//
// It is per service because gateways restrict callers by tool name, and runs
// only the service's named read commands: with the generic get, whoever may use
// it could read any path.
func registerShowTool(srv *mcp.Server, svc *manifest.Service, name string, shows showTools, registered map[string]bool) {
	if len(shows) == 0 || registered[name] {
		return
	}
	names := make([]string, 0, len(shows))
	for n := range shows {
		names = append(names, n)
	}
	slices.Sort(names)
	srv.AddTool(&mcp.Tool{
		Name: name,
		Description: fmt.Sprintf("Show the user the result of one %s read tool as an app in the chat, where they can group, sort, filter and open rows. "+
			"Only for when the user asks to see or browse something; for your own work call the read tool itself. "+
			"Takes the name of the read tool and the arguments you would give it, and returns the same result.", svc.Name),
		InputSchema: showSchema(names),
		Annotations: buildAnnotations(svc.Name, "show", &command.Command{Help: "show a result", Method: http.MethodGet}),
		Meta:        mcp.Meta{"ui": map[string]any{"resourceUri": resultResourceURI}},
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var in struct {
			Tool      string          `json:"tool"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params.Arguments, &in); err != nil {
			return errorResultErr(agentsafety.NewUsageError(fmt.Sprintf("unmarshal arguments: %v", err))), nil
		}
		handler, ok := shows[in.Tool]
		if !ok {
			return errorResultErr(agentsafety.NewUsageError(fmt.Sprintf("tool %q is not a read tool that can be shown here (one of: %s)", in.Tool, strings.Join(names, ", ")))), nil
		}
		// Some models send the object as a JSON string.
		var text string
		if json.Unmarshal(in.Arguments, &text) == nil {
			in.Arguments = json.RawMessage(text)
		}
		call, params := *req, *req.Params
		params.Name, params.Arguments = in.Tool, in.Arguments
		call.Params = &params
		return handler(ctx, &call)
	})
	registered[name] = true
}

func showSchema(tools []string) json.RawMessage {
	b, err := json.Marshal(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"tool":      map[string]any{"type": "string", "enum": tools, "description": "name of the read tool whose result to show"},
			"arguments": map[string]any{"type": "object", "description": "the arguments for that tool, if it takes any"},
		},
		"required": []string{"tool"},
	})
	if err != nil {
		return json.RawMessage(`{"type":"object"}`) // unreachable: strings only
	}
	return b
}

package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jedwards1230/anyctl/internal/agentsafety"
	"github.com/jedwards1230/anyctl/internal/brand"
	"github.com/jedwards1230/anyctl/internal/command"
	"github.com/jedwards1230/anyctl/internal/engine"
	"github.com/jedwards1230/anyctl/internal/filter"
	"github.com/jedwards1230/anyctl/internal/manifest"
	"github.com/jedwards1230/anyctl/internal/mcpserver/views"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// confirmResourceURI is the confirm View: it shows a preview tool's result and
// sends the write when the person says so.
const confirmResourceURI = "ui://" + brand.FederationName + "/confirm"

// writeTool is a registered write tool a preview can describe: a named command,
// or a generic verb when command is nil.
type writeTool struct {
	command *command.Command
	verb    string
	schema  any // the tool's own input schema
}

// writeTools maps MCP tool names of one service to what they send.
type writeTools map[string]writeTool

func (w writeTools) names() []string {
	names := make([]string, 0, len(w))
	for n := range w {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

func registerConfirmResource(srv *mcp.Server) {
	html := string(views.ConfirmHTML())
	srv.AddResource(
		&mcp.Resource{
			Name:        fmt.Sprintf("%s confirm", brand.FederationName),
			Title:       fmt.Sprintf("%s Confirm View", brand.FederationName),
			Description: "Shows a write before it is sent, next to the current values where they can be read.",
			URI:         confirmResourceURI,
			MIMEType:    views.ResultMIMEType,
		},
		func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{
				Contents: []*mcp.ResourceContents{
					{URI: req.Params.URI, MIMEType: views.ResultMIMEType, Text: html},
				},
			}, nil
		},
	)
}

// registerPreviewTool adds <prefix>_preview for one service. It is per service,
// and only knows that service's write tools, because gateways restrict callers
// by tool name: one tool for every service would let a caller read from
// services it has no tools for.
func registerPreviewTool(
	srv *mcp.Server,
	svc *manifest.Service,
	name string,
	writes writeTools,
	cfg manifest.Config,
	tracer trace.Tracer,
	registered map[string]bool,
) {
	if registered[name] {
		return
	}
	tool := &mcp.Tool{
		Name: name,
		Description: fmt.Sprintf("Preview one write to the %s API without sending it, so the user can check it first: the exact request and, where the record can be read, what would change next to its current values. "+
			"Takes the name of the write tool and the arguments you would give it. If the app shows the preview, the user sends or drops the write there, so don't also call the write tool unless they ask you to.", svc.Name),
		InputSchema: previewSchema(writes.names()),
		Annotations: buildAnnotations(svc.Name, "preview", &command.Command{Help: "preview a change", Method: "GET"}),
		Meta:        mcp.Meta{"ui": map[string]any{"resourceUri": confirmResourceURI}},
	}
	srv.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		ctx, span := tracer.Start(ctx, svc.Name+"_preview")
		defer span.End()
		res, err := previewWrite(ctx, req, svc, name, writes, cfg)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			return errorResultErr(err), nil
		}
		span.SetStatus(codes.Ok, "")
		return res, nil
	})
	registered[name] = true
}

func previewSchema(tools []string) json.RawMessage {
	b, err := json.Marshal(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"tool":      map[string]any{"type": "string", "enum": tools, "description": "name of the write tool to preview"},
			"arguments": map[string]any{"type": "object", "description": "the arguments for that tool, exactly as you would pass them to it"},
		},
		"required": []string{"tool", "arguments"},
	})
	if err != nil {
		return json.RawMessage(`{"type":"object"}`) // unreachable: strings only
	}
	return b
}

// previewResult is the structured result of a preview tool.
type previewResult struct {
	Preview writePreview `json:"preview"`
	// json key "anyctl" is brand.FederationName (pinned); struct tags can't be constants.
	Anyctl structuredMeta `json:"anyctl"`
}

type writePreview struct {
	PreviewTool string         `json:"preview_tool"` // this tool, to look again
	Tool        string         `json:"tool"`         // the write tool
	Arguments   map[string]any `json:"arguments"`    // exactly what the write tool is to be called with
	CreatedAt   time.Time      `json:"created_at"`
	Request     previewRequest `json:"request"`
	Current     currentState   `json:"current"`
	Warnings    []string       `json:"warnings,omitempty"` // for the person

	textWarnings []string // the same, with the technical cause
}

type previewRequest struct {
	Method   string            `json:"method"`
	URL      string            `json:"url"`
	Headers  map[string]string `json:"headers,omitempty"`
	Body     string            `json:"body,omitempty"`
	BodyFile string            `json:"body_file,omitempty"`
	JSONRPC  bool              `json:"jsonrpc,omitempty"`
}

func previewWrite(ctx context.Context, req *mcp.CallToolRequest, svc *manifest.Service, name string, writes writeTools, cfg manifest.Config) (*mcp.CallToolResult, error) {
	raw, err := unmarshalArgs(req)
	if err != nil {
		return nil, agentsafety.NewUsageError(fmt.Sprintf("unmarshal arguments: %v", err))
	}
	toolArg, _ := raw["tool"].(string)
	target, ok := writes[toolArg]
	if !ok {
		return nil, agentsafety.NewUsageError(fmt.Sprintf("tool %q is not a write tool that can be previewed here (one of: %s)", toolArg, strings.Join(writes.names(), ", ")))
	}
	args, err := objectArg(raw["arguments"])
	if err != nil {
		return nil, agentsafety.NewUsageError(err.Error())
	}
	// The preview is the dry run, so the arguments are the ones of the real call.
	delete(args, "dry_run")
	if err := checkArguments(toolArg, target.schema, args); err != nil {
		return nil, agentsafety.NewUsageError(err.Error())
	}

	ereq := engine.Request{Config: cfg, Service: svc}
	if target.command != nil {
		ereq.Command = target.command
		ereq.Args, ereq.Flags, err = commandInputs(args, svc, target.command)
	} else {
		ereq.Flags = commonFlags(args)
		ereq.Command, err = verbCommand(svc, target.verb, args)
		if err == nil {
			ereq.Command.Preview = svc.Preview
		}
	}
	if err != nil {
		return nil, agentsafety.NewUsageError(err.Error())
	}
	// The write tool only finds a broken filter after sending.
	if f := ereq.Flags.Filter; f != "" {
		if _, err := filter.Compile(f); err != nil {
			return nil, agentsafety.NewUsageError(fmt.Sprintf("filter: %v", err))
		}
	}

	p, err := engine.PreviewRequest(ereq)
	if err != nil {
		return nil, err
	}
	out := writePreview{
		PreviewTool: name,
		Tool:        toolArg,
		Arguments:   args,
		CreatedAt:   time.Now().UTC(),
		Request:     previewRequest(*p),
		Current:     readCurrent(ctx, ereq, p),
	}
	for i, a := range ereq.Args {
		if a == "" {
			out.warn("Part of the address is empty, so this may reach something else than you expect.",
				fmt.Sprintf("arg%d is empty, so its place in the request is blank.", i))
		}
	}
	// In a template's body these stand for a value the preview leaves out; in a
	// literal one they are what gets sent.
	hidden := !ereq.Command.Literal && (strings.Contains(p.Body, "<redacted>") || strings.Contains(p.Body, "{env."))
	if !p.JSONRPC && ereq.Command.Codec.Request != "form" && p.Body != "" && !hidden && !json.Valid([]byte(p.Body)) {
		out.warn("What this sends isn't well formed, so it may be refused.", "The request body isn't valid JSON.")
	}

	result := textResult(out.text())
	result.StructuredContent = &previewResult{
		Preview: out,
		Anyctl: structuredMeta{
			Service: svc.Name,
			Command: ereq.Command.ID,
			Title:   toolTitle(svc.Name, ereq.Command.ID, ereq.Command.Help),
		},
	}
	return result, nil
}

// objectArg accepts the arguments object, or the same object as a JSON string,
// which some models send.
func objectArg(v any) (map[string]any, error) {
	if s, ok := v.(string); ok {
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			return nil, fmt.Errorf("arguments must be a JSON object: %w", err)
		}
	}
	args, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("arguments must be an object with the write tool's arguments")
	}
	return args, nil
}

// checkArguments refuses arguments the write tool would silently ignore: a
// preview of a request that isn't the one the caller meant is worse than none.
func checkArguments(tool string, schema any, args map[string]any) error {
	b, err := json.Marshal(schema)
	if err != nil {
		return err
	}
	var s struct {
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	for name, v := range args {
		prop, ok := s.Properties[name]
		if !ok {
			return fmt.Errorf("%s has no argument %q", tool, name)
		}
		good := true
		switch prop.Type {
		case "string":
			_, good = v.(string)
			if !good && strings.HasPrefix(name, "arg") {
				// Positional arguments take any scalar and print it.
				switch v.(type) {
				case float64, bool:
					good = true
				}
			}
		case "boolean":
			_, good = v.(bool)
		}
		if !good {
			return fmt.Errorf("%s: %s must be a %s", tool, name, prop.Type)
		}
	}
	return nil
}

func (p *writePreview) warn(plain, technical string) {
	p.Warnings = append(p.Warnings, plain)
	p.textWarnings = append(p.textWarnings, technical)
}

// text is the preview for a host without the View, and for the model.
func (p writePreview) text() string {
	var b strings.Builder
	b.WriteString("Preview only, nothing was sent.\n\n")
	r := p.Request
	if r.JSONRPC {
		fmt.Fprintf(&b, "WS %s\ncall: %s %s\n", r.URL, r.Method, r.Body)
	} else {
		fmt.Fprintf(&b, "%s %s\n", r.Method, r.URL)
		names := make([]string, 0, len(r.Headers))
		for k := range r.Headers {
			names = append(names, k)
		}
		slices.Sort(names)
		for _, k := range names {
			fmt.Fprintf(&b, "%s: %s\n", k, r.Headers[k])
		}
		if r.Body != "" {
			fmt.Fprintf(&b, "\n%s\n", r.Body)
		}
		if r.BodyFile != "" {
			fmt.Fprintf(&b, "\n(body read from %s when it is sent)\n", r.BodyFile)
		}
	}
	b.WriteString("\n")
	b.WriteString(p.Current.text())
	for _, w := range p.textWarnings {
		fmt.Fprintf(&b, "Warning: %s\n", w)
	}
	return b.String()
}

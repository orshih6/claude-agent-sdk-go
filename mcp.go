package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"sort"
	"strings"
	"sync"
)

// MCPServerConfig is one entry of Options.MCPServers: MCPStdioServer,
// MCPSSEServer, MCPHTTPServer or *SDKMCPServer.
type MCPServerConfig interface{ mcpWire() map[string]any }

// MCPStdioServer runs an MCP server as a subprocess.
type MCPStdioServer struct {
	Command string
	Args    []string
	Env     map[string]string
}

// MCPSSEServer connects to an MCP server over SSE.
type MCPSSEServer struct {
	URL     string
	Headers map[string]string
}

// MCPHTTPServer connects to an MCP server over streamable HTTP.
type MCPHTTPServer struct {
	URL     string
	Headers map[string]string
}

func (s MCPStdioServer) mcpWire() map[string]any {
	m := map[string]any{"type": "stdio", "command": s.Command}
	if len(s.Args) > 0 {
		m["args"] = s.Args
	}
	if len(s.Env) > 0 {
		m["env"] = s.Env
	}
	return m
}

func (s MCPSSEServer) mcpWire() map[string]any {
	m := map[string]any{"type": "sse", "url": s.URL}
	if len(s.Headers) > 0 {
		m["headers"] = s.Headers
	}
	return m
}

func (s MCPHTTPServer) mcpWire() map[string]any {
	m := map[string]any{"type": "http", "url": s.URL}
	if len(s.Headers) > 0 {
		m["headers"] = s.Headers
	}
	return m
}

// MCPHandler serves MCP JSON-RPC messages in process. Return nil (and no
// error) for notifications. NewMCPServer builds one from tools; implement
// it yourself to serve resources or prompts too.
type MCPHandler interface {
	HandleMCP(ctx context.Context, message map[string]any) (map[string]any, error)
}

// SDKMCPServer is an in-process MCP server: Claude Code reaches it over the
// control protocol, so its tools run inside your Go program with direct
// access to its state. Make one with NewMCPServer.
type SDKMCPServer struct {
	Name    string
	Handler MCPHandler
}

func (s *SDKMCPServer) mcpWire() map[string]any {
	return map[string]any{"type": "sdk", "name": s.Name}
}

// ToolAnnotations are hints about a tool's behaviour, plus Claude Code's
// MaxResultSizeChars: the size up to which Claude Code keeps the tool's
// result inline instead of saving it to a file and showing a preview.
type ToolAnnotations struct {
	Title              string `json:"title,omitempty"`
	ReadOnlyHint       *bool  `json:"readOnlyHint,omitempty"`
	DestructiveHint    *bool  `json:"destructiveHint,omitempty"`
	IdempotentHint     *bool  `json:"idempotentHint,omitempty"`
	OpenWorldHint      *bool  `json:"openWorldHint,omitempty"`
	MaxResultSizeChars *int   `json:"-"`
}

// ToolResult is what a tool returns.
type ToolResult struct {
	Content []ToolContent
	IsError bool
}

// ToolContent is one block of a tool result. Type is "text" (Text), "image"
// (Data base64 and MimeType), "resource_link" (Name, URI, Description) or
// "resource" (Resource with "text"). Links and text resources are sent as
// text, which is what Claude Code renders.
type ToolContent struct {
	Type        string
	Text        string
	Data        string
	MimeType    string
	Name        string
	URI         string
	Description string
	Resource    map[string]any
}

// TextResult is a ToolResult holding one text block.
func TextResult(text string) *ToolResult {
	return &ToolResult{Content: []ToolContent{{Type: "text", Text: text}}}
}

// ErrorResult is a ToolResult that tells Claude the tool failed.
func ErrorResult(text string) *ToolResult {
	return &ToolResult{Content: []ToolContent{{Type: "text", Text: text}}, IsError: true}
}

// Tool is a tool served by an in-process MCP server. Claude sees it as
// mcp__<server>__<Name>.
type Tool struct {
	Name        string
	Description string
	// InputSchema is a JSON Schema object for the arguments.
	InputSchema map[string]any
	Annotations *ToolAnnotations
	// SearchHint helps Claude Code's tool search find a deferred tool.
	SearchHint string
	// AlwaysLoad keeps the tool loaded instead of deferred behind search.
	AlwaysLoad bool
	// Handler runs the tool. Returning an error reports it to Claude as an
	// error result; ctx is cancelled if Claude Code cancels the call.
	Handler func(ctx context.Context, args map[string]any) (*ToolResult, error)
}

// NewTool makes a Tool whose arguments are decoded into T, a struct. The
// input schema is derived from T's fields: the JSON name comes from the
// `json` tag, a `description` tag documents the field, and a field is
// required unless it is a pointer or tagged omitempty.
//
//	type AddArgs struct {
//		A float64 `json:"a" description:"first number"`
//		B float64 `json:"b"`
//	}
//	add := claude.NewTool("add", "Add two numbers", func(ctx context.Context, a AddArgs) (*claude.ToolResult, error) {
//		return claude.TextResult(fmt.Sprint(a.A + a.B)), nil
//	})
func NewTool[T any](name, description string, handler func(ctx context.Context, args T) (*ToolResult, error)) *Tool {
	var zero T
	schema := SchemaFor(reflect.TypeOf(zero))
	return &Tool{
		Name:        name,
		Description: description,
		InputSchema: schema,
		Handler: func(ctx context.Context, args map[string]any) (*ToolResult, error) {
			var v T
			b, err := json.Marshal(args)
			if err != nil {
				return nil, err
			}
			if err := json.Unmarshal(b, &v); err != nil {
				return nil, fmt.Errorf("invalid arguments: %w", err)
			}
			return handler(ctx, v)
		},
	}
}

// SchemaFor returns the JSON Schema NewTool derives for a Go type.
func SchemaFor(t reflect.Type) map[string]any {
	if t == nil {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}
	case reflect.Slice, reflect.Array:
		return map[string]any{"type": "array", "items": SchemaFor(t.Elem())}
	case reflect.Map:
		return map[string]any{"type": "object"}
	case reflect.Interface:
		return map[string]any{}
	case reflect.Struct:
		props := map[string]any{}
		required := []string{}
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			name := f.Name
			omitempty := false
			if tag, ok := f.Tag.Lookup("json"); ok {
				parts := strings.Split(tag, ",")
				if parts[0] == "-" {
					continue
				}
				if parts[0] != "" {
					name = parts[0]
				}
				for _, p := range parts[1:] {
					if p == "omitempty" || p == "omitzero" {
						omitempty = true
					}
				}
			}
			s := SchemaFor(f.Type)
			if d := f.Tag.Get("description"); d != "" {
				s["description"] = d
			}
			if e := f.Tag.Get("enum"); e != "" {
				vals := []any{}
				for _, v := range strings.Split(e, ",") {
					vals = append(vals, v)
				}
				s["enum"] = vals
			}
			props[name] = s
			if !omitempty && f.Type.Kind() != reflect.Pointer {
				required = append(required, name)
			}
		}
		out := map[string]any{"type": "object", "properties": props}
		if len(required) > 0 {
			sort.Strings(required)
			out["required"] = required
		}
		return out
	}
	return map[string]any{"type": "string"}
}

// NewMCPServer makes an in-process MCP server serving tools. Put it in
// Options.MCPServers under the same name and allow its tools as
// "mcp__<name>__<tool>".
//
// Arguments are checked against each tool's schema; unknown tools, invalid
// arguments and handler errors reach Claude as error results, not protocol
// errors, as in the official SDKs.
func NewMCPServer(name, version string, tools ...*Tool) *SDKMCPServer {
	if version == "" {
		version = "1.0.0"
	}
	ts := &toolServer{name: name, version: version, tools: map[string]*Tool{}, inflight: map[string]context.CancelFunc{}}
	for _, t := range tools {
		ts.order = append(ts.order, t.Name)
		ts.tools[t.Name] = t
	}
	return &SDKMCPServer{Name: name, Handler: ts}
}

// Protocol versions this server can speak, newest first.
var mcpProtocolVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

type toolServer struct {
	name, version string
	instructions  string
	order         []string
	tools         map[string]*Tool
	logger        *slog.Logger

	mu       sync.Mutex
	inflight map[string]context.CancelFunc
}

func rpcResult(id any, result any) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "id": id, "result": result}
}

func rpcError(id any, code int, msg string) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": msg}}
}

func (s *toolServer) HandleMCP(ctx context.Context, msg map[string]any) (map[string]any, error) {
	method, _ := msg["method"].(string)
	id, hasID := msg["id"]
	if method == "" {
		// A response to a request we never send: nothing to do.
		return nil, nil
	}
	if !hasID {
		if method == "notifications/cancelled" {
			params, _ := msg["params"].(map[string]any)
			key := fmt.Sprint(params["requestId"])
			s.mu.Lock()
			cancel := s.inflight[key]
			s.mu.Unlock()
			if cancel != nil {
				cancel()
			}
		}
		return nil, nil
	}
	params, _ := msg["params"].(map[string]any)
	switch method {
	case "initialize":
		want, _ := params["protocolVersion"].(string)
		version := mcpProtocolVersions[0]
		for _, v := range mcpProtocolVersions {
			if v == want {
				version = v
			}
		}
		res := map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": s.name, "version": s.version},
		}
		if s.instructions != "" {
			res["instructions"] = s.instructions
		}
		return rpcResult(id, res), nil
	case "ping":
		return rpcResult(id, map[string]any{}), nil
	case "tools/list":
		list := []any{}
		for _, n := range s.order {
			t := s.tools[n]
			schema := t.InputSchema
			if schema == nil {
				schema = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			w := map[string]any{"name": t.Name, "description": t.Description, "inputSchema": schema}
			meta := map[string]any{}
			if t.SearchHint != "" {
				meta["anthropic/searchHint"] = t.SearchHint
			}
			if t.AlwaysLoad {
				meta["anthropic/alwaysLoad"] = true
			}
			if t.Annotations != nil {
				b, _ := json.Marshal(t.Annotations)
				a := map[string]any{}
				_ = json.Unmarshal(b, &a)
				if len(a) > 0 {
					w["annotations"] = a
				}
				if t.Annotations.MaxResultSizeChars != nil {
					meta["anthropic/maxResultSizeChars"] = *t.Annotations.MaxResultSizeChars
				}
			}
			if len(meta) > 0 {
				w["_meta"] = meta
			}
			list = append(list, w)
		}
		return rpcResult(id, map[string]any{"tools": list}), nil
	case "tools/call":
		name, _ := params["name"].(string)
		args, _ := params["arguments"].(map[string]any)
		if args == nil {
			args = map[string]any{}
		}
		key := fmt.Sprint(id)
		cctx, cancel := context.WithCancel(ctx)
		s.mu.Lock()
		s.inflight[key] = cancel
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			delete(s.inflight, key)
			s.mu.Unlock()
			cancel()
		}()
		res := s.runTool(cctx, name, args)
		if cctx.Err() != nil && ctx.Err() == nil {
			return rpcError(id, -32800, "Request cancelled"), nil
		}
		return rpcResult(id, res), nil
	}
	return rpcError(id, -32601, "Method not found: "+method), nil
}

func toolErrorWire(msg string) map[string]any {
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": msg}}, "isError": true}
}

func (s *toolServer) runTool(ctx context.Context, name string, args map[string]any) (out map[string]any) {
	t := s.tools[name]
	if t == nil {
		return toolErrorWire(fmt.Sprintf("Tool '%s' not found", name))
	}
	if err := ValidateJSONSchema(args, t.InputSchema); err != nil {
		return toolErrorWire("Input validation error: " + err.Error())
	}
	defer func() {
		if r := recover(); r != nil {
			out = toolErrorWire(fmt.Sprint(r))
		}
	}()
	res, err := t.Handler(ctx, args)
	if err != nil {
		return toolErrorWire(err.Error())
	}
	if res == nil {
		res = &ToolResult{}
	}
	return map[string]any{"content": convertToolContent(res.Content, s.logger), "isError": res.IsError}
}

func convertToolContent(items []ToolContent, logger *slog.Logger) []any {
	if logger == nil {
		logger = slog.Default()
	}
	out := []any{}
	for _, it := range items {
		switch it.Type {
		case "text":
			out = append(out, map[string]any{"type": "text", "text": it.Text})
		case "image":
			out = append(out, map[string]any{"type": "image", "data": it.Data, "mimeType": it.MimeType})
		case "resource_link":
			var parts []string
			for _, p := range []string{it.Name, it.URI, it.Description} {
				if p != "" {
					parts = append(parts, p)
				}
			}
			text := "Resource link"
			if len(parts) > 0 {
				text = strings.Join(parts, "\n")
			}
			out = append(out, map[string]any{"type": "text", "text": text})
		case "resource":
			if txt, ok := it.Resource["text"]; ok {
				out = append(out, map[string]any{"type": "text", "text": fmt.Sprint(txt)})
			} else {
				logger.Warn("Binary embedded resource cannot be converted to text, skipping")
			}
		default:
			logger.Warn("Unsupported content type in tool result, skipping", "type", it.Type)
		}
	}
	return out
}

// ValidateJSONSchema checks value against the subset of JSON Schema that tool
// inputs use: type (including type lists), properties, required, items,
// enum, const, anyOf, oneOf, allOf, additionalProperties false, minimum,
// maximum, minLength, maxLength, minItems and maxItems.
func ValidateJSONSchema(value any, schema map[string]any) error {
	return validate(value, schema, "")
}

func validate(v any, schema map[string]any, path string) error {
	if schema == nil {
		return nil
	}
	where := func(msg string) error {
		if path == "" {
			return fmt.Errorf("%s", msg)
		}
		return fmt.Errorf("%s: %s", path, msg)
	}
	if t, ok := schema["type"]; ok {
		var types []string
		switch tt := t.(type) {
		case string:
			types = []string{tt}
		case []any:
			for _, x := range tt {
				if s, ok := x.(string); ok {
					types = append(types, s)
				}
			}
		case []string:
			types = tt
		}
		if len(types) > 0 {
			match := false
			for _, ty := range types {
				if jsonTypeIs(v, ty) {
					match = true
					break
				}
			}
			if !match {
				return where(fmt.Sprintf("%s is not of type %s", jsonRepr(v), quoteJoin(types)))
			}
		}
	}
	if e, ok := schema["enum"].([]any); ok {
		found := false
		for _, x := range e {
			if jsonEqual(x, v) {
				found = true
				break
			}
		}
		if !found {
			return where(fmt.Sprintf("%s is not one of %s", jsonRepr(v), jsonRepr(e)))
		}
	}
	if c, ok := schema["const"]; ok && !jsonEqual(c, v) {
		return where(fmt.Sprintf("%s was expected", jsonRepr(c)))
	}
	if list, ok := schema["anyOf"].([]any); ok {
		okAny := false
		for _, sub := range list {
			sm, _ := sub.(map[string]any)
			if validate(v, sm, path) == nil {
				okAny = true
				break
			}
		}
		if !okAny {
			return where(fmt.Sprintf("%s is not valid under any of the given schemas", jsonRepr(v)))
		}
	}
	if list, ok := schema["oneOf"].([]any); ok {
		n := 0
		for _, sub := range list {
			sm, _ := sub.(map[string]any)
			if validate(v, sm, path) == nil {
				n++
			}
		}
		if n != 1 {
			return where(fmt.Sprintf("%s is not valid under exactly one of the given schemas", jsonRepr(v)))
		}
	}
	if list, ok := schema["allOf"].([]any); ok {
		for _, sub := range list {
			sm, _ := sub.(map[string]any)
			if err := validate(v, sm, path); err != nil {
				return err
			}
		}
	}
	switch val := v.(type) {
	case map[string]any:
		props, _ := schema["properties"].(map[string]any)
		for _, r := range anyStrings(schema["required"]) {
			if _, ok := val[r]; !ok {
				return where(fmt.Sprintf("'%s' is a required property", r))
			}
		}
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			ps, ok := props[k].(map[string]any)
			if ok {
				if err := validate(val[k], ps, joinPath(path, k)); err != nil {
					return err
				}
			} else if ap, ok := schema["additionalProperties"].(bool); ok && !ap {
				return where(fmt.Sprintf("Additional properties are not allowed ('%s' was unexpected)", k))
			} else if aps, ok := schema["additionalProperties"].(map[string]any); ok {
				if err := validate(val[k], aps, joinPath(path, k)); err != nil {
					return err
				}
			}
		}
	case []any:
		if items, ok := schema["items"].(map[string]any); ok {
			for i, it := range val {
				if err := validate(it, items, joinPath(path, fmt.Sprint(i))); err != nil {
					return err
				}
			}
		}
		if n, ok := asInt(schema["minItems"]); ok && len(val) < n {
			return where(fmt.Sprintf("%s is too short", jsonRepr(v)))
		}
		if n, ok := asInt(schema["maxItems"]); ok && len(val) > n {
			return where(fmt.Sprintf("%s is too long", jsonRepr(v)))
		}
	case string:
		if n, ok := asInt(schema["minLength"]); ok && len([]rune(val)) < n {
			return where(fmt.Sprintf("%s is too short", jsonRepr(v)))
		}
		if n, ok := asInt(schema["maxLength"]); ok && len([]rune(val)) > n {
			return where(fmt.Sprintf("%s is too long", jsonRepr(v)))
		}
	case float64:
		if m, ok := asFloat(schema["minimum"]); ok && val < m {
			return where(fmt.Sprintf("%v is less than the minimum of %v", val, m))
		}
		if m, ok := asFloat(schema["maximum"]); ok && val > m {
			return where(fmt.Sprintf("%v is greater than the maximum of %v", val, m))
		}
	}
	return nil
}

func joinPath(p, k string) string {
	if p == "" {
		return k
	}
	return p + "." + k
}

func anyStrings(v any) []string {
	switch l := v.(type) {
	case []string:
		return l
	case []any:
		out := []string{}
		for _, x := range l {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func jsonTypeIs(v any, t string) bool {
	switch t {
	case "string":
		_, ok := v.(string)
		return ok
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "null":
		return v == nil
	case "object":
		_, ok := v.(map[string]any)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "number":
		_, ok := asFloat(v)
		return ok
	case "integer":
		f, ok := asFloat(v)
		return ok && f == float64(int64(f))
	}
	return true
}

func jsonEqual(a, b any) bool {
	ab, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	return string(ab) == string(bb)
}

func jsonRepr(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

func quoteJoin(types []string) string {
	q := make([]string, len(types))
	for i, t := range types {
		q[i] = "'" + t + "'"
	}
	return strings.Join(q, ", ")
}

// WithInstructions sets the instructions the server gives Claude (how and
// when to use its tools). It returns the server.
func (s *SDKMCPServer) WithInstructions(text string) *SDKMCPServer {
	if ts, ok := s.Handler.(*toolServer); ok {
		ts.instructions = text
	}
	return s
}

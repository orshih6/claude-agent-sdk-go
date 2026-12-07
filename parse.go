package claude

import (
	"fmt"
	"math"
)

// fieldMissing is raised inside the parser and turned into a
// MessageParseError naming the message kind, as the Python SDK does with
// KeyError.
type fieldMissing struct{ key string }

func (f fieldMissing) Error() string { return fmt.Sprintf("'%s'", f.key) }

type fields map[string]any

func (f fields) req(key string) any {
	v, ok := f[key]
	if !ok {
		panic(fieldMissing{key})
	}
	return v
}

func (f fields) reqString(key string) string {
	v := f.req(key)
	s, ok := v.(string)
	if !ok {
		if v == nil {
			return ""
		}
		panic(fieldMissing{key + " (expected string)"})
	}
	return s
}

func (f fields) reqMap(key string) fields {
	m, ok := f.req(key).(map[string]any)
	if !ok {
		panic(fieldMissing{key + " (expected object)"})
	}
	return fields(m)
}

func (f fields) str(key string) string {
	s, _ := f[key].(string)
	return s
}

func (f fields) mapv(key string) map[string]any {
	m, _ := f[key].(map[string]any)
	return m
}

func (f fields) strList(key string) []string {
	raw, ok := f[key].([]any)
	if !ok {
		if s, ok := f[key].([]string); ok {
			return s
		}
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func (f fields) int64p(key string) *int64 {
	if n, ok := asInt64(f[key]); ok {
		return &n
	}
	return nil
}

func asInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		if n != math.Trunc(n) {
			return int64(n), true
		}
		return int64(n), true
	case int:
		return int64(n), true
	case int64:
		return n, true
	case int32:
		return int64(n), true
	}
	return 0, false
}

func asInt(v any) (int, bool) {
	n, ok := asInt64(v)
	return int(n), ok
}

func asFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

func reqInt64(f fields, key string) int64 {
	n, ok := asInt64(f.req(key))
	if !ok {
		panic(fieldMissing{key + " (expected number)"})
	}
	return n
}

// parseOrigin returns data["origin"] if it is an object with a string "kind".
func parseOrigin(f fields) map[string]any {
	o, ok := f["origin"].(map[string]any)
	if !ok {
		return nil
	}
	if _, ok := o["kind"].(string); !ok {
		return nil
	}
	return o
}

// ParseMessage turns one raw message from Claude Code into a typed Message.
// It returns (nil, nil) for message types this SDK version does not know, so
// newer CLI versions do not break older SDKs.
func ParseMessage(data map[string]any) (msg Message, err error) {
	if data == nil {
		return nil, &MessageParseError{Message: "Invalid message data type (expected dict, got NoneType)", Data: data}
	}
	f := fields(data)
	kind := "message"
	defer func() {
		if r := recover(); r != nil {
			fm, ok := r.(fieldMissing)
			if !ok {
				if pe, ok := r.(*MessageParseError); ok {
					msg, err = nil, pe
					return
				}
				panic(r)
			}
			msg, err = nil, &MessageParseError{
				Message: fmt.Sprintf("Missing required field in %s message: %s", kind, fm.Error()),
				Data:    data,
			}
		}
	}()

	// Hook lifecycle events are system messages with these subtypes.
	if f.str("type") == "system" && (f.str("subtype") == "hook_started" || f.str("subtype") == "hook_response") {
		name := f.str("hook_event")
		if name == "" {
			name = f.str("hook_name")
		}
		if name == "" {
			name = f.str("hook_event_name")
		}
		return &HookEventMessage{
			SystemMessage: SystemMessage{Subtype: f.str("subtype"), Data: data},
			HookEventName: name,
			SessionID:     f.str("session_id"),
			UUID:          f.str("uuid"),
		}, nil
	}

	msgType, _ := data["type"].(string)
	if msgType == "" {
		return nil, &MessageParseError{Message: "Message missing 'type' field", Data: data}
	}

	switch msgType {
	case "user":
		kind = "user"
		m := f.reqMap("message")
		um := &UserMessage{
			UUID:            f.str("uuid"),
			ParentToolUseID: f.str("parent_tool_use_id"),
			ToolUseResult:   f["tool_use_result"],
			Origin:          parseOrigin(f),
			Raw:             data,
		}
		content := m.req("content")
		if list, ok := content.([]any); ok {
			um.Content = []ContentBlock{}
			for _, raw := range list {
				b, ok := raw.(map[string]any)
				if !ok {
					panic(&MessageParseError{Message: fmt.Sprintf("Invalid content block (expected dict, got %T)", raw), Data: data})
				}
				bf := fields(b)
				switch bf.reqString("type") {
				case "text":
					um.Content = append(um.Content, &TextBlock{Text: bf.reqString("text")})
				case "tool_use":
					um.Content = append(um.Content, &ToolUseBlock{ID: bf.reqString("id"), Name: bf.reqString("name"), Input: inputMap(bf.req("input"))})
				case "tool_result":
					um.Content = append(um.Content, toolResultBlock(bf))
				}
			}
		} else if s, ok := content.(string); ok {
			um.Text = s
		}
		return um, nil

	case "assistant":
		kind = "assistant"
		m := f.reqMap("message")
		raw := m.req("content")
		list, ok := raw.([]any)
		if !ok {
			return nil, &MessageParseError{Message: fmt.Sprintf("Invalid assistant content (expected list, got %T)", raw), Data: data}
		}
		am := &AssistantMessage{Content: []ContentBlock{}, Raw: data}
		for _, rb := range list {
			b, ok := rb.(map[string]any)
			if !ok {
				return nil, &MessageParseError{Message: fmt.Sprintf("Invalid content block (expected dict, got %T)", rb), Data: data}
			}
			bf := fields(b)
			switch bf.reqString("type") {
			case "text":
				am.Content = append(am.Content, &TextBlock{Text: bf.reqString("text")})
			case "thinking":
				am.Content = append(am.Content, &ThinkingBlock{Thinking: bf.reqString("thinking"), Signature: bf.reqString("signature")})
			case "tool_use":
				am.Content = append(am.Content, &ToolUseBlock{ID: bf.reqString("id"), Name: bf.reqString("name"), Input: inputMap(bf.req("input"))})
			case "tool_result":
				am.Content = append(am.Content, toolResultBlock(bf))
			case "server_tool_use":
				am.Content = append(am.Content, &ServerToolUseBlock{ID: bf.reqString("id"), Name: bf.reqString("name"), Input: inputMap(bf.req("input"))})
			case "advisor_tool_result":
				c, _ := bf.req("content").(map[string]any)
				am.Content = append(am.Content, &ServerToolResultBlock{ToolUseID: bf.reqString("tool_use_id"), Content: c})
			}
		}
		am.Model = m.reqString("model")
		am.ParentToolUseID = f.str("parent_tool_use_id")
		am.Error = f.str("error")
		am.Usage = m.mapv("usage")
		am.MessageID = m.str("id")
		am.StopReason = m.str("stop_reason")
		am.SessionID = f.str("session_id")
		am.UUID = f.str("uuid")
		am.UserMessageUUID = f.str("user_message_uuid")
		am.UserMessageUUIDs = f.strList("user_message_uuids")
		return am, nil

	case "system":
		kind = "system"
		subtype := f.reqString("subtype")
		base := SystemMessage{Subtype: subtype, Data: data}
		switch subtype {
		case "task_started":
			return &TaskStartedMessage{
				SystemMessage: base,
				TaskID:        f.reqString("task_id"),
				Description:   f.reqString("description"),
				UUID:          f.reqString("uuid"),
				SessionID:     f.reqString("session_id"),
				ToolUseID:     f.str("tool_use_id"),
				TaskType:      f.str("task_type"),
			}, nil
		case "task_progress":
			return &TaskProgressMessage{
				SystemMessage: base,
				TaskID:        f.reqString("task_id"),
				Description:   f.reqString("description"),
				Usage:         taskUsage(f.reqMap("usage")),
				UUID:          f.reqString("uuid"),
				SessionID:     f.reqString("session_id"),
				ToolUseID:     f.str("tool_use_id"),
				LastToolName:  f.str("last_tool_name"),
			}, nil
		case "task_notification":
			tn := &TaskNotificationMessage{
				SystemMessage: base,
				TaskID:        f.reqString("task_id"),
				Status:        f.reqString("status"),
				OutputFile:    f.reqString("output_file"),
				Summary:       f.reqString("summary"),
				UUID:          f.reqString("uuid"),
				SessionID:     f.reqString("session_id"),
				ToolUseID:     f.str("tool_use_id"),
			}
			if u := f.mapv("usage"); u != nil {
				tu := taskUsage(fields(u))
				tn.Usage = &tu
			}
			return tn, nil
		case "mirror_error":
			me := &MirrorErrorMessage{SystemMessage: base, Error: f.str("error")}
			if k := f.mapv("key"); k != nil {
				kf := fields(k)
				me.Key = &SessionKey{ProjectKey: kf.str("project_key"), SessionID: kf.str("session_id"), Subpath: kf.str("subpath")}
			}
			return me, nil
		case "task_updated":
			patch := f.mapv("patch")
			if patch == nil {
				patch = map[string]any{}
			}
			st, _ := patch["status"].(string)
			return &TaskUpdatedMessage{
				SystemMessage: base,
				TaskID:        f.str("task_id"),
				Patch:         patch,
				Status:        st,
				SessionID:     f.str("session_id"),
				UUID:          f.str("uuid"),
			}, nil
		default:
			return &base, nil
		}

	case "result":
		kind = "result"
		r := &ResultMessage{
			Subtype:           f.reqString("subtype"),
			DurationMS:        reqInt64(f, "duration_ms"),
			DurationAPIMS:     reqInt64(f, "duration_api_ms"),
			NumTurns:          int(reqInt64(f, "num_turns")),
			SessionID:         f.reqString("session_id"),
			StopReason:        f.str("stop_reason"),
			Usage:             f.mapv("usage"),
			Result:            resultText(f["result"]),
			StructuredOutput:  f["structured_output"],
			ModelUsage:        f.mapv("modelUsage"),
			Errors:            f.strList("errors"),
			UUID:              f.str("uuid"),
			TerminalReason:    f.str("terminal_reason"),
			Origin:            parseOrigin(f),
			UserMessageUUID:   f.str("user_message_uuid"),
			UserMessageUUIDs:  f.strList("user_message_uuids"),
			PermissionDenials: anyList(f["permission_denials"]),
			Raw:               data,
		}
		isErr, ok := f.req("is_error").(bool)
		if !ok {
			panic(fieldMissing{"is_error (expected bool)"})
		}
		r.IsError = isErr
		if c, ok := asFloat(f["total_cost_usd"]); ok {
			r.TotalCostUSD = &c
		}
		if n, ok := asInt(f["api_error_status"]); ok {
			r.APIErrorStatus = &n
		}
		if d := f.mapv("deferred_tool_use"); len(d) > 0 {
			df := fields(d)
			r.DeferredToolUse = &DeferredToolUse{ID: df.reqString("id"), Name: df.reqString("name"), Input: inputMap(df.req("input"))}
		}
		return r, nil

	case "stream_event":
		kind = "stream_event"
		ev, _ := f.req("event").(map[string]any)
		return &StreamEvent{
			UUID:             f.reqString("uuid"),
			SessionID:        f.reqString("session_id"),
			Event:            ev,
			ParentToolUseID:  f.str("parent_tool_use_id"),
			UserMessageUUID:  f.str("user_message_uuid"),
			UserMessageUUIDs: f.strList("user_message_uuids"),
			Raw:              data,
		}, nil

	case "rate_limit_event":
		kind = "rate_limit_event"
		info := f.reqMap("rate_limit_info")
		ri := RateLimitInfo{
			Status:                info.reqString("status"),
			ResetsAt:              info.int64p("resetsAt"),
			RateLimitType:         info.str("rateLimitType"),
			OverageStatus:         info.str("overageStatus"),
			OverageResetsAt:       info.int64p("overageResetsAt"),
			OverageDisabledReason: info.str("overageDisabledReason"),
			Raw:                   info,
		}
		if u, ok := asFloat(info["utilization"]); ok {
			ri.Utilization = &u
		}
		return &RateLimitEvent{RateLimitInfo: ri, UUID: f.reqString("uuid"), SessionID: f.reqString("session_id"), Raw: data}, nil

	case "conversation_reset":
		kind = "conversation_reset"
		return &ConversationResetMessage{
			NewConversationID: f.reqString("new_conversation_id"),
			UUID:              f.reqString("uuid"),
			SessionID:         f.reqString("session_id"),
			Raw:               data,
		}, nil
	}
	if m := parseTSMessage(msgType, f); m != nil {
		return m, nil
	}
	// Unknown message types (and keep_alive) are skipped (forward
	// compatibility).
	return nil, nil
}

func toolResultBlock(bf fields) *ToolResultBlock {
	tr := &ToolResultBlock{ToolUseID: bf.reqString("tool_use_id"), Content: bf["content"]}
	if b, ok := bf["is_error"].(bool); ok {
		tr.IsError = &b
	}
	return tr
}

func taskUsage(u fields) TaskUsage {
	t := TaskUsage{}
	t.TotalTokens, _ = asInt64(u["total_tokens"])
	t.ToolUses, _ = asInt64(u["tool_uses"])
	t.DurationMS, _ = asInt64(u["duration_ms"])
	return t
}

func inputMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	if m == nil {
		return map[string]any{}
	}
	return m
}

func anyList(v any) []any {
	l, _ := v.([]any)
	return l
}

// resultText returns a result's text; a non-string result (seen from some
// CLI versions) is returned as its JSON.
func resultText(v any) string {
	switch r := v.(type) {
	case nil:
		return ""
	case string:
		return r
	}
	return jsonRepr(v)
}

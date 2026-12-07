package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Run sends one prompt and returns the run's final ResultMessage. It is
// Query for callers that only want the outcome: a run that ends in an error
// result returns a *ResultError (use IsAuthError and IsUsageLimit to tell
// the common causes apart), and a run that yields no result is an error.
func Run(ctx context.Context, prompt string, opts *Options) (*ResultMessage, error) {
	var last *ResultMessage
	for msg, err := range Query(ctx, prompt, opts) {
		if err != nil {
			return last, err
		}
		if r, ok := msg.(*ResultMessage); ok {
			last = r
		}
	}
	if ctx.Err() != nil {
		return last, ctx.Err()
	}
	if last == nil {
		return nil, &CLIConnectionError{Message: "Claude Code ended without a result"}
	}
	if last.IsError {
		// Normally the CLI's exit already produced a ResultError above.
		return last, newResultError("Claude Code returned an error result: "+errorResultText(last.Raw), last.Raw, nil, nil)
	}
	return last, nil
}

// RunJSON sends one prompt that must be answered with JSON matching schema
// (a JSON Schema as a map, a json.RawMessage, a JSON string, or a Go value
// that marshals to one) and decodes the answer into out. If the CLI returns
// no structured output, the last JSON object in the result text is used.
// It sets opts.OutputFormat on a copy of opts.
func RunJSON(ctx context.Context, prompt string, schema any, out any, opts *Options) (*ResultMessage, error) {
	s, err := schemaMap(schema)
	if err != nil {
		return nil, err
	}
	o := opts.clone()
	o.OutputFormat = map[string]any{"type": "json_schema", "schema": s}
	res, err := Run(ctx, prompt, o)
	if err != nil {
		return res, err
	}
	raw, err := StructuredJSON(res)
	if err != nil {
		return res, err
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return res, fmt.Errorf("claude answer does not fit: %w: %s", err, tailString(string(raw), 300))
		}
	}
	return res, nil
}

// StructuredJSON returns a result's structured output as JSON, falling back
// to the last JSON object in its text.
func StructuredJSON(r *ResultMessage) (json.RawMessage, error) {
	if r == nil {
		return nil, errors.New("no result")
	}
	if r.StructuredOutput != nil {
		b, err := json.Marshal(r.StructuredOutput)
		if err != nil {
			return nil, err
		}
		return b, nil
	}
	if obj := lastJSONObject(r.Result); obj != "" {
		return json.RawMessage(obj), nil
	}
	return nil, errors.New("claude gave no structured answer")
}

func schemaMap(schema any) (map[string]any, error) {
	var raw []byte
	switch s := schema.(type) {
	case nil:
		return nil, errors.New("RunJSON needs a schema")
	case map[string]any:
		return s, nil
	case json.RawMessage:
		raw = s
	case []byte:
		raw = s
	case string:
		raw = []byte(s)
	default:
		b, err := json.Marshal(s)
		if err != nil {
			return nil, err
		}
		raw = b
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return nil, fmt.Errorf("schema is not a JSON object: %v", err)
	}
	return m, nil
}

func lastJSONObject(s string) string {
	end := strings.LastIndex(s, "}")
	for start := strings.LastIndex(s[:max(end, 0)], "{"); start >= 0 && end > start; start = strings.LastIndex(s[:start], "{") {
		if c := s[start : end+1]; json.Valid([]byte(c)) {
			return c
		}
	}
	return ""
}

func tailString(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return "…" + string(r[len(r)-n:])
}

var (
	authMarkers = []string{"Not logged in", "Failed to authenticate", "Invalid bearer token", "invalid x-api-key",
		"OAuth token has expired", "OAuth token revoked", "Invalid API key", "Please run /login", "authentication_error"}
	usageLimitRe = regexp.MustCompile(`(?i)hit your (session |usage |weekly |daily |5-hour |opus )?limit|usage limit reached|rate_limit_error|limit will reset`)
)

func resultErrorText(err error) (string, int, bool) {
	var re *ResultError
	if !errors.As(err, &re) {
		return "", 0, false
	}
	st := 0
	if re.APIErrorStatus != nil {
		st = *re.APIErrorStatus
	}
	return re.Result + "\n" + strings.Join(re.Errors, "\n") + "\n" + re.Message, st, true
}

// IsAuthError reports whether err is a run that failed because Claude Code
// is not signed in or its credential was rejected. Nothing works until a
// person signs in again.
func IsAuthError(err error) bool {
	text, status, ok := resultErrorText(err)
	if !ok {
		return false
	}
	if status == 401 {
		return true
	}
	for _, m := range authMarkers {
		if strings.Contains(text, m) {
			return true
		}
	}
	return false
}

// IsUsageLimit reports whether err is a run that failed because the
// subscription's usage limit (or the API rate limit) was reached.
func IsUsageLimit(err error) bool {
	text, status, ok := resultErrorText(err)
	if !ok {
		return false
	}
	return status == 429 || usageLimitRe.MatchString(text)
}

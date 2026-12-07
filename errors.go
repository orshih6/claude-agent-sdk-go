package claude

import (
	"errors"
	"fmt"
	"strings"
)

// ErrSDK matches every error this package returns about Claude Code itself
// (it is the Go form of the Python SDK's ClaudeSDKError base class):
//
//	if errors.Is(err, claude.ErrSDK) { ... }
var ErrSDK = errors.New("claude agent sdk error")

// CLIConnectionError is returned when the SDK cannot start or talk to the
// Claude Code CLI.
type CLIConnectionError struct {
	Message string
	Err     error // underlying cause, if any
}

func (e *CLIConnectionError) Error() string { return e.Message }
func (e *CLIConnectionError) Unwrap() error { return e.Err }
func (e *CLIConnectionError) Is(target error) bool {
	return target == ErrSDK
}

// CLINotFoundError is returned when the Claude Code CLI cannot be found.
// errors.As(err, *CLIConnectionError) also matches it.
type CLINotFoundError struct {
	Message string
	CLIPath string
}

func (e *CLINotFoundError) Error() string {
	if e.CLIPath != "" {
		return e.Message + ": " + e.CLIPath
	}
	return e.Message
}

// Unwrap lets errors.As find a *CLIConnectionError, mirroring the Python
// class hierarchy (CLINotFoundError subclasses CLIConnectionError).
func (e *CLINotFoundError) Unwrap() error {
	return &CLIConnectionError{Message: e.Error()}
}
func (e *CLINotFoundError) Is(target error) bool { return target == ErrSDK }

// ProcessError is returned when the CLI process exits with a failure.
type ProcessError struct {
	Message  string
	ExitCode *int
	Stderr   string
}

func (e *ProcessError) Error() string {
	msg := e.Message
	if e.ExitCode != nil {
		msg = fmt.Sprintf("%s (exit code: %d)", msg, *e.ExitCode)
	}
	if e.Stderr != "" {
		msg = msg + "\nError output: " + e.Stderr
	}
	return msg
}
func (e *ProcessError) Is(target error) bool { return target == ErrSDK }

// ResultError is returned when the CLI exits after reporting a terminal error
// result (a "result" message with is_error=true). It replaces the bare
// "exit code 1" ProcessError and carries the result's payload, so callers can
// branch on why the run failed:
//
//	var re *claude.ResultError
//	if errors.As(err, &re) && re.TerminalReason == "api_error" { retry() }
//
// errors.As(err, *ProcessError) also matches it.
type ResultError struct {
	Message        string
	ExitCode       *int
	Subtype        string   // "error_max_turns", "error_during_execution", ... or "success"
	Errors         []string // error strings reported by the CLI (may be empty)
	Result         string   // the result text; for API failures the "API Error: ..." prose
	APIErrorStatus *int     // HTTP status of the failing API call, if any
	TerminalReason string   // why the run ended, if reported ("api_error", "max_turns", ...)
	SessionID      string
	Data           map[string]any // the raw result message
	cause          error
}

func newResultError(message string, data map[string]any, exitCode *int, cause error) *ResultError {
	if data == nil {
		data = map[string]any{}
	}
	e := &ResultError{Message: message, ExitCode: exitCode, Data: data, cause: cause}
	e.Subtype, _ = data["subtype"].(string)
	e.Errors = normalizeResultErrors(data["errors"])
	e.Result, _ = data["result"].(string)
	if n, ok := asInt(data["api_error_status"]); ok {
		e.APIErrorStatus = &n
	}
	e.TerminalReason, _ = data["terminal_reason"].(string)
	e.SessionID, _ = data["session_id"].(string)
	return e
}

func (e *ResultError) Error() string {
	if e.ExitCode != nil {
		return fmt.Sprintf("%s (exit code: %d)", e.Message, *e.ExitCode)
	}
	return e.Message
}

// Unwrap exposes the ProcessError view of this error, and the original
// ProcessError it replaced.
func (e *ResultError) Unwrap() []error {
	out := []error{&ProcessError{Message: e.Message, ExitCode: e.ExitCode}}
	if e.cause != nil {
		out = append(out, e.cause)
	}
	return out
}
func (e *ResultError) Is(target error) bool { return target == ErrSDK }

// JSONDecodeError is returned when a line of CLI output looks like JSON but
// does not parse, or when a single message exceeds Options.MaxBufferSize.
type JSONDecodeError struct {
	Line string
	Err  error
}

func (e *JSONDecodeError) Error() string {
	line := e.Line
	if len(line) > 100 {
		line = line[:100]
	}
	return "Failed to decode JSON: " + line + "..."
}
func (e *JSONDecodeError) Unwrap() error        { return e.Err }
func (e *JSONDecodeError) Is(target error) bool { return target == ErrSDK }

// MessageParseError is returned when a CLI message cannot be turned into a
// typed Message (a required field is missing or has the wrong type).
type MessageParseError struct {
	Message string
	Data    any
}

func (e *MessageParseError) Error() string        { return e.Message }
func (e *MessageParseError) Is(target error) bool { return target == ErrSDK }

// ControlError is returned by a control request (Interrupt, SetModel, ...)
// that Claude Code answered with an error.
type ControlError struct {
	Message string
}

func (e *ControlError) Error() string        { return e.Message }
func (e *ControlError) Is(target error) bool { return target == ErrSDK }

// normalizeResultErrors turns the "errors" field of a result frame into clean
// strings: a bare string is accepted, and non-string or blank entries are
// dropped.
func normalizeResultErrors(raw any) []string {
	var items []any
	switch v := raw.(type) {
	case string:
		items = []any{v}
	case []any:
		items = v
	case []string:
		for _, s := range v {
			items = append(items, s)
		}
	default:
		return nil
	}
	var out []string
	for _, it := range items {
		if s, ok := it.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}

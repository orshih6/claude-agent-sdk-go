package claude

import (
	"context"
	"iter"
)

// Transport is the raw channel to Claude Code: newline-delimited JSON in both
// directions. The SDK's default is the CLI subprocess; implement this to talk
// to Claude Code some other way (a remote sandbox, a test double).
//
// Write must be safe for concurrent use. Close must bound its own waits: the
// SDK cannot interrupt it.
type Transport interface {
	// Connect starts the transport.
	Connect(ctx context.Context) error
	// Write sends raw data (one or more JSON lines, each ending in "\n").
	Write(ctx context.Context, data string) error
	// ReadMessages yields each JSON object Claude Code sends, then ends when
	// the stream does. A fatal error is yielded once, as the last item.
	ReadMessages(ctx context.Context) iter.Seq2[map[string]any, error]
	// EndInput closes the input stream (stdin).
	EndInput() error
	// Close stops the transport and releases its resources.
	Close() error
	// IsReady reports whether the transport can be written to.
	IsReady() bool
}

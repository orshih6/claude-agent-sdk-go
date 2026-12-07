// Sessions: list this project's saved conversations, read one back, and
// mirror a new run to a session store, then resume it from the store.
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	claude "github.com/orshih6/claude-agent-sdk-go"
)

func main() {
	ctx := context.Background()
	cwd, _ := os.Getwd()

	for _, s := range claude.ListSessions(claude.ListSessionsOptions{Directory: cwd, Limit: 5}) {
		fmt.Printf("%s  %s\n", s.SessionID, s.Summary)
	}

	// Any SessionStore works (Postgres, Redis, S3, ...); this one is in memory.
	store := claude.NewInMemorySessionStore()
	opts := &claude.Options{SessionStore: store, MaxTurns: 1}
	var sessionID string
	for msg, err := range claude.Query(ctx, "Remember the number 42. Reply only: ok", opts) {
		if err != nil {
			log.Fatal(err)
		}
		if r, ok := msg.(*claude.ResultMessage); ok {
			sessionID = r.SessionID
		}
	}

	msgs, err := claude.GetSessionMessagesFromStore(ctx, store, sessionID, "", 0, 0)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("messages in the store:", len(msgs))

	// Resume from the store (works even where the local transcript is gone).
	opts.Resume = sessionID
	for msg, err := range claude.Query(ctx, "Which number did I ask you to remember?", opts) {
		if err != nil {
			log.Fatal(err)
		}
		if m, ok := msg.(*claude.AssistantMessage); ok {
			fmt.Println("Claude:", m.Text())
		}
	}
}

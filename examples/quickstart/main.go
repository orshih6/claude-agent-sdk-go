// Quick start: one prompt, print the answer and the cost.
package main

import (
	"context"
	"fmt"
	"log"

	claude "github.com/orshih6/claude-agent-sdk-go"
)

func main() {
	ctx := context.Background()
	opts := &claude.Options{MaxTurns: 1}
	for msg, err := range claude.Query(ctx, "What is 2 + 2? Answer with just the number.", opts) {
		if err != nil {
			log.Fatal(err)
		}
		switch m := msg.(type) {
		case *claude.AssistantMessage:
			fmt.Println("Claude:", m.Text())
		case *claude.ResultMessage:
			if m.TotalCostUSD != nil {
				fmt.Printf("Cost: $%.4f\n", *m.TotalCostUSD)
			}
		}
	}
}

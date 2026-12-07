// A multi-turn conversation with a Client: follow-ups keep context, and the
// model can be changed mid-session.
package main

import (
	"context"
	"fmt"
	"log"

	claude "github.com/orshih6/claude-agent-sdk-go"
)

func main() {
	ctx := context.Background()
	c := claude.NewClient(&claude.Options{MaxTurns: 1})
	if err := c.Connect(ctx); err != nil {
		log.Fatal(err)
	}
	defer c.Close()

	for _, prompt := range []string{
		"Pick a random animal and tell me only its name.",
		"How many legs does it have? One short sentence.",
	} {
		fmt.Println("You:", prompt)
		if err := c.Query(ctx, prompt); err != nil {
			log.Fatal(err)
		}
		for msg, err := range c.ReceiveResponse(ctx) {
			if err != nil {
				log.Fatal(err)
			}
			if m, ok := msg.(*claude.AssistantMessage); ok {
				fmt.Println("Claude:", m.Text())
			}
		}
		if err := c.SetModel(ctx, "haiku"); err != nil { // the next turn runs on Haiku
			log.Fatal(err)
		}
	}
}

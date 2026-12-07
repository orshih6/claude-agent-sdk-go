// Structured output: the final answer is JSON that matches a schema.
package main

import (
	"context"
	"fmt"
	"log"
	"reflect"

	claude "github.com/orshih6/claude-agent-sdk-go"
)

type Capital struct {
	Country    string `json:"country"`
	Capital    string `json:"capital"`
	Population int    `json:"population" description:"approximate city population"`
}

func main() {
	opts := &claude.Options{OutputFormat: map[string]any{
		"type":   "json_schema",
		"schema": claude.SchemaFor(reflect.TypeOf(Capital{})), // or write the schema by hand
	}}
	for msg, err := range claude.Query(context.Background(), "Tell me about the capital of Mongolia.", opts) {
		if err != nil {
			log.Fatal(err)
		}
		if r, ok := msg.(*claude.ResultMessage); ok {
			fmt.Printf("%+v\n", r.StructuredOutput)
		}
	}
}

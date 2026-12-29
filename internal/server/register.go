package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// What a tool does to the world, for its annotations.
type effect int

const (
	// reads changes nothing.
	reads effect = iota
	// writes changes something without losing anything.
	writes
	// sets changes something; repeating the call changes nothing more.
	sets
	// destroys can lose work or material.
	destroys
	// destroysOnce can lose something and repeating the call changes nothing more.
	destroysOnce
)

type toolSpec struct {
	name        string
	title       string
	description string
	effect      effect
	openWorld   bool
	// enums restricts string arguments, and the elements of lists of strings,
	// to the listed values.
	enums map[string][]string
}

// addTool registers a tool. Whatever it returns or fails with is stripped of
// access codes before it leaves.
func addTool[In, Out any](c *core, spec toolSpec, handler mcp.ToolHandlerFor[In, Out]) {
	destructive := spec.effect == destroys || spec.effect == destroysOnce
	tool := &mcp.Tool{
		Name:        spec.name,
		Description: spec.description,
		Annotations: &mcp.ToolAnnotations{
			Title:           spec.title,
			ReadOnlyHint:    spec.effect == reads,
			IdempotentHint:  spec.effect == reads || spec.effect == sets || spec.effect == destroysOnce,
			DestructiveHint: &destructive,
			OpenWorldHint:   &spec.openWorld,
		},
		InputSchema: inputSchema[In](spec),
	}

	mcp.AddTool(c.server, tool, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		var zero Out

		res, out, err := handler(ctx, req, in)
		if err != nil {
			message := c.secrets.scrub(libraryText(err.Error()))
			c.log.Info("tool failed", "tool", spec.name, "error", message)

			return nil, zero, errors.New(message)
		}

		c.log.Debug("tool done", "tool", spec.name)

		if res != nil {
			for _, content := range res.Content {
				if text, ok := content.(*mcp.TextContent); ok {
					text.Text = c.secrets.scrub(text.Text)
				}
			}
		}

		if out, err = scrubbed(c.secrets, out); err != nil {
			return nil, zero, fmt.Errorf("server: encode the result of %s: %w", spec.name, err)
		}

		// A result that brings its own content also gets the structured result
		// as text: some clients show only that. The SDK does so itself only for
		// a result without content.
		if res != nil && len(res.Content) > 0 {
			data, err := json.Marshal(out)
			if err != nil {
				return nil, zero, fmt.Errorf("server: encode the result of %s: %w", spec.name, err)
			}

			res.Content = append(res.Content, &mcp.TextContent{Text: string(data)})
		}

		return res, out, nil
	})
}

// inputSchema derives the schema of a tool's arguments and adds the enums. It
// panics on a type that has no schema, which is a programming error.
func inputSchema[In any](spec toolSpec) *jsonschema.Schema {
	schema, err := jsonschema.For[In](nil)
	if err != nil {
		panic(fmt.Sprintf("server: schema of %s: %v", spec.name, err))
	}

	// A list is nullable as a slice is, and a value that may be left out as a
	// pointer is, which not every client can read.
	for _, property := range schema.Properties {
		if len(property.Types) == 2 && property.Types[0] == "null" {
			property.Type, property.Types = property.Types[1], nil
		}
	}

	for name, values := range spec.enums {
		property := schema.Properties[name]
		if property == nil {
			panic(fmt.Sprintf("server: %s has no argument %q", spec.name, name))
		}

		if property.Items != nil {
			property = property.Items
		}

		for _, v := range values {
			property.Enum = append(property.Enum, v)
		}
	}

	return schema
}

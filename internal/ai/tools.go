package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Tool calling (OpenAI-compatible "function calling", which LocalAI
// supports for models with a tool-calling template). The model asks for
// tools by name with JSON arguments; the caller runs them and sends the
// results back as "tool" messages.

// Tool describes one tool for the model.
type Tool struct {
	Type     string       `json:"type"` // "function"
	Function ToolFunction `json:"function"`
}

// ToolFunction is a tool's name, description and JSON Schema of its input.
type ToolFunction struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  any    `json:"parameters"`
}

// ToolCall is one call the model asks for.
type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function FunctionCall `json:"function"`
}

// FunctionCall is the tool's name and its arguments as a JSON object.
type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// UnmarshalJSON accepts arguments as a JSON string (the OpenAI format) or,
// as some servers send them, as an object.
func (f *FunctionCall) UnmarshalJSON(b []byte) error {
	var v struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	f.Name = v.Name
	var s string
	switch {
	case len(v.Arguments) == 0 || string(v.Arguments) == "null":
		f.Arguments = "{}"
	case json.Unmarshal(v.Arguments, &s) == nil:
		f.Arguments = s
	default:
		f.Arguments = string(v.Arguments)
	}
	return nil
}

// ErrNoTools means the server or model refused a request with tools.
var ErrNoTools = errors.New("the AI server or model does not support tool calling")

// ChatTools sends a conversation with tools and returns the model's reply:
// either tool calls to run, or the answer (with any reasoning removed).
// With choice "none" the model must answer without calling tools.
func (c Client) ChatTools(ctx context.Context, model string, messages []Message, tools []Tool, choice string) (Message, error) {
	if model == "" {
		return Message{}, errors.New("no model is selected: a platform administrator must choose one in System settings")
	}
	req := map[string]any{"model": model, "messages": messages, "temperature": 0.2, "stream": false}
	if len(tools) > 0 {
		req["tools"] = tools
		if choice == "" {
			choice = "auto"
		}
		req["tool_choice"] = choice
	}
	var r struct {
		Choices []struct {
			Message Message `json:"message"`
		} `json:"choices"`
	}
	if err := c.do(ctx, http.MethodPost, "/v1/chat/completions", req, &r); err != nil {
		var se *ServerError
		if errors.As(err, &se) && se.Status >= 400 && se.Status < 500 && strings.Contains(strings.ToLower(se.Message), "tool") {
			return Message{}, fmt.Errorf("%w: %s", ErrNoTools, se.Message)
		}
		return Message{}, err
	}
	if len(r.Choices) == 0 {
		return Message{}, errors.New("the AI server returned no answer")
	}
	m := r.Choices[0].Message
	m.Role = "assistant"
	m.Content = StripThinking(m.Content)
	for i := range m.ToolCalls {
		if m.ToolCalls[i].ID == "" {
			m.ToolCalls[i].ID = fmt.Sprintf("call_%d", i+1)
		}
		m.ToolCalls[i].Type = "function"
	}
	return m, nil
}

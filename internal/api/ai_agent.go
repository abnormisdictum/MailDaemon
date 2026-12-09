package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/abnormisdictum/maildaemon/internal/ai"
	"github.com/abnormisdictum/maildaemon/internal/mailtools"
	"github.com/abnormisdictum/maildaemon/internal/settings"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

// Ask AI with tools: the model may search, count and read the user's mail
// (the read-only tools of package mailtools) over a few rounds before it
// answers. The tools run in the user's database scope and within the
// user's AI access setting, and cannot change anything; changes still go
// through proposals the user confirms.

const (
	maxCallsPerStep = 4     // tool calls run from one reply
	toolResultChars = 16000 // of one tool result given to the model
	toolBudgetChars = 60000 // of all tool results for one question
)

// toolSteps returns how many tool rounds a model may use, or 0 when the
// platform does not let it use tools.
func (s *Server) toolSteps(ctx context.Context, model string) int {
	var steps int
	err := s.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error {
		on, err := s.settings.Bool(tx, settings.Platform, "", "ai.tools")
		if err != nil || !on {
			return err
		}
		models, err := s.settings.Str(tx, settings.Platform, "", "ai.tool_models")
		if err != nil {
			return err
		}
		if strings.TrimSpace(models) == "" {
			if models, err = s.settings.Str(tx, settings.Platform, "", "ai.chat_model"); err != nil {
				return err
			}
		}
		for _, m := range strings.Split(models, ",") {
			if strings.TrimSpace(m) == model {
				steps, err = s.settings.Int(tx, settings.Platform, "", "ai.tool_steps")
				return err
			}
		}
		return nil
	})
	if err != nil {
		s.log.Error("reading tool settings", "err", err)
		return 0
	}
	return steps
}

func agentPrompt(user, today string) string {
	return "You are the mail assistant in MailDaemon, helping " + user + ". You have tools to search, count and read the user's email. " +
		"Use them to answer: count_messages for numbers and for who or when (it is exact and cheap), search_messages to find messages " +
		"(it returns dates, senders, subjects and snippets), read_message for a message's full text, list_folders for folder and tag names. " +
		"Use filters (from, after, before, folder, …) rather than many words in query; dates are YYYY-MM-DD. " +
		"Each message has a number (ref); cite the messages you used as [1], [2] and so on. " +
		"Answer from what the tools return only; if they do not give the answer, say so plainly instead of guessing. " + dataRule + " " +
		"Answer in the language of the question, concisely, in plain text without Markdown tables. " + today
}

// toolDefs are the mail tools in the AI server's format.
func toolDefs() []ai.Tool {
	var out []ai.Tool
	for _, t := range mailtools.Tools() {
		out = append(out, ai.Tool{Type: "function", Function: ai.ToolFunction{Name: t.Name, Description: t.Description, Parameters: t.Input}})
	}
	return out
}

// agentRun is one question answered with tools.
type agentRun struct {
	env   *mailtools.Env
	steps int

	calls    int                // tool calls run
	read     []mailtools.Source // messages read in full
	note     string             // for the user, such as a budget that ran out
	fallback bool               // the model or server cannot use tools: answer without them
}

// run lets the model call tools until it answers, for at most a.steps
// rounds and toolBudgetChars of results; then it must answer.
func (a *agentRun) run(ctx context.Context, c ai.Client, model string, msgs []ai.Message, status func(string)) (string, error) {
	defs := toolDefs()
	used := 0
	for step := 0; ; step++ {
		offer := defs
		last := step >= a.steps || used >= toolBudgetChars
		if last {
			// Without tools the model has to answer.
			offer = nil
			msgs = append(msgs, ai.Message{Role: "user", Content: "Answer now from what you have found; no more tools."})
			status("Writing the answer…")
		}
		reply, err := c.ChatTools(ctx, model, msgs, offer, "")
		if err != nil {
			var se *ai.ServerError
			if step == 0 && (errors.Is(err, ai.ErrNoTools) || errors.As(err, &se) && se.Status >= 400 && se.Status < 500) {
				a.fallback = true
				a.note = "The model could not use tools, so it answered from the messages found by a search."
			}
			return "", err
		}
		if len(reply.ToolCalls) == 0 || last {
			if strings.TrimSpace(reply.Content) == "" {
				return "", errors.New("the model gave no answer")
			}
			if used >= toolBudgetChars {
				a.note = "The assistant read as much mail as one question allows; the answer may be incomplete."
			}
			return reply.Content, nil
		}
		msgs = append(msgs, ai.Message{Role: "assistant", Content: reply.Content, ToolCalls: reply.ToolCalls})
		for i, call := range reply.ToolCalls {
			var content string
			if i >= maxCallsPerStep {
				content = `{"error":"Too many tool calls at once; make fewer."}`
			} else {
				status(describeCall(call))
				a.calls++
				res, err := mailtools.Call(ctx, a.env, call.Function.Name, json.RawMessage(call.Function.Arguments))
				var ae *mailtools.ArgError
				switch {
				case errors.As(err, &ae):
					content = toolJSON(map[string]string{"error": ae.Msg})
				case err != nil:
					return "", err
				default:
					content = toolJSON(res)
					if call.Function.Name == "read_message" {
						a.noteRead(res)
					}
				}
				if len(content) > toolResultChars {
					content = content[:toolResultChars] + ` … (cut: ask for less, such as a smaller limit)`
				}
				used += len(content)
			}
			msgs = append(msgs, ai.Message{Role: "tool", ToolCallID: call.ID, Content: content})
		}
	}
}

func toolJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return `{"error":"internal error"}`
	}
	return string(b)
}

func (a *agentRun) noteRead(res any) {
	m, ok := res.(map[string]any)
	if !ok {
		return
	}
	if h, ok := m["message"].(mailtools.Header); ok && len(a.read) < 10 {
		if src, ok := a.env.Refs.Lookup(h.ID); ok {
			a.read = append(a.read, src)
		}
	}
}

// describeCall says what a tool call does, for the user waiting.
func describeCall(call ai.ToolCall) string {
	var f mailtools.Filter
	_ = json.Unmarshal([]byte(call.Function.Arguments), &f)
	var parts []string
	if f.Query != "" {
		parts = append(parts, "“"+f.Query+"”")
	}
	if f.From != "" {
		parts = append(parts, "from "+f.From)
	}
	if f.To != "" {
		parts = append(parts, "to "+f.To)
	}
	if f.Folder != "" {
		parts = append(parts, "in "+f.Folder)
	}
	if f.After != "" || f.Before != "" {
		parts = append(parts, strings.TrimSpace(fmt.Sprintf("%s – %s", f.After, f.Before)))
	}
	what := strings.Join(parts, ", ")
	switch call.Function.Name {
	case "search_messages":
		return strings.TrimSpace("Searching " + what)
	case "count_messages":
		return strings.TrimSpace("Counting " + what)
	case "read_message":
		return "Reading a message"
	case "list_folders":
		return "Looking at your folders"
	}
	return "Using " + call.Function.Name
}

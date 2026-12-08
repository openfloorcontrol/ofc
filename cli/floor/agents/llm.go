// Package agents implements concrete Agent types — LLMAgent (OpenAI-compatible
// chat-completion API) and ACPAgent (external Agent Client Protocol process).
// Both depend only on the floor.AgentTurn interface and floor's small value
// types (ChatMessage, Event variants, ToolInteraction). Neither reaches into
// the Floor or Session concrete types.
package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/openfloorcontrol/ofc/blueprint"
	"github.com/openfloorcontrol/ofc/floor"
	"github.com/openfloorcontrol/ofc/furniture"
	llmsdk "github.com/openfloorcontrol/ofc/llm"
)

// LLMAgent is an agent backed by an OpenAI-compatible LLM API.
type LLMAgent struct {
	agent *blueprint.Agent
}

// NewLLM creates an LLM agent from a blueprint agent definition.
func NewLLM(agent *blueprint.Agent) *LLMAgent {
	return &LLMAgent{agent: agent}
}

func (a *LLMAgent) AgentID() string { return a.agent.ID }

// Run executes one LLM agent turn: build context, call LLM, handle tool calls,
// post results to the bound room. Blocks until complete.
func (a *LLMAgent) Run(ctx context.Context, turn floor.AgentTurn) error {
	client := llmsdk.NewClient(a.agent.Endpoint, a.agent.Key)
	client.Thinking = thinkingConfig(a.agent)
	client.MaxTokens = a.agent.OutputLimit
	client.ReasoningEffort = a.agent.Effort
	client.Temperature = a.agent.Temperature
	if a.agent.ResponseFormat != nil {
		format, err := json.Marshal(a.agent.ResponseFormat)
		if err != nil {
			err = fmt.Errorf("agent %s: response_format: %w", a.agent.ID, err)
			turn.Status(floor.AgentErrorEvent{AgentID: a.agent.ID, Err: err})
			return err
		}
		client.ResponseFormat = format
	}
	messages, err := a.buildContext(turn)
	if err != nil {
		turn.Status(floor.AgentErrorEvent{AgentID: a.agent.ID, Err: err})
		return err
	}
	tools := a.buildTools(turn)

	var fullResponse, fullReasoning strings.Builder
	var interactions []floor.ToolInteraction
	limit := a.agent.ModelCallLimit()
	limited := true // until an answer comes without tool calls

	// Emit agent label before first token
	turn.Stream(floor.AgentLabel{AgentID: a.agent.ID})

	for range limit {
		// Check for cancellation
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		result, err := client.ChatStream(a.agent.Model, messages, tools,
			llmsdk.StreamHandler{
				OnToken: func(token string) {
					turn.Stream(floor.TokenStreamed{AgentID: a.agent.ID, Token: token})
				},
				OnThought: func(token string) {
					turn.Stream(floor.ThoughtStreamed{AgentID: a.agent.ID, Token: token})
				},
				OnRetry: func(r llmsdk.Retry) {
					turn.Stream(floor.ModelRetry{AgentID: a.agent.ID, Model: a.agent.Model,
						Attempt: r.Attempt, Wait: ptr(r.Wait), Error: r.Err.Error()})
				},
			})
		turn.Stream(floor.ModelCall{
			AgentID:      a.agent.ID,
			Model:        a.agent.Model,
			Duration:     ptr(result.Duration),
			FirstToken:   result.FirstToken,
			FirstContent: result.FirstContent,
			Attempts:     result.Attempts,
			RetryTime:    ptr(result.RetryTime),
			Usage:        result.Usage,

			FinishReason: result.FinishReason,
		})
		turn.ReportUsage(result.Usage)
		if result.CutOff() {
			limit := "the model's own limit"
			if n := a.agent.OutputLimit; n > 0 {
				limit = fmt.Sprintf("max_output_tokens: %d", n)
			}
			turn.Status(floor.InfoEvent{Text: fmt.Sprintf("%s's reply was cut off (%s)", a.agent.ID, limit)})
		}
		if err != nil {
			turn.Status(floor.AgentErrorEvent{
				AgentID: a.agent.ID,
				Err:     err,
				Partial: fullResponse.String(),
			})
			return err
		}

		fullResponse.WriteString(result.Content)
		fullReasoning.WriteString(result.Reasoning)

		// No tool calls — done
		if len(result.ToolCalls) == 0 {
			limited = false
			break
		}

		// Execute tool calls
		expanded := a.expandToolCalls(turn, result.ToolCalls)

		calls := make([]llmsdk.ToolCall, 0, len(expanded))
		for _, ex := range expanded {
			calls = append(calls, ex.Call)
		}
		messages = append(messages, llmsdk.Message{
			Role:      "assistant",
			Content:   result.Content,
			ToolCalls: calls,
		})

		for _, ex := range expanded {
			interactions = append(interactions, floor.ToolInteraction{
				Command:   ex.Title,
				Output:    ex.Output,
				CallID:    ex.Call.ID,
				Tool:      ex.Call.Function.Name,
				Arguments: ex.Call.Function.Arguments,
			})

			messages = append(messages, llmsdk.Message{
				Role:       "tool",
				Content:    ex.Output,
				ToolCallID: ex.Call.ID,
			})
		}
	}

	if limited {
		turn.Status(floor.InfoEvent{Text: fmt.Sprintf("%s stopped at its limit of model calls (max_model_calls: %d)", a.agent.ID, limit)})
	}

	content := fullResponse.String()

	// Check for [PASS] or empty response (LLM returned nothing)
	if strings.Contains(strings.ToLower(content), "[pass]") || (strings.TrimSpace(content) == "" && len(interactions) == 0) {
		turn.Status(floor.AgentPassedEvent{AgentID: a.agent.ID})
		return nil
	}

	// Post the final message
	turn.Reply(floor.ChatMessage{
		From:             a.agent.ID,
		Content:          content,
		Reasoning:        fullReasoning.String(),
		ToolInteractions: interactions,
	})
	return nil
}

func ptr[T any](v T) *T { return &v }

// thinkingConfig maps the agent's blueprint settings onto the client's
// reasoning separation. An unset mode means auto.
func thinkingConfig(a *blueprint.Agent) llmsdk.Thinking {
	t := llmsdk.Thinking{Mode: llmsdk.Mode(a.Thinking)}
	if len(a.ThinkingTags) == 2 {
		t.OpenTag, t.CloseTag = a.ThinkingTags[0], a.ThinkingTags[1]
	}
	return t
}

// buildContext converts the agent's accumulated context to LLM messages,
// applying tool_context filtering.
func (a *LLMAgent) buildContext(turn floor.AgentTurn) ([]llmsdk.Message, error) {
	prompt, err := a.agent.RenderPrompt()
	if err != nil {
		return nil, fmt.Errorf("agent %s: prompt template: %w", a.agent.ID, err)
	}

	messages := []llmsdk.Message{
		{Role: "system", Content: prompt},
	}

	chatMsgs := turn.Entries()

	for _, msg := range chatMsgs {
		if msg.From == "@system" {
			// System messages (room transitions, etc.)
			messages = append(messages, llmsdk.Message{
				Role:    "system",
				Content: msg.Content,
			})
		} else if msg.From == a.agent.ID {
			// Own messages: role = "assistant", with the tool calls exactly
			// as the agent made them. Interactions stored without the call
			// (CallID empty) are not replayed.
			var replayed []floor.ToolInteraction
			for _, ti := range msg.ToolInteractions {
				if ti.CallID != "" {
					replayed = append(replayed, ti)
				}
			}
			if len(replayed) > 0 {
				// Batch all tool calls into one assistant message
				var calls []llmsdk.ToolCall
				for _, ti := range replayed {
					call := llmsdk.ToolCall{ID: ti.CallID, Type: "function"}
					call.Function.Name = ti.Tool
					call.Function.Arguments = ti.Arguments
					calls = append(calls, call)
				}
				messages = append(messages, llmsdk.Message{
					Role:      "assistant",
					ToolCalls: calls,
				})
				// Tool results
				for _, ti := range replayed {
					messages = append(messages, llmsdk.Message{
						Role:       "tool",
						Content:    ti.Output,
						ToolCallID: ti.CallID,
					})
				}
				// Final response after tool use
				if msg.Content != "" {
					messages = append(messages, llmsdk.Message{
						Role:    "assistant",
						Content: msg.Content,
					})
				}
			} else {
				messages = append(messages, llmsdk.Message{
					Role:    "assistant",
					Content: msg.Content,
				})
			}
		} else {
			// Other participants: role = "user", apply tool_context filtering.
			// The text starts with the speaker ("@hiro: "), as for ACP
			// agents; Name carries it too, but providers that don't support
			// it drop it on the way to the model.
			content := msg.From + ": " + msg.Content
			if len(msg.ToolInteractions) > 0 {
				toolSummary := floor.FormatToolInteractions(msg.ToolInteractions, a.agent.ToolContext)
				if toolSummary != "" {
					content += "\n\n" + toolSummary
				}
			}
			images, notes := a.loadImages(turn, msg.Attachments)
			for _, note := range notes {
				content += "\n" + note
			}
			messages = append(messages, llmsdk.Message{
				Role:    "user",
				Content: content,
				Name:    strings.TrimPrefix(msg.From, "@"),
				Images:  images,
			})
		}
	}

	return messages, nil
}

// loadImages turns a message's attachments into images for the model,
// or, for a model without vision and for images that fail to load, into
// notes for the message text.
func (a *LLMAgent) loadImages(turn floor.AgentTurn, atts []floor.Attachment) (images []llmsdk.Image, notes []string) {
	for _, att := range atts {
		if !a.agent.Vision {
			notes = append(notes, imageNote(att))
			continue
		}
		data, err := turn.AttachmentData(att.ID)
		if err != nil {
			notes = append(notes, missingImageNote(att, err))
			continue
		}
		images = append(images, llmsdk.Image{MIME: att.MIME, Data: data})
	}
	return images, notes
}

// buildTools constructs the tool list for this agent.
func (a *LLMAgent) buildTools(turn floor.AgentTurn) []llmsdk.Tool {
	var tools []llmsdk.Tool
	for _, fname := range a.agent.Furniture {
		f, ok := turn.Furniture(fname)
		if !ok {
			continue
		}
		for _, t := range f.Tools() {
			tools = append(tools, furnitureToolToLLM(fname, t))
		}
	}
	return tools
}

// expandToolCalls processes tool calls, splitting concatenated JSON arguments.
func (a *LLMAgent) expandToolCalls(turn floor.AgentTurn, toolCalls []llmsdk.ToolCall) []expandedCall {
	var result []expandedCall
	for _, tc := range toolCalls {
		result = append(result, a.dispatchToolCall(turn, tc)...)
	}
	return result
}

// dispatchToolCall executes a tool call.
func (a *LLMAgent) dispatchToolCall(turn floor.AgentTurn, tc llmsdk.ToolCall) []expandedCall {
	name := tc.Function.Name

	// Check for furniture tool (namespaced as furniture__tool)
	if parts := strings.SplitN(name, "__", 2); len(parts) == 2 {
		return a.dispatchFurnitureCall(turn, tc, parts[0], parts[1])
	}

	return []expandedCall{a.runCall(turn, tc, name, func() (string, error) {
		return "", fmt.Errorf("unknown tool %q", name)
	})}
}

func (a *LLMAgent) dispatchFurnitureCall(turn floor.AgentTurn, tc llmsdk.ToolCall, furnitureName, toolName string) []expandedCall {
	title := fmt.Sprintf("%s.%s", furnitureName, toolName)

	f, ok := turn.Furniture(furnitureName)
	if !ok {
		return []expandedCall{a.runCall(turn, tc, title, func() (string, error) {
			return "", fmt.Errorf("no furniture %q available to %s", furnitureName, a.agent.ID)
		})}
	}

	argsList, err := parseJSONObjects(tc.Function.Arguments)
	if err != nil {
		return []expandedCall{a.runCall(turn, tc, title, func() (string, error) {
			return "", fmt.Errorf("invalid arguments: %v", err)
		})}
	}

	var expanded []expandedCall
	for i, args := range argsList {
		argsJSON, _ := json.Marshal(args)
		call := llmsdk.ToolCall{
			ID:   tc.ID,
			Type: tc.Type,
		}
		call.Function.Name = tc.Function.Name
		call.Function.Arguments = string(argsJSON)
		if i > 0 {
			call.ID = fmt.Sprintf("%s_%d", tc.ID, i)
		}

		expanded = append(expanded, a.runCall(turn, call, title, func() (string, error) {
			result, err := f.Call(toolName, args)
			if err != nil {
				return "", err
			}
			return furniture.ResultText(result)
		}))
	}
	return expanded
}

// runCall runs one tool call, streaming its start and its result. An
// error becomes the call's output.
func (a *LLMAgent) runCall(turn floor.AgentTurn, call llmsdk.ToolCall, title string, run func() (string, error)) expandedCall {
	args := jsonArguments(call.Function.Arguments)
	turn.Stream(floor.ToolCallStarted{AgentID: a.agent.ID, ID: call.ID, Title: title, Arguments: args})

	start := time.Now()
	output, err := run()
	duration := ptr(time.Since(start))
	if err != nil {
		output = fmt.Sprintf("[ERROR: %v]", err)
	}

	turn.Stream(floor.ToolCallResult{AgentID: a.agent.ID, ID: call.ID, Title: title,
		Arguments: args, Output: output, Duration: duration})
	return expandedCall{Call: call, Title: title, Output: output}
}

// jsonArguments is a model's tool call arguments as a JSON value: as they
// are if they are valid JSON, else as a string holding the raw text.
func jsonArguments(s string) json.RawMessage {
	if json.Valid([]byte(s)) {
		return json.RawMessage(s)
	}
	quoted, _ := json.Marshal(s)
	return quoted
}

// --- Shared tool helpers ---

// expandedCall holds one tool call with its result, ready for the message history.
type expandedCall struct {
	Call   llmsdk.ToolCall
	Title  string
	Output string
}

// furnitureToolToLLM converts a furniture tool to an LLM tool definition.
// Tool names are namespaced as {furniture}__{tool} to avoid collisions.
func furnitureToolToLLM(furnitureName string, t furniture.Tool) llmsdk.Tool {
	tool := llmsdk.Tool{Type: "function"}
	tool.Function.Name = furnitureName + "__" + t.Name
	tool.Function.Description = fmt.Sprintf("[%s] %s", furnitureName, t.Description)
	tool.Function.Parameters = t.Parameters
	return tool
}

// parseJSONObjects decodes one or more concatenated JSON objects from a string.
// Handles the case where LLM providers concatenate multiple tool call arguments
// into a single string (e.g. {"a":1}{"b":2}).
func parseJSONObjects(s string) ([]map[string]interface{}, error) {
	dec := json.NewDecoder(strings.NewReader(s))
	var results []map[string]interface{}
	for dec.More() {
		var obj map[string]interface{}
		if err := dec.Decode(&obj); err != nil {
			return nil, err
		}
		results = append(results, obj)
	}
	if len(results) == 0 {
		return []map[string]interface{}{{}}, nil
	}
	return results, nil
}

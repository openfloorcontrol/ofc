package agents

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"

	acpsdk "github.com/coder/acp-go-sdk"
	acpclient "github.com/openfloorcontrol/ofc/acp"
	"github.com/openfloorcontrol/ofc/blueprint"
	"github.com/openfloorcontrol/ofc/floor"
)

// ACPAgent is an agent backed by the Agent Client Protocol (external process).
// Subprocess lifecycle (spawn, MCP server URL list) lives in floor/floor_acp.go
// because it's a Floor-level concern.
type ACPAgent struct {
	agent *blueprint.Agent
}

// NewACP creates an ACP agent from a blueprint agent definition.
func NewACP(agent *blueprint.Agent) *ACPAgent {
	return &ACPAgent{agent: agent}
}

func (a *ACPAgent) AgentID() string { return a.agent.ID }

// Run executes one ACP agent turn: build context, prompt session, post results.
// Blocks until complete.
func (a *ACPAgent) Run(ctx context.Context, turn floor.AgentTurn) error {
	subproc, err := turn.ACPSubprocess()
	if err != nil {
		turn.Status(floor.AgentErrorEvent{AgentID: a.agent.ID, Err: err})
		return err
	}

	client := subproc.Client
	client.Reset()

	// Wire ACP callbacks to stream events
	client.OnToken = func(token string) {
		turn.Stream(floor.TokenStreamed{AgentID: a.agent.ID, Token: token})
	}
	client.OnThought = func(token string) {
		turn.Stream(floor.ThoughtStreamed{AgentID: a.agent.ID, Token: token})
	}
	client.OnToolCall = func(tc acpclient.ToolCall) {
		turn.Stream(floor.ToolCallStarted{AgentID: a.agent.ID, ID: tc.ID, Title: tc.Title, Arguments: tc.Arguments})
	}
	client.OnToolOutput = func(id, output string) {
		turn.Stream(floor.ToolCallOutput{AgentID: a.agent.ID, ID: id, Output: output})
	}
	client.OnToolResult = func(tr acpclient.ToolResult) {
		turn.Stream(floor.ToolCallResult{AgentID: a.agent.ID, ID: tr.ID, Title: tr.Title,
			Arguments: tr.Arguments, Output: tr.Output, Duration: tr.Duration})
	}

	// Emit agent label before first token
	turn.Stream(floor.AgentLabel{AgentID: a.agent.ID})

	blocks, err := a.buildACPContext(turn, subproc.AcceptsImages)
	if err != nil {
		turn.Status(floor.AgentErrorEvent{AgentID: a.agent.ID, Err: err})
		return err
	}
	turn.Debug("ACP prompt for %s (%d blocks)", a.agent.ID, len(blocks))

	tokens, err := subproc.Prompt(ctx, blocks)
	turn.ReportUsage(tokens)
	if err != nil {
		turn.Status(floor.AgentErrorEvent{
			AgentID: a.agent.ID,
			Err:     fmt.Errorf("ACP prompt failed: %w", err),
			Partial: client.ResponseText.String(),
		})
		return err
	}

	// Convert ACP tool interactions to floor tool interactions
	var interactions []floor.ToolInteraction
	for _, ti := range client.Interactions {
		interactions = append(interactions, floor.ToolInteraction{
			Command:   ti.Command,
			Output:    ti.Output,
			Arguments: ti.Arguments,
		})
	}

	content := client.ResponseText.String()

	// Check for [PASS]
	if strings.Contains(strings.ToLower(content), "[pass]") {
		turn.Status(floor.AgentPassedEvent{AgentID: a.agent.ID})
		return nil
	}

	// Post the final message
	turn.Reply(floor.ChatMessage{
		From:             a.agent.ID,
		Content:          content,
		ToolInteractions: interactions,
	})
	return nil
}

// buildACPContext builds content blocks for the ACP agent prompt.
// Uses Delta() to send only new messages since the last prompt; ACP
// agents maintain their own session state, so we skip the agent's own
// messages (it already remembers them) and only send the system prompt
// once. A message's images follow its text as image blocks if the agent
// accepts images, else as notes in the text.
func (a *ACPAgent) buildACPContext(turn floor.AgentTurn, acceptsImages bool) ([]acpsdk.ContentBlock, error) {
	var blocks []acpsdk.ContentBlock

	delta := turn.Delta()
	// "First prompt" is when the delta equals the full history. We
	// detect this by comparing delta length to entry count.
	entries := turn.Entries()
	isFirstPrompt := len(delta) == len(entries)

	// Only include system prompt on first prompt (ACP agent remembers it)
	if isFirstPrompt && a.agent.Prompt != "" {
		prompt, err := a.agent.RenderPrompt()
		if err != nil {
			return nil, fmt.Errorf("agent %s: prompt template: %w", a.agent.ID, err)
		}
		blocks = append(blocks, acpsdk.TextBlock("[System] "+prompt))
	}

	for _, msg := range delta {
		// Skip own messages — ACP agent already has these in session memory
		if msg.From == a.agent.ID {
			continue
		}

		var sb strings.Builder
		if msg.From == "@system" {
			sb.WriteString("[System] ")
			sb.WriteString(msg.Content)
		} else {
			sb.WriteString(msg.From)
			sb.WriteString(": ")
			sb.WriteString(msg.Content)

			if len(msg.ToolInteractions) > 0 {
				summary := floor.FormatToolInteractions(msg.ToolInteractions, a.agent.ToolContext)
				if summary != "" {
					sb.WriteString("\n")
					sb.WriteString(summary)
				}
			}
		}

		var images []acpsdk.ContentBlock
		for _, att := range msg.Attachments {
			if !acceptsImages {
				sb.WriteString("\n" + imageNote(att))
				continue
			}
			data, err := turn.AttachmentData(att.ID)
			if err != nil {
				sb.WriteString("\n" + missingImageNote(att, err))
				continue
			}
			images = append(images, acpsdk.ImageBlock(base64.StdEncoding.EncodeToString(data), att.MIME))
		}

		blocks = append(blocks, acpsdk.TextBlock(sb.String()))
		blocks = append(blocks, images...)
	}

	blocks = append(blocks, acpsdk.TextBlock("Your turn to respond."))

	// Mark all entries as sent so next Delta() only returns new messages.
	turn.MarkSent()

	return blocks, nil
}

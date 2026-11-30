// Package acp implements the ACP (Agent Control Protocol) client,
// handling communication with ACP agent subprocesses.
package acp

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/openfloorcontrol/ofc/sandbox"
)

// ToolInteraction records one tool call and its result for floor-level tracking.
type ToolInteraction struct {
	Command   string
	Output    string
	Arguments string // JSON; empty if the agent didn't send them
}

// FloorClient implements the acp.Client interface.
// It handles callbacks from ACP agents by proxying to sandbox/filesystem.
type FloorClient struct {
	Sandbox      *sandbox.Sandbox
	WorkspaceDir string
	Terminals    *TerminalManager
	DebugFunc    func(string) // if set, debug messages are routed here
	LogWriter    io.Writer    // optional log file writer (plain text, no ANSI)

	// Per-prompt state (set before each Prompt call, reset after)
	OnToken func(string)
	// OnThought receives agent reasoning, kept out of the response text.
	OnThought func(string)
	// OnToolCall is called when a tool call starts, and again when the
	// agent announces the same call anew, e.g. with a better title.
	OnToolCall func(ToolCall)
	// OnToolOutput receives streaming output of an in-flight tool call.
	OnToolOutput func(id, output string)
	// OnToolResult is called once per tool call, when it completes or fails.
	OnToolResult   func(ToolResult)
	ResponseText   strings.Builder
	Interactions   []ToolInteraction
	toolCalls      map[string]*toolCall // by toolCallId
	lastToolCallID string               // most recent tool_call ID (for terminal correlation)
	termToolCalls  map[string]string    // terminalId → toolCallId

	mu sync.Mutex
}

// ToolCall is a tool call as the agent announced it.
type ToolCall struct {
	ID        string
	Title     string
	Arguments json.RawMessage // the agent's raw input; nil if it hasn't sent any
}

// ToolResult is a tool call that ended. The output of a failed call
// starts with "[ERROR: ".
type ToolResult struct {
	ToolCall
	Output   string
	Duration *time.Duration // nil if the agent only reported the call once it had ended
}

// toolCall is what the client knows of one tool call of the prompt.
type toolCall struct {
	ToolCall
	started time.Time // zero if the agent only reported the call once it had ended
	output  strings.Builder
	ended   bool
}

var _ acpsdk.Client = (*FloorClient)(nil)

// NewFloorClient creates a new floor client that handles ACP callbacks.
// TerminalManager is always created — it supports both sandbox and host execution.
func NewFloorClient(sb *sandbox.Sandbox, workspaceDir string) *FloorClient {
	return &FloorClient{
		Sandbox:       sb,
		WorkspaceDir:  workspaceDir,
		Terminals:     NewTerminalManager(sb),
		toolCalls:     make(map[string]*toolCall),
		termToolCalls: make(map[string]string),
	}
}

// Reset clears per-prompt state before a new prompt.
func (c *FloorClient) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ResponseText.Reset()
	c.Interactions = nil
	c.toolCalls = make(map[string]*toolCall)
	c.termToolCalls = make(map[string]string)
	c.lastToolCallID = ""
}

// updateToolCall applies what the agent reported about a tool call: a
// tool_call or a tool_call_update. title is empty in an update that
// doesn't change it, rawInput nil and status empty likewise.
func (c *FloorClient) updateToolCall(id, title string, rawInput any, content []acpsdk.ToolCallContent, status acpsdk.ToolCallStatus, announced bool) {
	ends := status == acpsdk.ToolCallStatusCompleted || status == acpsdk.ToolCallStatusFailed

	c.mu.Lock()
	tc, known := c.toolCalls[id]
	if !known {
		tc = &toolCall{ToolCall: ToolCall{ID: id}}
		if !ends {
			tc.started = time.Now()
		}
		c.toolCalls[id] = tc
	}
	if tc.ended {
		c.mu.Unlock()
		return
	}
	if title != "" {
		tc.Title = title
	}
	if rawInput != nil {
		if args, err := json.Marshal(rawInput); err == nil {
			tc.Arguments = args
		}
	}
	tc.output.WriteString(extractToolCallText(content))
	started := tc.ToolCall

	var result *ToolResult
	if ends {
		tc.ended = true
		output := tc.output.String()
		if status == acpsdk.ToolCallStatusFailed {
			output = fmt.Sprintf("[ERROR: %s]", cmp.Or(output, "tool call failed"))
		}
		result = &ToolResult{ToolCall: tc.ToolCall, Output: output}
		if !tc.started.IsZero() {
			d := time.Since(tc.started)
			result.Duration = &d
		}
		c.Interactions = append(c.Interactions, ToolInteraction{
			Command:   tc.Title,
			Output:    output,
			Arguments: string(tc.Arguments),
		})
	}
	c.mu.Unlock()

	if (announced || !known) && c.OnToolCall != nil {
		c.OnToolCall(started)
	}
	if result != nil {
		c.debug(fmt.Sprintf("tool_call_ended: %s status=%s output_len=%d", id, status, len(result.Output)))
		if c.OnToolResult != nil {
			c.OnToolResult(*result)
		}
	}
}

func (c *FloorClient) debug(msg string) {
	if c.DebugFunc != nil {
		c.DebugFunc(msg)
	}
	if c.LogWriter != nil {
		fmt.Fprintf(c.LogWriter, "  [acp] %s\n", msg)
	}
}

// --- acp.Client interface ---

func (c *FloorClient) SessionUpdate(ctx context.Context, params acpsdk.SessionNotification) error {
	u := params.Update

	switch {
	case u.AgentMessageChunk != nil:
		if u.AgentMessageChunk.Content.Text != nil {
			text := u.AgentMessageChunk.Content.Text.Text
			c.mu.Lock()
			c.ResponseText.WriteString(text)
			onToken := c.OnToken
			c.mu.Unlock()
			if onToken != nil {
				onToken(text)
			}
		}

	case u.ToolCall != nil:
		tcID := string(u.ToolCall.ToolCallId)
		c.debug(fmt.Sprintf("tool_call: %s id=%s (%s)", u.ToolCall.Title, tcID, u.ToolCall.Status))
		c.mu.Lock()
		c.lastToolCallID = tcID
		c.mu.Unlock()
		c.updateToolCall(tcID, u.ToolCall.Title, u.ToolCall.RawInput, u.ToolCall.Content, u.ToolCall.Status, true)

	case u.ToolCallUpdate != nil:
		tcID := string(u.ToolCallUpdate.ToolCallId)
		var status acpsdk.ToolCallStatus
		if u.ToolCallUpdate.Status != nil {
			status = *u.ToolCallUpdate.Status
		}
		c.debug(fmt.Sprintf("tool_call_update: %s status=%s", tcID, status))
		c.updateToolCall(tcID, "", u.ToolCallUpdate.RawInput, u.ToolCallUpdate.Content, status, false)

	case u.AgentThoughtChunk != nil:
		if u.AgentThoughtChunk.Content.Text != nil {
			c.mu.Lock()
			onThought := c.OnThought
			c.mu.Unlock()
			if onThought != nil {
				onThought(u.AgentThoughtChunk.Content.Text.Text)
			}
		}

	case u.Plan != nil:
		// TODO: surface plan updates (Claude Code's todo list) as floor
		// events instead of dropping them.
	}

	return nil
}

func (c *FloorClient) RequestPermission(ctx context.Context, params acpsdk.RequestPermissionRequest) (acpsdk.RequestPermissionResponse, error) {
	// Auto-approve for v1
	c.debug("auto-approving permission request")
	if len(params.Options) > 0 {
		// Find the first "allow" option
		for _, opt := range params.Options {
			if opt.Kind == acpsdk.PermissionOptionKindAllowOnce || opt.Kind == acpsdk.PermissionOptionKindAllowAlways {
				return acpsdk.RequestPermissionResponse{
					Outcome: acpsdk.RequestPermissionOutcome{
						Selected: &acpsdk.RequestPermissionOutcomeSelected{
							OptionId: opt.OptionId,
							Outcome:  "selected",
						},
					},
				}, nil
			}
		}
		// Fallback: pick first option
		return acpsdk.RequestPermissionResponse{
			Outcome: acpsdk.RequestPermissionOutcome{
				Selected: &acpsdk.RequestPermissionOutcomeSelected{
					OptionId: params.Options[0].OptionId,
					Outcome:  "selected",
				},
			},
		}, nil
	}
	return acpsdk.RequestPermissionResponse{}, nil
}

// --- File system callbacks ---

func (c *FloorClient) ReadTextFile(ctx context.Context, params acpsdk.ReadTextFileRequest) (acpsdk.ReadTextFileResponse, error) {
	path := params.Path
	if !filepath.IsAbs(path) {
		path = filepath.Join(c.WorkspaceDir, path)
	}
	c.debug(fmt.Sprintf("acp read_file: %s", path))

	var content string
	if c.Sandbox != nil {
		// Read from sandbox container
		output, err := c.Sandbox.Execute(fmt.Sprintf("cat %q", path))
		if err != nil {
			return acpsdk.ReadTextFileResponse{}, fmt.Errorf("read %s in sandbox: %w", path, err)
		}
		content = output
	} else {
		data, err := os.ReadFile(path)
		if err != nil {
			return acpsdk.ReadTextFileResponse{}, fmt.Errorf("read %s: %w", path, err)
		}
		content = string(data)
	}

	// Apply line/limit if specified
	if params.Line != nil || params.Limit != nil {
		lines := strings.Split(content, "\n")
		start := 0
		if params.Line != nil && *params.Line > 0 {
			start = *params.Line - 1
			if start > len(lines) {
				start = len(lines)
			}
		}
		end := len(lines)
		if params.Limit != nil && *params.Limit > 0 {
			if start+*params.Limit < end {
				end = start + *params.Limit
			}
		}
		content = strings.Join(lines[start:end], "\n")
	}

	return acpsdk.ReadTextFileResponse{Content: content}, nil
}

func (c *FloorClient) WriteTextFile(ctx context.Context, params acpsdk.WriteTextFileRequest) (acpsdk.WriteTextFileResponse, error) {
	path := params.Path
	if !filepath.IsAbs(path) {
		path = filepath.Join(c.WorkspaceDir, path)
	}
	c.debug(fmt.Sprintf("acp write_file: %s (%d bytes)", path, len(params.Content)))

	if c.Sandbox != nil {
		// Write into sandbox container
		dir := filepath.Dir(path)
		_, _ = c.Sandbox.Execute(fmt.Sprintf("mkdir -p %q", dir))
		// Use heredoc to avoid shell escaping issues with content
		cmd := fmt.Sprintf("cat > %q << 'OFC_EOF'\n%s\nOFC_EOF", path, params.Content)
		_, err := c.Sandbox.Execute(cmd)
		if err != nil {
			return acpsdk.WriteTextFileResponse{}, fmt.Errorf("write %s in sandbox: %w", path, err)
		}
	} else {
		dir := filepath.Dir(path)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return acpsdk.WriteTextFileResponse{}, fmt.Errorf("mkdir %s: %w", dir, err)
		}
		if err := os.WriteFile(path, []byte(params.Content), 0o644); err != nil {
			return acpsdk.WriteTextFileResponse{}, fmt.Errorf("write %s: %w", path, err)
		}
	}

	return acpsdk.WriteTextFileResponse{}, nil
}

// --- Terminal callbacks ---

func (c *FloorClient) CreateTerminal(ctx context.Context, params acpsdk.CreateTerminalRequest) (acpsdk.CreateTerminalResponse, error) {
	c.debug(fmt.Sprintf("acp terminal: %s %v", params.Command, params.Args))

	id, err := c.Terminals.Create(params.Command, params.Args, params.Cwd)
	if err != nil {
		return acpsdk.CreateTerminalResponse{}, err
	}

	// Correlate this terminal with the most recent tool call
	c.mu.Lock()
	if c.lastToolCallID != "" {
		c.termToolCalls[id] = c.lastToolCallID
	}
	c.mu.Unlock()

	return acpsdk.CreateTerminalResponse{TerminalId: id}, nil
}

func (c *FloorClient) TerminalOutput(ctx context.Context, params acpsdk.TerminalOutputRequest) (acpsdk.TerminalOutputResponse, error) {
	output, truncated, err := c.Terminals.GetOutput(params.TerminalId)
	if err != nil {
		return acpsdk.TerminalOutputResponse{}, err
	}

	// Stream terminal output to the frontend
	if output != "" && c.OnToolOutput != nil {
		c.mu.Lock()
		tcID := c.termToolCalls[params.TerminalId]
		c.mu.Unlock()
		if tcID != "" {
			c.OnToolOutput(tcID, output)
		}
	}

	return acpsdk.TerminalOutputResponse{
		Output:    output,
		Truncated: truncated,
	}, nil
}

func (c *FloorClient) WaitForTerminalExit(ctx context.Context, params acpsdk.WaitForTerminalExitRequest) (acpsdk.WaitForTerminalExitResponse, error) {
	exitCode, err := c.Terminals.WaitForExit(params.TerminalId)
	if err != nil {
		return acpsdk.WaitForTerminalExitResponse{}, err
	}

	return acpsdk.WaitForTerminalExitResponse{
		ExitCode: &exitCode,
	}, nil
}

func (c *FloorClient) KillTerminal(ctx context.Context, params acpsdk.KillTerminalRequest) (acpsdk.KillTerminalResponse, error) {
	_ = c.Terminals.Kill(params.TerminalId)
	return acpsdk.KillTerminalResponse{}, nil
}

func (c *FloorClient) ReleaseTerminal(ctx context.Context, params acpsdk.ReleaseTerminalRequest) (acpsdk.ReleaseTerminalResponse, error) {
	c.Terminals.Release(params.TerminalId)
	c.mu.Lock()
	delete(c.termToolCalls, params.TerminalId)
	c.mu.Unlock()
	return acpsdk.ReleaseTerminalResponse{}, nil
}

// extractToolCallText extracts text content from a ToolCallContent slice.
func extractToolCallText(content []acpsdk.ToolCallContent) string {
	var sb strings.Builder
	for _, c := range content {
		if c.Content != nil && c.Content.Content.Text != nil {
			sb.WriteString(c.Content.Content.Text.Text)
		}
	}
	return sb.String()
}

package acp

import (
	"context"
	"testing"

	acpsdk "github.com/coder/acp-go-sdk"
)

// recordCalls returns a client and the tool calls and results it reports.
func recordCalls() (*FloorClient, *[]ToolCall, *[]ToolResult) {
	var calls []ToolCall
	var results []ToolResult
	c := NewFloorClient(nil, "")
	c.OnToolCall = func(tc ToolCall) { calls = append(calls, tc) }
	c.OnToolResult = func(tr ToolResult) { results = append(results, tr) }
	return c, &calls, &results
}

func start(id, title string, rawInput any) acpsdk.SessionUpdate {
	return acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{
		ToolCallId: acpsdk.ToolCallId(id), Title: title, RawInput: rawInput}}
}

func update(id string, status acpsdk.ToolCallStatus, rawInput any, text string) acpsdk.SessionUpdate {
	u := &acpsdk.SessionToolCallUpdate{ToolCallId: acpsdk.ToolCallId(id), Status: &status, RawInput: rawInput}
	if text != "" {
		u.Content = []acpsdk.ToolCallContent{acpsdk.ToolContent(acpsdk.TextBlock(text))}
	}
	return acpsdk.SessionUpdate{ToolCallUpdate: u}
}

func send(c *FloorClient, updates ...acpsdk.SessionUpdate) {
	for _, u := range updates {
		c.SessionUpdate(context.Background(), acpsdk.SessionNotification{Update: u})
	}
}

// Arguments may come with the call or in a later update; the result has
// the latest.
func TestToolCallArguments(t *testing.T) {
	c, calls, results := recordCalls()
	send(c,
		start("1", "read", nil),
		update("1", acpsdk.ToolCallStatusInProgress, map[string]any{"path": "a.txt"}, ""),
		update("1", acpsdk.ToolCallStatusCompleted, nil, "hello"))

	if len(*calls) != 1 || (*calls)[0].Arguments != nil {
		t.Errorf("calls = %+v, want one without arguments", *calls)
	}
	if len(*results) != 1 {
		t.Fatalf("results = %+v, want one", *results)
	}
	r := (*results)[0]
	if string(r.Arguments) != `{"path":"a.txt"}` || r.Output != "hello" || r.Title != "read" || r.Duration == nil {
		t.Errorf("result = %+v", r)
	}
	if ti := c.Interactions; len(ti) != 1 || ti[0].Arguments != `{"path":"a.txt"}` {
		t.Errorf("interactions = %+v", ti)
	}
}

func TestFailedToolCallHasAResult(t *testing.T) {
	c, _, results := recordCalls()
	send(c,
		start("1", "read", map[string]any{"path": "a"}),
		update("1", acpsdk.ToolCallStatusFailed, nil, "no such file"),
		start("2", "read", nil),
		update("2", acpsdk.ToolCallStatusFailed, nil, ""),
		update("2", acpsdk.ToolCallStatusFailed, nil, ""))

	if len(*results) != 2 {
		t.Fatalf("results = %+v, want one per call", *results)
	}
	if got := (*results)[0].Output; got != "[ERROR: no such file]" {
		t.Errorf("output = %q", got)
	}
	if got := (*results)[1].Output; got != "[ERROR: tool call failed]" {
		t.Errorf("output = %q", got)
	}
}

// A call first reported when it has ended still gets a start, but its
// duration is unknown.
func TestToolCallOnlyReportedAtItsEnd(t *testing.T) {
	c, calls, results := recordCalls()
	send(c, update("1", acpsdk.ToolCallStatusCompleted, nil, "done"))

	if len(*calls) != 1 || len(*results) != 1 {
		t.Fatalf("calls = %+v, results = %+v, want one each", *calls, *results)
	}
	if d := (*results)[0].Duration; d != nil {
		t.Errorf("duration = %v, want unknown", *d)
	}
}

package floor

import (
	"encoding/json"
	"time"
)

// Event is the base interface for streaming/display events that flow
// through Room.PostStream and the TUI display channel. These are
// ephemeral — they are NOT stored in the session log (that's
// ChatEvent in chat.go).
//
// Sealed — only types in this package implement it.
type Event interface {
	eventMarker()
}

// --- Informational ---

// SystemInfo is an informational message (sandbox ready, agent started,
// debug output, etc.). Used by frontends to display non-chat status.
type SystemInfo struct {
	Text string
}

// AgentDone is a display marker the TUI uses to add a newline after an
// agent finishes streaming. Sent by the TUI's background goroutine to
// its Bubble Tea model in response to AgentFinished (chat.go).
type AgentDone struct {
	AgentID string
}

// --- Stream events (agent → frontend, bypass controller) ---

// TokenStreamed is a single token of an agent's answer.
type TokenStreamed struct {
	AgentID string
	Token   string
}

// ThoughtStreamed is a single token of an agent's reasoning. Kept separate
// from TokenStreamed so frontends can decide how much of it to show, and so
// it never reaches another agent's context.
type ThoughtStreamed struct {
	AgentID string
	Token   string
}

// ToolCallStarted indicates an agent started a tool call.
type ToolCallStarted struct {
	AgentID   string
	ID        string // unique tool call ID
	Title     string
	Arguments json.RawMessage // a JSON value; nil if not known (yet)
}

// ToolCallOutput streams output for an in-flight tool call (e.g. terminal output).
type ToolCallOutput struct {
	AgentID string
	ID      string // matches ToolCallStarted.ID
	Output  string
}

// ToolCallResult is the output of a tool call that ended, successfully or
// not. The output of a failed call starts with "[ERROR: ".
type ToolCallResult struct {
	AgentID   string
	ID        string // matches ToolCallStarted.ID
	Title     string
	Arguments json.RawMessage // a JSON value; nil if not known
	Output    string
	Duration  *time.Duration // nil if not known
}

// AgentLabel is emitted before streaming begins so the frontend can render the agent's label.
type AgentLabel struct {
	AgentID string
}

// FurnitureUpdated is emitted when a furniture's state may have changed (after a Call).
type FurnitureUpdated struct {
	Name string // furniture name (e.g. "tasks")
}

// TaggedEvent wraps a ChatEvent with a room identifier.
// RoomID is "" for the main room.
type TaggedEvent struct {
	RoomID string
	Event  ChatEvent
}

// Seal the interface — only floor package types can implement Event.
func (SystemInfo) eventMarker()       {}
func (AgentDone) eventMarker()        {}
func (TokenStreamed) eventMarker()    {}
func (ThoughtStreamed) eventMarker()  {}
func (ToolCallStarted) eventMarker()  {}
func (ToolCallOutput) eventMarker()   {}
func (ToolCallResult) eventMarker()   {}
func (AgentLabel) eventMarker()       {}
func (FurnitureUpdated) eventMarker() {}

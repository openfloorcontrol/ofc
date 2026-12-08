package floor

import (
	"encoding/json"
	"time"

	"github.com/openfloorcontrol/ofc/usage"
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

// ModelCall is emitted when a request of an LLM agent to its model ends,
// successfully or not. A turn has several if the agent calls tools.
type ModelCall struct {
	AgentID    string
	Model      string
	Duration   *time.Duration // of the last attempt, as FirstToken
	FirstToken *time.Duration // until the first reasoning, content or tool call; nil if none arrived
	// FirstContent is the time until the first content or tool call, not
	// counting reasoning; nil if none arrived. It equals FirstToken when
	// the model streams no reasoning, also when it reasons unseen.
	FirstContent *time.Duration
	Attempts     int            // how often the request was sent; more than 1 if it was rate limited
	RetryTime    *time.Duration // from the first attempt to the start of the last
	Usage        *usage.Usage   // nil if unknown

	// FinishReason is why the model stopped, as the API reports it
	// ("stop", "tool_calls", "length" for a cut-off reply, …); empty if
	// unknown.
	FinishReason string
}

// ModelRetry is emitted when a request of an LLM agent was rate limited
// and will be sent again.
type ModelRetry struct {
	AgentID string
	Model   string
	Attempt int            // the attempt that was rejected, from 1
	Wait    *time.Duration // until the next one
	Error   string
}

// FurnitureUpdated is emitted when a furniture's state may have changed (after a Call).
type FurnitureUpdated struct {
	Name string // furniture name (e.g. "tasks")
}

// TimedEvent is a ChatEvent and when it happened.
type TimedEvent struct {
	Time  time.Time
	Event ChatEvent
}

// TaggedEvent is a ChatEvent with its room and when it happened. RoomID
// is "" for the main room. Time is zero if not known.
type TaggedEvent struct {
	RoomID string
	Time   time.Time
	Event  ChatEvent
}

// Seal the interface — only floor package types can implement Event.
func (SystemInfo) eventMarker()       {}
func (ModelCall) eventMarker()        {}
func (ModelRetry) eventMarker()       {}
func (TokenStreamed) eventMarker()    {}
func (ThoughtStreamed) eventMarker()  {}
func (ToolCallStarted) eventMarker()  {}
func (ToolCallOutput) eventMarker()   {}
func (ToolCallResult) eventMarker()   {}
func (AgentLabel) eventMarker()       {}
func (FurnitureUpdated) eventMarker() {}

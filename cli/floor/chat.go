package floor

import (
	"strings"
	"time"

	"github.com/openfloorcontrol/ofc/usage"
)

// ChatMessage is a session-level message from any participant.
type ChatMessage struct {
	From             string            // "@user", "@data", "@code", "@system"
	Content          string            // The text content
	Reasoning        string            // Model reasoning, if any — displayed but never fed back as context
	ToolInteractions []ToolInteraction // Tool calls made during this turn
	Attachments      []Attachment      `json:",omitempty"` // images; bytes in the session's blob store
}

// UserInput is what a user sends: text, and images uploaded to the
// session beforehand (Session.AttachImage). Text starting with "/" is a
// slash command, which takes no attachments.
type UserInput struct {
	Text        string
	Attachments []Attachment
}

// ChatEvent is anything that happens in a room — messages, streaming, lifecycle.
type ChatEvent interface {
	chatEventMarker()
}

// MessagePosted is emitted when a complete message is added to history.
// Seq is its position in the session store (0 for rooms without one).
type MessagePosted struct {
	Message ChatMessage
	Seq     uint64
}

// StreamEvent wraps a streaming event (tokens, tool calls) from an agent.
// These are NOT stored in history — they're ephemeral display events.
type StreamEvent struct {
	Event Event // TokenStreamed, ThoughtStreamed, ToolCallStarted, ToolCallResult, AgentLabel, ModelCall
}

// AgentFinished is emitted at the end of an agent's turn, right before
// its message, AgentPassedEvent or AgentErrorEvent.
type AgentFinished struct {
	AgentID  string
	Duration *time.Duration // of the turn
	Usage    *usage.Usage   // of the whole turn; nil if unknown
}

// AgentPassedEvent is emitted when an agent responds with [PASS].
type AgentPassedEvent struct {
	AgentID string
}

// AgentErrorEvent is emitted when an agent encounters an error.
type AgentErrorEvent struct {
	AgentID string
	Err     error
	Partial string
}

// UserCommandEvent is emitted when the user types a slash command.
type UserCommandEvent struct {
	Command string
}

// AddressDecided carries the floor's Addresser's answer for decision Seq
// of the room it is posted to; the session loop turns it into who speaks
// next.
type AddressDecided struct {
	Seq      uint64
	Address  Address
	Duration *time.Duration // how long the Addresser took; nil if unknown
}

// --- Emitted by the session loop to subscribers (not posted to a room, except InfoEvent) ---

// AgentStarted is emitted when the session loop dispatches an agent.
type AgentStarted struct {
	AgentID string
}

// AwaitingInput is emitted when the main room is waiting for the user.
type AwaitingInput struct{}

// InfoEvent is a status line from the session loop (room closed,
// command result, unknown agent). An agent's turn may post one to its
// room too.
type InfoEvent struct {
	Text string
}

// SessionCleared is emitted after /clear.
type SessionCleared struct{}

// SessionStopped is emitted after /quit; the loop dispatches no more agents.
type SessionStopped struct{}

func (MessagePosted) chatEventMarker()    {}
func (StreamEvent) chatEventMarker()      {}
func (AgentFinished) chatEventMarker()    {}
func (AgentPassedEvent) chatEventMarker() {}
func (AgentErrorEvent) chatEventMarker()  {}
func (UserCommandEvent) chatEventMarker() {}
func (AddressDecided) chatEventMarker()   {}
func (AgentStarted) chatEventMarker()     {}
func (AwaitingInput) chatEventMarker()    {}
func (InfoEvent) chatEventMarker()        {}
func (SessionCleared) chatEventMarker()   {}
func (SessionStopped) chatEventMarker()   {}

// IsCommand returns whether the text is a slash command.
func IsCommand(text string) bool {
	return strings.HasPrefix(text, "/")
}

package floor

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/openfloorcontrol/ofc/usage"
)

// EventJSON converts an event to a JSON-serializable map: its type, time,
// room_id (for sub-rooms) and own fields. Returns nil for events that
// should not be serialized (e.g. UserCommandEvent). Used by the SSE
// endpoint and the JSON frontend.
func EventJSON(tagged TaggedEvent) map[string]interface{} {
	payload := chatEventJSON(tagged.Event)
	if payload == nil {
		return nil
	}
	payload["time"] = EventTime(tagged.Time)
	if tagged.RoomID != "" {
		payload["room_id"] = tagged.RoomID
	}
	return payload
}

// EventTime is the time of an event as EventJSON writes it: UTC in RFC
// 3339 with microseconds, which sorts as text; nil if t is zero.
func EventTime(t time.Time) *string {
	if t.IsZero() {
		return nil
	}
	s := t.UTC().Format("2006-01-02T15:04:05.000000Z")
	return &s
}

// chatEventJSON is the type and own fields of an event.
func chatEventJSON(ev ChatEvent) map[string]interface{} {
	switch e := ev.(type) {
	case MessagePosted:
		return map[string]interface{}{
			"type": "message_posted",
			"seq":  e.Seq,
			"message": map[string]interface{}{
				"from":              e.Message.From,
				"content":           e.Message.Content,
				"reasoning":         e.Message.Reasoning,
				"tool_interactions": e.Message.ToolInteractions,
				"attachments":       e.Message.Attachments,
			},
		}
	case StreamEvent:
		switch se := e.Event.(type) {
		case TokenStreamed:
			return map[string]interface{}{
				"type":     "token",
				"agent_id": se.AgentID,
				"token":    se.Token,
			}
		case ToolCallStarted:
			return map[string]interface{}{
				"type":      "tool_call_started",
				"agent_id":  se.AgentID,
				"id":        se.ID,
				"title":     se.Title,
				"arguments": se.Arguments,
			}
		case ToolCallOutput:
			return map[string]interface{}{
				"type":     "tool_call_output",
				"agent_id": se.AgentID,
				"id":       se.ID,
				"output":   se.Output,
			}
		case ToolCallResult:
			return map[string]interface{}{
				"type":        "tool_call_result",
				"agent_id":    se.AgentID,
				"id":          se.ID,
				"title":       se.Title,
				"arguments":   se.Arguments,
				"output":      se.Output,
				"duration_ms": durationMS(se.Duration),
			}
		case AgentLabel:
			return map[string]interface{}{
				"type":     "agent_label",
				"agent_id": se.AgentID,
			}
		case ThoughtStreamed:
			return map[string]interface{}{
				"type":     "thought",
				"agent_id": se.AgentID,
				"token":    se.Token,
			}
		case ModelCall:
			var finishReason *string // null if unknown
			if se.FinishReason != "" {
				finishReason = &se.FinishReason
			}
			return map[string]interface{}{
				"type":             "model_call",
				"finish_reason":    finishReason,
				"agent_id":         se.AgentID,
				"model":            se.Model,
				"duration_ms":      durationMS(se.Duration),
				"first_token_ms":   durationMS(se.FirstToken),
				"first_content_ms": durationMS(se.FirstContent),
				"attempts":         se.Attempts,
				"retry_ms":         durationMS(se.RetryTime),
				"usage":            se.Usage,
			}
		case ModelRetry:
			return map[string]interface{}{
				"type":     "model_retry",
				"agent_id": se.AgentID,
				"model":    se.Model,
				"attempt":  se.Attempt,
				"wait_ms":  durationMS(se.Wait),
				"error":    se.Error,
			}
		case FurnitureUpdated:
			return map[string]interface{}{
				"type": "furniture_updated",
				"name": se.Name,
			}
		default:
			return nil
		}
	case AgentFinished:
		return map[string]interface{}{
			"type":        "agent_finished",
			"agent_id":    e.AgentID,
			"duration_ms": durationMS(e.Duration),
			"usage":       e.Usage,
		}
	case AgentPassedEvent:
		return map[string]interface{}{
			"type":     "agent_passed",
			"agent_id": e.AgentID,
		}
	case AgentErrorEvent:
		return map[string]interface{}{
			"type":     "agent_error",
			"agent_id": e.AgentID,
			"error":    e.Err.Error(),
		}
	case AgentStarted:
		return map[string]interface{}{
			"type":     "agent_started",
			"agent_id": e.AgentID,
		}
	case AwaitingInput:
		return map[string]interface{}{"type": "awaiting_input"}
	case InfoEvent:
		return map[string]interface{}{
			"type": "system_info",
			"text": e.Text,
		}
	case SessionCleared:
		return map[string]interface{}{"type": "session_cleared"}
	case SessionStopped:
		return map[string]interface{}{"type": "session_stopped"}
	case AddressDecided:
		payload := map[string]interface{}{
			"type":        "address_decided",
			"kind":        string(e.Address.Kind),
			"agent_id":    e.Address.AgentID,
			"reason":      e.Address.Reason,
			"duration_ms": durationMS(e.Duration),
		}
		if e.Address.Model != "" {
			payload["model"] = e.Address.Model
			payload["attempts"] = e.Address.Attempts
			payload["retry_ms"] = durationMS(&e.Address.RetryTime)
			payload["usage"] = e.Address.Usage
		}
		return payload
	default:
		return nil
	}
}

// eventJSON holds every field EventJSON writes, for ParseEventJSON.
type eventJSON struct {
	Type    string `json:"type"`
	RoomID  string `json:"room_id"`
	Seq     uint64 `json:"seq"`
	Message *struct {
		From             string            `json:"from"`
		Content          string            `json:"content"`
		Reasoning        string            `json:"reasoning"`
		ToolInteractions []ToolInteraction `json:"tool_interactions"`
		Attachments      []Attachment      `json:"attachments"`
	} `json:"message"`
	AgentID string `json:"agent_id"`
	Token   string `json:"token"`
	ID      string `json:"id"`
	Title   string `json:"title"`
	Output  string `json:"output"`
	Name    string `json:"name"`
	Error   string `json:"error"`
	Text    string `json:"text"`
	Kind    string `json:"kind"`
	Reason  string `json:"reason"`

	Time           time.Time       `json:"time"`
	Arguments      json.RawMessage `json:"arguments"`
	Model          string          `json:"model"`
	DurationMS     *float64        `json:"duration_ms"`
	FirstTokenMS   *float64        `json:"first_token_ms"`
	FirstContentMS *float64        `json:"first_content_ms"`
	Attempt        int             `json:"attempt"`
	Attempts       int             `json:"attempts"`
	WaitMS         *float64        `json:"wait_ms"`
	RetryMS        *float64        `json:"retry_ms"`
	FinishReason   string          `json:"finish_reason"`
	Usage          *usage.Usage    `json:"usage"`
}

// durationMS is d in milliseconds, to the microsecond; nil stays nil.
func durationMS(d *time.Duration) *float64 {
	if d == nil {
		return nil
	}
	ms := float64(d.Microseconds()) / 1000
	return &ms
}

// parseMS is the inverse of durationMS.
func parseMS(ms *float64) *time.Duration {
	if ms == nil {
		return nil
	}
	d := time.Duration(math.Round(*ms*1000)) * time.Microsecond
	return &d
}

// ParseEventJSON is the inverse of EventJSON: it decodes one serialized
// event. AgentErrorEvent comes back with only its message (Partial is not
// serialized).
func ParseEventJSON(data []byte) (TaggedEvent, error) {
	var j eventJSON
	if err := json.Unmarshal(data, &j); err != nil {
		return TaggedEvent{}, err
	}
	if string(j.Arguments) == "null" {
		j.Arguments = nil
	}
	var ev ChatEvent
	switch j.Type {
	case "message_posted":
		if j.Message == nil {
			return TaggedEvent{}, fmt.Errorf("message_posted without message")
		}
		ev = MessagePosted{Seq: j.Seq, Message: ChatMessage{
			From:             j.Message.From,
			Content:          j.Message.Content,
			Reasoning:        j.Message.Reasoning,
			ToolInteractions: j.Message.ToolInteractions,
			Attachments:      j.Message.Attachments,
		}}
	case "token":
		ev = StreamEvent{Event: TokenStreamed{AgentID: j.AgentID, Token: j.Token}}
	case "thought":
		ev = StreamEvent{Event: ThoughtStreamed{AgentID: j.AgentID, Token: j.Token}}
	case "tool_call_started":
		ev = StreamEvent{Event: ToolCallStarted{AgentID: j.AgentID, ID: j.ID, Title: j.Title, Arguments: j.Arguments}}
	case "tool_call_output":
		ev = StreamEvent{Event: ToolCallOutput{AgentID: j.AgentID, ID: j.ID, Output: j.Output}}
	case "tool_call_result":
		ev = StreamEvent{Event: ToolCallResult{AgentID: j.AgentID, ID: j.ID, Title: j.Title,
			Arguments: j.Arguments, Output: j.Output, Duration: parseMS(j.DurationMS)}}
	case "agent_label":
		ev = StreamEvent{Event: AgentLabel{AgentID: j.AgentID}}
	case "model_call":
		ev = StreamEvent{Event: ModelCall{AgentID: j.AgentID, Model: j.Model,
			Duration: parseMS(j.DurationMS), FirstToken: parseMS(j.FirstTokenMS), FirstContent: parseMS(j.FirstContentMS),
			Attempts: j.Attempts, RetryTime: parseMS(j.RetryMS),
			FinishReason: j.FinishReason, Usage: j.Usage}}
	case "model_retry":
		ev = StreamEvent{Event: ModelRetry{AgentID: j.AgentID, Model: j.Model,
			Attempt: j.Attempt, Wait: parseMS(j.WaitMS), Error: j.Error}}
	case "furniture_updated":
		ev = StreamEvent{Event: FurnitureUpdated{Name: j.Name}}
	case "agent_finished":
		ev = AgentFinished{AgentID: j.AgentID, Duration: parseMS(j.DurationMS), Usage: j.Usage}
	case "agent_passed":
		ev = AgentPassedEvent{AgentID: j.AgentID}
	case "agent_error":
		ev = AgentErrorEvent{AgentID: j.AgentID, Err: errors.New(j.Error)}
	case "agent_started":
		ev = AgentStarted{AgentID: j.AgentID}
	case "awaiting_input":
		ev = AwaitingInput{}
	case "system_info":
		ev = InfoEvent{Text: j.Text}
	case "session_cleared":
		ev = SessionCleared{}
	case "session_stopped":
		ev = SessionStopped{}
	case "address_decided":
		addr := Address{Kind: AddressKind(j.Kind), AgentID: j.AgentID, Reason: j.Reason,
			Model: j.Model, Attempts: j.Attempts, Usage: j.Usage}
		if d := parseMS(j.RetryMS); d != nil {
			addr.RetryTime = *d
		}
		ev = AddressDecided{Duration: parseMS(j.DurationMS), Address: addr}
	default:
		return TaggedEvent{}, fmt.Errorf("unknown event type %q", j.Type)
	}
	return TaggedEvent{RoomID: j.RoomID, Time: j.Time, Event: ev}, nil
}

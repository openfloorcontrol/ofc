package floor

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/openfloorcontrol/ofc/usage"
)

func ptr[T any](v T) *T { return &v }

func TestParseEventJSONRoundTrip(t *testing.T) {
	events := []ChatEvent{
		MessagePosted{Seq: 7, Message: ChatMessage{From: "@a", Content: "hi", Reasoning: "r",
			ToolInteractions: []ToolInteraction{{Command: "ls", Output: "x"}}}},
		StreamEvent{Event: TokenStreamed{AgentID: "@a", Token: "t"}},
		StreamEvent{Event: ThoughtStreamed{AgentID: "@a", Token: "th"}},
		StreamEvent{Event: ToolCallStarted{AgentID: "@a", ID: "1", Title: "bash"}},
		StreamEvent{Event: ToolCallOutput{AgentID: "@a", ID: "1", Output: "o"}},
		StreamEvent{Event: ToolCallResult{AgentID: "@a", ID: "1", Title: "bash", Output: "done"}},
		StreamEvent{Event: ToolCallStarted{AgentID: "@a", ID: "1", Title: "bash", Arguments: json.RawMessage(`{"cmd":"ls"}`)}},
		StreamEvent{Event: ToolCallResult{AgentID: "@a", ID: "1", Title: "bash", Output: "done",
			Arguments: json.RawMessage(`"not json"`), Duration: ptr(1234567 * time.Microsecond)}},
		StreamEvent{Event: AgentLabel{AgentID: "@a"}},
		StreamEvent{Event: FurnitureUpdated{Name: "tasks"}},
		StreamEvent{Event: ModelCall{AgentID: "@a", Model: "m", Duration: ptr(2 * time.Second),
			FirstToken: ptr(time.Second), FirstContent: ptr(2 * time.Second), Attempts: 2, RetryTime: ptr(3 * time.Second), FinishReason: "length",
			Usage: &usage.Usage{InputTokens: ptr(3), CachedTokens: ptr(0)}}},
		StreamEvent{Event: ModelRetry{AgentID: "@a", Model: "m", Attempt: 1, Wait: ptr(3 * time.Second), Error: "API error 429"}},
		StreamEvent{Event: ModelCall{AgentID: "@a", Model: "m", Duration: ptr(time.Second)}},
		AgentFinished{AgentID: "@a", Duration: ptr(time.Second), Usage: &usage.Usage{TotalTokens: ptr(5)}},
		AgentFinished{AgentID: "@a", Duration: ptr(time.Second)},
		AgentPassedEvent{AgentID: "@a"},
		AgentErrorEvent{AgentID: "@a", Err: errors.New("boom")},
		AgentStarted{AgentID: "@a"},
		AwaitingInput{},
		InfoEvent{Text: "room closed"},
		SessionCleared{},
		SessionStopped{},
		AddressDecided{Address: Address{Kind: AddressCall, AgentID: "@a", Reason: "asked by name"}},
		AddressDecided{Duration: ptr(time.Millisecond), Address: Address{Kind: AddressNobody, Model: "m",
			Attempts: 2, RetryTime: time.Second, Usage: &usage.Usage{InputTokens: ptr(7)}}},
	}
	at := time.Date(2026, 12, 1, 10, 0, 0, 123456000, time.UTC)
	for _, ev := range events {
		payload := EventJSON(TaggedEvent{RoomID: "#sub", Time: at, Event: ev})
		data, _ := json.Marshal(payload)
		got, err := ParseEventJSON(data)
		if err != nil {
			t.Errorf("%T: %v", ev, err)
			continue
		}
		if got.RoomID != "#sub" {
			t.Errorf("%T: room = %q", ev, got.RoomID)
		}
		if !got.Time.Equal(at) {
			t.Errorf("%T: time = %v", ev, got.Time)
		}
		if e, ok := ev.(AgentErrorEvent); ok {
			g, _ := got.Event.(AgentErrorEvent)
			if g.AgentID != e.AgentID || g.Err == nil || g.Err.Error() != e.Err.Error() {
				t.Errorf("AgentErrorEvent: got %+v", got.Event)
			}
			continue
		}
		if !reflect.DeepEqual(got.Event, ev) {
			t.Errorf("round trip: got %#v, want %#v", got.Event, ev)
		}
	}
}

// What isn't known is null, not left out and not zero; usage is left out
// only where no model was asked.
func TestEventJSONUnknowns(t *testing.T) {
	tests := []struct {
		ev   ChatEvent
		want string
	}{
		{StreamEvent{Event: ModelCall{AgentID: "@a", Model: "m", Attempts: 1}},
			`{"agent_id":"@a","attempts":1,"duration_ms":null,"finish_reason":null,"first_content_ms":null,"first_token_ms":null,"model":"m","retry_ms":null,"time":null,"type":"model_call","usage":null}`},
		{AgentFinished{AgentID: "@a", Usage: &usage.Usage{InputTokens: ptr(0)}},
			`{"agent_id":"@a","duration_ms":null,"time":null,"type":"agent_finished","usage":{"input_tokens":0,"output_tokens":null,"total_tokens":null,"cached_tokens":null,"reasoning_tokens":null}}`},
		{AddressDecided{Address: Address{Kind: AddressNobody}},
			`{"agent_id":"","duration_ms":null,"kind":"nobody","reason":"","time":null,"type":"address_decided"}`},
		{AddressDecided{Address: Address{Kind: AddressNobody, Model: "m", Attempts: 1}},
			`{"agent_id":"","attempts":1,"duration_ms":null,"kind":"nobody","model":"m","reason":"","retry_ms":0,"time":null,"type":"address_decided","usage":null}`},
		{StreamEvent{Event: ToolCallResult{AgentID: "@a", ID: "1"}},
			`{"agent_id":"@a","arguments":null,"duration_ms":null,"id":"1","output":"","time":null,"title":"","type":"tool_call_result"}`},
	}
	for _, tt := range tests {
		got, _ := json.Marshal(EventJSON(TaggedEvent{Event: tt.ev}))
		if string(got) != tt.want {
			t.Errorf("%T:\ngot  %s\nwant %s", tt.ev, got, tt.want)
		}
	}
}

func TestParseEventJSONRejectsUnknownType(t *testing.T) {
	if _, err := ParseEventJSON([]byte(`{"type":"nope"}`)); err == nil {
		t.Error("expected an error")
	}
}

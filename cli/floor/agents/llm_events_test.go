package agents_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/openfloorcontrol/ofc/blueprint"
	"github.com/openfloorcontrol/ofc/floor"
	"github.com/openfloorcontrol/ofc/floor/agents"
	"github.com/openfloorcontrol/ofc/furniture"
	"github.com/openfloorcontrol/ofc/llm/llmtest"
	"github.com/openfloorcontrol/ofc/usage"
)

// llmEvents runs one turn of an LLM agent with a task board against a
// scripted model and returns the events of its room.
func llmEvents(t *testing.T, script ...llmtest.Response) []floor.ChatEvent {
	t.Helper()
	srv := httptest.NewServer(llmtest.New().Script(script...))
	t.Cleanup(srv.Close)

	bp := &blueprint.Blueprint{Name: "test", Agents: []blueprint.Agent{{
		ID: "@a", Endpoint: srv.URL + "/v1", Model: "m", Furniture: []string{"tasks"},
	}}}
	f := floor.NewFloor(bp)
	f.Furniture["tasks"] = furniture.NewTaskBoard()
	f.AgentFactory = agents.New
	sess := f.DefaultSession()

	done := make(chan []floor.ChatEvent)
	go func() {
		var events []floor.ChatEvent
		for ev := range sess.MainRoom.Events() {
			events = append(events, ev.Event)
		}
		done <- events
	}()
	turn := floor.NewAgentTurn(sess, sess.MainRoom, f, "@a")
	agents.NewLLM(&bp.Agents[0]).Run(context.Background(), turn)
	sess.Close()
	return <-done
}

// streamed picks the stream events of type T.
func streamed[T floor.Event](events []floor.ChatEvent) []T {
	var out []T
	for _, ev := range events {
		if se, ok := ev.(floor.StreamEvent); ok {
			if e, ok := se.Event.(T); ok {
				out = append(out, e)
			}
		}
	}
	return out
}

// Each call's result follows its start, before the next call starts, and
// both carry the arguments.
func TestToolCallEvents(t *testing.T) {
	events := llmEvents(t,
		llmtest.Response{ToolCalls: []llmtest.Call{
			{ID: "1", Name: "tasks__add_task", Args: `{"title":"first"}`},
			{ID: "2", Name: "tasks__add_task", Args: `{"title":`},
			{ID: "3", Name: "nope__x", Args: `{}`},
			{ID: "4", Name: "nope", Args: `{}`},
		}},
		llmtest.Response{Content: "Done."})

	var order []string
	for _, ev := range events {
		if se, ok := ev.(floor.StreamEvent); ok {
			switch e := se.Event.(type) {
			case floor.ToolCallStarted:
				order = append(order, "start "+e.ID+" "+string(e.Arguments))
			case floor.ToolCallResult:
				order = append(order, "end "+e.ID+" "+string(e.Arguments))
				if e.Duration == nil {
					t.Errorf("call %s has no duration", e.ID)
				}
			}
		}
	}
	want := []string{
		`start 1 {"title":"first"}`, `end 1 {"title":"first"}`,
		`start 2 "{\"title\":"`, `end 2 "{\"title\":"`,
		`start 3 {}`, `end 3 {}`,
		`start 4 {}`, `end 4 {}`,
	}
	if len(order) != len(want) {
		t.Fatalf("events = %q, want %q", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Errorf("event %d = %q, want %q", i, order[i], want[i])
		}
	}
}

// finished returns the turn's AgentFinished, which must come right before the
// event that ended the turn.
func finished(t *testing.T, events []floor.ChatEvent) floor.AgentFinished {
	t.Helper()
	if len(events) < 2 {
		t.Fatalf("events = %v", events)
	}
	fin, ok := events[len(events)-2].(floor.AgentFinished)
	if !ok {
		t.Fatalf("event before the last is %T, want AgentFinished", events[len(events)-2])
	}
	if fin.Duration == nil {
		t.Error("AgentFinished has no duration")
	}
	return fin
}

func usageJSON(u *usage.Usage) string {
	data, _ := json.Marshal(u)
	return string(data)
}

// Every request of a turn is a model call with its usage; the turn has
// their sum.
func TestModelCallEvents(t *testing.T) {
	events := llmEvents(t,
		llmtest.Response{
			ToolCalls: []llmtest.Call{{Name: "tasks__list_tasks"}},
			Usage:     `{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12,"prompt_tokens_details":{"cached_tokens":0}}`,
		},
		llmtest.Response{
			Content: "None.",
			Usage: `{"prompt_tokens":20,"completion_tokens":3,"total_tokens":23,"prompt_tokens_details":{"cached_tokens":8},` +
				`"completion_tokens_details":{"reasoning_tokens":1}}`,
		})

	calls := streamed[floor.ModelCall](events)
	if len(calls) != 2 {
		t.Fatalf("got %d model calls, want 2", len(calls))
	}
	for _, c := range calls {
		if c.AgentID != "@a" || c.Model != "m" || c.Duration == nil || c.FirstToken == nil || *c.FirstToken > *c.Duration {
			t.Errorf("model call = %+v", c)
		}
	}
	want := `{"input_tokens":10,"output_tokens":2,"total_tokens":12,"cached_tokens":0,"reasoning_tokens":null}`
	if got := usageJSON(calls[0].Usage); got != want {
		t.Errorf("first call: usage = %s, want %s", got, want)
	}
	want = `{"input_tokens":30,"output_tokens":5,"total_tokens":35,"cached_tokens":8,"reasoning_tokens":null}`
	if got := usageJSON(finished(t, events).Usage); got != want {
		t.Errorf("turn: usage = %s, want %s", got, want)
	}
}

func TestUsageUnknownIfNotReported(t *testing.T) {
	events := llmEvents(t, llmtest.Response{Content: "hi"})
	if calls := streamed[floor.ModelCall](events); len(calls) != 1 || calls[0].Usage != nil {
		t.Errorf("model calls = %+v, want one with unknown usage", calls)
	}
	if u := finished(t, events).Usage; u != nil {
		t.Errorf("turn: usage = %s, want unknown", usageJSON(u))
	}
}

func TestPassFinishesTheTurn(t *testing.T) {
	events := llmEvents(t, llmtest.Response{Content: "[PASS]",
		Usage: `{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}`})
	if u := finished(t, events).Usage; u == nil || *u.TotalTokens != 2 {
		t.Errorf("usage = %s", usageJSON(u))
	}
}

// A failed request is a model call with unknown usage and no first token.
func TestErrorFinishesTheTurn(t *testing.T) {
	events := llmEvents(t) // the script is empty: the request fails
	if _, ok := events[len(events)-1].(floor.AgentErrorEvent); !ok {
		t.Fatalf("last event = %T", events[len(events)-1])
	}
	if u := finished(t, events).Usage; u != nil {
		t.Errorf("usage = %s, want unknown", usageJSON(u))
	}
	calls := streamed[floor.ModelCall](events)
	if len(calls) != 1 || calls[0].Duration == nil || calls[0].FirstToken != nil || calls[0].Usage != nil {
		t.Errorf("model calls = %+v", calls)
	}
}

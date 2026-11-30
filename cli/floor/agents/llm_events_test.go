package agents_test

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/openfloorcontrol/ofc/blueprint"
	"github.com/openfloorcontrol/ofc/floor"
	"github.com/openfloorcontrol/ofc/floor/agents"
	"github.com/openfloorcontrol/ofc/furniture"
	"github.com/openfloorcontrol/ofc/llm/llmtest"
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
			events = append(events, ev)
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

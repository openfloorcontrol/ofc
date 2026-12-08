package agents_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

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
	events, _ := llmEventsWith(t, blueprint.Agent{}, script...)
	return events
}

// llmEventsWith is llmEvents with the agent's limits taken from limits; it
// also returns the model, for its requests.
func llmEventsWith(t *testing.T, limits blueprint.Agent, script ...llmtest.Response) ([]floor.ChatEvent, *llmtest.Mock) {
	t.Helper()
	mock := llmtest.New().Script(script...)
	srv := httptest.NewServer(mock)
	t.Cleanup(srv.Close)

	bp := &blueprint.Blueprint{Name: "test", Agents: []blueprint.Agent{{
		ID: "@a", Endpoint: srv.URL + "/v1", Model: "m", Furniture: []string{"tasks"},
		MaxModelCalls: limits.MaxModelCalls, OutputLimit: limits.OutputLimit, Effort: limits.Effort,
		ResponseFormat: limits.ResponseFormat, Temperature: limits.Temperature,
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
	return <-done, mock
}

// infos picks the texts of the InfoEvents.
func infos(events []floor.ChatEvent) []string {
	var out []string
	for _, ev := range events {
		if info, ok := ev.(floor.InfoEvent); ok {
			out = append(out, info.Text)
		}
	}
	return out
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

// The first content or tool call is timed apart from the first token,
// which may be reasoning.
func TestFirstContent(t *testing.T) {
	for _, c := range []struct {
		name    string
		reply   llmtest.Response
		content bool
	}{
		{"reasoning, then content", llmtest.Response{Reasoning: "hm", Content: "hi"}, true},
		{"content only", llmtest.Response{Content: "hi"}, true},
		{"tool call only", llmtest.Response{ToolCalls: []llmtest.Call{{Name: "tasks__list_tasks"}}}, true},
		{"reasoning only, cut off", llmtest.Response{Reasoning: "hm", FinishReason: "length"}, false},
	} {
		script := []llmtest.Response{c.reply}
		if len(c.reply.ToolCalls) > 0 {
			script = append(script, llmtest.Response{Content: "done"})
		}
		call := streamed[floor.ModelCall](llmEvents(t, script...))[0]
		switch {
		case call.FirstToken == nil:
			t.Errorf("%s: no first token", c.name)
		case !c.content && call.FirstContent != nil:
			t.Errorf("%s: first content = %v, want none", c.name, *call.FirstContent)
		case c.content && (call.FirstContent == nil || *call.FirstContent < *call.FirstToken):
			t.Errorf("%s: first content = %v, first token %v", c.name, call.FirstContent, *call.FirstToken)
		}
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

// A rate-limited request is one model call, which doesn't count the
// rejected attempts as unknown usage.
func TestModelRetryEvents(t *testing.T) {
	events := llmEvents(t,
		llmtest.Response{Status: 429, Content: `{"extra_fields":{"retry_after_ms":20}}`},
		llmtest.Response{Content: "hi", Usage: `{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}`})

	retries := streamed[floor.ModelRetry](events)
	if len(retries) != 1 || retries[0].AgentID != "@a" || retries[0].Attempt != 1 || *retries[0].Wait < 20*time.Millisecond {
		t.Errorf("retries = %+v", retries)
	}
	calls := streamed[floor.ModelCall](events)
	if len(calls) != 1 || calls[0].Attempts != 2 || *calls[0].RetryTime < 20*time.Millisecond {
		t.Errorf("model calls = %+v", calls)
	}
	if u := finished(t, events).Usage; u == nil || *u.TotalTokens != 2 {
		t.Errorf("usage = %s", usageJSON(u))
	}
}

// At its limit, the agent posts what it has, with a note. An answer in
// the last allowed call is an ordinary one.
func TestModelCallLimit(t *testing.T) {
	tool := llmtest.Response{Content: "Looking. ", ToolCalls: []llmtest.Call{{Name: "tasks__list_tasks"}}}
	for _, c := range []struct {
		script  []llmtest.Response
		limited bool
		content string
	}{
		{[]llmtest.Response{tool, tool, tool}, true, "Looking. Looking. "},
		{[]llmtest.Response{tool, {Content: "Done."}}, false, "Looking. Done."},
	} {
		limit := 2
		events, _ := llmEventsWith(t, blueprint.Agent{MaxModelCalls: &limit}, c.script...)
		if n := len(streamed[floor.ModelCall](events)); n != 2 {
			t.Errorf("%d model calls, want 2", n)
		}
		notes := infos(events)
		if c.limited && (len(notes) != 1 || notes[0] != "@a stopped at its limit of model calls (max_model_calls: 2)") ||
			!c.limited && len(notes) != 0 {
			t.Errorf("limited %v: notes = %q", c.limited, notes)
		}
		finished(t, events)
		if mp, ok := events[len(events)-1].(floor.MessagePosted); !ok || mp.Message.Content != c.content {
			t.Errorf("last event = %+v, want message %q", events[len(events)-1], c.content)
		}
	}
}

// The limit goes to the model, and a reply it cuts off is posted with a
// note.
func TestOutputLimit(t *testing.T) {
	events, mock := llmEventsWith(t, blueprint.Agent{OutputLimit: 7},
		llmtest.Response{Content: "on and on", FinishReason: "length"})
	if got := mock.Requests()[0].MaxTokens; got == nil || *got != 7 {
		t.Errorf("max_tokens = %v, want 7", got)
	}
	if got := infos(events); len(got) != 1 || got[0] != "@a's reply was cut off (max_output_tokens: 7)" {
		t.Errorf("notes = %q", got)
	}
	if calls := streamed[floor.ModelCall](events); len(calls) != 1 || calls[0].FinishReason != "length" {
		t.Errorf("model calls = %+v", calls)
	}
	if mp, ok := events[len(events)-1].(floor.MessagePosted); !ok || mp.Message.Content != "on and on" {
		t.Errorf("last event = %+v", events[len(events)-1])
	}
}

func TestReasoningEffort(t *testing.T) {
	_, mock := llmEventsWith(t, blueprint.Agent{Effort: "low"}, llmtest.Response{Content: "hi"})
	if got := mock.Requests()[0].ReasoningEffort; got == nil || *got != "low" {
		t.Errorf("reasoning_effort = %v, want low", got)
	}
	_, mock = llmEventsWith(t, blueprint.Agent{}, llmtest.Response{Content: "hi"})
	if got := mock.Requests()[0].ReasoningEffort; got != nil {
		t.Errorf("reasoning_effort = %q, want it not sent", *got)
	}
}

// A temperature of 0 is sent; none sends none.
func TestTemperature(t *testing.T) {
	zero := 0.0
	_, mock := llmEventsWith(t, blueprint.Agent{Temperature: &zero}, llmtest.Response{Content: "hi"})
	if got := mock.Requests()[0].Temperature; got == nil || *got != 0 {
		t.Errorf("temperature = %v, want 0", got)
	}
	_, mock = llmEventsWith(t, blueprint.Agent{}, llmtest.Response{Content: "hi"})
	if got := mock.Requests()[0].Temperature; got != nil {
		t.Errorf("temperature = %v, want it not sent", *got)
	}
}

func TestResponseFormat(t *testing.T) {
	_, mock := llmEventsWith(t, blueprint.Agent{ResponseFormat: map[string]any{"type": "json_object"}},
		llmtest.Response{Content: "{}"})
	if got := string(mock.Requests()[0].ResponseFormat); got != `{"type":"json_object"}` {
		t.Errorf("response_format = %s", got)
	}
	_, mock = llmEventsWith(t, blueprint.Agent{}, llmtest.Response{Content: "hi"})
	if got := mock.Requests()[0].ResponseFormat; got != nil {
		t.Errorf("response_format = %s, want it not sent", got)
	}
}

func TestNoOutputLimit(t *testing.T) {
	events, mock := llmEventsWith(t, blueprint.Agent{}, llmtest.Response{Content: "hi"})
	if got := mock.Requests()[0].MaxTokens; got != nil {
		t.Errorf("max_tokens = %d, want it not sent", *got)
	}
	if got := infos(events); len(got) != 0 {
		t.Errorf("notes = %q", got)
	}

	events = llmEvents(t, llmtest.Response{Content: "on and", FinishReason: "length"})
	if got := infos(events); len(got) != 1 || got[0] != "@a's reply was cut off (the model's own limit)" {
		t.Errorf("notes = %q", got)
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

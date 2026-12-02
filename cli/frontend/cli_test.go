package frontend

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/openfloorcontrol/ofc/floor"
)

// rendered returns what the CLI prints for events.
func rendered(t *testing.T, events ...floor.Event) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	f := &CLIFrontend{out: NewOutput("", false)}
	for _, ev := range events {
		f.renderStream(ev, "")
	}
	os.Stdout = stdout
	w.Close()
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// From the agent's label on, thinking… shows until the first token, tool
// call or reasoning.
func TestCLIThinkingUntilFirstToken(t *testing.T) {
	label := floor.AgentLabel{AgentID: "@a"}
	cases := []struct {
		name   string
		events []floor.Event
		want   string // without color codes
	}{
		{"token", []floor.Event{label, floor.TokenStreamed{Token: "hi"}},
			"\r[@a]: \rthinking… (0s)\r[@a]: hi"},
		{"tool call", []floor.Event{label, floor.ToolCallStarted{Title: "ls"}},
			"\r[@a]: \rthinking… (0s)\r[@a]: \n  ▶ ls\n"},
		{"reasoning", []floor.Event{label, floor.ThoughtStreamed{Token: "hm"}, floor.TokenStreamed{Token: "hi"}},
			"\r[@a]: \rthinking… (0s)\rthinking… (0s)\r[@a]: hi"},
	}
	for _, c := range cases {
		got := ansiRe.ReplaceAllString(rendered(t, c.events...), "")
		got = strings.ReplaceAll(got, "\x1b[K", "")                   // clearing the line
		got = strings.ReplaceAll(got, "[@a]: thinking", "thinking") // the label is part of the line
		if got != c.want {
			t.Errorf("%s:\ngot  %q\nwant %q", c.name, got, c.want)
		}
	}
}

func TestCLIToolOutput(t *testing.T) {
	started := floor.ToolCallStarted{Title: "ls"}
	result := floor.ToolCallResult{Output: "a\nb\n"}
	cases := []struct {
		name   string
		events []floor.Event
		want   string // without color codes
	}{
		{"answer", []floor.Event{started, result, floor.TokenStreamed{Token: "done"}}, "\n  ▶ ls\n  a\nb\n\ndone"},
		{"answer with leading newlines", []floor.Event{started, result, floor.TokenStreamed{Token: "\n"}, floor.TokenStreamed{Token: "\ndone\n"}}, "\n  ▶ ls\n  a\nb\n\ndone\n"},
		{"next call", []floor.Event{started, result, started}, "\n  ▶ ls\n  a\nb\n\n  ▶ ls\n"},
		{"two results", []floor.Event{started, started, result, result}, "\n  ▶ ls\n\n  ▶ ls\n  a\nb\n\n  a\nb\n"},
		{"streamed output", []floor.Event{started, floor.ToolCallOutput{Output: "a"}, floor.TokenStreamed{Token: "done"}}, "\n  ▶ ls\n  a\n\ndone"},
		{"no output", []floor.Event{started, floor.ToolCallResult{}, floor.TokenStreamed{Token: "done"}}, "\n  ▶ ls\ndone"},
	}
	for _, c := range cases {
		if got := ansiRe.ReplaceAllString(rendered(t, c.events...), ""); got != c.want {
			t.Errorf("%s:\ngot  %q\nwant %q", c.name, got, c.want)
		}
	}

	if got := rendered(t, result); !strings.HasPrefix(got, Gray+"  a\nb\n"+Reset) {
		t.Errorf("tool output is not grey: %q", got)
	}
}

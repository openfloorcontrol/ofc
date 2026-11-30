package agents_test

import (
	"testing"
	"time"

	"github.com/openfloorcontrol/ofc/floor"
)

// askFinished posts a message and returns the AgentFinished of @fake's turn.
func askFinished(t *testing.T, sess *floor.Session, events <-chan floor.TaggedEvent, text string) floor.AgentFinished {
	t.Helper()
	if err := sess.MainRoom.PostUserInput(floor.UserInput{Text: text}); err != nil {
		t.Fatal(err)
	}
	var fin floor.AgentFinished
	timeout := time.After(10 * time.Second)
	for {
		select {
		case tagged := <-events:
			switch e := tagged.Event.(type) {
			case floor.AgentFinished:
				fin = e
			case floor.AwaitingInput:
				return fin
			}
		case <-timeout:
			t.Fatalf("no answer to %q", text)
		}
	}
}

// A turn of an ACP agent has the usage the agent reports, and unknown
// usage if it reports none.
func TestACPUsage(t *testing.T) {
	f := startACPFloor(t)
	sess, err := f.CreateSession("")
	if err != nil {
		t.Fatal(err)
	}
	events := sess.Subscribe()

	fin := askFinished(t, sess, events, "usage=12/3")
	want := `{"input_tokens":12,"output_tokens":3,"total_tokens":15,"cached_tokens":null,"reasoning_tokens":null}`
	if got := usageJSON(fin.Usage); got != want {
		t.Errorf("usage = %s, want %s", got, want)
	}
	if fin.Duration == nil || *fin.Duration <= 0 {
		t.Errorf("duration = %v", fin.Duration)
	}

	if fin := askFinished(t, sess, events, "hello"); fin.AgentID != "@fake" || fin.Usage != nil {
		t.Errorf("finished = %+v, want unknown usage", fin)
	}
}

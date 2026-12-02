package frontend

import (
	"testing"
	"time"

	"github.com/openfloorcontrol/ofc/floor"
	"github.com/openfloorcontrol/ofc/usage"
)

func TestTurnStats(t *testing.T) {
	n := func(v int) *int { return &v }
	d := func(v time.Duration) *time.Duration { return &v }
	for _, c := range []struct {
		ev   floor.AgentFinished
		want string
	}{
		{floor.AgentFinished{Duration: d(812 * time.Millisecond), Usage: &usage.Usage{InputTokens: n(1380), OutputTokens: n(73)}},
			"0.8s · 1.4k in · 73 out"},
		{floor.AgentFinished{Duration: d(65 * time.Second), Usage: &usage.Usage{InputTokens: n(2_500_000), OutputTokens: n(999)}},
			"1m5s · 2.5M in · 999 out"},
		{floor.AgentFinished{Duration: d(time.Second), Usage: &usage.Usage{InputTokens: n(999_960), OutputTokens: n(1000)}},
			"1.0s · 1.0M in · 1.0k out"},
		{floor.AgentFinished{Duration: d(time.Second), Usage: &usage.Usage{InputTokens: n(5)}},
			"1.0s · 5 in · ? out"},
		{floor.AgentFinished{Duration: d(time.Second)}, "1.0s · tokens unknown"},
		{floor.AgentFinished{}, "? s · tokens unknown"},
	} {
		if got := turnStats(c.ev); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
}

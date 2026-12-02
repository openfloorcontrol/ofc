package frontend

import (
	"fmt"
	"time"

	"github.com/openfloorcontrol/ofc/floor"
)

// turnStats is the line shown after an agent's turn: how long it took
// and the tokens it read and wrote, e.g. "0.8s · 1.4k in · 73 out".
func turnStats(e floor.AgentFinished) string {
	s := "? s"
	if e.Duration != nil {
		s = formatDuration(*e.Duration)
	}
	if e.Usage == nil {
		return s + " · tokens unknown"
	}
	return fmt.Sprintf("%s · %s in · %s out", s, formatTokens(e.Usage.InputTokens), formatTokens(e.Usage.OutputTokens))
}

// formatDuration is d to a tenth of a second, in minutes and seconds
// from a minute on.
func formatDuration(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return d.Round(time.Second).String()
}

// formatTokens is a token count as 73, 1.4k or 2.5M; "?" if unknown.
func formatTokens(n *int) string {
	switch {
	case n == nil:
		return "?"
	case *n < 1000:
		return fmt.Sprint(*n)
	case *n < 999_950:
		return fmt.Sprintf("%.1fk", float64(*n)/1e3)
	default:
		return fmt.Sprintf("%.1fM", float64(*n)/1e6)
	}
}

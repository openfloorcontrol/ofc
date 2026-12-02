package blueprint

import (
	"strings"
	"testing"
)

// The agent's effort comes before its model's, and that before the
// defaults'; "" at any of them leaves it to the model.
func TestReasoningEffort(t *testing.T) {
	t.Setenv("OFC_TEST_EFFORT", "minimal")
	bp, err := loadText(t, `name: t
models:
  free: {endpoint: http://localhost:1/v1, model: m}
  low: {endpoint: http://localhost:1/v1, model: m, reasoning_effort: low}
defaults: {reasoning_effort: medium}
floor_control: {model: free}
agents:
  - {id: "@default", model: free}
  - {id: "@model", model: low}
  - {id: "@own", model: low, reasoning_effort: none}
  - {id: "@off", model: low, reasoning_effort: ""}
  - {id: "@env", model: low, reasoning_effort: "${OFC_TEST_EFFORT}"}
`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"medium", "low", "none", "", "minimal"}
	for i, a := range bp.Agents {
		if a.Effort != want[i] {
			t.Errorf("%s = %q, want %q", a.ID, a.Effort, want[i])
		}
	}
	if got := bp.FloorControl.Effort; got != "" {
		t.Errorf("floor_control = %q, want the defaults not to apply", got)
	}

	for fc, want := range map[string]string{
		"{model: low}":                         "low",
		"{model: low, reasoning_effort: none}": "none",
	} {
		bp, err := loadText(t, "name: t\nmodels:\n  low: {endpoint: x, model: m, reasoning_effort: low}\nfloor_control: "+fc+"\nagents:\n  - {id: \"@a\", model: low}\n")
		if err != nil {
			t.Fatal(err)
		}
		if got := bp.FloorControl.Effort; got != want {
			t.Errorf("floor_control %s = %q, want %q", fc, got, want)
		}
	}
}

func TestReasoningEffortOfACPAgentRejected(t *testing.T) {
	_, err := loadText(t, "name: t\nagents:\n  - {id: \"@a\", type: acp, command: x, reasoning_effort: low}\n")
	if err == nil || !strings.Contains(err.Error(), "agent @a: reasoning_effort is for LLM agents") {
		t.Errorf("error = %v", err)
	}
}

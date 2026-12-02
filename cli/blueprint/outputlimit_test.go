package blueprint

import (
	"strings"
	"testing"
)

// The agent's limit comes before its model's, and that before the
// defaults'; 0 at any of them means no limit.
func TestMaxOutputTokens(t *testing.T) {
	const models = `name: t
models:
  free: {endpoint: http://localhost:1/v1, model: m}
  small: {endpoint: http://localhost:1/v1, model: m, max_output_tokens: 2000}
  zero: {endpoint: http://localhost:1/v1, model: m, max_output_tokens: 0}
`
	const agents = `agents:
  - {id: "@free", model: free}
  - {id: "@small", model: small}
  - {id: "@zero", model: zero}
  - {id: "@own", model: small, max_output_tokens: 50}
  - {id: "@off", model: small, max_output_tokens: 0}
`
	for _, c := range []struct {
		defaults string
		want     []int
	}{
		{"", []int{0, 2000, 0, 50, 0}},
		{"defaults: {max_output_tokens: 700}\n", []int{700, 2000, 0, 50, 0}},
	} {
		bp, err := loadText(t, models+c.defaults+agents)
		if err != nil {
			t.Fatal(err)
		}
		for i, a := range bp.Agents {
			if a.OutputLimit != c.want[i] {
				t.Errorf("%q: %s = %d, want %d", c.defaults, a.ID, a.OutputLimit, c.want[i])
			}
		}
	}

	for _, c := range []struct {
		floorControl string
		want         int
	}{
		{"{model: small}", 2000},
		{"{model: small, max_output_tokens: 100}", 100},
		{"{model: free}", 0}, // not the defaults'
	} {
		bp, err := loadText(t, models+"defaults: {max_output_tokens: 700}\nfloor_control: "+c.floorControl+"\n"+agents)
		if err != nil {
			t.Fatal(err)
		}
		if got := bp.FloorControl.OutputLimit; got != c.want {
			t.Errorf("floor_control %s = %d, want %d", c.floorControl, got, c.want)
		}
	}
}

func TestMaxOutputTokensRejected(t *testing.T) {
	for _, c := range []struct{ text, want string }{
		{"defaults: {max_output_tokens: -1}\nagents: []\n", "defaults: max_output_tokens must be 0 or more"},
		{"floor_control: {max_output_tokens: -1}\nagents: []\n", "floor_control: max_output_tokens must be 0 or more"},
		{"models:\n  m: {endpoint: x, model: m, max_output_tokens: -1}\nagents: []\n", "models: m: max_output_tokens must be 0 or more"},
		{"agents:\n  - {id: \"@a\", max_output_tokens: -1}\n", "agent @a: max_output_tokens must be 0 or more"},
		{"agents:\n  - {id: \"@a\", type: acp, command: x, max_output_tokens: 5}\n", "agent @a: max_output_tokens is for LLM agents"},
	} {
		_, err := loadText(t, "name: t\n"+c.text)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("error = %v, want %q", err, c.want)
		}
	}
}

package blueprint

import (
	"fmt"
	"strings"
	"testing"
)

func temperature(t *float64) string {
	if t == nil {
		return "unset"
	}
	return fmt.Sprint(*t)
}

// An agent's temperature comes before its model's, and that before the
// defaults'; 0 is a temperature, and none at all sends none.
func TestTemperature(t *testing.T) {
	const models = `name: t
models:
  free: {endpoint: http://localhost:1/v1, model: m}
  warm: {endpoint: http://localhost:1/v1, model: m, temperature: 0.9}
`
	const agents = `agents:
  - {id: "@free", model: free}
  - {id: "@warm", model: warm}
  - {id: "@zero", model: warm, temperature: 0}
`
	for _, c := range []struct {
		defaults string
		want     []string
	}{
		{"", []string{"unset", "0.9", "0"}},
		{"defaults: {temperature: 0.2}\n", []string{"0.2", "0.9", "0"}},
	} {
		bp, err := loadText(t, models+c.defaults+agents)
		if err != nil {
			t.Fatal(err)
		}
		for i, a := range bp.Agents {
			if got := temperature(a.Temperature); got != c.want[i] {
				t.Errorf("%q: %s = %s, want %s", c.defaults, a.ID, got, c.want[i])
			}
		}
	}

	for _, c := range []struct {
		floorControl string
		want         float64
	}{
		{"{model: free}", 0}, // not the defaults'
		{"{model: warm}", 0.9},
		{"{model: warm, temperature: 0.3}", 0.3},
	} {
		bp, err := loadText(t, models+"defaults: {temperature: 0.2}\nfloor_control: "+c.floorControl+"\n"+agents)
		if err != nil {
			t.Fatal(err)
		}
		if got := bp.FloorControl.DecisionTemperature; got != c.want {
			t.Errorf("floor_control %s = %g, want %g", c.floorControl, got, c.want)
		}
	}
}

func TestTemperatureRejected(t *testing.T) {
	for _, c := range []struct{ text, want string }{
		{"defaults: {temperature: -1}\nagents: []\n", "defaults: temperature must be 0 or more"},
		{"agents:\n  - {id: \"@a\", temperature: -0.5}\n", "agent @a: temperature must be 0 or more"},
		{"agents:\n  - {id: \"@a\", type: acp, command: x, temperature: 0.5}\n", "agent @a: temperature is for LLM agents"},
	} {
		_, err := loadText(t, "name: t\n"+c.text)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("error = %v, want %q", err, c.want)
		}
	}
}

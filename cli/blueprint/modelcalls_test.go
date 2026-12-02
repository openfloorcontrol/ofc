package blueprint

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadText(t *testing.T, text string) (*Blueprint, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "blueprint.yaml")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

const modelCallsHead = `name: t
models:
  m: {endpoint: http://localhost:1/v1, model: m}
`

func TestMaxModelCalls(t *testing.T) {
	agents := `agents:
  - id: "@plain"
  - id: "@own"
    max_model_calls: 50
  - id: "@acp"
    type: acp
    command: x
`
	for _, c := range []struct {
		defaults string
		plain    int
	}{
		{"defaults: {model: m}\n", DefaultMaxModelCalls},
		{"defaults: {model: m, max_model_calls: 3}\n", 3},
	} {
		bp, err := loadText(t, modelCallsHead+c.defaults+agents)
		if err != nil {
			t.Fatal(err)
		}
		if got := bp.Agents[0].ModelCallLimit(); got != c.plain {
			t.Errorf("%s: @plain = %d, want %d", c.defaults, got, c.plain)
		}
		if got := bp.Agents[1].ModelCallLimit(); got != 50 {
			t.Errorf("%s: @own = %d, want 50", c.defaults, got)
		}
	}
}

func TestMaxModelCallsRejected(t *testing.T) {
	for _, c := range []struct{ text, want string }{
		{"defaults: {model: m, max_model_calls: 0}\nagents:\n  - id: \"@a\"\n", "defaults: max_model_calls must be 1 or more"},
		{"defaults: {model: m}\nagents:\n  - id: \"@a\"\n    max_model_calls: 0\n", "agent @a: max_model_calls must be 1 or more"},
		{"agents:\n  - id: \"@a\"\n    type: acp\n    command: x\n    max_model_calls: 5\n", "agent @a: max_model_calls is for LLM agents"},
	} {
		_, err := loadText(t, modelCallsHead+c.text)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("error = %v, want %q", err, c.want)
		}
	}
}

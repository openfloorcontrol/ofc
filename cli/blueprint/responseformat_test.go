package blueprint

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A response format can be written in YAML, in JSON (which is YAML too),
// or in a JSON file; all three give the same JSON.
func TestResponseFormat(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "grade.json"), []byte(`{"type": "json_schema",
  "json_schema": {"name": "grade", "schema": {"type": "object", "properties": {"score": {"type": "integer"}}}}}`), 0o644)
	path := filepath.Join(dir, "blueprint.yaml")
	os.WriteFile(path, []byte(`name: t
agents:
  - id: "@yaml"
    response_format:
      type: json_schema
      json_schema:
        name: grade
        schema:
          type: object
          properties:
            score: {type: integer}
  - id: "@json"
    response_format: {"type": "json_schema",
      "json_schema": {"name": "grade", "schema": {"type": "object",
                      "properties": {"score": {"type": "integer"}}}}}
  - id: "@file"
    response_format_file: grade.json
  - id: "@none"
`), 0o644)

	bp, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"json_schema":{"name":"grade","schema":{"properties":{"score":{"type":"integer"}},"type":"object"}},"type":"json_schema"}`
	for _, a := range bp.Agents[:3] {
		got, err := json.Marshal(a.ResponseFormat)
		if err != nil || string(got) != want {
			t.Errorf("%s: %s, %v; want %s", a.ID, got, err, want)
		}
	}
	if bp.Agents[3].ResponseFormat != nil {
		t.Errorf("@none: %v", bp.Agents[3].ResponseFormat)
	}
}

func TestResponseFormatRejected(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "list.json"), []byte(`["json_object"]`), 0o644)
	for _, c := range []struct{ agent, want string }{
		{`{id: "@a", response_format: {json_schema: {}}}`, "agent @a: response_format needs a type"},
		{`{id: "@a", response_format: {type: json_object}, response_format_file: list.json}`, "cannot set both"},
		{`{id: "@a", response_format_file: list.json}`, "is not a JSON object"},
		{`{id: "@a", response_format_file: missing.json}`, "reading response_format_file"},
		{`{id: "@a", type: acp, command: x, response_format: {type: json_object}}`, "response_format is for LLM agents"},
		{`{id: "@a", response_format: json_object}`, `line 3: expected a mapping (key: value), got the text "json_ob`},
	} {
		path := filepath.Join(dir, "blueprint.yaml")
		os.WriteFile(path, []byte("name: t\nagents:\n  - "+c.agent+"\n"), 0o644)
		_, err := Load(path)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error = %v, want %q", c.agent, err, c.want)
		}
	}
}

package blueprint

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadValidatesSandboxAndAgentFurniture(t *testing.T) {
	const box = "furniture:\n  - name: box\n    type: sandbox\n  - name: tasks\n    type: taskboard\n"
	cases := map[string]bool{
		box + "agents:\n  - id: \"@a\"\n    furniture: [box, tasks]\n":                      true,
		box + "agents:\n  - id: \"@c\"\n    type: acp\n    sandbox: box\n":                  true,
		box + "agents:\n  - id: \"@a\"\n    furniture: [missing]\n":                         false,
		box + "agents:\n  - id: \"@a\"\n    sandbox: box\n":                                 false, // LLM agent
		box + "agents:\n  - id: \"@c\"\n    type: acp\n    sandbox: tasks\n":                false, // not a sandbox
		"furniture:\n  - name: kb\n    type: taskboard\n    image: python\n":                false,
		"furniture:\n  - name: box\n    type: sandbox\n    image: a\n    dockerfile: ./d\n": true,
	}
	for body, ok := range cases {
		path := filepath.Join(t.TempDir(), "blueprint.yaml")
		os.WriteFile(path, []byte("name: t\n"+body), 0o644)
		_, err := Load(path)
		if ok && err != nil {
			t.Errorf("%q: unexpected error %v", body, err)
		}
		if !ok && err == nil {
			t.Errorf("%q: expected an error", body)
		}
	}
}

func TestLoadFilesPath(t *testing.T) {
	dir := t.TempDir()
	load := func(furniture string) (*Blueprint, error) {
		path := filepath.Join(dir, "blueprint.yaml")
		os.WriteFile(path, []byte("name: t\nfurniture:\n  - name: docs\n"+furniture), 0o644)
		return Load(path)
	}
	for path, want := range map[string]string{"./docs": filepath.Join(dir, "docs"), "/srv/docs": "/srv/docs"} {
		bp, err := load("    type: files\n    path: " + path + "\n")
		if err != nil {
			t.Fatal(err)
		}
		if got := bp.Furniture[0].Path; got != want {
			t.Errorf("path %s resolves to %s, want %s", path, got, want)
		}
	}
	for _, furniture := range []string{
		"    type: files\n",
		"    type: taskboard\n    path: ./docs\n",
		"    type: taskboard\n    exclude: [a]\n",
		"    type: taskboard\n    search: true\n",
		"    type: files\n    path: .\n    exclude: a\n",
		"    type: files\n    path: .\n    search: maybe\n",
	} {
		if _, err := load(furniture); err == nil {
			t.Errorf("%q: expected an error", furniture)
		}
	}

	bp, err := load("    type: files\n    path: .\n    search: false\n    exclude: [node_modules, \"*.log\", drafts/private, \"v[12]\", .x]\n")
	if err != nil {
		t.Fatal(err)
	}
	if fd := bp.Furniture[0]; len(fd.Exclude) != 5 || fd.Search == nil || *fd.Search {
		t.Errorf("exclude %q, search %v", fd.Exclude, fd.Search)
	}
	for _, pattern := range []string{"", ".", "..", "../a", "/a", "a/", "./a", "a//b", "**/a", "["} {
		if _, err := load("    type: files\n    path: .\n    exclude: [\"" + pattern + "\"]\n"); err == nil {
			t.Errorf("exclude %q: expected an error", pattern)
		}
	}
}

func TestLoadValidatesOAuth(t *testing.T) {
	const head = "name: t\nfurniture:\n  - name: kb\n    type: mcp\n"
	cases := map[string]bool{
		"    url: https://kb\n    oauth: {}\n": true,
		"    url: https://kb\n    oauth: {grant: client_credentials, client_id: a, client_secret: b}\n": true,
		"    command: kbmcp\n    oauth: {}\n":                                         false, // stdio
		"    url: https://kb\n    oauth: {grant: client_credentials, client_id: a}\n": false, // no secret
		"    url: https://kb\n    oauth: {grant: implicit}\n":                         false,
	}
	for tail, ok := range cases {
		path := filepath.Join(t.TempDir(), "blueprint.yaml")
		os.WriteFile(path, []byte(head+tail), 0o644)
		_, err := Load(path)
		if ok && err != nil {
			t.Errorf("%q: unexpected error %v", tail, err)
		}
		if !ok && err == nil {
			t.Errorf("%q: expected an error", tail)
		}
	}
}

func TestLoadRequiresURLSafeName(t *testing.T) {
	cases := map[string]bool{
		"name: taskboard-demo\n": true,
		"name: v1.2_ok\n":        true,
		"description: none\n":    false,
		"name: My Floor\n":       false,
		"name: a/b\n":            false,
	}
	for yaml, ok := range cases {
		path := filepath.Join(t.TempDir(), "blueprint.yaml")
		if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := Load(path)
		if ok && err != nil {
			t.Errorf("%q: unexpected error %v", yaml, err)
		}
		if !ok && err == nil {
			t.Errorf("%q: expected an error", yaml)
		}
	}
}

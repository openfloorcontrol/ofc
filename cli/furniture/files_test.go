package furniture

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type args = map[string]interface{}

// newTestFiles serves a folder with the given files. Beside the folder is
// outside.txt, which contains "needle".
func newTestFiles(t *testing.T, files map[string]string) (*Files, string) {
	t.Helper()
	parent := t.TempDir()
	dir := filepath.Join(parent, "served")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	files["../outside.txt"] = "needle outside\n"
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f, err := NewFiles("docs", dir, FilesOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f, dir
}

func call(t *testing.T, f *Files, tool string, a args) string {
	t.Helper()
	result, err := f.Call(tool, a)
	if err != nil {
		t.Fatalf("%s %v: %v", tool, a, err)
	}
	return result.(string)
}

func wantCall(t *testing.T, f *Files, tool string, a args, want string) {
	t.Helper()
	if got := call(t, f, tool, a); got != want {
		t.Errorf("%s %v:\ngot  %q\nwant %q", tool, a, got, want)
	}
}

func wantError(t *testing.T, f *Files, tool string, a args, want string) {
	t.Helper()
	result, err := f.Call(tool, a)
	if err == nil {
		t.Errorf("%s %v: no error, got %q", tool, a, result)
	} else if !strings.Contains(err.Error(), want) {
		t.Errorf("%s %v: error %q does not contain %q", tool, a, err, want)
	}
}

func TestFilesListDirectory(t *testing.T) {
	f, _ := newTestFiles(t, map[string]string{
		"a.txt": "", "sub/b.txt": "", "sub/deep/c.txt": "", "sub.txt": "", ".env": "", ".git/config": "", "sub/.hidden": "",
	})
	top := "[FILE] a.txt\n[DIR] sub\n[FILE] sub.txt\n"
	wantCall(t, f, "list_directory", args{}, top)
	wantCall(t, f, "list_directory", args{"path": "."}, top)
	wantCall(t, f, "list_directory", args{"path": "sub/"}, "[FILE] b.txt\n[DIR] deep\n")
	wantCall(t, f, "list_directory", args{"path": "sub", "recursive": true}, "[FILE] b.txt\n[DIR] deep\n[FILE] deep/c.txt\n")
	wantError(t, f, "list_directory", args{"path": "a.txt"}, "not a directory")
	wantError(t, f, "list_directory", args{"path": "nope"}, "no such file")
}

// Following every "continue with from" visits each entry once.
func TestFilesListDirectoryPages(t *testing.T) {
	f, _ := newTestFiles(t, map[string]string{"a": "", "sub/b": "", "sub/c": "", "sub.txt": "", "z": ""})
	all := call(t, f, "list_directory", args{"recursive": true})
	var pages strings.Builder
	from := ""
	for i := 0; ; i++ {
		if i > 10 {
			t.Fatal("paging does not end")
		}
		page := call(t, f, "list_directory", args{"recursive": true, "max_results": 1, "from": from})
		entries, more, found := strings.Cut(page, "... (more entries; continue with from: ")
		pages.WriteString(entries)
		if !found {
			break
		}
		from = strings.Trim(more, "\")\n")
	}
	if pages.String() != all {
		t.Errorf("pages:\n%s\nall:\n%s", pages.String(), all)
	}
}

func TestFilesRead(t *testing.T) {
	f, _ := newTestFiles(t, map[string]string{
		"a.txt":     "one\ntwo\r\nthree",
		"empty.txt": "",
		"bin":       "a\x00b",
		"big.txt":   strings.Repeat("0123456789\n", filesMaxRead/10),
		"dir/x":     "",
	})
	wantCall(t, f, "read_file", args{"path": "a.txt"}, "one\ntwo\r\nthree")
	wantError(t, f, "read_file", args{"path": "bin"}, "binary")
	wantError(t, f, "read_file", args{"path": "big.txt"}, "read_lines")
	wantError(t, f, "read_file", args{"path": "dir"}, "is a directory")
	wantError(t, f, "read_file", args{}, "is a directory")
	wantError(t, f, "read_file", args{"path": "a.txt", "head": 3}, `unknown field "head"`)
	wantError(t, f, "read_file", args{"path": 3}, "invalid arguments")

	wantCall(t, f, "read_lines", args{"path": "a.txt"}, "     1\tone\n     2\ttwo\n     3\tthree\n")
	wantCall(t, f, "read_lines", args{"path": "a.txt", "start": float64(2), "end": float64(2)}, "     2\ttwo\n")
	wantCall(t, f, "read_lines", args{"path": "a.txt", "start": 3, "end": 99}, "     3\tthree\n")
	wantCall(t, f, "read_lines", args{"path": "empty.txt"}, "")
	wantError(t, f, "read_lines", args{"path": "a.txt", "start": 4}, "has 3 lines")
	wantError(t, f, "read_lines", args{"path": "a.txt", "start": 0}, "1 or more")
	wantError(t, f, "read_lines", args{"path": "a.txt", "start": 2, "end": 1}, "before start")
	wantError(t, f, "read_lines", args{"path": "bin"}, "binary")

	page := call(t, f, "read_lines", args{"path": "big.txt"})
	_, more, found := strings.Cut(page, "continue with start: ")
	if !found {
		t.Fatal("large read_lines is not truncated")
	}
	var next int
	fmt.Sscanf(more, "%d", &next)
	if !strings.Contains(page, fmt.Sprintf("%6d\t", next-1)) || strings.Contains(page, fmt.Sprintf("%6d\t", next)) {
		t.Errorf("truncated before line %d, but the page ends elsewhere", next)
	}
}

func TestFilesLongLines(t *testing.T) {
	f, _ := newTestFiles(t, map[string]string{
		"long.txt":  strings.Repeat("x", 3*filesMaxLine) + "\nneedle\n",
		"exact.txt": strings.Repeat("x", filesMaxLine) + "\r\n",
	})
	if got := call(t, f, "read_lines", args{"path": "long.txt"}); !strings.Contains(got, "line clipped") || !strings.HasSuffix(got, "     2\tneedle\n") {
		t.Errorf("long line is not clipped, or the line after it is lost: ...%q", got[len(got)-80:])
	}
	if got := call(t, f, "read_lines", args{"path": "exact.txt"}); strings.Contains(got, "clipped") {
		t.Error("a line of exactly the maximum is clipped")
	}
	wantCall(t, f, "search", args{"substring": "needle"}, "long.txt:2: needle\n")
}

func TestFilesSearch(t *testing.T) {
	f, _ := newTestFiles(t, map[string]string{
		"a.md":      "Needle one\nnothing\nneedle [two]\n",
		"sub/b.txt": "needle three\n",
		"bin":       "needle\x00",
		".env":      "needle\n",
		".git/conf": "needle\n",
		"sub/.x.md": "needle\n",
	})
	a1, a3, b1 := "a.md:1: Needle one\n", "a.md:3: needle [two]\n", "sub/b.txt:1: needle three\n"
	wantCall(t, f, "search", args{"substring": "needle"}, a1+a3+b1)
	wantCall(t, f, "search", args{"substring": "needle", "case_sensitive": true}, a3+b1)
	wantCall(t, f, "search", args{"substring": "[two]"}, a3)
	wantCall(t, f, "search", args{"regex": `^needle\s\w+$`}, a1+b1)
	wantCall(t, f, "search", args{"substring": "needle", "path": "sub"}, b1)
	wantCall(t, f, "search", args{"substring": "needle", "path": "a.md"}, a1+a3)
	wantCall(t, f, "search", args{"substring": "needle", "glob": "*.md"}, a1+a3)
	wantCall(t, f, "search", args{"substring": "needle", "max_results": 1}, a1+"... (more than 1 matches)\n")
	wantCall(t, f, "search", args{"substring": "needle", "max_results": 3}, a1+a3+b1)
	wantCall(t, f, "search", args{"substring": "absent"}, "(no matches)\n")
	// A glob that names dotfiles does not reveal them.
	wantCall(t, f, "search", args{"substring": "needle", "glob": ".*"}, "(no matches)\n")
	wantCall(t, f, "search", args{"substring": "needle", "glob": "conf"}, "(no matches)\n")

	wantError(t, f, "search", args{}, "exactly one")
	wantError(t, f, "search", args{"regex": "a", "substring": "b"}, "exactly one")
	wantError(t, f, "search", args{"regex": "("}, "missing closing )")
	wantError(t, f, "search", args{"substring": "a", "glob": "sub/*"}, "cannot contain '/'")
	wantError(t, f, "search", args{"substring": "a", "glob": "["}, "syntax error")
	wantError(t, f, "search", args{"substring": "a", "max_results": 5000}, "max_results")
}

// No tool reaches anything outside the folder, hidden, or behind a symlink.
func TestFilesConfinement(t *testing.T) {
	f, dir := newTestFiles(t, map[string]string{
		".env": "needle\n", ".git/config": "needle\n", "sub/.secret": "needle\n", "sub/ok.txt": "fine\n",
	})
	for link, target := range map[string]string{
		"to-env": ".env", "to-git": ".git", "to-outside": "../outside.txt", "to-parent": "..",
		"to-abs": filepath.Join(dir, "../outside.txt"), "to-ok": "sub/ok.txt",
	} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}

	for _, p := range []string{
		"../outside.txt", "sub/../../outside.txt", "/etc/passwd", filepath.Join(dir, "sub/ok.txt"),
		".env", "./.env", "sub/../.env", "sub/.secret", ".git", ".git/config",
		"to-env", "to-git/config", "to-outside", "to-parent/outside.txt", "to-abs", "to-ok",
	} {
		for _, tool := range []string{"read_file", "read_lines", "list_directory"} {
			wantError(t, f, tool, args{"path": p}, "")
		}
		wantError(t, f, "search", args{"path": p, "substring": "needle"}, "")
		if _, _, err := f.ReadFileRaw(p); err == nil {
			t.Errorf("ReadFileRaw(%q) is served", p)
		}
	}
	wantCall(t, f, "list_directory", args{"recursive": true}, "[DIR] sub\n[FILE] sub/ok.txt\n")
	wantCall(t, f, "search", args{"substring": "needle"}, "(no matches)\n")
}

func TestFilesExclude(t *testing.T) {
	f, _ := newTestFiles(t, map[string]string{
		"a.md":                   "needle\n",
		"a.LOG":                  "needle\n",
		"node_modules/x.md":      "needle\n",
		"sub/node_modules/y.md":  "needle\n",
		"sub/b.log":              "needle\n",
		"sub/node_modules.md":    "needle\n",
		"drafts/private/deep/z":  "needle\n",
		"drafts/public.md":       "needle\n",
		"sub/drafts/private/ok":  "needle\n",
		"build/v1/out.md":        "needle\n",
		"build/keep/v1/notes.md": "needle\n",
	})
	f.opts.Exclude = []string{"node_modules", "*.log", "Drafts/private", "build/v?"}

	wantCall(t, f, "list_directory", args{"recursive": true},
		"[FILE] a.md\n[DIR] build\n[DIR] build/keep\n[DIR] build/keep/v1\n[FILE] build/keep/v1/notes.md\n"+
			"[DIR] drafts\n[FILE] drafts/public.md\n[DIR] sub\n[DIR] sub/drafts\n[DIR] sub/drafts/private\n"+
			"[FILE] sub/drafts/private/ok\n[FILE] sub/node_modules.md\n")
	wantCall(t, f, "search", args{"substring": "needle"},
		"a.md:1: needle\nbuild/keep/v1/notes.md:1: needle\ndrafts/public.md:1: needle\n"+
			"sub/drafts/private/ok:1: needle\nsub/node_modules.md:1: needle\n")

	for _, p := range []string{
		"a.LOG", "node_modules", "node_modules/x.md", "sub/node_modules/y.md", "sub/../node_modules/x.md",
		"NODE_MODULES/x.md", "sub/b.log", "drafts/private", "drafts/private/deep/z", "build/v1/out.md",
		"node_modules/missing",
	} {
		for _, tool := range []string{"read_file", "read_lines", "list_directory"} {
			wantError(t, f, tool, args{"path": p}, "excluded")
		}
		wantError(t, f, "search", args{"path": p, "substring": "needle"}, "excluded")
		if _, _, err := f.ReadFileRaw(p); err == nil {
			t.Errorf("ReadFileRaw(%q) is served", p)
		}
	}
}

func TestFilesNoSearch(t *testing.T) {
	f, _ := newTestFiles(t, map[string]string{"a.md": "needle\n"})
	names := func() string {
		var names []string
		for _, tool := range f.Tools() {
			names = append(names, tool.Name)
		}
		return strings.Join(names, " ")
	}
	if got := names(); got != "list_directory read_file read_lines search" {
		t.Errorf("tools: %s", got)
	}
	f.opts.NoSearch = true
	if got := names(); got != "list_directory read_file read_lines" {
		t.Errorf("tools without search: %s", got)
	}
	wantError(t, f, "search", args{"substring": "needle"}, "has no tool")
}

func TestFilesReadFileRaw(t *testing.T) {
	f, _ := newTestFiles(t, map[string]string{"img/a.png": "\x89PNG\x00"})
	data, mimeType, err := f.ReadFileRaw("img/a.png")
	if err != nil || string(data) != "\x89PNG\x00" || mimeType != "image/png" {
		t.Errorf("got %q, %q, %v", data, mimeType, err)
	}
}

func TestNewFilesMissingFolder(t *testing.T) {
	if _, err := NewFiles("docs", filepath.Join(t.TempDir(), "nope"), FilesOptions{}); err == nil {
		t.Error("no error for a missing folder")
	}
}

package furniture

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const (
	filesMaxRead    = 256 << 10 // bytes one read_file or read_lines returns
	filesMaxLine    = 64 << 10  // bytes of a line that read_lines and search look at
	filesMaxExcerpt = 500       // bytes of a matching line that search returns
	filesMaxList    = 1000      // entries one list_directory returns
	filesMaxMatches = 1000      // matches one search returns at most

	filesDefaultMatches = 100
)

// Files is furniture for reading the text files of one folder. All paths
// are relative to the folder. Dotfiles, and anything below a
// dot-directory, do not exist for it; symlinks inside the folder and
// special files (pipes, devices) are not served either.
//
// Tool names and the list_directory format follow the MCP filesystem
// server where the two overlap.
type Files struct {
	name string
	root *os.Root // confines every access to the folder
	opts FilesOptions
}

// FilesOptions narrow what Files furniture offers.
type FilesOptions struct {
	// Exclude hides the files and directories that match one of these
	// path.Match patterns, and everything below them. A pattern without /
	// is matched against the name, one with / against the path from the
	// folder. Case is ignored, as a file system may ignore it too.
	Exclude []string

	NoSearch bool // leave out the search tool
}

// NewFiles opens dir, which must exist, as furniture called name.
func NewFiles(name, dir string, opts FilesOptions) (*Files, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("files %q: %w", name, err)
	}
	return &Files{name: name, root: root, opts: opts}, nil
}

func (f *Files) Name() string { return f.name }

func (f *Files) Close() error { return f.root.Close() }

func (f *Files) Tools() []Tool {
	str := func(desc string) map[string]interface{} {
		return map[string]interface{}{"type": "string", "description": desc}
	}
	integer := func(desc string) map[string]interface{} {
		return map[string]interface{}{"type": "integer", "description": desc}
	}
	boolean := func(desc string) map[string]interface{} {
		return map[string]interface{}{"type": "boolean", "description": desc}
	}
	object := func(properties map[string]interface{}, required ...string) map[string]interface{} {
		schema := map[string]interface{}{"type": "object", "properties": properties}
		if len(required) > 0 {
			schema["required"] = required
		}
		return schema
	}

	tools := []Tool{
		{
			Name:        "list_directory",
			Description: "List a directory, one [DIR] or [FILE] entry per line. Names are relative to the listed directory.",
			Parameters: object(map[string]interface{}{
				"path":        str("Directory, relative to the served folder. Omit for the folder itself."),
				"recursive":   boolean("Also list everything below subdirectories (default false)."),
				"max_results": integer(fmt.Sprintf("Maximum entries to return (default and maximum %d).", filesMaxList)),
				"from":        str("Start at this entry; a truncated listing says which to pass."),
			}),
		},
		{
			Name:        "read_file",
			Description: fmt.Sprintf("Read a whole text file of up to %d KiB. Use read_lines for larger ones.", filesMaxRead>>10),
			Parameters: object(map[string]interface{}{
				"path": str("File, relative to the served folder."),
			}, "path"),
		},
		{
			Name:        "read_lines",
			Description: "Read a range of lines of a text file, each prefixed with its line number.",
			Parameters: object(map[string]interface{}{
				"path":  str("File, relative to the served folder."),
				"start": integer("First line, counting from 1 (default 1)."),
				"end":   integer("Last line, inclusive (default: end of file)."),
			}, "path"),
		},
	}
	if !f.opts.NoSearch {
		tools = append(tools, Tool{
			Name:        "search",
			Description: "Search the lines of text files. Pass exactly one of regex or substring. Returns path:line: text, with paths relative to the served folder.",
			Parameters: object(map[string]interface{}{
				"regex":          str("Regular expression (Go/RE2 syntax) matched against each line."),
				"substring":      str("Literal text to find in a line."),
				"path":           str("Directory or file to search, relative to the served folder. Omit to search everything."),
				"glob":           str("Only search files whose name matches, e.g. *.md. Matches the file name, not its directory."),
				"case_sensitive": boolean("Match case (default false)."),
				"max_results":    integer(fmt.Sprintf("Maximum matches to return (default %d, maximum %d).", filesDefaultMatches, filesMaxMatches)),
			}),
		})
	}
	return tools
}

func (f *Files) Call(toolName string, args map[string]interface{}) (interface{}, error) {
	switch {
	case toolName == "list_directory":
		return f.listDirectory(args)
	case toolName == "read_file":
		return f.readFile(args)
	case toolName == "read_lines":
		return f.readLines(args)
	case toolName == "search" && !f.opts.NoSearch:
		return f.search(args)
	default:
		return nil, &ErrUnknownTool{Furniture: f.name, Tool: toolName}
	}
}

// ReadFileRaw implements FileReader; unlike the read tools it also serves
// binary files.
func (f *Files) ReadFileRaw(p string) ([]byte, string, error) {
	file, err := f.open(p)
	if err != nil {
		return nil, "", err
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, "", err
	}
	mimeType := mime.TypeByExtension(path.Ext(p))
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	return data, mimeType, nil
}

func (f *Files) listDirectory(args map[string]interface{}) (string, error) {
	var in struct {
		Path       string `json:"path"`
		Recursive  bool   `json:"recursive"`
		MaxResults int    `json:"max_results"`
		From       string `json:"from"`
	}
	if err := decodeArgs("list_directory", args, &in); err != nil {
		return "", err
	}
	limit, err := resultLimit(in.MaxResults, filesMaxList, filesMaxList)
	if err != nil {
		return "", err
	}
	dir, info, err := f.resolve(in.Path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%q is not a directory", in.Path)
	}

	from := strings.Split(in.From, "/")
	var b strings.Builder
	count := 0
	err = f.walk(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == dir {
			return nil
		}
		rel := p
		if dir != "." {
			rel = strings.TrimPrefix(p, dir+"/")
		}
		// The walk is ordered by path component, so this also works when
		// the entry named by from is gone.
		if in.From == "" || slices.Compare(strings.Split(rel, "/"), from) >= 0 {
			if count == limit {
				fmt.Fprintf(&b, "... (more entries; continue with from: %q)\n", rel)
				return fs.SkipAll
			}
			count++
			kind := "FILE"
			if d.IsDir() {
				kind = "DIR"
			}
			fmt.Fprintf(&b, "[%s] %s\n", kind, rel)
		}
		if d.IsDir() && !in.Recursive {
			return fs.SkipDir
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if b.Len() == 0 {
		return "(no entries)\n", nil
	}
	return b.String(), nil
}

func (f *Files) readFile(args map[string]interface{}) (string, error) {
	var in struct {
		Path string `json:"path"`
	}
	if err := decodeArgs("read_file", args, &in); err != nil {
		return "", err
	}
	file, err := f.open(in.Path)
	if err != nil {
		return "", err
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, filesMaxRead+1))
	if err != nil {
		return "", err
	}
	if isBinary(data) {
		return "", fmt.Errorf("%q is a binary file", in.Path)
	}
	if len(data) > filesMaxRead {
		return "", fmt.Errorf("%q is larger than %d KiB; read parts of it with read_lines", in.Path, filesMaxRead>>10)
	}
	return string(data), nil
}

func (f *Files) readLines(args map[string]interface{}) (string, error) {
	var in struct {
		Path  string `json:"path"`
		Start *int   `json:"start"`
		End   *int   `json:"end"`
	}
	if err := decodeArgs("read_lines", args, &in); err != nil {
		return "", err
	}
	start := 1
	if in.Start != nil {
		start = *in.Start
	}
	if start < 1 {
		return "", fmt.Errorf("read_lines: start must be 1 or more")
	}
	if in.End != nil && *in.End < start {
		return "", fmt.Errorf("read_lines: end (%d) is before start (%d)", *in.End, start)
	}
	file, err := f.open(in.Path)
	if err != nil {
		return "", err
	}
	defer file.Close()

	var b strings.Builder
	r := bufio.NewReader(file)
	n := 0
	for in.End == nil || n < *in.End {
		line, clipped, err := readLine(r)
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		n++
		if isBinary(line) {
			return "", fmt.Errorf("%q is a binary file", in.Path)
		}
		if n < start {
			continue
		}
		text := fmt.Sprintf("%6d\t%s", n, line)
		if clipped {
			text += fmt.Sprintf("... (line clipped at %d KiB)", filesMaxLine>>10)
		}
		if b.Len() > 0 && b.Len()+len(text) > filesMaxRead {
			fmt.Fprintf(&b, "... (more lines; continue with start: %d)\n", n)
			return b.String(), nil
		}
		b.WriteString(text + "\n")
	}
	if n < start && !(n == 0 && start == 1) {
		return "", fmt.Errorf("%q has %d lines; start is %d", in.Path, n, start)
	}
	return b.String(), nil
}

func (f *Files) search(args map[string]interface{}) (string, error) {
	var in struct {
		Regex         string `json:"regex"`
		Substring     string `json:"substring"`
		Path          string `json:"path"`
		Glob          string `json:"glob"`
		CaseSensitive bool   `json:"case_sensitive"`
		MaxResults    int    `json:"max_results"`
	}
	if err := decodeArgs("search", args, &in); err != nil {
		return "", err
	}
	if (in.Regex == "") == (in.Substring == "") {
		return "", fmt.Errorf("search: pass exactly one of regex (a regular expression) or substring (literal text)")
	}
	if strings.Contains(in.Glob, "/") {
		return "", fmt.Errorf("search: glob matches file names and cannot contain '/'; use path to choose a directory")
	}
	if _, err := path.Match(in.Glob, ""); err != nil {
		return "", fmt.Errorf("search: glob %q: %w", in.Glob, err)
	}
	pattern := in.Regex
	if in.Substring != "" {
		pattern = regexp.QuoteMeta(in.Substring)
	}
	if !in.CaseSensitive {
		pattern = "(?i)" + pattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return "", fmt.Errorf("search: %w", err)
	}
	limit, err := resultLimit(in.MaxResults, filesDefaultMatches, filesMaxMatches)
	if err != nil {
		return "", err
	}
	scope, _, err := f.resolve(in.Path)
	if err != nil {
		return "", err
	}

	var b strings.Builder
	count, unreadable := 0, 0
	err = f.walk(scope, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			unreadable++
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if in.Glob != "" {
			if ok, _ := path.Match(in.Glob, path.Base(p)); !ok {
				return nil
			}
		}
		full, err := f.searchFile(&b, p, re, &count, limit)
		if err != nil {
			unreadable++
			return nil
		}
		if full {
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if count == 0 {
		b.WriteString("(no matches)\n")
	}
	if unreadable > 0 {
		fmt.Fprintf(&b, "(%d files or directories could not be read)\n", unreadable)
	}
	return b.String(), nil
}

// searchFile writes the matching lines of the file p to b, counting them
// in count. It reports whether there are more matches than limit. Binary
// files have no matches.
func (f *Files) searchFile(b *strings.Builder, p string, re *regexp.Regexp, count *int, limit int) (full bool, err error) {
	file, err := f.open(p)
	if err != nil {
		return false, err
	}
	defer file.Close()

	r := bufio.NewReader(file)
	if head, err := r.Peek(r.Size()); isBinary(head) {
		return false, nil
	} else if err != nil && err != io.EOF {
		return false, err
	}
	for n := 1; ; n++ {
		line, _, err := readLine(r)
		if err == io.EOF {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if !re.Match(line) {
			continue
		}
		if *count == limit {
			fmt.Fprintf(b, "... (more than %d matches)\n", limit)
			return true, nil
		}
		*count++
		excerpt := string(line)
		if len(excerpt) > filesMaxExcerpt {
			excerpt = strings.ToValidUTF8(excerpt[:filesMaxExcerpt], "") + "..."
		}
		fmt.Fprintf(b, "%s:%d: %s\n", p, n, excerpt)
	}
}

// resolve checks that p, relative to the folder, may be served, and
// returns it in clean slash-separated form. An empty p is the folder.
func (f *Files) resolve(p string) (string, fs.FileInfo, error) {
	local := filepath.FromSlash(p)
	if local == "" {
		local = "."
	}
	if !filepath.IsLocal(local) {
		return "", nil, fmt.Errorf("path must be relative to the served folder and stay inside it: %q", p)
	}
	clean := filepath.ToSlash(filepath.Clean(local))
	if clean == "." {
		info, err := f.root.Stat(".")
		return clean, info, err
	}

	var info fs.FileInfo
	parts := strings.Split(clean, "/")
	for i, part := range parts {
		if isHidden(part) {
			return "", nil, fmt.Errorf("hidden files are not served: %q", p)
		}
		if f.isExcluded(path.Join(parts[:i+1]...)) {
			return "", nil, fmt.Errorf("excluded, not served: %q", p)
		}
		var err error
		info, err = f.root.Lstat(filepath.Join(parts[:i+1]...))
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil, fmt.Errorf("no such file or directory: %q", p)
		}
		if err != nil {
			return "", nil, err
		}
		if !isServed(info.Mode()) {
			return "", nil, fmt.Errorf("not a regular file or directory: %q", p)
		}
	}
	return clean, info, nil
}

// open opens the regular file p, relative to the folder.
func (f *Files) open(p string) (*os.File, error) {
	clean, info, err := f.resolve(p)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%q is a directory", p)
	}
	return f.root.Open(filepath.FromSlash(clean))
}

// walk visits start, a path from resolve, and every served entry below it.
func (f *Files) walk(start string, visit fs.WalkDirFunc) error {
	return fs.WalkDir(f.root.FS(), start, func(p string, d fs.DirEntry, err error) error {
		if err == nil && p != start {
			if isHidden(d.Name()) || f.isExcluded(p) {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if !isServed(d.Type()) {
				return nil
			}
		}
		return visit(p, d, err)
	})
}

// isExcluded reports whether an exclude pattern matches the entry at p, a
// clean path from the folder. It does not look at p's parents.
func (f *Files) isExcluded(p string) bool {
	p = strings.ToLower(p)
	return slices.ContainsFunc(f.opts.Exclude, func(pattern string) bool {
		target := p
		if !strings.Contains(pattern, "/") {
			target = path.Base(p)
		}
		ok, err := path.Match(strings.ToLower(pattern), target)
		return ok || err != nil // a malformed pattern must not expose files
	})
}

func isHidden(name string) bool { return strings.HasPrefix(name, ".") }

func isServed(mode fs.FileMode) bool { return mode.IsRegular() || mode.IsDir() }

func isBinary(data []byte) bool { return bytes.IndexByte(data, 0) >= 0 }

// readLine returns the next line without its line ending, clipped to
// filesMaxLine bytes, or io.EOF after the last one.
func readLine(r *bufio.Reader) (line []byte, clipped bool, err error) {
	read := false
	for {
		chunk, err := r.ReadSlice('\n')
		read = read || len(chunk) > 0
		if room := filesMaxLine - len(line); len(chunk) > room {
			// The line ending itself does not count as clipped.
			clipped = clipped || len(bytes.TrimRight(chunk, "\r\n")) > room
			chunk = chunk[:room]
		}
		line = append(line, chunk...)
		switch {
		case err == bufio.ErrBufferFull:
			continue
		case err == io.EOF && !read:
			return nil, false, io.EOF
		case err != nil && err != io.EOF:
			return nil, false, err
		}
		line = bytes.TrimSuffix(line, []byte("\n"))
		return bytes.TrimSuffix(line, []byte("\r")), clipped, nil
	}
}

// decodeArgs fills in, a pointer to a struct, from a tool call's
// arguments. An argument the tool does not have is an error.
func decodeArgs(tool string, args map[string]interface{}, in interface{}) error {
	data, err := json.Marshal(args)
	if err != nil {
		return fmt.Errorf("%s: %w", tool, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(in); err != nil {
		return fmt.Errorf("%s: invalid arguments: %s", tool, strings.TrimPrefix(err.Error(), "json: "))
	}
	return nil
}

// resultLimit is n, or def when n is 0; n must be between 1 and max.
func resultLimit(n, def, max int) (int, error) {
	if n == 0 {
		return def, nil
	}
	if n < 0 || n > max {
		return 0, fmt.Errorf("max_results must be between 1 and %d", max)
	}
	return n, nil
}

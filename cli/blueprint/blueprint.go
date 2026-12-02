// Package blueprint defines the blueprint schema and loading for OFC floors.
package blueprint

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/template"

	"gopkg.in/yaml.v3"

	"github.com/openfloorcontrol/ofc/secret"
)

// validName matches blueprint names, which are used unescaped in URLs.
var validName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// parsePromptTemplate parses a prompt as a Go template using <% %> delimiters.
// Paths given to readfile resolve against dir.
//
// Available functions:
//   - readfile "path"     — read a file (paths relative to blueprint directory)
//   - env "VAR"           — read an environment variable; unset is an error
//   - env "VAR" "default" — read an environment variable, with a fallback
//
// The env function requires a reference to resolve unless a default is given,
// matching the ${VAR} / ${VAR-default} policy in env.go.
//
// Example:
//
//	You are a camera expert.
//
//	Available products:
//	<% readfile "data/catalog.md" %>
func parsePromptTemplate(prompt string, dir string) (*template.Template, error) {
	funcs := template.FuncMap{
		"readfile": func(path string) (string, error) {
			if !filepath.IsAbs(path) {
				path = filepath.Join(dir, path)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return "", err
			}
			return string(data), nil
		},
		"env": func(name string, def ...string) (string, error) {
			if val, ok := os.LookupEnv(name); ok {
				return val, nil
			}
			if len(def) > 0 {
				return def[0], nil
			}
			return "", fmt.Errorf("environment variable %s is not set "+
				"(use <%% env %q \"default\" %%> to make it optional)", name, name)
		},
	}

	tmpl, err := template.New("prompt").Delims("<%", "%>").Funcs(funcs).Parse(prompt)
	if err != nil {
		return nil, fmt.Errorf("parse template: %w", err)
	}
	return tmpl, nil
}

// RenderPrompt produces the agent's system prompt for the current turn.
// Templates are rendered per turn, so readfile and env see the state of the
// world at that moment. A prompt with no <% marker is returned as-is.
//
// Load parses and caches the template, so a syntax error surfaces at startup;
// an agent built without Load parses on demand.
func (a *Agent) RenderPrompt() (string, error) {
	if !strings.Contains(a.Prompt, "<%") {
		return a.Prompt, nil
	}

	tmpl := a.tmpl
	if tmpl == nil {
		var err error
		if tmpl, err = parsePromptTemplate(a.Prompt, a.dir); err != nil {
			return "", err
		}
	}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, nil); err != nil {
		return "", fmt.Errorf("execute template: %w", err)
	}
	return buf.String(), nil
}

// Agent configuration
type Agent struct {
	// Ref points to a standalone agent YAML file. When set, the blueprint
	// entry is replaced by the contents of that file at load time; other
	// fields on the entry are ignored. Path resolves relative to the
	// blueprint directory. Referenced files are read as-is — ${VAR}
	// expansion runs on the blueprint only, so env-coupled values (a
	// model's endpoint and api_key) belong in the blueprint's models.
	Ref string `yaml:"ref,omitempty"`

	// Enabled: false drops the agent when the blueprint loads, as if the
	// entry were not there. Omitted means enabled.
	Enabled *bool `yaml:"enabled,omitempty"`

	ID   string `yaml:"id"`
	Name string `yaml:"name"`
	Type string `yaml:"type"` // "llm" (default) or "acp"

	// ModelRef names an LLM agent's model: a name from the blueprint's
	// models section, else an mf address. Empty means defaults.model.
	ModelRef string `yaml:"model,omitempty"`
	// Endpoint, Model (the provider's model ID) and Key are the resolved
	// model, and ModelSource says where it came from. Load sets them
	// from ModelRef. Key is fetched for every request.
	Endpoint    string        `yaml:"-"`
	Model       string        `yaml:"-"`
	Key         secret.Source `yaml:"-"`
	ModelSource string        `yaml:"-"`
	Vision      bool          `yaml:"-"` // the model takes images (models.<name>.vision)

	Command string            `yaml:"command"` // ACP: command to launch agent
	Args    []string          `yaml:"args"`    // ACP: args for the command
	Env     map[string]string `yaml:"env"`     // ACP: env vars for agent process
	// Prompt is the agent's system prompt. It may be a <% %> template, which
	// is parsed at load and rendered on every turn — see RenderPrompt.
	Prompt     string `yaml:"prompt"`
	PromptFile string `yaml:"prompt_file"`
	// ResponseFormat is sent as the response_format of an LLM agent's
	// model calls, e.g. {"type": "json_schema", "json_schema": {…}}.
	// ResponseFormatFile is a JSON file with it, relative to the
	// blueprint directory; Load reads it into ResponseFormat.
	ResponseFormat     map[string]any `yaml:"response_format,omitempty"`
	ResponseFormatFile string         `yaml:"response_format_file,omitempty"`

	Activation string `yaml:"activation"`
	// TurnPrompt tells the floor control model when this agent should
	// get the floor, e.g. "stays out while Hiro talks to the customer".
	TurnPrompt string `yaml:"turn_prompt,omitempty"`
	// Sandbox names a furniture of type sandbox in which an ACP agent's
	// file and terminal requests run. Empty runs them on the host.
	Sandbox string `yaml:"sandbox,omitempty"`
	// Thinking selects how reasoning is separated from the answer:
	// "auto" (default), "tags", "field" or "none".
	Thinking string `yaml:"thinking,omitempty"`
	// ThinkingTags overrides the inline tag pair, e.g. ["<think>", "</think>"].
	ThinkingTags []string `yaml:"thinking_tags,omitempty"`
	// MaxModelCalls is how many requests an LLM agent may make to its
	// model in one turn: one, plus one after each round of tool calls.
	// Load sets it from the defaults; see ModelCallLimit.
	MaxModelCalls *int `yaml:"max_model_calls,omitempty"`
	// MaxOutputTokens is where the model is cut off in one call,
	// reasoning included; 0 means no limit. It overrides the model's and
	// the defaults'. Load resolves the three into OutputLimit.
	MaxOutputTokens *int `yaml:"max_output_tokens,omitempty"`
	OutputLimit     int  `yaml:"-"`
	// ReasoningEffort is how much the model reasons, in the provider's
	// terms ("low", "high", …); "" leaves it to the model. It overrides
	// the model's and the defaults'. Load resolves the three into Effort.
	ReasoningEffort *string `yaml:"reasoning_effort,omitempty"`
	Effort          string  `yaml:"-"`

	// Temperature is the LLM's sampling temperature; nil sends none,
	// which leaves it to the model. Load sets it from the model's and the
	// defaults' if the agent has none.
	Temperature *float64 `yaml:"temperature,omitempty"`
	ToolContext string   `yaml:"tool_context"`
	Furniture   []string `yaml:"furniture,omitempty"` // names of the furniture the agent may use

	// dir is the blueprint directory, used to resolve readfile paths at
	// render time. tmpl is the parsed prompt template, nil when the prompt
	// has no <% marker. Both are set by Load.
	dir  string
	tmpl *template.Template
}

// Defaults for the blueprint
type Defaults struct {
	// Model is the model of every LLM agent that names none: a name from
	// the models section, else an mf address.
	Model    string `yaml:"model,omitempty"`
	Thinking string `yaml:"thinking,omitempty"`
	// These are for LLM agents; ACP agents run their own loop.
	MaxModelCalls   *int     `yaml:"max_model_calls,omitempty"`
	MaxOutputTokens *int     `yaml:"max_output_tokens,omitempty"`
	ReasoningEffort *string  `yaml:"reasoning_effort,omitempty"`
	Temperature     *float64 `yaml:"temperature,omitempty"`
}

// loadResponseFormat reads an agent's response_format_file, and checks
// its response format: a mapping with a type, for an LLM agent.
func loadResponseFormat(a *Agent, dir string) error {
	if a.ResponseFormatFile != "" {
		if a.ResponseFormat != nil {
			return fmt.Errorf("agent %s: cannot set both response_format and response_format_file", a.ID)
		}
		p := a.ResponseFormatFile
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("agent %s: reading response_format_file: %w", a.ID, err)
		}
		if err := json.Unmarshal(data, &a.ResponseFormat); err != nil || a.ResponseFormat == nil {
			return fmt.Errorf("agent %s: response_format_file %s is not a JSON object: %v", a.ID, a.ResponseFormatFile, err)
		}
	}
	if a.ResponseFormat == nil {
		return nil
	}
	if a.Type != "" && a.Type != "llm" {
		return fmt.Errorf("agent %s: response_format is for LLM agents, not type %s", a.ID, a.Type)
	}
	if t, ok := a.ResponseFormat["type"].(string); !ok || t == "" {
		return fmt.Errorf("agent %s: response_format needs a type, e.g. json_schema or json_object", a.ID)
	}
	if _, err := json.Marshal(a.ResponseFormat); err != nil {
		return fmt.Errorf("agent %s: response_format can't be sent as JSON: %w", a.ID, err)
	}
	return nil
}

// DefaultMaxModelCalls is MaxModelCalls where neither the agent nor the
// defaults set it.
const DefaultMaxModelCalls = 10

// ModelCallLimit is how many requests the agent may make to its model in
// one turn.
func (a *Agent) ModelCallLimit() int {
	if a.MaxModelCalls == nil {
		return DefaultMaxModelCalls
	}
	return *a.MaxModelCalls
}

// resolveModelCallLimits gives LLM agents the limit of the defaults.
func resolveModelCallLimits(bp *Blueprint) error {
	if n := bp.Defaults.MaxModelCalls; n != nil && *n < 1 {
		return fmt.Errorf("defaults: max_model_calls must be 1 or more, got %d", *n)
	}
	for i := range bp.Agents {
		a := &bp.Agents[i]
		switch {
		case a.Type != "llm" && a.MaxModelCalls != nil:
			return fmt.Errorf("agent %s: max_model_calls is for LLM agents, not type %s", a.ID, a.Type)
		case a.MaxModelCalls != nil && *a.MaxModelCalls < 1:
			return fmt.Errorf("agent %s: max_model_calls must be 1 or more, got %d", a.ID, *a.MaxModelCalls)
		case a.Type == "llm" && a.MaxModelCalls == nil:
			a.MaxModelCalls = bp.Defaults.MaxModelCalls
		}
	}
	return nil
}

// ModelDef is a model the blueprint defines itself, in its models section.
type ModelDef struct {
	Endpoint string `yaml:"endpoint"`          // OpenAI-compatible API base URL
	Model    string `yaml:"model"`             // the provider's model ID
	APIKey   string `yaml:"api_key,omitempty"` // supports ${VAR} env expansion
	// APIKeyCommand, in place of APIKey, is an argv (run without a shell)
	// that prints the key; it runs before every request.
	APIKeyCommand []string `yaml:"api_key_command,omitempty"`
	// Vision says the model takes images. Agents on a model without it
	// get a note in place of each image.
	Vision bool `yaml:"vision,omitempty"`
	// MaxOutputTokens is where the model is cut off in one call,
	// reasoning included; 0 means no limit. Agents and floor_control can
	// override it.
	MaxOutputTokens *int `yaml:"max_output_tokens,omitempty"`
	// ReasoningEffort is how much the model reasons, in the provider's
	// terms; "" leaves it to the model. Agents and floor_control can
	// override it.
	ReasoningEffort *string `yaml:"reasoning_effort,omitempty"`
	// Temperature is the sampling temperature for the model. Agents and
	// floor_control can override it.
	Temperature *float64 `yaml:"temperature,omitempty"`
}

// FurnitureDef configures a piece of furniture on the floor.
type FurnitureDef struct {
	// Enabled: false drops the furniture when the blueprint loads, as if
	// the entry were not there. Omitted means enabled.
	Enabled *bool `yaml:"enabled,omitempty"`

	Name    string            `yaml:"name"`              // identifier (e.g. "tasks")
	Type    string            `yaml:"type"`              // "taskboard", "mcp", etc.
	Command string            `yaml:"command,omitempty"` // executable for external MCP servers (stdio)
	Args    []string          `yaml:"args,omitempty"`    // arguments for external MCP command
	URL     string            `yaml:"url,omitempty"`     // URL for already-running MCP servers (HTTP)
	Headers map[string]string `yaml:"headers,omitempty"` // HTTP headers (supports ${VAR} env expansion)
	Config  map[string]string `yaml:"config,omitempty"`  // type-specific configuration
	OAuth   *OAuthConfig      `yaml:"oauth,omitempty"`   // OAuth for a URL-based MCP server

	// Sandbox furniture: a Docker container from Image. With Dockerfile
	// (a Dockerfile or its directory), ofc builds Image from it when the
	// image is missing or older than the Dockerfile. Workspace is a host
	// directory mounted into the container at the same absolute path
	// (default ./workspace, relative to where ofc runs).
	Image      string `yaml:"image,omitempty"`
	Dockerfile string `yaml:"dockerfile,omitempty"`
	Workspace  string `yaml:"workspace,omitempty"`

	// Files furniture serves the folder Path, relative to the blueprint,
	// without what matches a pattern in Exclude. Search: false leaves out
	// the search tool; omitted means true.
	Path    string   `yaml:"path,omitempty"`
	Exclude []string `yaml:"exclude,omitempty"`
	Search  *bool    `yaml:"search,omitempty"`
}

// OAuthConfig makes a URL-based MCP furniture authorize with OAuth.
type OAuthConfig struct {
	// Grant is "authorization_code" (default): a person consents once,
	// with `ofc auth` or when an interactive `ofc run` asks; ofc then keeps
	// and refreshes the token. "client_credentials" needs no person and
	// requires ClientID and ClientSecret.
	Grant string `yaml:"grant,omitempty"`
	// ClientID and ClientSecret name a client registered with the
	// authorization server. Without ClientID, ofc registers itself
	// (dynamic client registration).
	ClientID     string `yaml:"client_id,omitempty"`
	ClientSecret string `yaml:"client_secret,omitempty"`
	// Scopes to request; empty requests what the server advertises.
	Scopes []string `yaml:"scopes,omitempty"`
}

// FloorControl configures how the floor decides who speaks next.
type FloorControl struct {
	// ModelRef names a model (a blueprint model, else an mf address) that
	// decides whom each message addresses. Empty: explicit "@name?"
	// mentions and activation "always" decide.
	ModelRef string `yaml:"model,omitempty"`
	// History is how many of the latest messages the model sees; 0
	// means DefaultFloorControlHistory.
	History int `yaml:"history,omitempty"`
	// Retries is how often an invalid answer is asked again before it
	// counts as addressing nobody.
	Retries int `yaml:"retries,omitempty"`
	// Prompt replaces the general instructions the model gets; the
	// participants, their turn prompts and the answer format follow it.
	Prompt string `yaml:"prompt,omitempty"`
	// MaxOutputTokens is where the model is cut off in one answer,
	// reasoning included; 0 means no limit. It overrides the model's;
	// defaults.max_output_tokens doesn't apply. Load resolves it into
	// OutputLimit.
	MaxOutputTokens *int `yaml:"max_output_tokens,omitempty"`
	OutputLimit     int  `yaml:"-"`
	// ReasoningEffort is how much the model reasons, in the provider's
	// terms; "" leaves it to the model. It overrides the model's;
	// defaults.reasoning_effort doesn't apply. Load resolves it into
	// Effort.
	ReasoningEffort *string `yaml:"reasoning_effort,omitempty"`
	Effort          string  `yaml:"-"`
	// Temperature is the sampling temperature; unset, it is the model's,
	// else DefaultFloorControlTemperature, so that the same conversation
	// is decided the same way. defaults.temperature doesn't apply. Load
	// resolves it into DecisionTemperature.
	Temperature         *float64 `yaml:"temperature,omitempty"`
	DecisionTemperature float64  `yaml:"-"`
	// MaxAgentTurns is how many agent turns may follow one user message
	// before the floor goes back to the user; 0 means no limit.
	MaxAgentTurns int `yaml:"max_agent_turns,omitempty"`
	// DefaultAgent gets the floor when a user message addresses nobody;
	// empty: the floor stays with the user.
	DefaultAgent string `yaml:"default_agent,omitempty"`
	// FollowupAgent gets the floor when another agent's message hands it
	// back to the user, and may add to it or pass; empty: the user gets it.
	FollowupAgent string `yaml:"followup_agent,omitempty"`

	// Endpoint, Model, Key and ModelSource are the resolved model; Load
	// sets them from ModelRef.
	Endpoint    string        `yaml:"-"`
	Model       string        `yaml:"-"`
	Key         secret.Source `yaml:"-"`
	ModelSource string        `yaml:"-"`
}

// DefaultFloorControlHistory is how many messages the floor control
// model sees when floor_control.history is unset.
const DefaultFloorControlHistory = 3

// DefaultFloorControlTemperature is the floor control model's temperature
// when neither floor_control nor its model sets one.
const DefaultFloorControlTemperature = 0.0

// Blueprint is a complete floor configuration: what the floor is. How a
// floor is run (frontend, ports, session store) is set by ofc's flags.
type Blueprint struct {
	Name        string   `yaml:"name"`
	Description string   `yaml:"description"`
	Defaults    Defaults `yaml:"defaults"`
	// Models are the blueprint's own models, by the name agents refer to
	// them with; a name not here is looked up in mf.
	Models    map[string]ModelDef `yaml:"models,omitempty"`
	Agents    []Agent             `yaml:"agents"`
	Furniture []FurnitureDef      `yaml:"furniture,omitempty"`
	// FloorControl configures how the floor decides who speaks next.
	FloorControl FloorControl `yaml:"floor_control,omitempty"`

	// Dir is the absolute directory containing the blueprint file.
	// Used as the cwd for subprocesses (MCP servers, ACP agents) so that
	// relative paths in command/args resolve correctly regardless of where
	// `ofc` is invoked from. Set automatically by Load.
	Dir string `yaml:"-"`
}

// validateOAuth checks a furniture's oauth block, if any.
func validateOAuth(fd FurnitureDef) error {
	o := fd.OAuth
	if o == nil {
		return nil
	}
	if fd.Type != "mcp" || fd.URL == "" {
		return fmt.Errorf("oauth needs an MCP server reached by url")
	}
	switch o.Grant {
	case "", "authorization_code":
	case "client_credentials":
		if o.ClientID == "" || o.ClientSecret == "" {
			return fmt.Errorf("oauth grant client_credentials needs client_id and client_secret")
		}
	default:
		return fmt.Errorf("oauth grant %q: want authorization_code or client_credentials", o.Grant)
	}
	return nil
}

// disabled reports whether an entry's enabled field is set to false.
func disabled(enabled *bool) bool { return enabled != nil && !*enabled }

// decodeStrict decodes YAML into v; a key without a matching field is an
// error. An empty document decodes to the zero value.
func decodeStrict(data []byte, v any) error {
	d := yaml.NewDecoder(bytes.NewReader(data))
	d.KnownFields(true)
	if err := d.Decode(v); err != nil && err != io.EOF {
		return readableYAMLError(err, v)
	}
	return nil
}

// Load reads a blueprint from a YAML file
func Load(path string) (*Blueprint, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	var bp Blueprint
	if err := decodeStrict(data, &bp); err != nil {
		return nil, err
	}

	// Drop disabled entries first, so nothing below looks at them.
	bp.Agents = slices.DeleteFunc(bp.Agents, func(a Agent) bool { return disabled(a.Enabled) })
	bp.Furniture = slices.DeleteFunc(bp.Furniture, func(fd FurnitureDef) bool { return disabled(fd.Enabled) })

	// Expand ${VAR} references across the whole blueprint, before anything
	// else looks at a value. Runs here so it only ever sees inline YAML —
	// prompt_file contents are loaded below and are not subject to it.
	if err := expandBlueprintEnv(&bp); err != nil {
		return nil, err
	}

	// The name is the floor's ID: it appears in API URLs and scopes which
	// stored sessions belong to this floor.
	if !validName.MatchString(bp.Name) {
		return nil, fmt.Errorf("blueprint name %q must be non-empty and use only letters, digits, '.', '_' or '-': it identifies the floor in URLs", bp.Name)
	}
	for _, fd := range bp.Furniture {
		if err := validateOAuth(fd); err != nil {
			return nil, fmt.Errorf("furniture %q: %w", fd.Name, err)
		}
		if err := validateSandboxFields(fd); err != nil {
			return nil, fmt.Errorf("furniture %q: %w", fd.Name, err)
		}
		if err := validateFilesFields(fd); err != nil {
			return nil, fmt.Errorf("furniture %q: %w", fd.Name, err)
		}
	}

	// Resolve prompt files relative to blueprint directory, then expand templates
	bpDir := filepath.Dir(path)
	if absDir, err := filepath.Abs(bpDir); err == nil {
		bp.Dir = absDir
	} else {
		bp.Dir = bpDir
	}

	// Resolve agent refs: an entry with ref: is replaced wholesale by the
	// contents of the referenced file. Referenced files are not env-expanded.
	for i := range bp.Agents {
		if bp.Agents[i].Ref == "" {
			continue
		}
		p := bp.Agents[i].Ref
		if !filepath.IsAbs(p) {
			p = filepath.Join(bp.Dir, p)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("agent[%d]: reading ref %q: %w", i, bp.Agents[i].Ref, err)
		}
		var a Agent
		if err := decodeStrict(data, &a); err != nil {
			return nil, fmt.Errorf("agent[%d]: parsing ref %q: %w", i, bp.Agents[i].Ref, err)
		}
		if a.Ref != "" {
			return nil, fmt.Errorf("agent[%d]: ref %q contains its own ref; chains are not supported", i, bp.Agents[i].Ref)
		}
		bp.Agents[i] = a
	}
	// A referenced file can disable its agent too.
	bp.Agents = slices.DeleteFunc(bp.Agents, func(a Agent) bool { return disabled(a.Enabled) })

	for i := range bp.Agents {
		if bp.Agents[i].PromptFile != "" {
			if bp.Agents[i].Prompt != "" {
				return nil, fmt.Errorf("agent %s: cannot set both prompt and prompt_file", bp.Agents[i].ID)
			}
			p := bp.Agents[i].PromptFile
			if !filepath.IsAbs(p) {
				p = filepath.Join(bpDir, p)
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return nil, fmt.Errorf("agent %s: reading prompt_file: %w", bp.Agents[i].ID, err)
			}
			bp.Agents[i].Prompt = string(data)
		}
		if err := loadResponseFormat(&bp.Agents[i], bpDir); err != nil {
			return nil, err
		}

		// Parse the prompt template now so syntax errors fail the load, and
		// keep it for rendering on each turn.
		bp.Agents[i].dir = bp.Dir
		if strings.Contains(bp.Agents[i].Prompt, "<%") {
			tmpl, err := parsePromptTemplate(bp.Agents[i].Prompt, bp.Dir)
			if err != nil {
				return nil, fmt.Errorf("agent %s: prompt template: %w", bp.Agents[i].ID, err)
			}
			bp.Agents[i].tmpl = tmpl
		}
	}

	// Resolve furniture paths relative to the blueprint directory
	for i := range bp.Furniture {
		fd := &bp.Furniture[i]
		if fd.Dockerfile != "" && !filepath.IsAbs(fd.Dockerfile) {
			fd.Dockerfile = filepath.Join(bpDir, fd.Dockerfile)
		}
		if fd.Workspace != "" && !filepath.IsAbs(fd.Workspace) {
			fd.Workspace = filepath.Join(bpDir, fd.Workspace)
		}
		if fd.Path != "" && !filepath.IsAbs(fd.Path) {
			fd.Path = filepath.Join(bpDir, fd.Path)
		}
	}

	// Apply defaults
	for i := range bp.Agents {
		if bp.Agents[i].Thinking == "" {
			bp.Agents[i].Thinking = bp.Defaults.Thinking
		}
		if bp.Agents[i].Activation == "" {
			bp.Agents[i].Activation = "mention"
		}
		if bp.Agents[i].ToolContext == "" {
			bp.Agents[i].ToolContext = "full"
		}
		if bp.Agents[i].Type == "" {
			bp.Agents[i].Type = "llm"
		}
	}
	if err := resolveModelCallLimits(&bp); err != nil {
		return nil, err
	}

	if fc := &bp.FloorControl; fc.MaxAgentTurns < 0 || fc.History < 0 || fc.Retries < 0 {
		return nil, fmt.Errorf("floor_control: history, retries and max_agent_turns must be 0 or more")
	}
	if bp.FloorControl.History == 0 {
		bp.FloorControl.History = DefaultFloorControlHistory
	}
	for _, f := range []struct{ field, id string }{
		{"default_agent", bp.FloorControl.DefaultAgent},
		{"followup_agent", bp.FloorControl.FollowupAgent},
	} {
		if f.id != "" && !slices.ContainsFunc(bp.Agents, func(a Agent) bool { return a.ID == f.id }) {
			return nil, fmt.Errorf("floor_control: %s %s is not an agent of this blueprint", f.field, f.id)
		}
	}
	if err := resolveModels(&bp); err != nil {
		return nil, err
	}
	if err := validateAgentFurniture(&bp); err != nil {
		return nil, err
	}

	return &bp, nil
}

// validateSandboxFields checks that only sandbox furniture sets the
// sandbox fields.
func validateSandboxFields(fd FurnitureDef) error {
	if fd.Type == "sandbox" {
		return nil
	}
	if fd.Image != "" || fd.Dockerfile != "" || fd.Workspace != "" {
		return fmt.Errorf("image, dockerfile and workspace are fields of type sandbox, not %q", fd.Type)
	}
	return nil
}

// validateFilesFields checks the fields of files furniture, and that no
// other furniture sets them.
func validateFilesFields(fd FurnitureDef) error {
	if fd.Type != "files" {
		if fd.Path != "" || fd.Exclude != nil || fd.Search != nil {
			return fmt.Errorf("path, exclude and search are fields of type files, not %q", fd.Type)
		}
		return nil
	}
	if fd.Path == "" {
		return fmt.Errorf("type files requires path, the folder to serve")
	}
	for _, pattern := range fd.Exclude {
		if _, err := path.Match(pattern, ""); err != nil {
			return fmt.Errorf("exclude %q: %w", pattern, err)
		}
		if strings.Contains(pattern, "**") {
			return fmt.Errorf("exclude %q: ** is not supported; a pattern without / matches at any depth", pattern)
		}
		if pattern == "." || path.IsAbs(pattern) || path.Clean(pattern) != pattern || strings.HasPrefix(pattern, "..") {
			return fmt.Errorf("exclude %q: must be a name or a path from the folder, without ./ or .. and not starting or ending in /", pattern)
		}
	}
	return nil
}

// validateAgentFurniture checks that every furniture an agent lists
// exists, and that an agent's sandbox is a sandbox furniture of an ACP
// agent.
func validateAgentFurniture(bp *Blueprint) error {
	types := map[string]string{}
	for _, fd := range bp.Furniture {
		types[fd.Name] = fd.Type
	}
	for _, a := range bp.Agents {
		for _, name := range a.Furniture {
			if _, ok := types[name]; !ok {
				return fmt.Errorf("agent %s: furniture %q is not on the floor", a.ID, name)
			}
		}
		if a.Sandbox == "" {
			continue
		}
		if a.Type != "acp" {
			return fmt.Errorf("agent %s: sandbox is a field of ACP agents; an LLM agent lists the sandbox in furniture", a.ID)
		}
		if types[a.Sandbox] != "sandbox" {
			return fmt.Errorf("agent %s: sandbox %q is not a furniture of type sandbox", a.ID, a.Sandbox)
		}
	}
	return nil
}

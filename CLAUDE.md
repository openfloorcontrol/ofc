# OFC (Open Floor Control)

Multi-agent conversational orchestration system in Go. Agents take turns in a shared "floor" — like a chatroom with structured turn-taking, shared furniture (task boards, filesystems), and multiple agent types (LLM, ACP).

## Build & Run

```bash
cd cli && go build -o ofc .    # binary at cli/ofc (canonical location)
go test ./...                   # run from cli/
ofc run examples/taskboard-acp/blueprint.yaml --log --debug
ofc building ~/my-building      # web UI over many floors made from templates/
```

Flags: `--debug` (debug output), `--log` (write ofc.log), `--tui` (Bubble Tea UI), `-f/--blueprint` (blueprint path), `--config` (env file of settings). Every flag `--foo-bar` is also `OFC_FOO_BAR`; precedence: flag > environment > config file > default (`cli/cmd/config.go`).

## Project Layout

```
cli/                          # Go module (github.com/openfloorcontrol/ofc)
  main.go                     # Entry point
  cmd/                        # Cobra CLI commands (run, building, auth, sessions, floor-control eval, check, eval, init, version)
  blueprint/                  # YAML blueprint schema + loader; models.go resolves model refs (blueprint models:, else mf registry; vision flag); yamlerrors.go rewrites yaml.v3 errors (unknown field → "did you mean", wrong kind → "expected a list")
  floor/                      # Core engine — types, interfaces, runtime
    floor.go                  # Floor: live DOM (agents, furniture, sandbox, ACP pool, sessions); ID (blueprint name, or NewFloorWithID); served by an APIServer and persisting to a store, both owned by the caller
    session.go                # Session: one conversation thread (rooms + AgentContexts + Controller); implements SessionView
    session_loop.go           # Session.Start: turn-taking loop (Observe → Addresser in a goroutine → AddressDecided → Next → dispatch); Subscribe for frontends
    floor_sessions.go         # CreateSession / Session(id) (resumes from store) / ListSessions, scoped by SessionMeta.Floor; Busy (for idle stop)
    room.go                   # Room: messages + event channel + subscribers; #main + sub-rooms
    controller.go             # Controller: pure-logic turn-taking (Observe → Request → Next, no I/O; Decide = all three with mentions)
    addressing.go             # Address (call/chime/nobody), Addresser interface, MentionAddresser (the @name? rules)
    agent.go                  # Agent interface (Run(ctx, AgentTurn) error)
    agent_iface.go            # AgentTurn, AgentRegistry, SessionView interfaces (DI seams)
    turn.go                   # agentTurn impl — one constructed per dispatch; emits AgentFinished (duration, usage) before the turn's last event
    agent_context.go          # AgentContext: per-agent reader over the store (Entries/Delta/MarkSent)
    chat.go                   # ChatMessage, ChatEvent variants
    attachment.go             # Image attachments: Attachment, blob IDs (sha256), Session.AttachImage
    events.go                 # Event variants (stream), TaggedEvent
    events_json.go            # EventJSON: TaggedEvent (with its time) → JSON (used by api/ and frontend/json); unknown = null
    store.go                  # SessionStore interface, StoredEvent, EventFilter, SessionMeta, MessagePostedEvent
    memorystore.go            # MemoryStore (default backend; stays here to avoid NewFloor import cycle)
    api_iface.go              # APIServer interface — concrete impl lives in api/
    floor_acp.go              # ACP subprocess lifecycle (spawnACPSubprocess, buildACPMCPServers)
    furniture_observable.go   # Furniture wrapper that emits FurnitureUpdated events
    run_once.go               # RunOnce helper (used by eval/)
  floor/sessionstore/         # File/DB-backed SessionStore implementations
    jsonl.go                  # JSONLStore: directory of <sessionID>.jsonl files + in-memory mirror, crash-recovery
    jsonl_migrate.go          # format migrations, counted in <dir>/schema_version
    postgres.go               # PostgresStore (+ postgres_migrations/)
  floor/agents/               # LLMAgent + ACPAgent — implement floor.Agent through floor.AgentTurn; agents.New = Floor.AgentFactory
  floor/floorcontrol/         # LLM Addresser: a small model decides whom a message addresses (blueprint floor_control:); Floor.Addresser
  frontend/                   # CLI / TUI / JSON frontends (composition layer)
    cli.go                    # CLIFrontend: stdin/stdout, renders Session.Subscribe events
    tui.go                    # TUIFrontend: Bubble Tea
    json.go                   # JSONFrontend: JSONL to stdout
    output.go                 # Terminal + log file multiplexer
    colors.go                 # ANSI palette, BuildColorMap
  api/                        # HTTP API server (composition layer)
    api.go                    # api.Server: serves several floors (AddFloor/RemoveFloor); /api/v1/floors, and per floor /api/v1/floors/{floor}/: sessions[/{id}/messages|events|attachments[/{aid}]], agents, furniture, mcp|sse/{name}, file/*
    building.go               # Building interface (SetBuilding): opens stopped floors on request; /api/v1/templates, POST /floors, PATCH /floors/{f} (rename), GET|PUT /floors/{f}/blueprint (PUT validates via blueprint.Load, 400 + reason), /floors/{f}/stop, DELETE /floors/{f}
  building/                   # Building: a directory of floors made from templates/ (floor.yaml manifests), lazy start + idle stop (composition layer)
  acp/                        # Agent Client Protocol integration (low-level)
    session.go                # ACP agent subprocess lifecycle + handshake
    client.go                 # FloorClient: implements acpsdk.Client callbacks
    terminal.go               # TerminalManager for ACP terminal operations
  llm/                        # OpenAI-compatible API client with streaming; the key is a secret.Source fetched per request; retry.go: 429s are sent again after a wait
  usage/                      # usage.Usage: token counts as reported; nil = unknown, not 0; Sum keeps unknowns
  secret/                     # secret.Source: a literal, or a command printing a key/token (api_key_command, --token-command)
  furniture/                  # Shared interactive objects
    furniture.go              # Furniture interface + Tool type
    taskboard.go              # Built-in in-memory task board
    files.go                  # Built-in read access to a folder (os.Root; no dotfiles, no symlinks)
    mcpwrap.go                # WrapAsMCP: Furniture → MCP Server (go-sdk)
    externalmcp.go            # ExternalMCP: spawn MCP subprocess as Furniture
  sandbox/                    # Docker container management for sandboxed execution
  eval/                       # LLM-as-judge evaluation (used by `ofc eval` + ofctest)
  ofctest/                    # Test helpers: RunFloor + assertions
  webui/                      # go:embed of the built web UI (dist/ from web/, `make build`)
web/                          # Web UI source (Vue + Vite)
examples/                     # Blueprint examples
  taskboard-acp/              # ACP agent (Claude Code) + taskboard + filesystem MCP
  everything/                 # External MCP test server demo
  taskboard/                  # LLM agents with shared task board
  files/                      # LLM agent answering from a folder (files furniture, docs/)
  data-analysis/              # LLM agents with Docker sandbox
  data-analysis-acp/          # LLM analyst (fs MCP) + Claude Code coder
  data-analysis-opencode/     # LLM analyst (fs MCP) + OpenCode coder
  acp-test/                   # ACP agent with sandbox
  chaindepth/                 # Delegation chain depth test
  fake/                       # No model: the test ACP agent (`make fakeagent`) + taskboard, for checks by hand
  building/                   # `ofc building examples/building`: templates fake, taskboard, assistant (persona.md); floors/ + sessions/ gitignored
```

**Package boundary cheat-sheet.** `floor/` owns the engine and defines the
interfaces. `floor/sessionstore/` and `floor/agents/{llm,acp}/` are
*extensions* — they implement floor interfaces (nesting signals the
plug-in relationship). `frontend/`, `api/` and `building/` are top-level
*composition* — they consume floor through its interfaces but aren't
part of it. Agents never reach into `*Floor` or `*Session`: they get a
`floor.AgentTurn` handle from the dispatch site with exactly the
capabilities they need (Entries/Delta, Stream/Status/Reply, Furniture,
Sandbox, ACPSubprocess, Debug).

## Architecture

**Event-driven** with clean separation:

```
User Input → Room.PostUserInput() → ChatEvent → Session loop (Session.Start)
                                                      ↓
                                              Controller.Observe → Addresser (goroutine)
                                                      ↓ AddressDecided
                                              Controller.Next(room, address) → Decision
                                                      ↓
                                              Agent.Run(ctx, AgentTurn) — goroutine
                                                      ↓
                                              turn.Reply() → Room.Post → next event

Session loop → Session.Subscribe() → frontends (CLI/TUI/JSON) render
```

**Floor** (`floor/floor.go`) is the live DOM: agents, furniture, sandbox, ACP subprocess pool, sessions, store, APIServer. Mutated only through `AddAgent`/`RemoveAgent`/`UpdateAgent`/`AddFurniture`/`RemoveFurniture` (all serialized by a mutex).

**Session** (`floor/session.go`) is one conversation thread on a Floor — owns `Rooms`, `AgentContexts`, and its `Controller`. `Session.Start` runs the turn-taking loop; frontends only subscribe and post input. Implements `SessionView` so Room and AgentContext consume it through an interface, not a back-pointer.

**Controller** (`floor/controller.go`) is the turn-taking heart — pure logic over the call stack and turn state: event in (`Observe`), address in (`Next`), Decision out. No I/O, no goroutines; whom a message addresses comes from the exchangeable `Addresser` (see Turn-Taking Protocol). Consumes an `AgentRegistry` (one-method interface, Floor satisfies it) so it's testable without a Floor.

**Agents** run as goroutines and consume `floor.AgentTurn` — a small capability handle constructed per dispatch. The turn binds the agent to its target room and gives scoped access to context (Entries/Delta), emission (Stream/Status/Reply), and resources (Furniture, Sandbox, ACPSubprocess). Agent impls never see `*Floor` or `*Session`.

## Two Agent Paths

- **LLM agents** (`floor/agents/llm.go`, factory `agents.NewLLM`): Builds `[]llmsdk.Message` from `turn.Entries()`. Calls OpenAI-compatible API. Furniture tools injected as function calls namespaced `{furniture}__{tool}`; dispatched through `turn.Furniture(name).Call(...)`, which returns only furniture the agent lists. Bash comes from sandbox furniture (`furniture/sandbox.go`, tool `{name}__bash`).
- **ACP agents** (`floor/agents/acp.go`, factory `agents.NewACP`, e.g. Claude Code, OpenCode): Send delta context via `turn.Delta()` / `turn.MarkSent()`. Subprocess obtained via `turn.ACPSubprocess()` — one per (session, agent), spawned on the agent's first turn in the session, closed on `/quit` or floor stop; prompt sent over stdio. Agents must advertise `sessionCapabilities.resume`: the ACP session ID and the Delta cursor are stored as `AgentState` in the SessionStore (JSONL `agent_state` records), so a reopened session resumes the agent's own session and sends only unseen messages. Tests use `cli/acp/fakeagent`, a deterministic ACP agent. Floor exposes furniture as MCP server URLs at startup (`floor/floor_acp.go` builds the list — SSE preferred when both transports advertised, HTTP fallback). ACP agents also have built-in file read/write and terminal execution via FloorClient callbacks: on the host, or in the sandbox furniture named by the agent's `sandbox:` field.

## Furniture System

Shared objects agents interact with via tool calls. OFC always proxies (for access control + observability).

```
Furniture interface:  Name(), Tools(), Call(toolName, args)
    ↓
Built-in:  TaskBoard (in-memory CRUD)
External:  ExternalMCP (spawns MCP subprocess, discovers tools, proxies calls)
    ↓
WrapAsMCP() → MCP Server (go-sdk)
    ↓
APIServer (Echo): /api/v1/floors/{floor}/mcp/{name}/  (Streamable HTTP)
                  /api/v1/floors/{floor}/sse/{name}/   (SSE, for claude-code-acp)
    ↓
LLM agents: tools injected directly as function calls
ACP agents: get MCP server URLs in session, connect themselves
```

## Turn-Taking Protocol

After each message, `Controller.Observe` updates state, `Request` builds an `AddressRequest`, the `Floor.Addresser` (async, in a goroutine; result posted back as `AddressDecided`, stale ones dropped) answers with an `Address`, and `Next` turns it into a Decision:

1. `call @user` → pause for user input
2. `call @agent` → push Frame(caller, callee) on CallStack, wake callee
3. `nobody` → pop CallStack (return to caller), else back to user
4. `chime @agent` → wake it only if the CallStack is empty
5. Nobody woken after a user message → `floor_control.default_agent`, if set; floor back to the user after an agent's message → `floor_control.followup_agent` first, if set
6. `[PASS]` → agent excluded from the next decision
7. `floor_control.max_agent_turns` agent turns since the last user message → back to user

`MentionAddresser` (default): `@x?` is a call, `activation: always` agents chime. `floorcontrol.Addresser` (with `floor_control.model`): a small LLM decides; tune with `ofc floor-control eval`.

## Key Dependencies

- `github.com/coder/acp-go-sdk` — ACP protocol (Claude Code integration)
- `github.com/modelcontextprotocol/go-sdk` — MCP server/client (furniture wrapping)
- `github.com/labstack/echo/v4` — HTTP server for MCP endpoints
- `github.com/spf13/cobra` — CLI framework
- `github.com/charmbracelet/bubbletea` — TUI framework
- `gopkg.in/yaml.v3` — Blueprint parsing

## Blueprint Schema

```yaml
name: my-floor
description: "..."
models:                                # the blueprint's own models
  local:
    endpoint: http://localhost:11434/v1
    model: some-model
    vision: true                       # takes images
defaults:
  model: local                         # a name from models:, else an mf address
floor_control:                         # optional: a small model decides who is addressed
  model: groq/qwen38
  default_agent: "@planner"            # takes user messages that address nobody
  followup_agent: "@planner"           # may add to another agent's answer
  max_agent_turns: 6
furniture:
  - name: tasks
    type: taskboard                    # built-in
  - name: fs
    type: mcp                          # external MCP subprocess
    command: npx
    args: ["-y", "@modelcontextprotocol/server-filesystem", "./workspace"]
agents:
  - id: "@planner"
    activation: always                 # always wakes when polled
    furniture: [tasks]                 # can access task board
    prompt: |
      You are @planner...
  - id: "@coder"
    type: acp                          # ACP agent (Claude Code)
    command: claude-code-acp           # subprocess to spawn
    activation: mention                # only wakes when @mentioned
    turn_prompt: "Speaks when asked to code."   # for floor_control.model
    furniture: [tasks, fs]             # can access task board + filesystem
    prompt: |
      You are @coder...
```

## Design Docs

- `FURNITURE.md` — Furniture architecture (proxy principle, two agent paths, MCP transport)
- `BLUEPRINT.md` — Blueprint YAML reference
- `TESTING.md` — Testing guide (`--json`, `ofc eval`, `ofctest` package, live ACP checks, `ofc floor-control eval`)
- `ROADMAP.md` — Project roadmap
- `BUILDING-BLOCKS.md` — Research notes on ACP, MCP, KAOS protocol stack
- `history/PROTOCOL.md` — Early protocol specification (historical)

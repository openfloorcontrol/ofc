package cmd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/google/uuid"
	"github.com/openfloorcontrol/ofc/blueprint"
	"github.com/openfloorcontrol/ofc/floor"
	"github.com/openfloorcontrol/ofc/floor/agents"
	"github.com/openfloorcontrol/ofc/floor/floorcontrol"
	"github.com/openfloorcontrol/ofc/api"
	"github.com/openfloorcontrol/ofc/frontend"
	"github.com/openfloorcontrol/ofc/secret"
	"github.com/openfloorcontrol/ofc/webui"
	"github.com/spf13/cobra"
)

// attachAPIServer starts an API server and attaches it to the floor:
// with --web the web server (see startWebServer), otherwise one on a
// free loopback port. Called before f.Start; stopFloor stops it.
func attachAPIServer(f *floor.Floor) {
	var srv *api.Server
	if useWeb {
		srv = startWebServer(api.New())
	} else {
		srv = api.New()
		srv.RegisterHealth(health())
		if err := srv.Start("127.0.0.1:0"); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
	}
	f.APIServer = srv
}

// tokenSource is the API token from --token or --token-command (a
// command line run by `sh -c` each time the token is fetched), or nil
// when neither is set.
func tokenSource() (secret.Source, error) {
	if apiToken != "" && tokenCommand != "" {
		return nil, fmt.Errorf("--token and --token-command are both set; keep one")
	}
	if tokenCommand != "" {
		return secret.ShellCommand(tokenCommand), nil
	}
	return secret.Static(apiToken), nil
}

// startWebServer starts srv (from api.New) with the web UI on
// --bind:--port and prints the UI's URL. It requires a Bearer token,
// fetched once at startup: --token or --token-command if set (stable
// across restarts, for clients like `ofc run --remote`), otherwise a
// random one.
func startWebServer(srv *api.Server) *api.Server {
	src, err := tokenSource()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	token, err := src.Get(context.Background())
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: token: %v\n", err)
		os.Exit(1)
	}
	if token == "" {
		token = api.GenerateToken()
	}
	srv.SetAuthToken(token)
	srv.RegisterHealth(health())
	if ui := webui.FS(); ui != nil {
		srv.ServeStaticWeb(ui)
	} else {
		fmt.Println("Warning: web UI not built into this binary (run `make web` before building); only the API is served")
	}
	if err := srv.Start(net.JoinHostPort(bindAddr, strconv.Itoa(webPort))); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Web UI at %s?token=%s\n", webBaseURL(srv), token)
	return srv
}

// webBaseURL is where browsers reach srv: --hostname if set, else its
// listen address.
func webBaseURL(srv *api.Server) string {
	if webHostname != "" {
		return strings.TrimSuffix(webHostname, "/")
	}
	return srv.BaseURL()
}

func health() api.Health {
	return api.Health{Version: deployVersion, OFC: fmt.Sprintf("%s (commit %s)", Version, Commit)}
}

// stopFloor stops the floor, then what this invocation owns besides it:
// its API server and its session store.
func stopFloor(f *floor.Floor) {
	f.Stop()
	f.APIServer.(*api.Server).Stop()
	if closer, ok := f.Store.(io.Closer); ok {
		closer.Close()
	}
}

var (
	blueprintFile  string
	debug          bool
	logFile        string
	useTUI         bool
	useWeb         bool
	webPort        int
	bindAddr       string
	webHostname    string
	useJSON        bool
	attachImages   []string
	sessionID      string
	remoteURL      string
	dbDSN          string
	apiToken       string
	tokenCommand   string
	acpIdleTimeout time.Duration
	deployVersion  string

	// resolvedSessionID is the actual UUID used by this invocation —
	// either passed via --session, or freshly generated. Captured here
	// so all frontends and applySessionStore can read it without re-doing
	// resolution.
	resolvedSessionID string
)

var runCmd = &cobra.Command{
	Use:   "run [prompt]",
	Short: "Run a floor",
	Long:  `Run a floor with optional initial prompt.`,
	Args:  cobra.MaximumNArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		prompt := frontend.Prompt{Images: attachImages}
		if len(args) > 0 {
			prompt.Text = args[0]
		}
		if len(attachImages) > 0 && (useWeb || useTUI) {
			fmt.Fprintln(os.Stderr, "Error: --attach works with the CLI and --json frontends")
			os.Exit(1)
		}

		if remoteURL != "" {
			if useWeb || useTUI {
				fmt.Fprintln(os.Stderr, "Error: --remote works with the CLI and --json frontends")
				os.Exit(1)
			}
			runRemote(prompt)
			return
		}

		// Load blueprint
		bp, err := blueprint.Load(blueprintFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error loading blueprint: %v\n", err)
			// Only suggest scaffolding one when there isn't a blueprint to
			// begin with — for a blueprint that exists but is misconfigured,
			// "ofc init" is a red herring.
			if os.IsNotExist(err) {
				fmt.Fprintln(os.Stderr, "Create one with: ofc init")
			}
			os.Exit(1)
		}

		if useWeb {
			if prompt.Text != "" {
				fmt.Fprintln(os.Stderr, "Error: --web takes no prompt; each browser tab starts its own session")
				os.Exit(1)
			}
			runWeb(bp)
		} else if useJSON {
			runJSON(bp, prompt)
		} else if useTUI {
			runTUI(bp, prompt.Text)
		} else {
			runCLI(bp, prompt)
		}
	},
}

func runCLI(bp *blueprint.Blueprint, initialPrompt frontend.Prompt) {
	fe := frontend.NewCLI(logFile, debug, frontend.BuildColorMap(agentIDs(bp)), historyFile())

	f, _ := newFloorWithStore(bp)
	if debug {
		f.DebugFunc = fe.Debug
	}
	f.LogWriter = fe.LogWriter()
	attachAPIServer(f)
	if debug {
		f.DefaultSession().Controller.DebugFunc = fe.Debug
	}

	client, err := startLocalSession(f, fe.RenderInfo)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	defer stopFloor(f)

	if err := fe.RunLoop(client, initialPrompt); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

// runRemote runs the CLI or JSON frontend against a session on the ofc
// web server at --remote, without a local floor.
func runRemote(initialPrompt frontend.Prompt) {
	client, err := openRemoteSession()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	if useJSON {
		err = frontend.NewJSON(logFile, debug).RunLoop(client, initialPrompt)
	} else {
		fmt.Fprintf(os.Stderr, "Session: %s (remote)\n", client.ID())
		fe := frontend.NewCLI(logFile, debug, frontend.BuildColorMap(client.Info().Agents), historyFile())
		err = fe.RunLoop(client, initialPrompt)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

// openRemoteSession connects to the server named by --remote. The URL
// may carry ?token=, ?floor= and ?session= (as printed by `ofc run
// --web`); the token otherwise comes from --token or --token-command
// (fetched for every request), the session from --session. Without a
// floor, the server's only floor is used; without a session, a new one
// is started.
func openRemoteSession() (frontend.SessionClient, error) {
	u, err := url.Parse(remoteURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("--remote needs a URL like https://host:port, got %q", remoteURL)
	}
	q := u.Query()
	token := secret.Static(q.Get("token"))
	if token == nil {
		if token, err = tokenSource(); err != nil {
			return nil, err
		}
	}
	sid := q.Get("session")
	if sid == "" {
		sid = sessionID
	}
	base := u.Scheme + "://" + u.Host + strings.TrimSuffix(u.Path, "/")
	return frontend.NewRemoteSession(base, token, q.Get("floor"), sid)
}

// startLocalSession starts the floor and its default session, subscribed
// before the session starts so no event is missed. The caller stops the
// floor.
func startLocalSession(f *floor.Floor, renderInfo func(string)) (frontend.SessionClient, error) {
	if err := f.Start(renderInfo); err != nil {
		return nil, err
	}
	sess := f.DefaultSession()
	client := frontend.NewLocalSession(f, sess)
	sess.Start()
	return client, nil
}

func agentIDs(bp *blueprint.Blueprint) []string {
	ids := make([]string, len(bp.Agents))
	for i, a := range bp.Agents {
		ids[i] = a.ID
	}
	return ids
}

// runWeb serves the web UI and API until interrupted. Each browser tab
// works in its own session; with --session, that session is resumed and
// its URL printed.
func runWeb(bp *blueprint.Blueprint) {
	f, resuming := newFloorWithStore(bp)
	if debug {
		f.DebugFunc = func(msg string) { fmt.Fprintf(os.Stderr, "[debug] %s\n", msg) }
	}
	srv := startWebServer(api.New())
	f.APIServer = srv

	if err := f.Start(func(msg string) { fmt.Println(msg) }); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	defer stopFloor(f)

	if resuming {
		sess := f.DefaultSession()
		sess.Start()
		fmt.Printf("Resumed session at %s?token=%s&session=%s\n", webBaseURL(srv), srv.AuthToken(), sess.ID())
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()
	fmt.Println("\nShutting down.")
}

func runTUI(bp *blueprint.Blueprint, initialPrompt string) {
	fe, model := frontend.NewTUI(logFile, debug, frontend.BuildColorMap(agentIDs(bp)))

	f, _ := newFloorWithStore(bp)
	if debug {
		f.DebugFunc = func(msg string) {
			fe.Render(floor.SystemInfo{Text: "[debug] " + msg})
		}
	}
	f.LogWriter = fe.LogWriter()

	var stderrWriter io.Writer = io.Discard
	if lw := fe.LogWriter(); lw != nil {
		stderrWriter = lw
	}
	f.StderrWriter = stderrWriter
	attachAPIServer(f)
	defer stopFloor(f)
	if debug {
		f.DefaultSession().Controller.DebugFunc = func(msg string) {
			fe.Render(floor.SystemInfo{Text: "[debug] " + msg})
		}
	}

	// Set up Bubble Tea
	model.SetChat(f.DefaultSession().MainRoom)
	p := tea.NewProgram(model,
		tea.WithAltScreen(),
		tea.WithMouseCellMotion(),
	)
	fe.SetProgram(p)

	// The floor starts alongside the program: RunLoop reports progress
	// through p.Send, which waits for the program to run. If the floor
	// can't start, the program quits and the error is printed after it.
	startErr := make(chan error, 1)
	go func() {
		err := fe.RunLoop(f, initialPrompt)
		startErr <- err
		if err != nil {
			p.Quit()
		}
	}()

	// Bubble Tea owns the main thread
	if _, err := p.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "TUI error: %v\n", err)
		os.Exit(1)
	}
	select {
	case err := <-startErr:
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
	default:
	}
}

func runJSON(bp *blueprint.Blueprint, initialPrompt frontend.Prompt) {
	fe := frontend.NewJSON(logFile, debug)

	f, _ := newFloorWithStore(bp)
	if debug {
		f.DebugFunc = fe.Debug
	}
	f.LogWriter = fe.LogWriter()
	attachAPIServer(f)
	if debug {
		f.DefaultSession().Controller.DebugFunc = fe.Debug
	}

	client, err := startLocalSession(f, fe.EmitInfo)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	defer stopFloor(f)

	if err := fe.RunLoop(client, initialPrompt); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func init() {
	fs := runCmd.Flags()
	addBlueprintFlag(fs, &blueprintFile)
	fs.BoolVar(&debug, "debug", false, "Enable debug output")
	fs.StringVar(&logFile, "log", "", "Log output to file (plain text, no colors)")
	fs.BoolVar(&useTUI, "tui", false, "Use terminal UI with split layout")
	fs.BoolVar(&useWeb, "web", false, "Enable web UI (served on --bind:--port)")
	fs.IntVar(&webPort, "port", 8080, "Port for web UI (used with --web)")
	fs.StringVar(&bindAddr, "bind", "127.0.0.1", "Address the web UI listens on (0.0.0.0 for all interfaces)")
	fs.StringVar(&webHostname, "hostname", "", "External URL for web UI (e.g. https://myhost.dev), overrides localhost in printed URL")
	fs.BoolVar(&useJSON, "json", false, "Output events as JSONL to stdout")
	fs.StringArrayVar(&attachImages, "attach", nil, "Image file to attach to the prompt (repeatable; CLI and --json)")
	fs.StringVar(&sessionID, "session", "", "Session UUID to resume (default: generate a new one)")
	fs.StringVar(&remoteURL, "remote", "", "Use a session on a running \"ofc run --web\" server at this URL (token from ?token=, --token or --token-command) instead of a local floor")
	fs.StringVar(&apiToken, "token", "", "API token for --web (default: a random one) and for --remote")
	fs.StringVar(&tokenCommand, "token-command", "", "Command line (run by sh -c) printing the API token, in place of --token: run once at startup for --web, before every request for --remote")
	fs.DurationVar(&acpIdleTimeout, "acp-idle-timeout", 0, "Close an ACP agent's subprocess after it is idle this long (e.g. 15m); 0 keeps it until its session closes")
	fs.StringVar(&deployVersion, "deploy-version", "", "Version reported as \"version\" by GET /api/health, e.g. the commit of the deployed blueprint")
	addStoreFlags(fs)
	addOAuthFlags(fs)
}

// resolveSessionID picks the floor's session UUID for this invocation:
//   - --session <uuid>: that UUID, marked as resuming
//   - otherwise:        a fresh UUID
//
// Sets resolvedSessionID as a side effect so frontends can print it.
func resolveSessionID() (sid string, resuming bool) {
	if sessionID == "" {
		sessionID = uuid.NewString()
	} else {
		resuming = true
	}
	resolvedSessionID = sessionID
	return sessionID, resuming
}

// newFloorWithStore resolves the session UUID, constructs the Floor
// with that UUID as its default session, and attaches the configured
// session store (Postgres if --db, else JSONL). On error it prints to
// stderr and exits — every caller (runCLI, runTUI, runJSON) handles
// failure the same way.
func newFloorWithStore(bp *blueprint.Blueprint) (f *floor.Floor, resuming bool) {
	sid, resuming := resolveSessionID()
	f = floor.NewFloorWithSession(bp, sid)
	if err := configureFloor(f); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	if err := applySessionStore(f, bp, resuming); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	return f, resuming
}

// configureFloor gives a floor what every command's floors get from the
// flags: agents, floor control, ACP idle timeout and OAuth.
func configureFloor(f *floor.Floor) error {
	f.AgentFactory = agents.New
	if f.Blueprint.FloorControl.Model != "" {
		f.Addresser = floorcontrol.New(f.Blueprint.FloorControl)
	}
	f.ACPIdleTimeout = acpIdleTimeout
	oauthDir, err := defaultOAuthDir()
	if err != nil {
		return err
	}
	f.OAuthDir = oauthDir
	if err := applyOAuthCallback(f); err != nil {
		return err
	}
	if interactive() {
		f.OAuthConsent = func(name, authURL string) {
			fmt.Fprintf(os.Stderr, "\n%s needs authorization. Open this URL to continue:\n  %s\n\n", name, authURL)
		}
	}
	return nil
}

// applySessionStore picks the session-store backend for this
// invocation. --db selects Postgres; otherwise
// JSONL. Either way SessionMeta is written on fresh sessions and
// checked on resume. The session UUID is f.DefaultSessionID() —
// shared across both backends.
func applySessionStore(f *floor.Floor, bp *blueprint.Blueprint, resuming bool) error {
	store, label, err := openSessionStore()
	if err != nil {
		return err
	}
	f.Store = store
	sid := f.DefaultSessionID()

	// Meta is for hygiene, not correctness: failing to build it is a warning.
	meta, metaErr := makeSessionMeta(f.ID(), bp, blueprintFile)
	if metaErr != nil {
		fmt.Fprintf(os.Stderr, "[warning] could not record session meta: %v\n", metaErr)
	} else {
		f.SessionMetaTemplate = &meta
	}

	// In web mode without --session the default session goes unused —
	// browsers create their own — so nothing is recorded for it.
	unused := useWeb && !resuming

	if !useJSON && !unused {
		if resuming {
			fmt.Fprintf(os.Stderr, "Resuming session %s (%s)\n", sid, label)
		} else {
			fmt.Fprintf(os.Stderr, "Session: %s (%s)\n", sid, label)
		}
	}

	if resuming {
		if existing, err := store.GetMeta(sid); err == nil {
			warnOnMetaMismatch(existing, bp, blueprintFile)
		}
		// If no meta recorded (older file/row), stay silent.
	} else if !unused && metaErr == nil {
		if err := store.SetMeta(sid, meta); err != nil {
			fmt.Fprintf(os.Stderr, "[warning] could not write session meta: %v\n", err)
		}
	}
	return nil
}

// makeSessionMeta builds a SessionMeta for the current invocation on
// floor floorID. The
// blueprint hash is sha256 of the on-disk file contents (captures any
// change — prompts, agent set, furniture config). User is $USER, the
// owner of this invocation's own session; sessions created over the web
// API get the gateway's user instead (Floor.CreateSession).
func makeSessionMeta(floorID string, bp *blueprint.Blueprint, bpPath string) (floor.SessionMeta, error) {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = "" // not fatal
	}
	absPath, err := filepath.Abs(bpPath)
	if err != nil {
		absPath = bpPath
	}
	hash, err := hashFile(absPath)
	if err != nil {
		return floor.SessionMeta{}, fmt.Errorf("hash blueprint: %w", err)
	}
	return floor.SessionMeta{
		Floor:         floorID,
		CWD:           cwd,
		BlueprintPath: absPath,
		BlueprintName: bp.Name,
		BlueprintHash: hash,
		OfcVersion:    Version,
		CreatedAt:     time.Now(),
		User:          os.Getenv("USER"),
	}, nil
}

// hashFile returns the hex-encoded sha256 of a file's contents.
func hashFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:]), nil
}

// warnOnMetaMismatch compares the resumed session's recorded meta to the
// current invocation's context. Each mismatch becomes a stderr warning;
// none of them block the resume — they're for the user to decide if the
// drift matters.
func warnOnMetaMismatch(existing floor.SessionMeta, bp *blueprint.Blueprint, bpPath string) {
	// CWD comparison
	cwd, _ := os.Getwd()
	if existing.CWD != "" && cwd != "" && existing.CWD != cwd {
		fmt.Fprintf(os.Stderr, "[warning] session was started in %s; current dir is %s\n", existing.CWD, cwd)
	}

	// Blueprint path comparison
	absPath, err := filepath.Abs(bpPath)
	if err != nil {
		absPath = bpPath
	}
	if existing.BlueprintPath != "" && existing.BlueprintPath != absPath {
		fmt.Fprintf(os.Stderr, "[warning] session was started with blueprint %s; now using %s\n", existing.BlueprintPath, absPath)
	}

	// Blueprint name comparison (catches a renamed blueprint file)
	if existing.BlueprintName != "" && existing.BlueprintName != bp.Name {
		fmt.Fprintf(os.Stderr, "[warning] blueprint name changed: %q → %q\n", existing.BlueprintName, bp.Name)
	}

	// Blueprint content hash
	currentHash, err := hashFile(absPath)
	if err == nil && existing.BlueprintHash != "" && existing.BlueprintHash != currentHash {
		fmt.Fprintf(os.Stderr, "[warning] blueprint file contents changed since session started (hash mismatch)\n")
	}

	// Version comparison (informational)
	if existing.OfcVersion != "" && existing.OfcVersion != Version && Version != "dev" {
		fmt.Fprintf(os.Stderr, "[info] session was created with ofc %s; running %s\n", existing.OfcVersion, Version)
	}
}


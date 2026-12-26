// Package app hosts Sutracoder's interactive controller: it owns the resolved
// configuration, the (lazily-established) provider connection, the tool engine,
// the store, and the event bus, and exposes an opencode/Claude-Code-style
// slash-command surface plus run control to the TUI and the headless runner.
// Provider connectivity is never required to start.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"sutracoder/internal/agent"
	"sutracoder/internal/branding"
	"sutracoder/internal/catalog"
	"sutracoder/internal/config"
	"sutracoder/internal/credentials"
	"sutracoder/internal/provider"
	"sutracoder/internal/skills"
	"sutracoder/internal/store"
	"sutracoder/internal/tools"
)

// Status is a consistent snapshot of controller state for the status bar.
type Status struct {
	Provider      string
	Model         string
	Mode          string
	Workspace     string
	Connected     bool
	Running       bool
	SessionID     string
	Turn          int
	Usage         provider.Usage
	ContextTokens int
	ContextLimit  int
	// SavedTokens estimates prompt tokens kept out of the context by
	// pruning, compaction, skipped re-reads and the prompt optimizer.
	SavedTokens int
	// Queued counts goals waiting in /queue.
	Queued int
	// CostUSD is the session's estimated spend (0 when prices are unknown).
	CostUSD float64
	// Priced reports whether CostUSD is backed by catalog prices.
	Priced bool
	// CostPartial reports that some models used have no known price.
	CostPartial bool
}

// Options configures a new App.
type Options struct {
	// SystemPrompt is the base prompt (instructions and environment are appended).
	SystemPrompt string
	// Headless disables interactive approval: restricted calls are denied
	// unless AutoApprove is set.
	Headless bool
	// AutoApprove allows every restricted call without asking (headless --yes).
	AutoApprove bool
}

// App is the interactive controller shared between main and the TUI. All
// exported methods are safe for concurrent use: the TUI calls them from its
// update loop while agent runs execute on background goroutines.
type App struct {
	mu      sync.Mutex
	baseCtx context.Context
	cancel  context.CancelFunc
	cfg     config.Config
	log     *slog.Logger
	store   *store.Store
	engine  *tools.Engine
	opts    Options

	prov     provider.Provider
	rawProv  provider.Provider // prov without the tool-mode wrapper
	toolMode string            // "native" or "text"
	// toolModePinned is set by /toolmode so model switches keep the choice.
	toolModePinned bool
	// noNativeTools holds "provider/model" keys whose server refused native
	// tools, so later switches to them start in text mode.
	noNativeTools map[string]bool
	spec          provider.Spec
	modelInfo     catalog.Model
	hasInfo       bool
	limits        agent.Limits
	models        []string // last model list fetched from the provider
	loop          *agent.Loop
	events        chan agent.Event
	running       bool
	runStop       context.CancelFunc
	// startupProvider is the provider the --base-url flag was meant for.
	startupProvider string
	// sessionAllow holds tools the user allowed for the rest of the session.
	sessionAllow map[string]bool
	// shellContext accumulates !command output to attach to the next message.
	shellContext []string
	// creds holds API keys saved from the /connect prompt.
	creds *credentials.Store
	// queue holds goals that run one after another (/queue); queuePaused
	// stops it after a failed or stopped run.
	queue       []string
	queuePaused bool
	// optSaved and optUsage account for the prompt optimizer (its usage is
	// also in sideUsage).
	optSaved int
	optUsage provider.Usage
	// opt caches the optimizer's model lookup.
	opt optimizerModel
	// sideUsage and sideCost total what ran outside the main conversation
	// (roles, the optimizer), priced per model. sideUnpriced marks that some
	// of it has no known price.
	sideUsage    provider.Usage
	sideCost     float64
	sideUnpriced bool
	// rolesActive is set while /team or /review roles run.
	rolesActive bool
	// side tracks background work that is not a run (/models, /diff, !command)
	// and reports through a system event.
	side sync.WaitGroup

	catOnce sync.Once
	cat     *catalog.Catalog
	catErr  error

	cmdOnce  sync.Once
	commands []*Command
}

// New builds the App, wiring the tool engine, the event bus, and the approval
// gate. It does not connect to any provider — that happens on first submit or
// via /connect.
func New(cfg config.Config, log *slog.Logger, st *store.Store, opts Options) *App {
	events := make(chan agent.Event, 1024)
	if log == nil {
		log = slog.Default()
	}
	engine := tools.NewEngine(cfg.Workspace)
	engine.MaxOutputBytes = cfg.MaxToolOutputBytes
	engine.ShellTimeout = time.Duration(cfg.ShellTimeoutSec) * time.Second
	engine.Shell = cfg.Shell
	engine.Supervised = cfg.Mode == config.ModeSupervised

	baseCtx, cancel := context.WithCancel(context.Background())
	a := &App{
		baseCtx:         baseCtx,
		cancel:          cancel,
		cfg:             cfg,
		log:             log,
		store:           st,
		engine:          engine,
		opts:            opts,
		events:          events,
		startupProvider: cfg.Provider,
		sessionAllow:    map[string]bool{},
		noNativeTools:   map[string]bool{},
	}
	credPath := ""
	if cfg.DataDir != "" {
		credPath = cfg.CredentialsPath()
	}
	a.creds = credentials.New(credPath)
	engine.Approver = a.approve
	if branding.Current().Skills.Enabled {
		engine.Register(&skills.Tool{List: a.Skills})
	}
	if taskMaxTurns() > 0 {
		engine.Register(&tools.TaskTool{Run: a.runTask})
	}
	return a
}

// Skills returns the skills offered in the current workspace (brand.yaml
// skills settings). Discovery reads only folder names and SKILL.md headers.
func (a *App) Skills() []skills.Skill { return skills.Discover(a.Workspace()) }

// Events returns the read side of the event bus the UI renders from.
func (a *App) Events() <-chan agent.Event { return a.events }

// SideDone returns a channel that is closed once background commands such as
// /models have posted their output. The caller must keep reading Events.
func (a *App) SideDone() <-chan struct{} {
	done := make(chan struct{})
	go func() {
		a.side.Wait()
		close(done)
	}()
	return done
}

// emit posts an event from a background goroutine (may block briefly when
// the UI is behind — that backpressure is intended).
func (a *App) emit(ev agent.Event) {
	select {
	case a.events <- ev:
	case <-a.baseCtx.Done():
	}
}

// notify posts a feedback line without ever blocking the caller, so it is
// safe from the UI goroutine (which is also the bus consumer).
func (a *App) notify(format string, args ...any) {
	ev := agent.Event{Kind: agent.EventSystem, Text: fmt.Sprintf(format, args...)}
	select {
	case a.events <- ev:
	default:
		go a.emit(ev)
	}
}

// approve is the engine's Approver: headless policy, session allow-list, or
// an interactive prompt routed to the UI. It honours ctx so a stopped run
// never leaves the agent goroutine blocked on an unanswered modal.
func (a *App) approve(ctx context.Context, call tools.Call) bool {
	if a.opts.Headless {
		return a.opts.AutoApprove
	}
	a.mu.Lock()
	allowed := !call.Dangerous && a.sessionAllow[call.Tool]
	a.mu.Unlock()
	if allowed {
		return true
	}
	reply := make(chan agent.Decision, 1)
	select {
	case a.events <- agent.Event{Kind: agent.EventApproval, Approval: &agent.Approval{Call: call, Reply: reply}}:
	case <-ctx.Done():
		return false
	}
	select {
	case d := <-reply:
		if d == agent.AllowSession && !call.Dangerous {
			a.mu.Lock()
			a.sessionAllow[call.Tool] = true
			a.mu.Unlock()
		}
		return d != agent.Deny
	case <-ctx.Done():
		return false
	}
}

// ---- status accessors ----

// Provider returns the selected provider name.
func (a *App) Provider() string { a.mu.Lock(); defer a.mu.Unlock(); return a.cfg.Provider }

// Model returns the configured model (empty means provider default).
func (a *App) Model() string { a.mu.Lock(); defer a.mu.Unlock(); return a.cfg.Model }

// Mode returns "autonomous" or "supervised".
func (a *App) Mode() string { a.mu.Lock(); defer a.mu.Unlock(); return a.cfg.Mode }

// Workspace returns the absolute workspace root.
func (a *App) Workspace() string { a.mu.Lock(); defer a.mu.Unlock(); return a.engine.Root }

// Connected reports whether a provider handle is established.
func (a *App) Connected() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.prov != nil }

// Running reports whether a background run is in flight.
func (a *App) Running() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.running }

// ShowThinking reports whether chain-of-thought is rendered.
func (a *App) ShowThinking() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.cfg.ShowThinking }

// HistoryPath is where the TUI persists prompt history.
func (a *App) HistoryPath() string { return a.cfg.HistoryPath() }

// SessionID returns the active session id ("" before the first goal).
func (a *App) SessionID() string {
	if l := a.currentLoop(); l != nil {
		return l.SessionID()
	}
	return ""
}

// Tokens returns cumulative tokens for the active session.
func (a *App) Tokens() int {
	if l := a.currentLoop(); l != nil {
		return l.TokensUsed()
	}
	return 0
}

// Turn returns the completed provider-call count for the active session.
func (a *App) Turn() int {
	if l := a.currentLoop(); l != nil {
		return l.Turn()
	}
	return 0
}

// Status returns a consistent snapshot for the status bar.
func (a *App) Status() Status {
	a.mu.Lock()
	s := Status{
		Provider: a.cfg.Provider, Model: a.cfg.Model, Mode: a.cfg.Mode, Workspace: a.engine.Root,
		Connected: a.prov != nil, Running: a.running, ContextLimit: a.limits.ContextLimit,
		SavedTokens: a.optSaved, Queued: len(a.queue),
	}
	loop, info, has := a.loop, a.modelInfo, a.hasInfo
	side, sideCost := a.sideUsage, a.sideCost
	s.CostPartial = a.sideUnpriced
	a.mu.Unlock()
	if loop != nil {
		st := loop.Stats()
		s.SessionID, s.Turn, s.Usage, s.ContextTokens = loop.SessionID(), st.Turn, st.Usage, st.ContextTokens
		s.SavedTokens += st.SavedTokens
		if s.ContextLimit == 0 {
			s.ContextLimit = st.ContextLimit
		}
	}
	if has && (info.Cost.Input > 0 || info.Cost.Output > 0) {
		s.Priced = true
		s.CostUSD = info.CostUSD(s.Usage.PromptTokens, s.Usage.CompletionTokens, s.Usage.CacheReadTokens, s.Usage.CacheWriteTokens)
	}
	s.Usage = s.Usage.Add(side)
	if sideCost > 0 {
		s.Priced = true
		s.CostUSD += sideCost
	}
	return s
}

func (a *App) currentLoop() *agent.Loop {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.loop
}

// ---- run control ----

// Submit interprets input: "!cmd" runs a shell command, "/cmd" a slash
// command; otherwise it interjects into a running loop, continues the
// session when idle, or starts a fresh one (connecting first if needed).
// It returns immediately; work runs in the background.
func (a *App) Submit(text string) { a.submit(text, "") }

// submit is Submit with a context scope for this message only ("" = the
// usual one).
func (a *App) submit(text, scope string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	if strings.HasPrefix(text, "!") {
		a.runShell(strings.TrimSpace(text[1:]))
		return
	}
	a.mu.Lock()
	if a.running {
		loop := a.loop
		roles := a.rolesActive
		a.mu.Unlock()
		if roles {
			a.notify("not sent: roles are working and cannot be steered — /queue <message> sends it afterwards, /stop ends the run")
			return
		}
		if loop != nil {
			loop.Inject(a.expandMentions(text))
			a.notify("↳ steering: delivered at the next step (use /queue to run it afterwards instead)")
		} else {
			a.notify("still connecting — wait a moment, or /stop")
		}
		return
	}
	shellCtx := a.shellContext
	a.shellContext = nil
	loop := a.loop
	if scope == "" {
		scope = a.cfg.ContextScope
	}
	a.mu.Unlock()

	// prepare optimizes the typed text (when enabled), then attaches
	// @mentions and pending !command output, which are never rewritten.
	prepare := func(ctx context.Context) string {
		message := a.expandMentions(a.optimizePrompt(ctx, text))
		if len(shellCtx) > 0 {
			message = strings.Join(shellCtx, "\n") + "\n\n" + message
		}
		return message
	}
	a.engine.Checkpoint(firstLine(text, 60))
	if loop != nil && loop.Active() {
		a.runBackground(func(ctx context.Context) error {
			if err := a.ensureConnected(ctx); err != nil {
				return err
			}
			loop.SetContextScope(scope)
			return loop.Continue(ctx, prepare(ctx))
		})
		return
	}
	a.runBackground(func(ctx context.Context) error {
		if err := a.ensureConnected(ctx); err != nil {
			return err
		}
		message := prepare(ctx)
		return a.newLoop().Start(ctx, a.systemPrompt(), message)
	})
}

// newLoop builds a loop wired to the bus with the current provider/limits
// and installs it as the active session.
func (a *App) newLoop() *agent.Loop {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.engine.ResetSession()
	a.sessionAllow = map[string]bool{}
	l := agent.New(a.cfg, a.prov, a.engine, a.store, a.log, a.emit)
	l.SetLimits(a.limits)
	a.loop = l
	return l
}

// Resume loads a prior session by id (or unique prefix), replays its
// transcript to the UI, and answers it if it ended on a user message.
func (a *App) Resume(id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		a.notify("usage: /resume <session-id>  (see /sessions)")
		return
	}
	if a.store == nil {
		a.notify("no session store available")
		return
	}
	full, err := a.store.ResolveSessionID(id)
	if err != nil {
		a.notify("✗ %v", err)
		return
	}
	a.runBackground(func(ctx context.Context) error {
		l := a.newLoop()
		if err := l.Load(full, a.systemPrompt()); err != nil {
			return err
		}
		a.emit(agent.Event{Kind: agent.EventClear})
		a.replay(l.Messages())
		a.emit(agent.Event{Kind: agent.EventSystem, Text: fmt.Sprintf("resumed session %s — %s", short(full), firstLine(l.Goal(), 80))})
		msgs := l.Messages()
		if n := len(msgs); n > 0 && msgs[n-1].Role == provider.RoleUser {
			if err := a.ensureConnected(ctx); err != nil {
				return err
			}
			return l.Retry(ctx)
		}
		return nil
	})
}

// replay renders a loaded conversation into the transcript.
func (a *App) replay(msgs []provider.Message) {
	for _, m := range msgs {
		switch m.Role {
		case provider.RoleUser:
			a.emit(agent.Event{Kind: agent.EventUserMessage, Text: m.Content})
		case provider.RoleAssistant:
			if strings.TrimSpace(m.Content) != "" {
				a.emit(agent.Event{Kind: agent.EventAssistantText, Text: m.Content})
			}
			for _, tc := range m.ToolCalls {
				a.emit(agent.Event{Kind: agent.EventToolStart, ToolID: tc.ID, ToolName: tc.Name, ToolArgs: []byte(tc.Arguments)})
			}
		case provider.RoleTool:
			status := tools.StatusSuccess
			if line, _, _ := strings.Cut(m.Content, "\n"); strings.HasPrefix(line, "status: ") {
				status = strings.Fields(strings.TrimPrefix(line, "status: "))[0]
			}
			a.emit(agent.Event{Kind: agent.EventToolEnd, ToolID: m.ToolCallID, ToolName: m.Name, Result: tools.Result{Status: status}})
		}
	}
	a.emit(agent.Event{Kind: agent.EventDone, Text: ""})
}

// Stop cancels the in-flight run, if any. The session remains resumable.
func (a *App) Stop() bool {
	a.mu.Lock()
	stop := a.runStop
	a.mu.Unlock()
	if stop != nil {
		stop()
		return true
	}
	return false
}

// Shutdown cancels any run and releases the base context. Call after the UI
// exits.
func (a *App) Shutdown() {
	a.Stop()
	if a.cancel != nil {
		a.cancel()
	}
}

// runBackground marks a run active, derives a cancellable context, and executes
// fn on a goroutine, clearing the running flag and emitting EventRunEnd when it
// returns.
func (a *App) runBackground(fn func(ctx context.Context) error) bool {
	a.mu.Lock()
	if a.running {
		a.mu.Unlock()
		a.notify("busy — /stop the current run first")
		return false
	}
	ctx, cancel := context.WithCancel(a.baseCtx)
	a.runStop = cancel
	a.running = true
	a.mu.Unlock()

	go func() {
		err := fn(ctx)
		a.mu.Lock()
		a.running = false
		a.runStop = nil
		a.mu.Unlock()
		cancel()
		if err != nil && !errors.Is(err, context.Canceled) {
			var fatal agent.ErrFatal
			var lim agent.ErrLimit
			if !errors.As(err, &fatal) && !errors.As(err, &lim) {
				// Errors the loop did not already report (connect, load).
				a.emit(agent.Event{Kind: agent.EventError, Err: err, Fatal: true})
			}
			a.log.Warn("run ended", "err", err)
		}
		a.emit(agent.Event{Kind: agent.EventRunEnd, Err: err})
		a.afterRun(err)
	}()
	return true
}

// runShell executes a !command in the workspace, shows its output, and
// queues it as context for the next message (like Claude Code's bash mode).
func (a *App) runShell(command string) {
	if command == "" {
		a.notify("usage: !<shell command>")
		return
	}
	a.side.Go(func() {
		a.emit(agent.Event{Kind: agent.EventSystem, Text: "$ " + command})
		res := a.engine.RunShell(a.baseCtx, command, 0)
		out := strings.TrimRight(res.Stdout, "\n")
		code := 0
		if res.ReturnCode != nil {
			code = *res.ReturnCode
		}
		if res.Stderr != "" && res.Status != tools.StatusSuccess {
			out += "\n" + res.Stderr
		}
		a.emit(agent.Event{Kind: agent.EventSystem, Text: out + fmt.Sprintf("\n[exit %d — output will be included with your next message]", code)})
		a.mu.Lock()
		a.shellContext = append(a.shellContext, fmt.Sprintf("<shell_command>\n$ %s\n%s\n[exit %d]\n</shell_command>", command, out, code))
		a.mu.Unlock()
	})
}

// firstLine returns the first line of s clipped to n runes.
func firstLine(s string, n int) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// short returns an 8-char session id prefix.
func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

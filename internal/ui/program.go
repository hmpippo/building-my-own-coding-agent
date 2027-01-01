package ui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
	"github.com/hmpippo/building-my-own-coding-agent/internal/debug"
	"github.com/hmpippo/building-my-own-coding-agent/internal/mcp"
	"github.com/hmpippo/building-my-own-coding-agent/internal/mention"
	"github.com/hmpippo/building-my-own-coding-agent/internal/session"
	"github.com/hmpippo/building-my-own-coding-agent/internal/subagent"
)

// UsageFunc returns the session's cumulative token usage and estimated cost
// in USD. Cost is -1 if unknown (e.g. unrecognized model). The TUI renders
// this on the status line when idle. Optional — pass nil to disable.
type UsageFunc func() (api.Usage, float64)

// PolicyFunc returns a short label for the active permission policy
// ("ask", "allowlist[read_file]", ...). The idle status line shows it so
// the user always knows whether tool calls need approval. Optional — pass
// nil to omit it.
type PolicyFunc func() string

// SessionSwitch is what SessionHooks.Resume hands back after loading a
// session into the agent: the replayed snapshot to render plus an optional
// warning (e.g. provider/model mismatch) printed above the transcript.
type SessionSwitch struct {
	Snapshot session.Snapshot
	Warning  string
}

// SessionHooks connects the /sessions picker to main's session store. All
// callbacks are optional; a nil List makes /sessions a no-op message.
type SessionHooks struct {
	ActiveID func() string
	List     func() ([]session.Summary, error)
	Resume   func(id string) (SessionSwitch, error)
}

// debugPanelHeight is the total vertical space the debug panel occupies when
// shown, including its border. Conversation viewport shrinks by this much.
const debugPanelHeight = 12

// debugModalMaxWidth / debugModalMaxHeight cap how big the detail modal can
// grow; smaller terminals get a near-full-screen modal with a 2-row margin.
const (
	debugModalMaxWidth  = 140
	debugModalMaxHeight = 50
	debugModalMinHeight = 10
)

// AgentRunner is what the program calls when the user submits a line. It
// covers both slash commands and normal agent turns — the harness wires it
// up in main, so the program doesn't need to know about commands or agents.
type AgentRunner func(ctx context.Context, input string) error

// ShutdownFunc runs once as the TUI quits — summarized sessions, flushed
// drafts, anything that would otherwise run after program.Run() returns and
// leave the user staring at a restored terminal. The program shows a spinner
// while it runs and lets ctrl-c/ctrl-d skip it. nil means quit immediately.
type ShutdownFunc func(ctx context.Context) error

// shutdownTimeout bounds ShutdownFunc. It runs while the user is trying to
// leave, so it stays bounded — but summarization sends the whole transcript
// and some providers are slow, so give it a real minute. A second
// ctrl-c/ctrl-d skips it instantly; nothing about the wait is hidden.
const shutdownTimeout = 60 * time.Second

// ── messages ──────────────────────────────────────────────────────────────

// AppendMsg appends text to the scrollback. Sent by the stdout-pipe forwarder.
type AppendMsg string

// ApprovalRequest is sent (via program.Send) when the agent needs y/n from
// the user. The program shows the prompt and writes the answer to Reply.
//
// Detail is optional long-form content. When non-empty, the TUI renders a
// full-screen modal with the detail (syntax-highlighted if it looks like
// a diff or JSON) instead of the inline single-line y/n box — used by
// write_file so the user can review the unified diff before approving.
type ApprovalRequest struct {
	Prompt string
	Detail string
	Reply  chan bool
}

// DebugRefreshMsg tells the TUI to re-read the debug ring and redraw the
// panel. Sent from debug.SetSink whenever a new event is recorded.
type DebugRefreshMsg struct{}

// DebugToggleMsg tells the TUI that debug.Enabled() may have changed, so it
// should recompute viewport heights. Sent by the /debug slash command.
type DebugToggleMsg struct{}

// QuitRequestMsg asks the program to run its ShutdownFunc and then exit.
// ctrl-c/ctrl-d and /exit send it.
type QuitRequestMsg struct {
	// FromCommand bypasses the "only summarize while idle" guard. Slash
	// commands (including /exit) are dispatched through the same input path
	// as model turns, so the harness is in stateRunning while the command
	// itself runs — even though no model turn is in flight and the message
	// slice is not being mutated. Without this, /exit would always take the
	// immediate-quit path and silently skip the summary.
	FromCommand bool
}

// MouseModeMsg turns terminal mouse reporting on or off at runtime. It is on
// by default for click-to-select in the debug panel; /mouse off restores
// ordinary terminal drag-select and copy.
type MouseModeMsg struct{ Enabled bool }

// SessionsOpenMsg asks the TUI to open the /sessions picker modal. Sent by
// the /sessions slash command.
type SessionsOpenMsg struct{}

// CommandOutputMsg carries a slash command's captured output to the TUI, to
// be shown in the scrollable command-result modal. Sent by runCommand when
// the output is too large for an inline scrollback ack.
type CommandOutputMsg struct {
	Title string
	Body  string
}

// NewSessionMsg tells the TUI to reset its scrollback after /new rotated
// the agent to a fresh session. Sent by the /new slash command.
type NewSessionMsg struct{}

// sessionsListMsg carries the result of SessionHooks.List back into Update.
type sessionsListMsg struct {
	list []session.Summary
	err  error
}

// sessionResumedMsg carries the result of SessionHooks.Resume back into Update.
type sessionResumedMsg struct {
	sw  SessionSwitch
	err error
}

// shutdownDoneMsg carries the ShutdownFunc result back into Update.
type shutdownDoneMsg struct{ err error }

// MCPStatusMsg reports progress while MCP servers are being connected in
// the background at startup. The TUI shows a "loading…" line above the
// input box until ProgressDone arrives.
type MCPStatusMsg struct {
	Server string
	Status mcp.ProgressStatus
	Total  int
}

// shineTickMsg drives the startup banner shine animation. Self-perpetuates
// until the shine peak passes off the right edge of the banner.
type shineTickMsg struct{}

// internal messages
type agentDoneMsg struct{ err error }

// ── model ─────────────────────────────────────────────────────────────────

type modelState int

const (
	stateIdle modelState = iota
	stateRunning
	stateAwaitingApproval
	stateSummarizing
)

type harness struct {
	runner     AgentRunner
	usageFunc  UsageFunc
	policyFunc PolicyFunc
	shutdown   ShutdownFunc
	location   WorkspaceLocation

	width, height int

	viewport  viewport.Model
	debugView viewport.Model // bottom panel, visible only when debug.Enabled()
	input     textarea.Model
	spinner   spinner.Model

	state          modelState
	approvalPrompt string
	approvalDetail string // optional diff/payload shown in the approval modal
	approvalReply  chan bool
	followBottom   bool // auto-scroll viewport to bottom on new content

	// shutdown bookkeeping. shutdownCancel aborts the provider call when the
	// user presses ctrl-c/ctrl-d a second time (or when it finishes).
	shutdownCancel context.CancelFunc

	// runCancel aborts the in-flight turn's context (esc). runCancelled stays
	// true from the esc press until agentDoneMsg arrives so the UI can show
	// "cancelling..." and avoid starting a new turn while the old agent loop
	// is still unwinding.
	runCancel    context.CancelFunc
	runCancelled bool

	// Input history, navigated with ctrl-p/ctrl-n (arrows move the cursor
	// inside the multi-line textarea). histIdx is -1
	// when not browsing; histDraft stashes whatever was typed before the
	// user started walking the list so ↓ can restore it.
	history   []string
	histIdx   int
	histDraft string

	// debug-panel interaction state
	debugFocus    bool      // Tab moves focus between input and debug panel
	debugMode     debugMode // list (overview) or detail (one event's payload)
	debugSelected uint64    // ID of the currently-selected event

	// banner shine animation state. bannerEnd is the byte offset in output
	// where the banner ends, so each tick can swap the banner without
	// touching the rest of the scrollback. bannerWidth is captured at
	// construction — it has to be, because by the time Init() runs main.go
	// has already redirected os.Stdout into the alt-screen pipe and
	// TermWidth() comes back as zero.
	shineCol    int
	shineTick   int // frame counter; eased into shineCol each frame
	shineDone   bool
	bannerEnd   int
	bannerWidth int

	// MCP background-loading state. mcpLoading is true between the
	// ProgressBegin and ProgressDone messages; the status line shows the
	// current server and an X/N counter while connections are in flight.
	mcpLoading bool
	mcpTotal   int
	mcpDone    int
	mcpFailed  int
	mcpCurrent string

	// session picker state. sessionsOpen is deliberately independent of
	// modelState: /sessions is dispatched as a command, so the trailing
	// agentDoneMsg arrives after SessionsOpenMsg and must not close the modal.
	sessionHooks SessionHooks
	sessionsOpen bool
	sessionList  []session.Summary
	sessionSel   int
	sessionErr   error
	sessionBusy  bool

	// @-mention picker state. mentionIndex/mentionHidden cache the working
	// tree walked for the current cwd; mentioning only replaces the input
	// token, expansion into a marker block happens at submit time.
	mentionRoot    string
	mentionIndex   *mention.Index
	mentionHidden  *mention.Index
	mentionOpen    bool
	mentionStart   int // rune offset of the triggering '@' in the input
	mentionQuery   string
	mentionEntries []mention.Entry
	mentionIdx     int

	// slash-command completion state. Only one of the input popups can be
	// open at a time: slash completion requires the input to start with '/',
	// mention completion requires an '@' token.
	slashHooks   SlashHooks
	slashOpen    bool
	slashQuery   string
	slashMatches []SlashCommand
	slashIdx     int

	popupH int // last laid-out popup height, for relayout detection

	// provider/model picker modal state. Like sessionsOpen, independent of
	// modelState so the trailing agentDoneMsg after a slash command cannot
	// close it.
	pickerHooks  PickerHooks
	pickerOpen   bool
	pickerMode   pickerMode
	pickerItems  []PickerItem
	pickerSel    int
	pickerFilter string
	pickerNote   string
	pickerErr    error
	pickerBusy   bool
	// connect-key step state: the masked input buffer and whose key it is.
	// Cleared by closePicker so the secret never lingers after the modal.
	keyInput         textinput.Model
	pickerConnectFor string

	// command-result modal state. Like sessionsOpen, independent of
	// modelState: the agentDoneMsg that follows a slash command must not
	// close the popup. Body is kept raw so a resize can re-wrap it.
	commandResultOpen  bool
	commandResultTitle string
	commandResultBody  string
	resultView         viewport.Model

	// banner is the original startup banner text so resetting the scrollback
	// (resume / new session) can re-render it without re-capturing terminal width.
	banner string

	// output must be a pointer: Bubble Tea passes the model by value through
	// Update, and strings.Builder panics when copied (copyCheck on its
	// internal self-pointer). The pointer survives the copy intact.
	output *strings.Builder
}

type debugMode int

const (
	debugList   debugMode = iota // overview list, one line per event
	debugDetail                  // one event's payload, scrollable
)

func newHarness(runner AgentRunner, usageFunc UsageFunc, shutdown ShutdownFunc, banner string) harness {
	// Width is unknown until the first WindowSizeMsg; layout() fixes it.
	ti := newChatTextarea(80)

	vp := viewport.New(80, 20)
	vp.SetContent(banner)

	dv := viewport.New(80, debugPanelHeight-2)
	dv.SetContent(Dimmed("(no debug events yet)"))

	rv := viewport.New(80, 20)

	sp := spinner.New()
	sp.Spinner = spinner.MiniDot
	sp.Style = lipgloss.NewStyle().Foreground(lipgloss.Color("36")).Bold(true)

	m := harness{
		runner:       runner,
		usageFunc:    usageFunc,
		shutdown:     shutdown,
		input:        ti,
		viewport:     vp,
		debugView:    dv,
		resultView:   rv,
		spinner:      sp,
		history:      loadHistory(),
		histIdx:      -1,
		followBottom: true,
		// shineCol starts off-screen left so the very first frame shows
		// the banner with no highlight visible — the streak slides in
		// as ticks fire and the easing function ramps it across.
		shineCol: -shineEdgePad,
		banner:   banner,
		output:   &strings.Builder{},
	}
	m.output.WriteString(banner)
	m.bannerEnd = m.output.Len()
	return m
}

// NewProgram builds the Bubble Tea program. Wire the returned program to
// a Confirm callback and a stdout-pipe forwarder before calling Run. Pass
// nil for usageFunc to omit the token-usage line on the status bar.
//
// We capture the terminal width here, before main.go redirects os.Stdout
// to the alt-screen pipe — once the redirect happens TermWidth() reports
// zero, which is too late for the banner animation to detect "this
// terminal can render the wide wordmark."
// activeViewportWidth is the latest terminal width seen by the UI. The live
// agent prints through a stdout pipe where TermWidth() no longer works, so
// callers that need the current width (e.g. the compaction callback) read it
// here instead.
var activeViewportWidth atomic.Int64

// CurrentWidth returns the UI's latest known terminal width. It is 0 before
// the first WindowSizeMsg when stdout isn't a TTY, in which case callers
// should fall back to their default width.
func CurrentWidth() int { return int(activeViewportWidth.Load()) }

func NewProgram(runner AgentRunner, usageFunc UsageFunc, shutdown ShutdownFunc, policyFunc PolicyFunc, sessionHooks SessionHooks, pickerHooks PickerHooks, slashHooks SlashHooks, location WorkspaceLocation) *tea.Program {
	width := TermWidth()
	activeViewportWidth.Store(int64(width))
	banner := BannerText(width)
	m := newHarness(runner, usageFunc, shutdown, banner)
	m.policyFunc = policyFunc
	m.location = location
	m.bannerWidth = width
	m.sessionHooks = sessionHooks
	m.pickerHooks = pickerHooks
	m.slashHooks = slashHooks
	// Enable cell motion by default for click-to-select in the debug panel.
	// No WithMouseAllMotion: that would track every pointer move. Hold
	// Option/Shift to drag-select, or use `/mouse off` to give the terminal
	// back its native selection behavior.
	return tea.NewProgram(
		m,
		tea.WithAltScreen(),
		tea.WithMouseCellMotion(),
	)
}

func (m harness) Init() tea.Cmd {
	// Animate the banner only when the wide variant is in play; the narrow
	// fallback is a single line and looks weird flickering. Width was
	// captured in NewProgram before main redirected stdout to the pipe.
	if m.bannerWidth >= bigBannerMinWidth {
		return tea.Batch(textarea.Blink, shineTickCmd())
	}
	return textarea.Blink
}

// shineTotalTicks / shineFrameMs together set how long the startup shine
// sweeps for: ~2.4 s with an ease-in-out curve. shineEdgePad is how far
// the peak overshoots each side of the wordmark before stopping, so the
// streak enters and exits fully off-screen.
const (
	shineTotalTicks = 60
	shineFrameMs    = 40
	shineEdgePad    = 15
)

// shineTickCmd schedules the next shine animation frame.
func shineTickCmd() tea.Cmd {
	return tea.Tick(shineFrameMs*time.Millisecond, func(time.Time) tea.Msg {
		return shineTickMsg{}
	})
}

// easeInOutCubic maps t ∈ [0,1] to [0,1] with a smooth-start/smooth-end
// shape: slow entrance, fast middle, slow exit. The classic curve for
// "object passing through" motion.
func easeInOutCubic(t float64) float64 {
	if t < 0 {
		return 0
	}
	if t > 1 {
		return 1
	}
	if t < 0.5 {
		return 4 * t * t * t
	}
	p := 2*t - 2
	return 0.5*p*p*p + 1
}

func (m harness) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		activeViewportWidth.Store(int64(msg.Width))
		m.layout()
		// Re-wrap the conversation scrollback to the new viewport width.
		// Without this, lines wrapped at the old width stay that way after
		// a resize — fine when the terminal grew, ugly when it shrank.
		m.setConversationContent()
		if m.commandResultOpen {
			m.renderCommandResult()
		}
		// Re-wrap the debug panel/modal to the new size. Cheap and matters
		// most for detail mode, where lines were wrapped at the old width.
		if debug.Enabled() {
			m.refreshDebugContent()
		}
		if m.followBottom {
			m.viewport.GotoBottom()
		}
		return m, nil

	case DebugToggleMsg:
		m.layout()
		if !debug.Enabled() {
			// Panel was just turned off — return focus to input and reset
			// detail mode so it's not lingering when we re-enable later.
			m.debugFocus = false
			m.debugMode = debugList
			m.input.Focus()
		}
		m.refreshDebugContent()
		if m.followBottom {
			m.viewport.GotoBottom()
		}
		return m, nil

	case DebugRefreshMsg:
		if debug.Enabled() {
			m.refreshDebugContent()
		}
		return m, nil

	case MCPStatusMsg:
		switch msg.Status {
		case mcp.ProgressBegin:
			if msg.Total == 0 {
				return m, nil
			}
			m.mcpLoading = true
			m.mcpTotal = msg.Total
			m.mcpDone = 0
			m.mcpFailed = 0
			m.mcpCurrent = ""
			// Kick the spinner so the loading line animates.
			return m, m.spinner.Tick
		case mcp.ProgressConnecting:
			m.mcpCurrent = msg.Server
		case mcp.ProgressConnected:
			m.mcpDone++
			m.mcpCurrent = ""
		case mcp.ProgressFailed:
			m.mcpDone++
			m.mcpFailed++
			m.mcpCurrent = ""
		case mcp.ProgressDone:
			m.mcpLoading = false
			m.mcpCurrent = ""
		}
		return m, nil

	case tea.MouseMsg:
		if m.commandResultOpen {
			var cmd tea.Cmd
			m.resultView, cmd = m.resultView.Update(msg)
			return m, cmd
		}
		if m.pickerOpen {
			return m, nil
		}
		// Mouse only matters when the bottom panel is on screen. The modal
		// hides it; in detail mode we ignore clicks entirely.
		if !debug.Enabled() || m.debugMode == debugDetail {
			break
		}
		if msg.Action != tea.MouseActionPress || msg.Button != tea.MouseButtonLeft {
			break
		}
		return m.mouseSelect(msg), nil

	case QuitRequestMsg:
		return m.beginShutdown(msg.FromCommand)

	case shutdownDoneMsg:
		if m.shutdownCancel != nil {
			m.shutdownCancel()
			m.shutdownCancel = nil
		}
		m.state = stateIdle
		if msg.err != nil && !errors.Is(msg.err, context.Canceled) {
			// Runs while the alt-screen is still up, so the failure is
			// visible for the last frame; main repeats one line after the
			// terminal is restored.
			m.output.WriteString(Dimmed(fmt.Sprintf("  ↳ summary: %v", msg.err)) + "\n")
			m.setConversationContent()
			m.viewport.GotoBottom()
		}
		return m, tea.Quit

	case MouseModeMsg:
		if msg.Enabled {
			return m, tea.EnableMouseCellMotion
		}
		return m, tea.DisableMouse

	case CommandOutputMsg:
		if msg.Body == "" {
			return m, nil
		}
		m.commandResultOpen = true
		m.commandResultTitle = msg.Title
		m.commandResultBody = msg.Body
		m.layout()
		m.renderCommandResult()
		return m, nil

	case SessionsOpenMsg:
		if m.sessionsOpen || m.sessionHooks.List == nil {
			return m, nil
		}
		m.sessionsOpen = true
		m.sessionList = nil
		m.sessionErr = nil
		m.sessionSel = 0
		m.sessionBusy = true
		m.layout()
		hooks := m.sessionHooks
		return m, func() tea.Msg {
			list, err := hooks.List()
			return sessionsListMsg{list: list, err: err}
		}

	case ProviderPickerOpenMsg:
		return m.openProviderPicker()

	case ModelPickerOpenMsg:
		return m.openModelPicker()

	case ConnectOpenMsg:
		return m.openConnectPicker(msg.Provider)

	case connectSaveMsg:
		return m.handleConnectSave(msg)

	case pickerModelsMsg:
		return m.handlePickerModels(msg)

	case pickerSwitchMsg:
		return m.handlePickerSwitch(msg)

	case pickerSelectMsg:
		return m.handlePickerSelect(msg)

	case sessionsListMsg:
		if !m.sessionsOpen {
			return m, nil
		}
		m.sessionBusy = false
		m.sessionList = msg.list
		m.sessionErr = msg.err
		m.sessionSel = 0
		if m.sessionSel >= len(m.sessionList) {
			m.sessionSel = len(m.sessionList) - 1
		}
		if m.sessionSel < 0 {
			m.sessionSel = 0
		}
		m.layout()
		return m, nil

	case sessionResumedMsg:
		m.sessionBusy = false
		m.sessionsOpen = false
		m.layout()
		if msg.err != nil {
			m.output.WriteString(Dimmed(fmt.Sprintf("  ↳ resume: %v", msg.err)) + "\n")
			m.setConversationContent()
			if m.followBottom {
				m.viewport.GotoBottom()
			}
			return m, nil
		}
		body := ""
		if msg.sw.Warning != "" {
			body += Dimmed(msg.sw.Warning) + "\n"
		}
		// Session lifecycle events (resume/end/switch) are log bookkeeping, not
		// conversation: scrollback shows only the replayed transcript itself.
		body += renderSnapshotTranscript(msg.sw.Snapshot, m.viewport.Width)
		m.resetScrollback(body)
		return m, nil

	case NewSessionMsg:
		m.resetScrollback(Dimmed("new session · previous conversation saved (see /sessions)") + "\n")
		return m, nil

	case tea.KeyMsg:
		if m.state == stateSummarizing {
			// Second interrupt skips the shutdown call. Other keys are
			// discarded so the input box can't accept a half-turn on the
			// way out.
			switch msg.Type {
			case tea.KeyCtrlC, tea.KeyCtrlD, tea.KeyEsc:
				if m.shutdownCancel != nil {
					m.shutdownCancel()
					m.shutdownCancel = nil
				}
				return m, tea.Quit
			}
			return m, nil
		}
		if m.commandResultOpen {
			return m.updateCommandResult(msg)
		}
		if m.state == stateAwaitingApproval {
			return m.updateApproval(msg)
		}
		if m.sessionsOpen {
			return m.updateSessions(msg)
		}
		if m.pickerOpen {
			return m.updatePicker(msg)
		}
		// The input completion popups get first crack at keys so tab accepts
		// a candidate instead of toggling the debug panel, and esc closes
		// the popup instead of reaching the textarea.
		if m.slashOpen {
			if next, cmd, handled := m.updateSlashKey(msg); handled {
				next.syncInputHeight()
				return next, cmd
			}
		}
		if m.mentionOpen {
			if next, cmd, handled := m.updateMentionKey(msg); handled {
				next.syncInputHeight()
				return next, cmd
			}
		}
		// Tab toggles focus between the input box and the debug panel,
		// regardless of which is currently active. Only meaningful when the
		// panel is visible.
		if msg.Type == tea.KeyTab && debug.Enabled() {
			return m.toggleDebugFocus(), nil
		}
		if m.debugFocus {
			return m.updateDebugFocus(msg)
		}
		if m.state == stateRunning && msg.Type == tea.KeyEsc {
			if m.runCancel != nil && !m.runCancelled {
				m.runCancel()
				m.runCancelled = true
			}
			return m, nil
		}
		model, cmd := m.updateInput(msg)
		if next, ok := model.(harness); ok {
			next.syncInputHeight()
			return next, cmd
		}
		return model, cmd

	case AppendMsg:
		m.output.WriteString(string(msg))
		m.setConversationContent()
		if m.followBottom {
			m.viewport.GotoBottom()
		}
		return m, nil

	case agentDoneMsg:
		// /exit is a runner command, so its completion message can land
		// after QuitRequestMsg has already moved us to stateSummarizing.
		// Resetting to idle there would stop the spinner and make the
		// shutdown look (and behave) like a normal turn ending.
		if m.state == stateSummarizing {
			if m.runCancel != nil {
				m.runCancel()
				m.runCancel = nil
			}
			return m, nil
		}
		if m.runCancel != nil {
			m.runCancel()
			m.runCancel = nil
		}
		cancelled := m.runCancelled
		m.runCancelled = false
		m.state = stateIdle
		if msg.err != nil {
			if cancelled {
				m.output.WriteString(Dimmed("  ↳ interrupted") + "\n")
			} else {
				m.output.WriteString(Dimmed(fmt.Sprintf("error: %v", msg.err)) + "\n")
			}
			m.setConversationContent()
			if m.followBottom {
				m.viewport.GotoBottom()
			}
		}
		return m, nil

	case ApprovalRequest:
		m.state = stateAwaitingApproval
		m.approvalPrompt = msg.Prompt
		m.approvalDetail = msg.Detail
		m.approvalReply = msg.Reply
		if m.approvalDetail != "" {
			// Reuse debugView (it's just a viewport) to host the diff
			// inside the approval modal. Set its size to the modal body
			// and fill it with the syntax-highlighted detail.
			m.layout()
			m.debugView.SetContent(HighlightPayload(m.approvalDetail, m.debugView.Width))
			m.debugView.GotoTop()
		}
		return m, nil

	case shineTickMsg:
		if m.shineDone {
			return m, nil
		}
		m.shineTick++
		if m.shineTick > shineTotalTicks {
			// Sweep complete: render once more in static mode and stop.
			m.shineCol = -1
			m.shineDone = true
			m.replaceBanner()
			m.setConversationContent()
			return m, nil
		}
		// Map tick → shineCol through easeInOutCubic so the streak
		// glides in, accelerates across the wordmark, and decelerates
		// as it exits. Range spans the full width plus a margin on
		// each side so the shine is fully off-screen at the endpoints.
		progress := float64(m.shineTick) / float64(shineTotalTicks)
		eased := easeInOutCubic(progress)
		m.shineCol = int(eased*float64(BigBannerWidth+shineEdgePad*2)) - shineEdgePad
		m.replaceBanner()
		m.setConversationContent()
		if m.followBottom {
			m.viewport.GotoBottom()
		}
		return m, shineTickCmd()

	case spinner.TickMsg:
		// Keep ticking while the agent is mid-call, waiting on approval, the
		// shutdown summary is running, or MCP is still connecting in the
		// background. Dropping the tick in stateAwaitingApproval would kill
		// the self-perpetuating loop and freeze the spinner for the rest of
		// the turn even after the state returns to running.
		if m.state != stateRunning && m.state != stateAwaitingApproval &&
			m.state != stateSummarizing && !m.mcpLoading {
			return m, nil
		}
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return m, cmd
	}

	// Forward unhandled events to the viewport (scroll keys/mouse) and the
	// textarea (cursor blink and clipboard paste results).
	var vpCmd, inputCmd tea.Cmd
	m.viewport, vpCmd = m.viewport.Update(msg)
	m.followBottom = m.viewport.AtBottom()
	m.input, inputCmd = m.input.Update(msg)
	m.syncInputHeight()
	return m, tea.Batch(vpCmd, inputCmd)
}

// renderSubmittedPrompt formats a (possibly multi-line) prompt as a distinct
// block in scrollback: every display line (including wrapped continuations)
// gets the cyan accent bar, so a turn boundary is visible at a glance.
func renderSubmittedPrompt(text string, width int) string {
	if width <= 0 {
		width = 80
	}
	textWidth := width - 2 // room for the "▌ " bar
	if textWidth < 10 {
		textWidth = 10
	}
	wrap := lipgloss.NewStyle().Width(textWidth)
	var sb strings.Builder
	for _, raw := range strings.Split(text, "\n") {
		line := raw
		if line != "" {
			line = wrap.Render(line)
		}
		for _, wrapped := range strings.Split(line, "\n") {
			sb.WriteString(promptMarkerStyle.Render("▌ "))
			sb.WriteString(promptTextStyle.Render(wrapped))
			sb.WriteString("\n")
		}
	}
	return sb.String()
}

func (m harness) updateInput(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if msg.Paste && msg.Type == tea.KeyRunes {
		msg.Runes = []rune(rewritePastedImages(string(msg.Runes)))
	}
	switch msg.Type {
	case tea.KeyEnter:
		// alt-enter is the newline fallback; let it fall through to the
		// textarea's InsertNewline binding instead of submitting.
		if msg.Alt {
			break
		}
		if m.state != stateIdle {
			return m, nil
		}
		text := strings.TrimSpace(m.input.Value())
		if text == "" {
			return m, nil
		}
		// The user-facing echo and history keep the raw @path tokens; the
		// model sees a marker block with file/directory annotations instead.
		runText := text
		// Echo the prompt into scrollback so the user can scan back through
		// the conversation. A timestamped divider above each turn gives an
		// obvious "this is a new prompt" marker — without it, tool log
		// lines and assistant text all run together visually.
		//
		// Slash commands skip the echo: their output either opens in the
		// result modal or is a self-describing inline ack, so echoing the
		// command line would only add clutter to the conversation.
		if !strings.HasPrefix(text, "/") {
			runText = expandMentions(text)
			m.output.WriteString("\n" + renderTurnHeader(m.viewport.Width) + "\n")
			m.output.WriteString(renderSubmittedPrompt(text, m.viewport.Width) + "\n")
			m.setConversationContent()
			m.viewport.GotoBottom()
			m.followBottom = true
		}
		m.closeSlash()
		m.closeMention()
		m.input.SetValue("")
		m.rememberInput(text)
		m.state = stateRunning
		ctx, cancel := context.WithCancel(context.Background())
		m.runCancel = cancel
		m.runCancelled = false
		// Kick the spinner alongside the agent run so it animates while
		// we wait. The TickMsg handler self-perpetuates while running.
		return m, tea.Batch(m.runOnce(ctx, runText), m.spinner.Tick)

	case tea.KeyCtrlC, tea.KeyCtrlD:
		// Both quit keys run the shutdown summary when the agent is idle.
		// beginShutdown is the gate: it falls back to an immediate quit while
		// a turn is in flight (summarizing a live message slice would race)
		// and a second ctrl-c/ctrl-d skips a summary already running. People
		// reach for ctrl-c out of habit; it shouldn't silently drop memory.
		return m.beginShutdown(false)

	case tea.KeyCtrlP:
		m.closeSlash()
		m.closeMention()
		return m.historyBack()

	case tea.KeyCtrlN:
		m.closeSlash()
		m.closeMention()
		return m.historyForward()

	case tea.KeyPgUp, tea.KeyPgDown, tea.KeyHome, tea.KeyEnd:
		var cmd tea.Cmd
		m.viewport, cmd = m.viewport.Update(msg)
		m.followBottom = m.viewport.AtBottom()
		return m, cmd
	}

	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	m.refreshSlash()
	m.refreshMention()
	return m, cmd
}

func (m harness) updateApproval(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	// When the approval includes a diff/detail, forward scroll keys to the
	// modal viewport so the user can browse long diffs. y/n still resolves.
	if m.approvalDetail != "" {
		switch msg.Type {
		case tea.KeyPgUp, tea.KeyPgDown, tea.KeyHome, tea.KeyEnd, tea.KeyUp, tea.KeyDown:
			var cmd tea.Cmd
			m.debugView, cmd = m.debugView.Update(msg)
			return m, cmd
		}
	}

	var answer bool
	switch msg.String() {
	case "y", "Y":
		answer = true
	case "n", "N", "esc", "ctrl+c", "ctrl+d", "enter":
		answer = false
	default:
		return m, nil
	}
	// Echo the decision into scrollback so the user can see what they answered.
	verdict := "denied"
	if answer {
		verdict = "approved"
	}
	m.output.WriteString(Dimmed(fmt.Sprintf("  ↳ %s", verdict)) + "\n")
	m.setConversationContent()
	m.viewport.GotoBottom()

	if m.approvalReply != nil {
		m.approvalReply <- answer
		m.approvalReply = nil
	}
	m.approvalPrompt = ""
	m.approvalDetail = ""
	m.state = stateRunning
	// If the modal was up, layout needs to revert from modal-size to the
	// normal panel/viewport split before the next render.
	m.layout()
	return m, nil
}

// updateSessions handles keys while the /sessions picker modal is open.
// ↑/↓ (or j/k) move, enter resumes the selected session, esc cancels. Picking
// the already-active session just closes the modal.
func (m harness) updateSessions(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "ctrl+c":
		m.sessionsOpen = false
		m.layout()
		return m, nil
	case "up", "k":
		if m.sessionSel > 0 {
			m.sessionSel--
		}
		return m, nil
	case "down", "j":
		if m.sessionSel < len(m.sessionList)-1 {
			m.sessionSel++
		}
		return m, nil
	case "home", "g":
		m.sessionSel = 0
		return m, nil
	case "end", "G":
		if len(m.sessionList) > 0 {
			m.sessionSel = len(m.sessionList) - 1
		}
		return m, nil
	case "enter":
		if m.sessionBusy || m.sessionErr != nil || len(m.sessionList) == 0 {
			return m, nil
		}
		chosen := m.sessionList[m.sessionSel]
		active := ""
		if m.sessionHooks.ActiveID != nil {
			active = m.sessionHooks.ActiveID()
		}
		if chosen.ID == active {
			m.sessionsOpen = false
			m.layout()
			return m, nil
		}
		m.sessionsOpen = false
		m.sessionBusy = true
		m.layout()
		hooks := m.sessionHooks
		id := chosen.ID
		return m, func() tea.Msg {
			if hooks.Resume == nil {
				return sessionResumedMsg{err: errors.New("session resume is not wired up")}
			}
			sw, err := hooks.Resume(id)
			return sessionResumedMsg{sw: sw, err: err}
		}
	}
	return m, nil
}

// resetScrollback replaces everything below the banner with body. Used when
// resuming a session or starting a new one: the old conversation is no longer
// what the agent holds, so leaving it in scrollback would be misleading.
func (m *harness) resetScrollback(body string) {
	m.output.Reset()
	m.output.WriteString(m.banner)
	m.bannerEnd = m.output.Len()
	if body != "" {
		m.output.WriteString(body)
		if !strings.HasSuffix(body, "\n") {
			m.output.WriteString("\n")
		}
	}
	m.setConversationContent()
	m.viewport.GotoBottom()
	m.followBottom = true
}

// renderSnapshotTranscript renders a resumed session's full display
// transcript, including messages that were later compacted away and the
// compaction dividers/summaries between them.
func renderSnapshotTranscript(snap session.Snapshot, width int) string {
	entries := snap.Transcript
	if len(entries) == 0 {
		entries = messageEntries(snap.Messages)
	}
	return renderTranscriptEntries(entries, snap.TurnUsages, width)
}

// renderLoadedTranscript is the message-only path used by tests and callers
// that do not have a full session transcript.
func renderLoadedTranscript(msgs []api.Message, turns []session.TurnUsage, width int) string {
	return renderTranscriptEntries(messageEntries(msgs), turns, width)
}

func messageEntries(msgs []api.Message) []session.TranscriptEntry {
	entries := make([]session.TranscriptEntry, 0, len(msgs))
	for i := range msgs {
		m := msgs[i]
		entries = append(entries, session.TranscriptEntry{Message: &m})
	}
	return entries
}

// renderTranscriptEntries renders the replayed live history into scrollback
// after a resume. User text gets the same accent-bar block and divider as live
// prompts, assistant text is shown plain, tool calls/results collapse to the
// same dim one-liners the live agent prints, and compaction entries render as
// a divider plus summary block.
func renderTranscriptEntries(entries []session.TranscriptEntry, turns []session.TurnUsage, width int) string {
	var sb strings.Builder
	turnUsageIdx := 0
	started := false
	pendingFooter := false
	writeTurnUsage := func() {
		pendingFooter = false
		if turnUsageIdx >= len(turns) {
			return
		}
		t := turns[turnUsageIdx]
		turnUsageIdx++
		cost := t.CostUSD
		if !t.CostKnown {
			cost = -1
		}
		if line := FormatUsageLine(t.Usage, cost); line != "" {
			sb.WriteString(Dimmed("  " + line))
			sb.WriteString("\n")
		}
	}
	for _, entry := range entries {
		if entry.Compaction != nil {
			// The messages before a compaction boundary form a completed
			// turn; its footer appeared before the divider live.
			if pendingFooter {
				writeTurnUsage()
				sb.WriteString("\n")
			}
			sb.WriteString(RenderCompaction(*entry.Compaction, width))
			continue
		}
		if entry.Message == nil {
			continue
		}
		msg := *entry.Message
		isTurnStart := msg.Role == api.RoleUser && !msg.HasToolResult()
		if isTurnStart {
			if started {
				if pendingFooter {
					writeTurnUsage()
				}
				sb.WriteString("\n")
			}
			sb.WriteString(renderTurnDivider(width))
			sb.WriteString("\n")
			started = true
			pendingFooter = true
		}
		switch msg.Role {
		case api.RoleUser:
			for _, b := range msg.Content {
				switch b.Type {
				case api.BlockText:
					if strings.TrimSpace(b.Text) != "" {
						sb.WriteString(renderSubmittedPrompt(b.Text, width))
						sb.WriteString("\n")
					}
				case api.BlockToolResult:
					sb.WriteString(Dimmed(api.FormatToolResult(b.ToolResult, b.IsError)))
					sb.WriteString("\n")
				}
			}
		case api.RoleAssistant:
			for _, b := range msg.Content {
				switch b.Type {
				case api.BlockText:
					if strings.TrimSpace(b.Text) != "" {
						sb.WriteString(b.Text)
						sb.WriteString("\n")
					}
				case api.BlockToolUse:
					sb.WriteString(Dimmed(api.FormatToolCall(b.ToolName, b.ToolInput)))
					sb.WriteString("\n")
				}
			}
		}
	}
	if started && pendingFooter {
		writeTurnUsage()
	}
	// Usage entries whose messages were compacted away still belong to the
	// session; render their footers at the end rather than dropping them.
	for turnUsageIdx < len(turns) {
		writeTurnUsage()
	}
	return sb.String()
}

func (m harness) runOnce(ctx context.Context, text string) tea.Cmd {
	return func() tea.Msg {
		err := m.runner(ctx, text)
		return agentDoneMsg{err: err}
	}
}

// beginShutdown starts the ShutdownFunc (if any) and switches the status
// line to a spinner. With no callback there is nothing to wait for, so it
// quits immediately. Quitting mid-turn skips the callback (force=false): the
// agent is still mutating its message slice, and summarizing it from a
// second goroutine would race. A turn the user abandoned isn't worth
// remembering. force=true is for /exit, where the "running" state is just
// the command dispatcher and no turn is in flight.
func (m harness) beginShutdown(force bool) (tea.Model, tea.Cmd) {
	if m.shutdown == nil {
		return m, tea.Quit
	}
	if m.state == stateSummarizing {
		// /exit sent twice must not start two summaries.
		return m, tea.Quit
	}
	if !force && m.state != stateIdle {
		return m, tea.Quit
	}
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	m.shutdownCancel = cancel
	m.state = stateSummarizing
	m.input.Blur()
	return m, tea.Batch(runShutdownCmd(ctx, m.shutdown), m.spinner.Tick)
}

func runShutdownCmd(ctx context.Context, fn ShutdownFunc) tea.Cmd {
	return func() tea.Msg {
		return shutdownDoneMsg{err: fn(ctx)}
	}
}

// historyBack moves one step into the past. The first press stashes the
// current text so historyForward can put it back — the same model as the
// standalone input loop in input.go.
func (m harness) historyBack() (tea.Model, tea.Cmd) {
	if len(m.history) == 0 {
		return m, nil
	}
	if m.histIdx == -1 {
		m.histDraft = m.input.Value()
		m.histIdx = 0
	} else if m.histIdx < len(m.history)-1 {
		m.histIdx++
	}
	m.input.SetValue(m.history[len(m.history)-1-m.histIdx])
	m.input.CursorEnd()
	return m, nil
}

// historyForward walks back toward the draft; at the newest entry it restores
// whatever was typed before navigation started.
func (m harness) historyForward() (tea.Model, tea.Cmd) {
	if m.histIdx == -1 {
		return m, nil
	}
	if m.histIdx == 0 {
		m.histIdx = -1
		m.input.SetValue(m.histDraft)
	} else {
		m.histIdx--
		m.input.SetValue(m.history[len(m.history)-1-m.histIdx])
	}
	m.input.CursorEnd()
	return m, nil
}

// rememberInput appends a submitted line to history. Consecutive duplicates
// are skipped so holding enter on the same prompt doesn't fill the file.
func (m *harness) rememberInput(text string) {
	m.histIdx = -1
	m.histDraft = ""
	if len(m.history) > 0 && m.history[len(m.history)-1] == text {
		return
	}
	m.history = append(m.history, text)
	appendHistory(text)
}

// syncInputHeight fits the textarea to its content (fixing the internal
// scroll offset when the row count changes) and re-runs layout when the box
// has grown or shrunk so the conversation viewport gives back (or reclaims)
// the rows.
func (m *harness) syncInputHeight() {
	before := m.input.Height()
	beforePopup := m.popupH
	fitTextarea(&m.input)
	if m.input.Height() != before || m.activePopupHeight() != beforePopup {
		m.layout()
		if m.followBottom {
			m.viewport.GotoBottom()
		}
	}
}

// activePopupHeight is the height of whichever input completion popup is
// open. The slash and mention pickers share the same slot under the input.
func (m harness) activePopupHeight() int {
	if m.slashOpen {
		return m.slashPopupHeight()
	}
	if m.mentionOpen {
		return m.mentionPopupHeight()
	}
	return 0
}

// layout recomputes viewport widths/heights from the current window size.
// In any modal state (debug detail OR approval-with-diff) the debug
// viewport is resized to fit the modal body; in every other state it
// goes back to the bottom-panel dimensions.
func (m *harness) layout() {
	m.input.SetWidth(max(m.width-6, 20))
	fitTextarea(&m.input)
	m.popupH = m.activePopupHeight()

	if m.inModal() {
		modalW, modalH := m.modalSize()
		// Inside: outer border (2 cols/rows) + horizontal padding (2 cols)
		// + 2 rows for title + separator.
		m.debugView.Width = max(modalW-4, 20)
		m.debugView.Height = max(modalH-4, 4)
		m.resultView.Width = max(modalW-4, 20)
		m.resultView.Height = max(modalH-4, 4)
		if m.pickerMode == pickerConnectKey {
			m.keyInput.Width = max(modalW-10, 10)
		}
		return
	}

	// spinner line (1) + box border (2) + textarea rows + popup + hint (1)
	inputHeight := 1 + 2 + m.input.Height() + m.activePopupHeight() + 1
	debugH := 0
	if debug.Enabled() {
		debugH = debugPanelHeight
	}
	m.viewport.Width = m.width
	m.viewport.Height = max(m.height-inputHeight-debugH, 3)
	m.debugView.Width = max(m.width-2, 20)
	m.debugView.Height = max(debugPanelHeight-2, 1)
}

// inModal reports whether the state should render a centered full-screen
// modal in place of the normal viewport+input layout: the sessions picker,
// the command-result view, the debug detail view, or approval-with-diff.
func (m *harness) inModal() bool {
	if m.sessionsOpen {
		return true
	}
	if m.pickerOpen {
		return true
	}
	if m.commandResultOpen {
		return true
	}
	if m.debugMode == debugDetail && debug.Enabled() {
		return true
	}
	if m.state == stateAwaitingApproval && m.approvalDetail != "" {
		return true
	}
	return false
}

// modalSize returns the outer width/height of the detail modal — capped so
// it doesn't get unreadably wide on big monitors, and clamped so small
// terminals still get something usable.
func (m *harness) modalSize() (int, int) {
	w := m.width - 4
	if w > debugModalMaxWidth {
		w = debugModalMaxWidth
	}
	if w < 30 {
		w = 30
	}
	h := m.height - 4
	if h > debugModalMaxHeight {
		h = debugModalMaxHeight
	}
	if h < debugModalMinHeight {
		h = debugModalMinHeight
	}
	return w, h
}

// renderCommandResult re-wraps the captured command output to the modal
// viewport width and starts at the top. Called when the modal opens and on
// terminal resize so long lines snap to the new width.
func (m *harness) renderCommandResult() {
	body := strings.TrimRight(m.commandResultBody, "\n")
	if w := m.resultView.Width; w > 0 {
		body = lipgloss.NewStyle().Width(w).Render(body)
	}
	m.resultView.SetContent(body)
	m.resultView.GotoTop()
}

// updateCommandResult handles keys while the command-result modal is open.
// esc/enter/q close it; everything else (arrows, j/k, pgup/pgdn, home/end)
// goes to the viewport so long dumps can be scrolled.
func (m harness) updateCommandResult(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "enter", "q", "ctrl+c":
		m.commandResultOpen = false
		m.commandResultTitle = ""
		m.commandResultBody = ""
		m.layout()
		return m, nil
	}
	var cmd tea.Cmd
	m.resultView, cmd = m.resultView.Update(msg)
	return m, cmd
}

// refreshDebugContent re-renders the debug ring into the debug viewport.
// Two modes:
//   - debugList: one line per event; the currently selected event (if any)
//     gets a background highlight. Auto-scrolls to the bottom when not
//     focused, follows the selection when focused.
//   - debugDetail: the selected event's full payload, scrollable.
//
// Cheap to call — Snapshot copies ~500 events at worst.
func (m *harness) refreshDebugContent() {
	if m.debugMode == debugDetail {
		m.renderDebugDetail()
		return
	}
	m.renderDebugList()
}

func (m *harness) renderDebugList() {
	events := debug.Snapshot()
	if len(events) == 0 {
		m.debugView.SetContent(Dimmed("(no debug events yet)"))
		return
	}
	selIdx := -1
	var sb strings.Builder
	for i, e := range events {
		line := formatDebugEvent(e)
		if m.debugFocus && e.ID == m.debugSelected {
			line = selectedLineStyle.Render(line)
			selIdx = i
		}
		sb.WriteString(line)
		sb.WriteString("\n")
	}
	m.debugView.SetContent(sb.String())
	if m.debugFocus && selIdx >= 0 {
		// Keep the selection roughly centered in the viewport so up/down
		// navigation feels stable.
		offset := selIdx - m.debugView.Height/2
		if offset < 0 {
			offset = 0
		}
		m.debugView.SetYOffset(offset)
	} else {
		m.debugView.GotoBottom()
	}
}

func (m *harness) renderDebugDetail() {
	e, ok := debug.FindByID(m.debugSelected)
	if !ok {
		m.debugView.SetContent(Dimmed(fmt.Sprintf("(event #%d is not in the ring anymore)", m.debugSelected)))
		return
	}
	body := e.Payload
	if body == "" {
		body = Dimmed("(no payload for this event)")
		m.debugView.SetContent(body)
		m.debugView.GotoTop()
		return
	}
	// Syntax-highlight JSON payloads and wrap long lines to the viewport
	// width so values, URLs, and no-break tool output snap into the modal
	// instead of spilling off the right edge. The modal's title bar is
	// rendered by viewDebugModal itself — viewport content is only the
	// payload.
	m.debugView.SetContent(HighlightPayload(body, m.debugView.Width))
	m.debugView.GotoTop()
}

// toggleDebugFocus flips focus between the input box and the debug panel.
// On the first focus, picks the latest event as the selection so ↑/↓ has a
// starting point.
func (m harness) toggleDebugFocus() tea.Model {
	m.debugFocus = !m.debugFocus
	if m.debugFocus {
		m.input.Blur()
		if m.debugSelected == 0 {
			events := debug.Snapshot()
			if len(events) > 0 {
				m.debugSelected = events[len(events)-1].ID
			}
		}
	} else {
		m.input.Focus()
	}
	// Always back to list mode on a focus change — Tab is a "reset" so the
	// user never gets stuck inside the modal after pressing it.
	m.debugMode = debugList
	m.layout()
	m.refreshDebugContent()
	return m
}

// updateDebugFocus is the key handler used while the debug panel is focused.
// It owns ↑/↓ navigation, Enter to drill in, Esc to back out, and forwards
// scroll keys to the viewport so PgUp/PgDn still work inside long payloads.
func (m harness) updateDebugFocus(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyCtrlD, tea.KeyCtrlC:
		return m, tea.Quit

	case tea.KeyEsc:
		if m.debugMode == debugDetail {
			m.debugMode = debugList
			m.layout()
			m.refreshDebugContent()
			return m, nil
		}
		m.debugFocus = false
		m.input.Focus()
		m.refreshDebugContent()
		return m, nil

	case tea.KeyEnter:
		if m.debugMode == debugList && m.debugSelected != 0 {
			m.debugMode = debugDetail
			m.layout()
			m.refreshDebugContent()
		}
		return m, nil

	case tea.KeyUp:
		if m.debugMode == debugList {
			m.moveSelection(-1)
			m.refreshDebugContent()
			return m, nil
		}

	case tea.KeyDown:
		if m.debugMode == debugList {
			m.moveSelection(+1)
			m.refreshDebugContent()
			return m, nil
		}

	case tea.KeyLeft, tea.KeyRight:
		// In detail mode, ←/→ jumps to the paired event (request ↔ response)
		// so the user can flip between halves of an exchange without backing
		// out to the list. In list mode these aren't bound to anything.
		if m.debugMode == debugDetail {
			if p, ok := debug.Pair(m.debugSelected); ok {
				m.debugSelected = p.ID
				m.refreshDebugContent()
			}
			return m, nil
		}

	case tea.KeyHome:
		if m.debugMode == debugList {
			if events := debug.Snapshot(); len(events) > 0 {
				m.debugSelected = events[0].ID
				m.refreshDebugContent()
			}
			return m, nil
		}

	case tea.KeyEnd:
		if m.debugMode == debugList {
			if events := debug.Snapshot(); len(events) > 0 {
				m.debugSelected = events[len(events)-1].ID
				m.refreshDebugContent()
			}
			return m, nil
		}
	}

	// Anything else (PgUp/PgDn, mouse wheel) feeds the viewport so the user
	// can scroll within a long detail payload or list.
	var cmd tea.Cmd
	m.debugView, cmd = m.debugView.Update(msg)
	return m, cmd
}

// moveSelection walks the snapshot to find the current selection, then
// shifts it by delta (clamped). The snapshot is small (≤500) so a linear
// scan is fine; the alternative is tracking an index that drifts as the
// ring rolls.
func (m *harness) moveSelection(delta int) {
	events := debug.Snapshot()
	if len(events) == 0 {
		return
	}
	idx := len(events) - 1 // default to latest if current selection is gone
	for i, e := range events {
		if e.ID == m.debugSelected {
			idx = i
			break
		}
	}
	idx += delta
	if idx < 0 {
		idx = 0
	}
	if idx >= len(events) {
		idx = len(events) - 1
	}
	m.debugSelected = events[idx].ID
}

// mouseSelect maps a left-click Y coordinate onto the debug panel and, if it
// lands on an event row, focuses the panel and selects that event.
func (m harness) mouseSelect(msg tea.MouseMsg) tea.Model {
	// Compute the y-range of the debug panel inside the alt-screen.
	debugTop := m.viewport.Height + 1                // +1 for the panel's top border row
	debugBottom := debugTop + (debugPanelHeight - 2) // -2 for top+bottom border
	if msg.Y < debugTop || msg.Y >= debugBottom {
		return m
	}
	row := msg.Y - debugTop + m.debugView.YOffset
	events := debug.Snapshot()
	if row < 0 || row >= len(events) {
		return m
	}
	if !m.debugFocus {
		m.input.Blur()
		m.debugFocus = true
	}
	m.debugSelected = events[row].ID
	// One click selects; pressing Enter (or another click in v2) drills in.
	m.debugMode = debugList
	m.refreshDebugContent()
	return m
}

// formatDebugEvent renders one event as a single line, color-coded by level
// and source. The leading `#<id>` is what the user passes to /debug show.
// A trailing dot marks events that have an inspectable payload.
func formatDebugEvent(e debug.Event) string {
	id := fmt.Sprintf("#%-4d", e.ID)
	ts := e.Time.Format("15:04:05.000")
	source := fmt.Sprintf("%-10s", e.Source)
	switch e.Source {
	case "provider":
		source = lipgloss.NewStyle().Foreground(lipgloss.Color("36")).Render(source)
	case "tool":
		source = lipgloss.NewStyle().Foreground(lipgloss.Color("114")).Render(source)
	case "compact":
		source = lipgloss.NewStyle().Foreground(lipgloss.Color("220")).Render(source)
	default:
		if strings.HasPrefix(e.Source, "tool/") {
			source = lipgloss.NewStyle().Foreground(lipgloss.Color("141")).Render(source)
		}
	}
	msg := e.Message
	switch e.Level {
	case debug.LevelError:
		msg = lipgloss.NewStyle().Foreground(lipgloss.Color("203")).Render(msg)
	case debug.LevelWarn:
		msg = lipgloss.NewStyle().Foreground(lipgloss.Color("214")).Render(msg)
	}
	marker := " "
	if e.Payload != "" {
		marker = lipgloss.NewStyle().Foreground(lipgloss.Color("245")).Render("•")
	}
	line := Dimmed(id) + " " + Dimmed(ts) + " " + marker + " " + source + " " + msg
	// A response carries its CorrelatedID; surface it inline so the user
	// can read the conversation flow without entering detail mode.
	if e.CorrelatedID != 0 {
		line += " " + lipgloss.NewStyle().Foreground(lipgloss.Color("141")).Render(
			fmt.Sprintf("↩ #%d", e.CorrelatedID))
	}
	return line
}

// ── view ──────────────────────────────────────────────────────────────────

// promptMarkerStyle and promptTextStyle echo the user's submitted prompt in
// scrollback as a cyan-barred block that stands out against dimmed [tool]
// logs and the spinner's status line.
var promptMarkerStyle = lipgloss.NewStyle().
	Foreground(lipgloss.Color("36")).Bold(true)

var promptTextStyle = lipgloss.NewStyle().
	Foreground(lipgloss.Color("253")).Bold(true)

// turnDividerStyle and turnTimestampStyle render the "── 15:23:45 ──"
// header that sits above each user prompt and serves as a visual turn
// boundary in the scrollback.
var turnDividerStyle = lipgloss.NewStyle().
	Foreground(lipgloss.Color("240"))

var turnTimestampStyle = lipgloss.NewStyle().
	Foreground(lipgloss.Color("245")).Bold(true)

// replaceBanner regenerates the banner with the current shine column and
// splices it into place inside m.output. Anything written after the banner
// (the user's first prompt, agent output, etc.) is preserved — replaceBanner
// only rewrites the leading byte range that bannerEnd points at. Width
// comes from m.bannerWidth (captured before the stdout redirect) rather
// than a fresh TermWidth() call.
func (m *harness) replaceBanner() {
	post := ""
	full := m.output.String()
	if m.bannerEnd > 0 && m.bannerEnd <= len(full) {
		post = full[m.bannerEnd:]
	}
	animated := AnimatedBanner(m.bannerWidth, m.shineCol)
	m.output.Reset()
	m.output.WriteString(animated)
	m.bannerEnd = m.output.Len()
	m.output.WriteString(post)
}

// setConversationContent pushes the current scrollback buffer into the
// viewport, wrapping it to the viewport's width first so long lines
// (file output, JSON in errors, etc.) snap to the panel instead of
// trailing off the right edge. The wrap is ANSI-aware via lipgloss, so
// turn dividers, tool logs, and the styled ❯ prompt keep their colors
// after the linebreak.
//
// The banner portion is special-cased: it's already sized correctly and
// uses dense per-cell ANSI escapes for the shine animation, which lipgloss
// can collapse during its wrap pass. We pass the banner through unchanged
// and only wrap what comes after it.
func (m *harness) setConversationContent() {
	w := m.viewport.Width
	content := m.output.String()
	if w <= 0 {
		m.viewport.SetContent(content)
		return
	}
	if m.bannerEnd > 0 && m.bannerEnd <= len(content) {
		banner := content[:m.bannerEnd]
		rest := content[m.bannerEnd:]
		if rest != "" {
			rest = lipgloss.NewStyle().Width(w).Render(rest)
		}
		m.viewport.SetContent(banner + rest)
		return
	}
	m.viewport.SetContent(lipgloss.NewStyle().Width(w).Render(content))
}

// renderTurnDivider returns a plain full-width divider used when replaying a
// saved transcript, where no submission timestamp is available.
func renderTurnDivider(width int) string {
	if width < 24 {
		width = 80
	}
	return turnDividerStyle.Render(strings.Repeat("─", width))
}

// renderTurnHeader returns a "── 15:23:45 ─────────…" divider sized to
// width. Called when the user submits a new prompt so each turn has an
// unmistakable boundary in the scrollback.
func renderTurnHeader(width int) string {
	if width < 24 {
		width = 80
	}
	leftSep := "── "
	label := " " + time.Now().Format("15:04:05") + " "
	// lipgloss.Width handles wide characters / ANSI sanely.
	used := lipgloss.Width(leftSep) + lipgloss.Width(label)
	tail := width - used
	if tail < 3 {
		tail = 3
	}
	return turnDividerStyle.Render(leftSep) +
		turnTimestampStyle.Render(label) +
		turnDividerStyle.Render(strings.Repeat("─", tail))
}

var debugBoxStyle = lipgloss.NewStyle().
	Border(lipgloss.NormalBorder()).
	BorderForeground(lipgloss.Color("240")).
	Padding(0, 1)

var debugBoxFocusedStyle = debugBoxStyle.
	BorderForeground(lipgloss.Color("36"))

var selectedLineStyle = lipgloss.NewStyle().
	Background(lipgloss.Color("237"))

func (m harness) View() string {
	if m.sessionsOpen {
		return m.viewSessionsModal()
	}
	if m.pickerOpen {
		return m.viewPickerModal()
	}
	if m.commandResultOpen {
		return m.viewCommandResultModal()
	}
	if m.state == stateAwaitingApproval && m.approvalDetail != "" {
		return m.viewApprovalModal()
	}
	if m.debugMode == debugDetail && debug.Enabled() {
		return m.viewDebugModal()
	}
	parts := []string{m.viewport.View()}
	if debug.Enabled() {
		boxStyle := debugBoxStyle
		if m.debugFocus {
			boxStyle = debugBoxFocusedStyle
		}
		parts = append(parts, boxStyle.Width(max(m.width-2, 20)).Render(m.debugView.View()))
	}
	parts = append(parts, m.inputArea())
	return lipgloss.JoinVertical(lipgloss.Left, parts...)
}

// viewCommandResultModal renders a slash command's captured output in a
// centered, scrollable modal. Same chrome as the debug detail modal; the
// title is the command line that produced the output.
func (m harness) viewCommandResultModal() string {
	modalW, modalH := m.modalSize()

	titleStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("36")).Bold(true)
	sep := lipgloss.NewStyle().Foreground(lipgloss.Color("240")).
		Render(strings.Repeat("─", max(modalW-4, 1)))

	inner := titleStyle.Render(m.commandResultTitle) + "\n" + sep + "\n" + m.resultView.View()

	modal := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("36")).
		Padding(0, 1).
		Width(modalW).
		Height(modalH).
		Render(inner)

	hint := Dimmed("  esc / enter: close · ↑/↓ or j/k: scroll · pgup/pgdn: page · home/end: top/bottom")
	modalLine := lipgloss.PlaceHorizontal(m.width, lipgloss.Center, modal)
	hintLine := lipgloss.PlaceHorizontal(m.width, lipgloss.Center, hint)
	content := modalLine + "\n" + hintLine

	pad := (m.height - lipgloss.Height(content)) / 2
	if pad < 0 {
		pad = 0
	}
	return strings.Repeat("\n", pad) + content
}

// viewApprovalModal renders the full-screen modal that takes over while
// the user is reviewing a write_file proposal. Same shape as the debug
// modal but with a yellow border so it's unmistakably a "you need to
// decide" state, and a different hint line (y/n instead of esc/tab).
func (m harness) viewApprovalModal() string {
	modalW, modalH := m.modalSize()

	titleStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("220")).Bold(true)
	sep := lipgloss.NewStyle().Foreground(lipgloss.Color("240")).
		Render(strings.Repeat("─", max(modalW-4, 1)))

	inner := titleStyle.Render(m.approvalPrompt) + "\n" + sep + "\n" + m.debugView.View()

	modal := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("220")).
		Padding(0, 1).
		Width(modalW).
		Height(modalH).
		Render(inner)

	hint := Dimmed("  y: approve · n / esc: deny · pgup/pgdn / ↑↓: scroll")
	modalLine := lipgloss.PlaceHorizontal(m.width, lipgloss.Center, modal)
	hintLine := lipgloss.PlaceHorizontal(m.width, lipgloss.Center, hint)
	content := modalLine + "\n" + hintLine

	pad := (m.height - lipgloss.Height(content)) / 2
	if pad < 0 {
		pad = 0
	}
	return strings.Repeat("\n", pad) + content
}

// viewDebugModal renders the full-screen modal that takes over while the
// user is inspecting one event. The conversation viewport and input box are
// hidden — Esc returns to the panel, Tab goes straight back to the input.
func (m harness) viewDebugModal() string {
	modalW, modalH := m.modalSize()

	var titleText, pairHint string
	hasPair := false
	if e, ok := debug.FindByID(m.debugSelected); ok {
		titleText = fmt.Sprintf("#%d  %s  %s  %s",
			e.ID,
			e.Time.Format("15:04:05.000"),
			e.Source,
			e.Message)
		if p, pok := debug.Pair(e.ID); pok {
			hasPair = true
			arrow := "→ response"
			if e.CorrelatedID != 0 {
				arrow = "← request"
			}
			pairHint = fmt.Sprintf("   %s #%d", arrow, p.ID)
		}
	} else {
		titleText = fmt.Sprintf("#%d  (event no longer in the ring)", m.debugSelected)
	}

	titleStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("36")).Bold(true)
	pairStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("141")).Bold(true)
	sep := lipgloss.NewStyle().Foreground(lipgloss.Color("240")).
		Render(strings.Repeat("─", max(modalW-4, 1)))

	titleLine := titleStyle.Render(titleText)
	if pairHint != "" {
		titleLine += pairStyle.Render(pairHint)
	}
	inner := titleLine + "\n" + sep + "\n" + m.debugView.View()

	modal := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("36")).
		Padding(0, 1).
		Width(modalW).
		Height(modalH).
		Render(inner)

	hintText := "  esc: close · pgup/pgdn: scroll · home/end: top/bottom · tab: input"
	if hasPair {
		hintText += " · ←/→: jump to pair"
	}
	hint := Dimmed(hintText)

	modalLine := lipgloss.PlaceHorizontal(m.width, lipgloss.Center, modal)
	hintLine := lipgloss.PlaceHorizontal(m.width, lipgloss.Center, hint)
	content := modalLine + "\n" + hintLine

	// Vertically center the modal in the alt-screen so it feels overlaid.
	pad := (m.height - lipgloss.Height(content)) / 2
	if pad < 0 {
		pad = 0
	}
	return strings.Repeat("\n", pad) + content
}

// viewSessionsModal renders the /sessions picker: a centered full-screen
// modal listing saved sessions, newest first, with the currently active one
// marked ●. The list window scrolls to keep the selection visible.
func (m harness) viewSessionsModal() string {
	modalW, modalH := m.modalSize()

	titleStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("36")).Bold(true)
	sep := lipgloss.NewStyle().Foreground(lipgloss.Color("240")).
		Render(strings.Repeat("─", max(modalW-4, 1)))

	activeID := ""
	if m.sessionHooks.ActiveID != nil {
		activeID = m.sessionHooks.ActiveID()
	}

	bodyRows := max(modalH-4, 1)
	var body strings.Builder
	switch {
	case m.sessionBusy && len(m.sessionList) == 0:
		body.WriteString(Dimmed(" loading sessions…"))
	case m.sessionErr != nil:
		body.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color("203")).
			Render(" " + m.sessionErr.Error()))
	case len(m.sessionList) == 0:
		body.WriteString(Dimmed(" no saved sessions yet — send a message, then come back"))
	default:
		start := 0
		if m.sessionSel >= bodyRows {
			start = m.sessionSel - bodyRows + 1
		}
		for i := start; i < len(m.sessionList) && i < start+bodyRows; i++ {
			row := formatSessionRow(m.sessionList[i], m.sessionList[i].ID == activeID, modalW-6)
			if i == m.sessionSel {
				row = selectedLineStyle.Render(row)
			}
			body.WriteString(row)
			body.WriteString("\n")
		}
	}

	inner := titleStyle.Render(" sessions") + "\n" + sep + "\n" + body.String()
	modal := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("36")).
		Padding(0, 1).
		Width(modalW).
		Height(modalH).
		Render(inner)

	hint := Dimmed("  ↑/↓ or j/k: select · enter: resume · esc: cancel")
	modalLine := lipgloss.PlaceHorizontal(m.width, lipgloss.Center, modal)
	hintLine := lipgloss.PlaceHorizontal(m.width, lipgloss.Center, hint)
	content := modalLine + "\n" + hintLine

	pad := (m.height - lipgloss.Height(content)) / 2
	if pad < 0 {
		pad = 0
	}
	return strings.Repeat("\n", pad) + content
}

// formatSessionRow renders one picker row to fit contentW columns: marker,
// title, then dim metadata (message count, provider/model, relative time).
func formatSessionRow(s session.Summary, current bool, contentW int) string {
	marker := "  "
	if current {
		marker = "● "
	}
	meta := session.FormatSummaryLine(s)
	if rel := formatRelativeTime(s.UpdatedAt); rel != "" {
		meta += " · " + rel
	}
	avail := contentW - lipgloss.Width(marker) - lipgloss.Width(meta) - 2
	if avail < 10 {
		meta = ""
		avail = contentW - lipgloss.Width(marker)
	}
	title := truncateRunes(s.Title, avail)
	row := marker + title
	if meta != "" {
		pad := max(avail-lipgloss.Width(title), 1)
		row += strings.Repeat(" ", pad) + Dimmed(meta)
	}
	return row
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes < 1 {
		return ""
	}
	if r := []rune(s); len(r) > maxRunes {
		if maxRunes == 1 {
			return "…"
		}
		return string(r[:maxRunes-1]) + "…"
	}
	return s
}

func formatRelativeTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := time.Since(t)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return t.Format("Jan 2")
	}
}

// activeSubagentSummary returns a short string like " · research" or
// " · research ×2, codereview" when subagents are running. Empty otherwise.
// Tacked onto the spinner line so the user can see what's in flight.
func activeSubagentSummary() string {
	active := subagent.Active()
	if len(active) == 0 {
		return ""
	}
	parts := make([]string, 0, len(active))
	for name, n := range active {
		if n == 1 {
			parts = append(parts, name)
		} else {
			parts = append(parts, fmt.Sprintf("%s ×%d", name, n))
		}
	}
	return " · " + strings.Join(parts, ", ")
}

func (m harness) inputArea() string {
	w := m.width - 2
	if w < 20 {
		w = 20
	}
	if m.state == stateAwaitingApproval {
		prompt := lipgloss.NewStyle().Foreground(lipgloss.Color("220")).Bold(true).Render(" ? ")
		box := lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("220")).
			Padding(0, 1).
			Width(w).
			Render(prompt + m.approvalPrompt + Dimmed(" (y/n)"))
		hint := Dimmed("  y: yes · n / esc / enter: no")
		return box + "\n" + hint
	}

	inputBorder := lipgloss.Color("36")
	if m.debugFocus {
		// Dim the input border when the debug panel has focus so it's
		// obvious where keystrokes are going.
		inputBorder = lipgloss.Color("240")
	}
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(inputBorder).
		Padding(0, 1).
		Width(w).
		Render(m.input.View())
	popup := ""
	if m.slashOpen {
		popup = "\n" + m.slashPopup()
	} else if m.mentionOpen {
		popup = "\n" + m.mentionPopup()
	}
	hint := Dimmed(m.hintText())

	// One line above the input box is always reserved. Priority order:
	//   running agent → spinner + thinking message
	//   MCP loading   → spinner + "connecting MCP…" while servers connect
	//   idle          → token-usage summary, if any
	statusLeft := ""
	switch {
	case m.state == stateRunning:
		if m.runCancelled {
			statusLeft = "  " + m.spinner.View() + " " + Dimmed("cancelling...")
		} else {
			statusLeft = "  " + m.spinner.View() + " " + Dimmed("thinking... · esc: cancel"+activeSubagentSummary())
		}
	case m.state == stateSummarizing:
		statusLeft = "  " + m.spinner.View() + " " + Dimmed("summarizing session... (ctrl-c to skip)")
	case m.mcpLoading:
		statusLeft = "  " + m.spinner.View() + " " + Dimmed(m.mcpStatusText())
	case m.state == stateIdle:
		statusLeft = "  " + Dimmed(m.idleStatus())
	}
	statusLine := m.composeStatusLine(statusLeft)
	return statusLine + "\n" + box + popup + "\n" + hint
}

const statusRightMargin = 2

// composeStatusLine right-aligns the workspace label on the status line.
// When space is tight the label yields first (compacted path, then branch,
// then hidden) so the left status text never shifts or wraps.
func (m harness) composeStatusLine(left string) string {
	minGap := 2
	avail := m.width - lipgloss.Width(left) - minGap - statusRightMargin
	right := m.locationLabelFor(avail)
	if right == "" {
		return left
	}
	gap := m.width - lipgloss.Width(left) - lipgloss.Width(right) - statusRightMargin
	if gap < 0 {
		return left
	}
	return left + strings.Repeat(" ", gap) + right + strings.Repeat(" ", statusRightMargin)
}

// locationLabelFor picks the most detailed workspace label that fits in
// avail columns: full path + branch → compact path + branch → compact path.
func (m harness) locationLabelFor(avail int) string {
	if avail <= 0 || m.location.Cwd == "" {
		return ""
	}
	candidates := []string{m.location.label(false), m.location.label(true)}
	if cp := m.location.compactPath(); cp != "" {
		candidates = append(candidates, Dimmed(cp))
	}
	for _, c := range candidates {
		if c != "" && lipgloss.Width(c) <= avail {
			return c
		}
	}
	return ""
}

// mcpStatusText formats the loading line shown next to the spinner while
// background MCP servers are being connected. Empty when nothing's in
// flight (the View() switch checks mcpLoading before calling).
func (m harness) mcpStatusText() string {
	var msg string
	if m.mcpCurrent != "" {
		msg = fmt.Sprintf("connecting MCP: %s (%d/%d)", m.mcpCurrent, m.mcpDone+1, m.mcpTotal)
	} else if m.mcpDone < m.mcpTotal {
		msg = fmt.Sprintf("connecting MCP (%d/%d)", m.mcpDone, m.mcpTotal)
	} else {
		msg = fmt.Sprintf("MCP ready (%d server%s)", m.mcpDone-m.mcpFailed, plural(m.mcpDone-m.mcpFailed))
	}
	if m.mcpFailed > 0 {
		msg += fmt.Sprintf(" · %d failed", m.mcpFailed)
	}
	return msg
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// hintText returns the keymap hint shown under the input box. Changes with
// the active focus so the user always sees which keys are live.
func (m harness) hintText() string {
	if m.slashOpen {
		return "  ↑/↓: select · tab/enter: complete · esc: close"
	}
	if m.mentionOpen {
		return "  ↑/↓: select · tab/enter: accept · esc: close"
	}
	if m.state == stateSummarizing {
		return "  quitting · ctrl-c/ctrl-d: skip summary and exit"
	}
	if m.debugFocus {
		if m.debugMode == debugDetail {
			return "  debug · esc: back · pgup/pgdn: scroll · tab: input · ctrl-d: exit"
		}
		return "  debug · ↑/↓ home/end: select · enter: detail · esc/tab: input · ctrl-d: exit"
	}
	if m.state == stateRunning {
		if m.runCancelled {
			return "  cancelling request... · ctrl-d: exit"
		}
		if debug.Enabled() {
			return "  esc: cancel · tab: debug panel · ctrl-d: exit"
		}
		return "  esc: cancel · ctrl-d: exit"
	}
	if debug.Enabled() {
		return "  enter: send · ctrl-j: newline · ctrl-p/n: history · tab: debug panel · pgup/pgdn: scroll · ctrl-d: exit"
	}
	return "  enter: send · ctrl-j: newline · ctrl-p/n: history · pgup/pgdn: scroll · ctrl-d: exit"
}

// idleStatus combines the permission-policy label and token usage for the
// idle status line, dropping whichever pieces are empty.
func (m harness) idleStatus() string {
	var parts []string
	if m.pickerHooks.KeyWarning != nil {
		if w := m.pickerHooks.KeyWarning(); w != "" {
			parts = append(parts, w)
		}
	}
	if m.policyFunc != nil {
		if name := m.policyFunc(); name != "" {
			parts = append(parts, "permission: "+name)
		}
	}
	if u := m.usageStatus(); u != "" {
		parts = append(parts, u)
	}
	return strings.Join(parts, " · ")
}

// usageStatus formats the session's cumulative token usage for the status
// line. Empty when no calls have been made or no UsageFunc was wired.
func (m harness) usageStatus() string {
	if m.usageFunc == nil {
		return ""
	}
	u, cost := m.usageFunc()
	if u.InputTokens == 0 && u.OutputTokens == 0 {
		return ""
	}
	return FormatUsageLine(u, cost)
}

// FormatUsageLine renders one compact usage summary for the status line and
// replayed session headers. Cache reads are labelled "in" (tokens served from
// the prompt cache) and cache writes "out"; a negative cost omits the dollar
// estimate (unknown pricing).
func FormatUsageLine(u api.Usage, cost float64) string {
	parts := []string{
		fmt.Sprintf("%s in", formatThousands(u.InputTokens)),
		fmt.Sprintf("%s out", formatThousands(u.OutputTokens)),
	}
	if u.CacheCreationTokens > 0 || u.CacheReadTokens > 0 {
		parts = append(parts, fmt.Sprintf("cache %s in/%s out",
			formatThousands(u.CacheReadTokens),
			formatThousands(u.CacheCreationTokens)))
	}
	if cost >= 0 {
		parts = append(parts, fmt.Sprintf("~$%.4f", cost))
	}
	return strings.Join(parts, " · ")
}

// formatThousands inserts thousands separators into a non-negative int.
// Mirrors the helper in commands.go; lives here too to avoid a UI → main
// dependency.
func formatThousands(n int) string {
	if n < 0 {
		return "-" + formatThousands(-n)
	}
	if n < 1000 {
		return fmt.Sprintf("%d", n)
	}
	return formatThousands(n/1000) + "," + fmt.Sprintf("%03d", n%1000)
}

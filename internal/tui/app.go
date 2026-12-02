// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package tui is dockmaster's bubbletea layer: one root App model, a map of
// views keyed by [style.ViewType], and the tuikit chrome around them.
//
// Views render and report intent; the App
// owns every mutation, which is what makes --readonly a single check
// rather than a flag threaded through nine views.
package tui

import (
	"context"
	"fmt"
	"log/slog"
	"net/netip"
	"os/exec"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/blairham/tuikit/chrome"
	"github.com/blairham/tuikit/loading"
	"github.com/blairham/tuikit/theme"
	"github.com/blairham/tuikit/viewfsm"

	"github.com/blairham/dockmaster/internal/config"
	"github.com/blairham/dockmaster/internal/docker"
	"github.com/blairham/dockmaster/internal/engines"
	"github.com/blairham/dockmaster/internal/scan"
	"github.com/blairham/dockmaster/internal/tui/style"
	"github.com/blairham/dockmaster/internal/tui/views"
)

const (
	// pollInterval is how often the active view auto-refreshes unless
	// config.yaml sets refreshRate. Three seconds rather than k9s's two:
	// `docker ps` against a VM-backed daemon (Colima, Rancher Desktop,
	// Docker Desktop) is measured in whole seconds, and views
	// single-flight their refreshes anyway.
	pollInterval = 3 * time.Second

	// splashDuration is how long the startup logo holds before the first
	// view takes over.
	splashDuration = 1500 * time.Millisecond

	// stopTimeout is the grace period handed to the daemon on stop and
	// restart, matching docker's own default.
	stopTimeout = 10
)

// tickMsg drives the periodic refresh.
type tickMsg time.Time

// splashDoneMsg fires when the splash duration elapses.
type splashDoneMsg struct{}

// logoLines is dockmaster's splash logo, in the figlet "Graffiti" font — the font
// k9s draws its own logo in, so the two read as the same family side by
// side. It is generated, not drawn: `figlet -f graffiti dockmaster` (or
// pyfiglet) reproduces it. Every line is padded to the same width so the
// block aligns. The header and the splash use the same art.
var logoLines = []string{
	`    .___             __                            __                `,
	`  __| _/____   ____ |  | __ _____ _____    _______/  |_  ___________ `,
	` / __ |/  _ \_/ ___\|  |/ //     \\__  \  /  ___/\   __\/ __ \_  __ \`,
	`/ /_/ (  <_> )  \___|    <|  Y Y  \/ __ \_\___ \  |  | \  ___/|  | \/`,
	`\____ |\____/ \___  >__|_ \__|_|  (____  /____  > |__|  \___  >__|   `,
	`     \/           \/     \/     \/     \/     \/            \/       `,
}

// dmLogo is the logo the header draws: DM, dockmaster's short name, in
// the same Graffiti font. The full name is 69 columns and the header only
// had room for it from 186; DM fits beside every column at k9s's widths.
// The splash keeps the full name (logoLines). `figlet -f graffiti DM`
// reproduces it; it is written as quoted strings because the art contains
// a backtick, which a raw string cannot.
var dmLogo = []string{
	"________      _____   ",
	"\\______ \\    /     \\  ",
	" |    |  \\  /  \\ /  \\ ",
	" |    `   \\/    Y    \\",
	"/_______  /\\____|__  /",
	"        \\/         \\/ ",
}

// loadingTips rotate beside the spinner. Index 0 doubles as the splash
// caption, so it has to be the one that is true at startup.
var loadingTips = []string{
	"Connecting to the Docker daemon...",
	"Reading the container list...",
	"Tip: press ? for the keymap",
	"Tip: <a> toggles stopped containers into the list",
	"Tip: <t> turns the CPU/MEM poll off — it costs one request per container",
	"A compose project is just a label: com.docker.compose.project",
	"Tip: </> filters; a leading ! negates the match",
	"Tip: <s> drops you into a shell inside the selected container",
	"Tip: <ctrl-d> removes; every destructive key asks first",
	"Tip: <:ctx> switches docker contexts without leaving dockmaster",
	"Dangling images are the ones no tag points at any more",
	"Tip: <f> pauses log follow so you can scroll back",
}

// pendingAction is a destructive action parked awaiting confirmation.
type pendingAction struct {
	action string
	param  string
}

// confirmAlt is a third answer to the confirm on screen: key runs action
// with param instead of the question's own — p's push to local (#120).
type confirmAlt struct {
	key    string
	action string
	param  string
}

// App is the root bubbletea model.
type App struct {
	client  *docker.Client
	viewMap map[style.ViewType]views.View
	// refresh is the auto-refresh interval (config refreshRate).
	refresh time.Duration
	// logTail and logShowTime configure new log views (config logger).
	logTail     int
	logShowTime bool
	logBuffer   int
	logSince    time.Duration
	liveRefresh bool
	aliases     map[string]string
	hotKeys     []HotKey
	plugins     []Plugin
	jumps       []Jump
	// requestTimeout is --request-timeout, carried onto each client a
	// context switch dials.
	requestTimeout time.Duration
	// thresholds survive a context switch, which rebuilds the views.
	thresholds    views.Thresholds
	dumpDir       string
	noExitOnCtrlC bool
	// keepStack is set while a keepHistory hotkey runs its command: a
	// view it switches to is pushed instead (switchView).
	keepStack     bool
	logWrap       bool
	logPaused     bool
	logFullscreen bool
	shell         string
	// hostShellImage is :hostshell's helper image; "" is the default.
	hostShellImage string
	// confirmAlt is the open confirm's other answer, nil for none.
	confirmAlt *confirmAlt
	// localRegistryName and localRegistryPort are config's localRegistry,
	// the container :registry up creates; zero values are the defaults.
	localRegistryName string
	localRegistryPort int
	noMouse           bool
	reload            func() (Reloaded, error)
	watchDir          string
	watchFP           string
	pendingFP         string
	// builder is the buildx builder :builds reads; "" is buildx's choice.
	builder string
	// applied is the config last read, so a reload changes a runtime
	// toggle only when its value in the file changed.
	applied         Options
	historyFile     string
	commandBar      *chrome.CommandBar
	filterBar       *chrome.FilterBar
	prompt          *chrome.Prompt
	confirm         *chrome.Modal
	promptDispatch  chrome.Dispatch
	confirmDispatch chrome.ModalDispatch
	filter          string
	errFlash        string
	flash           string
	// log is dockmaster's log file (#60); loggedFlash is the error flash
	// last written to it, so a flash is logged once however long it shows.
	log         *slog.Logger
	loggedFlash string
	version     string
	viewStack   []style.ViewType
	// history is the top-level views visited, for [ ] and -.
	history viewfsm.History
	// fullscreen hides header and crumbs for a log (F); preFullscreen
	// is what they were, to put back.
	fullscreen    bool
	preFullscreen [2]bool
	loader        loading.Model
	chrome        chrome.Chrome
	view          style.ViewType
	width         int
	height        int
	loading       bool
	// forwards are the port-forward helpers this session started; quitting
	// stops them.
	forwards []string
	// urlOpener opens a URL in the browser; tests replace it.
	urlOpener func(string) error
	// stopForward replaces the daemon call that stops a forward; tests only.
	stopForward func(context.Context, string) error
	// startForwardFn replaces the daemon call that starts a forward; tests
	// only, so no test ever runs a helper.
	startForwardFn func(context.Context, docker.Container, netip.Addr, int, int) (docker.PortForward, error)
	// forwardAddr is where a forward publishes (portForwardAddress);
	// invalid means loopback.
	forwardAddr netip.Addr
	// headerLogo is whether this frame's header carries the logo; see
	// shortcutGrid.
	headerLogo bool
	// composeRunner replaces the docker CLI for compose verbs; tests only.
	composeRunner docker.ComposeRunner
	// streamFn replaces running a streamed CLI command — a build — and
	// builderFn the buildx probe; tests only.
	streamFn docker.StreamFunc
	// historyRunner replaces running `docker buildx history`; tests only.
	historyRunner docker.HistoryRunner
	// builds are the builds started this session, running and recent
	// (#121): the app owns them, so leaving their output never stops one.
	builds []*views.Build
	// quitAsked is set while the quit confirm is up, so a second ctrl-c
	// answers it.
	quitAsked bool
	builderFn func(ctx context.Context, bin string) docker.Builder
	// buildxRun replaces the docker CLI for the builders view's buildx
	// verbs; tests only.
	buildxRun docker.CLIRunner
	// execProcess replaces tea.ExecProcess, which hands a child the
	// terminal; tests only.
	execProcess func(*exec.Cmd, tea.ExecCallback) tea.Cmd
	// execPipelineFn replaces tea.Exec for a plugin's pipeline; tests only.
	execPipelineFn func(tea.ExecCommand, tea.ExecCallback) tea.Cmd
	// pluginPending is the plugin whose inputs form is open, with the
	// variables of the row it was started on.
	pluginPending *pendingPlugin
	// sizedView, sizedW and sizedH record what the active view was last
	// sized to; see syncViewSize.
	sizedView    style.ViewType
	sizedW       int
	sizedH       int
	splashActive bool
	showHelp     bool
	readonly     bool
	logoless     bool
	statsOn      bool
	showAll      bool
	// startCommand is a non-view -c, run once by Init.
	startCommand string
	// globalTheme is the top-level skin's theme (ui.skin, DOCKMASTER_SKIN),
	// put back on leaving a context with a skin of its own (#55).
	globalTheme theme.Theme
	// lastViews is the top-level view last open on each docker context, by
	// name, kept in contextStateFile between runs.
	lastViews        map[string]string
	contextStateFile string
	// scans is the scan cache the VULN column reads and every scan writes
	// (#63); imageScans is config.yaml's imageScans as last applied.
	scans      *scan.Cache
	imageScans ImageScans
	// alerts is the alert watcher and what it raised this session (#109).
	alerts alertWatch
}

// Options configures a new App.
type Options struct {
	// Engines are the container runtimes detected on this machine (colima,
	// podman, Docker Desktop, ...); empty when there are none.
	Engines []engines.Provider
	// Notice is shown as an error flash on the first frame. main sets it
	// when the daemon did not answer and dockmaster started anyway.
	Notice   string
	Version  string
	ReadOnly bool
	ShowAll  bool
	NoStats  bool
	Logoless bool
	// Command is the view to open on, by palette name (-c). Empty means
	// containers. StartOnRuntimes wins over it.
	Command string
	// StartOnRuntimes opens on the runtimes view instead of containers: the
	// daemon is a stopped runtime's, and that view is where it starts.
	StartOnRuntimes bool
	// Splashless skips the startup splash.
	Splashless bool
	// Headless hides the whole header: info panel, shortcuts and logo.
	Headless bool
	// Crumbsless hides the breadcrumb footer.
	Crumbsless bool
	// RefreshRate is the auto-refresh interval; zero means pollInterval.
	RefreshRate time.Duration
	// LogTail is the backlog a log view opens with; zero means the view's
	// default. LogShowTime starts log views with timestamps on.
	LogTail     int
	LogShowTime bool
	// LogBuffer caps the lines a log view keeps (0: no cap); LogSince is
	// how far back one opens (0: the last LogTail lines).
	LogBuffer int
	LogSince  time.Duration
	// LiveRefresh refreshes inspect views on the tick.
	LiveRefresh bool
	// NoExitOnCtrlC makes ctrl-c a no-op; :q still quits.
	NoExitOnCtrlC bool
	// DumpDir replaces the state directory as where saves go and :sd looks.
	DumpDir string
	// LogWrap, LogPaused and LogFullscreen are how log views open:
	// wrapped, not following, fullscreen.
	LogWrap, LogPaused, LogFullscreen bool
	// NoMouse leaves mouse reporting off.
	NoMouse bool
	// Shell is the shell s opens in a container when it has it, before the
	// usual bash-then-sh.
	Shell string
	// ForwardAddress is where a port forward publishes (portForwardAddress);
	// the zero value is 127.0.0.1.
	ForwardAddress netip.Addr
	// HostShellImage is the privileged helper :hostshell runs (config's
	// hostShell.image); "" is config.DefaultHostShellImage.
	HostShellImage string
	// LocalRegistryName and LocalRegistryPort are config's localRegistry
	// (#120); zero values are the defaults.
	LocalRegistryName string
	LocalRegistryPort int
	// Builder is the buildx builder :builds reads (config's builder); ""
	// is buildx's own choice for the daemon.
	Builder string
	// Reload re-reads the config directory, for ui.reactive; nil turns
	// live reload off. WatchDir is the directory it watches.
	Reload   func() (Reloaded, error)
	WatchDir string
	// HistoryFile is where the command and filter bars' history is kept
	// between runs; "" keeps it for this run only.
	HistoryFile string
	// Aliases are the user's `:` command names (aliases.yaml), validated by
	// ValidateAliases.
	Aliases map[string]string
	// HotKeys are the user's hotkeys (hotkeys.yaml), validated by HotKeys.
	HotKeys []HotKey
	// Plugins are the user's plugins (plugins.yaml), validated by Plugins.
	Plugins []Plugin
	// Jumps are the user's jumps (jumps.yaml), validated by Jumps.
	Jumps []Jump
	// ColumnLayouts are the user's per-view columns (views.yaml), by view,
	// validated by ColumnLayouts. nil keeps every view's own.
	ColumnLayouts map[string]views.ColumnLayout
	// RequestTimeout overrides every daemon request's own deadline when
	// non-zero (--request-timeout).
	RequestTimeout time.Duration
	// Thresholds colour the containers view's CPU% and MEM; zero is k9s's
	// 70/90.
	Thresholds views.Thresholds
	// Logger is the log file (--log-file, --log-level); nil logs nothing.
	Logger *slog.Logger
	// Contexts are config.yaml's per-context settings (#55), by docker
	// context name: applied at startup and on every context switch.
	Contexts map[string]ContextSettings
	// ContextStateFile is where the view last open on each context is kept
	// between runs; "" keeps it for this run only.
	ContextStateFile string
	// ImageScans is config.yaml's imageScans (#63): the VULN column, the
	// cache's TTL and background scanning.
	ImageScans ImageScans
	// ScanCacheDir is where scan results are cached by image ID between
	// runs (<state>/scans); "" keeps them for this run only.
	ScanCacheDir string
	// ForceReadOnly is --readonly on the command line: read-only on every
	// context, whatever its readOnly says. ReadOnly is the top-level value.
	ForceReadOnly bool
	// CommandFromFlag says Command came from -c, which beats a context's
	// defaultView; from config.yaml's defaultView, the context's wins.
	CommandFromFlag bool
	// Alerts is config.yaml's alerts block (#109); a context's entry in
	// Contexts lays its own keys over it.
	Alerts config.Alerts
}

// ThresholdsFrom converts config.yaml's thresholds block for the views.
func ThresholdsFrom(t config.Thresholds) views.Thresholds {
	return views.Thresholds{
		CPUWarn: float64(t.CPU.Warn), CPUCritical: float64(t.CPU.Critical),
		MemWarn: float64(t.Memory.Warn), MemCritical: float64(t.Memory.Critical),
	}
}

// containersView builds the root view with the configured thresholds.
func containersView(client *docker.Client, opts Options) *views.ContainersView {
	v := views.NewContainersView(client, opts.ShowAll, !opts.NoStats)
	v.SetThresholds(opts.Thresholds)
	return v
}

// rootViews builds the top-level views for one daemon connection. The
// runtimes view is passed in: it lists VMs, not daemon objects, so it
// survives a context switch.
func rootViews(
	client *docker.Client,
	ctrOpts Options,
	runtimes *views.RuntimesView,
	statsOn bool,
	refresh time.Duration,
) map[style.ViewType]views.View {
	return map[style.ViewType]views.View{
		style.ViewContainers:   containersView(client, ctrOpts),
		style.ViewImages:       views.NewImagesView(client, false),
		style.ViewVolumes:      views.NewVolumesView(client),
		style.ViewNetworks:     views.NewNetworksView(client),
		style.ViewProjects:     views.NewProjectsView(client),
		style.ViewRuntimes:     runtimes,
		style.ViewDiskUsage:    views.NewDiskUsageView(client),
		style.ViewPortForwards: views.NewPortForwardsView(client),
		style.ViewPods:         views.NewPodsView(podmanOf(runtimes.Providers())),
		style.ViewEvents:       views.NewEventsView(client),
		style.ViewPulses:       views.NewPulsesView(client, statsOn, refresh),
		style.ViewServices:     views.NewSwarmView(client, views.SwarmServices),
		style.ViewTasks:        views.NewSwarmView(client, views.SwarmTasks),
		style.ViewSwarmNodes:   views.NewSwarmView(client, views.SwarmNodes),
		style.ViewSecrets:      views.NewSwarmView(client, views.SwarmSecrets),
		style.ViewConfigs:      views.NewSwarmView(client, views.SwarmConfigs),
	}
}

// startingView is the view the app opens on and the command, if any, it
// runs from Init: a view's command opens that view, and any other command
// (-c xray, -c pg, -c "images @prod") runs as if typed at the palette (#57).
func startingView(opts Options, command string) (style.ViewType, string) {
	startView, startCommand := style.ViewContainers, ""
	if vt, ok := ViewForCommand(command); ok {
		startView = vt
	} else if strings.TrimSpace(command) != "" {
		startCommand = command
	}
	if opts.StartOnRuntimes {
		startView = style.ViewRuntimes
	}
	return startView, startCommand
}

// NewApp builds the root model.
func NewApp(client *docker.Client, opts Options) *App {
	statsOn := !opts.NoStats
	refresh := opts.RefreshRate
	// Before the views are built: their columns depend on it.
	scans := scan.NewCache(opts.ScanCacheDir, opts.ImageScans.TTL)
	views.SetImageScans(scans, opts.ImageScans.Enable)
	if refresh <= 0 {
		refresh = pollInterval
	}
	vm := rootViews(client, opts, views.NewRuntimesView(opts.Engines, hostOf(client)), statsOn, refresh)
	ctxName := ""
	if client != nil {
		ctxName = client.ContextName
	}
	lastViews := readContextState(opts.ContextStateFile)
	startView, startCommand := startingView(opts, startingCommand(opts, ctxName, lastViews))

	if client != nil && opts.RequestTimeout > 0 {
		client.RequestTimeout = opts.RequestTimeout
	}
	a := &App{
		client:            client,
		viewMap:           vm,
		dumpDir:           opts.DumpDir,
		noExitOnCtrlC:     opts.NoExitOnCtrlC,
		logWrap:           opts.LogWrap,
		logPaused:         opts.LogPaused,
		logFullscreen:     opts.LogFullscreen,
		shell:             opts.Shell,
		forwardAddr:       opts.ForwardAddress,
		hostShellImage:    opts.HostShellImage,
		localRegistryName: opts.LocalRegistryName,
		localRegistryPort: opts.LocalRegistryPort,
		noMouse:           opts.NoMouse,
		reload:            opts.Reload,
		watchDir:          opts.WatchDir,
		watchFP:           fingerprint(opts.WatchDir),
		applied:           opts,
		historyFile:       opts.HistoryFile,
		urlOpener:         openInBrowser,
		version:           opts.Version,
		errFlash:          opts.Notice,
		view:              startView,
		loading:           true,
		splashActive:      !opts.Splashless,
		readonly:          opts.readOnlyFor(ctxName),
		logoless:          opts.Logoless,
		statsOn:           statsOn,
		showAll:           opts.ShowAll,
		refresh:           refresh,
		logTail:           opts.LogTail,
		logShowTime:       opts.LogShowTime,
		logBuffer:         opts.LogBuffer,
		logSince:          opts.LogSince,
		liveRefresh:       opts.LiveRefresh,
		aliases:           opts.Aliases,
		hotKeys:           opts.HotKeys,
		plugins:           opts.Plugins,
		jumps:             opts.Jumps,
		requestTimeout:    opts.RequestTimeout,
		thresholds:        opts.Thresholds,
		log:               opts.Logger,
		builder:           opts.Builder,
		// main has put the top-level skin in already.
		globalTheme:      style.Base(),
		lastViews:        lastViews,
		contextStateFile: opts.ContextStateFile,
		scans:            scans,
	}
	if a.log == nil {
		a.log = slog.New(slog.DiscardHandler)
	}
	views.SetColumnLayouts(opts.ColumnLayouts)
	a.applyImageScans(opts.ImageScans)
	// The starting context's skin, if it has one, before the chrome is
	// built on it.
	th := opts.themeFor(a.globalTheme, ctxName)
	style.SetBase(th)
	a.buildChrome(th, opts.Headless, opts.Crumbsless)
	a.history.Visit(viewfsm.ViewID(startView))
	a.startCommand = startCommand
	a.loadHistory(opts.HistoryFile)
	return a
}

// startingCommand is what the app opens on (#55): -c, else the starting
// context's defaultView, else config.yaml's defaultView, else the view last
// open on that context; "" is containers.
func startingCommand(opts Options, ctxName string, lastViews map[string]string) string {
	if opts.CommandFromFlag && strings.TrimSpace(opts.Command) != "" {
		return opts.Command
	}
	if dv := opts.Contexts[ctxName].DefaultView; dv != "" {
		return dv
	}
	if strings.TrimSpace(opts.Command) != "" {
		return opts.Command
	}
	return lastViews[ctxName]
}

// buildChrome builds the frame and the bars on theme t. NewApp builds them
// once; a reskin (ui.reactive) builds them again, keeping the bars' history
// and the header and crumbs as they are. The command bar's suggestions read
// the app's aliases, so they follow a reload too.
func (a *App) buildChrome(t theme.Theme, headless, crumbsless bool) {
	var cmdHistory, filterHistory []string
	if a.commandBar != nil {
		cmdHistory, filterHistory = a.commandBar.History(), a.filterBar.History()
	}
	a.commandBar = chrome.NewCommandBar(t, chrome.CommandBarOpts{
		Prompt:    "🐳:",
		CharLimit: 128,
		// bubbles v2.2.2 truncates the inline completion to Width minus
		// what is typed, so an unset width (0) shows none of it.
		Width: 128,
		SuggestFn: func(value string) []string {
			if best := fuzzyMatch(value, aliasNames(a.aliases)...); best != "" {
				return []string{best}
			}
			return nil
		},
	})
	a.filterBar = chrome.NewFilterBar(t, chrome.FilterBarOpts{Prompt: "🔍/", CharLimit: 128})
	a.commandBar.SetHistory(cmdHistory)
	a.filterBar.SetHistory(filterHistory)

	cfg := chrome.Config{
		Theme:         t,
		InfoPanelRows: 6, // Context, Host, Version, Containers, CPU/MEM, Dockmaster Rev
		// Six view digits, one per row; tuikit would otherwise budget five
		// when logoless and the sixth would overflow the header.
		ShortcutRows: 6,
		MinLogoWidth: 120,
	}
	if !a.logoless {
		cfg.Logo = dmLogo
	}
	a.chrome = chrome.New(cfg)
	a.chrome.HeaderHidden, a.chrome.CrumbsHidden = headless, crumbsless
	a.prompt = chrome.NewPrompt(t, chrome.PromptOpts{CharLimit: 256})
	a.confirm = chrome.NewModal(t)
	a.loader = loading.New(t, loadingTips)
}

// activeView returns the current view, or nil when unregistered.
func (a *App) activeView() views.View { return a.viewMap[a.view] }

// setView registers a view under a view type.
func (a *App) setView(vt style.ViewType, v views.View) { a.viewMap[vt] = v }

// typedView returns a view cast to its concrete type, or the zero value.
func typedView[T views.View](a *App, vt style.ViewType) T {
	if v, ok := a.viewMap[vt].(T); ok {
		return v
	}
	var zero T
	return zero
}

// Init starts the first fetch, the splash timer, and the spinner.
func (a *App) Init() tea.Cmd {
	if a.startCommand != "" {
		errMsg, cmd := a.dispatchCommand(a.startCommand)
		a.startCommand = ""
		if errMsg != "" {
			a.errFlash = errMsg
		}
		return tea.Batch(a.init(), cmd)
	}
	return a.init()
}

// init is Init's start of the first view, the spinner and the poll.
func (a *App) init() tea.Cmd {
	if !a.splashActive {
		// Splashless: straight to the first frame, so the poll starts now
		// rather than when a splash that never showed would have ended.
		return tea.Batch(a.activeView().Init(), a.loader.Tick(), a.tick(), a.ensureAlerts())
	}
	return tea.Batch(
		a.activeView().Init(),
		a.loader.Tick(),
		a.splashTimer(),
		a.ensureAlerts(),
	)
}

func (a *App) splashTimer() tea.Cmd {
	return tea.Tick(splashDuration, func(_ time.Time) tea.Msg { return splashDoneMsg{} })
}

func (a *App) tick() tea.Cmd {
	return tea.Tick(a.refresh, func(t time.Time) tea.Msg { return tickMsg(t) })
}

// Update handles one message, then logs an error flash it left on screen:
// every error a user is shown passes here, whichever of the many places
// set it.
func (a *App) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	m, cmd := a.update(msg)
	a.logFlash()
	return m, cmd
}

// update is the flat message dispatch.
//
//nolint:gocyclo,gocognit,funlen // flat message dispatch: one case per message type, long by count not depth
func (a *App) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		a.width, a.height = msg.Width, msg.Height
		a.resizeActiveView()
		return a, nil

	case splashDoneMsg:
		a.splashActive = false
		a.loading = false
		a.resizeActiveView()
		return a, a.tick()

	case tickMsg:
		// Only the volatile views poll (see `polled`), and those
		// single-flight their own refresh — so a tick landing while a slow
		// `docker ps` is outstanding is a no-op, not a second request.
		// A background image scan, when one is due, is a command of its
		// own: it never holds up the poll.
		return a, tea.Batch(a.refreshPolledView(), a.scanNextImage(), a.checkReload(), a.tick(), a.ensureAlerts())

	case reloadedMsg:
		a.applyReload(msg)
		cmd := a.ensureAlerts()
		return a, cmd

	case alertEventsMsg:
		cmd := a.handleAlertEvents(msg)
		return a, cmd

	case loading.TickMsg:
		return a, a.loader.Update(msg)

	case tea.KeyMsg:
		return a.handleKey(msg)

	case tea.PasteMsg:
		switch {
		case a.commandBar.Active():
			_, cmd := a.commandBar.Update(msg, a.dispatchCommand)
			return a, cmd
		case a.filterBar.Active():
			_, cmd := a.filterBar.Update(msg, a.onFilterChange)
			return a, cmd
		case a.prompt.Active():
			_, cmd := a.prompt.Update(msg, a.promptDispatch)
			return a, cmd
		}
		if c, ok := a.activeView().(views.InputCapturer); ok && c.CapturesInput() {
			return a, a.updateActiveTable(msg)
		}
		return a, nil

	case actionDoneMsg:
		return a.handleActionDone(msg)

	case runDoneMsg:
		return a.handleRunDone(msg)

	case copyDoneMsg:
		return a.handleCopyDone(msg)

	case commitDoneMsg:
		return a.handleCommitDone(msg)

	case tarDoneMsg:
		return a.handleTarDone(msg)

	case loadDoneMsg:
		return a.handleLoadDone(msg)

	case editStateMsg:
		return a.handleEditState(msg)

	case editDoneMsg:
		return a.handleEditDone(msg)
	case registryLoginDoneMsg:
		return a.handleRegistryLoginDone(msg)
	case builderCreateDoneMsg:
		return a.handleBuilderCreateDone(msg)
	case localCatalogMsg:
		return a.handleLocalCatalog(msg)
	case registryPulledMsg:
		return a.handleRegistryPulled(msg)
	case tagDoneMsg:
		return a.handleTagDone(msg)
	case pushProgressMsg:
		return a.handlePushProgress(msg)

	case createDoneMsg:
		return a.handleCreateDone(msg)

	case netFormMsg:
		return a.handleNetForm(msg)

	case netDoneMsg:
		return a.handleNetDone(msg)

	case execDoneMsg:
		if msg.err != nil {
			a.errFlash = msg.err.Error()
		}
		// The terminal was handed to the child process; reclaim the
		// screen and resize the view to whatever size came back.
		return a, tea.Batch(a.refreshActiveView(), tea.ClearScreen)

	case switchContextMsg:
		return a.applySwitchContext(msg)

	case runtimeDoneMsg:
		return a.handleRuntimeDone(msg)

	case composeDoneMsg:
		return a.handleComposeDone(msg)

	case pluginDoneMsg:
		return a.handlePluginDone(msg)

	case composeEditedMsg:
		return a.handleComposeEdited(msg)

	case forwardStartedMsg:
		return a.handleForwardStarted(msg)

	// The runtimes listing goes to the runtimes view whichever view is active.
	// Delivered only to the active view, a listing that lands after the
	// user has moved away is dropped, the view's single-flight guard never
	// clears, and it never refreshes again — including the poll that shows
	// a start finishing.
	case views.PodsRefreshMsg:
		if a.view == style.ViewPods && !a.splashActive {
			a.loading = false
		}
		if pv := typedView[*views.PodsView](a, style.ViewPods); pv != nil {
			return a, pv.Update(msg)
		}
		return a, nil

	// A history listing goes to the builds view that asked, whichever view
	// is showing: dropped, it would leave the single-flight guard set.
	case views.BuildsRefreshMsg:
		if a.view == style.ViewBuilds && !a.splashActive {
			a.loading = false
		}
		return a, msg.View.Update(msg)

	case rebuildMsg:
		a.handleRebuild(msg)
		return a, nil

	case views.RuntimesRefreshMsg:
		if a.view == style.ViewRuntimes && !a.splashActive {
			a.loading = false
		}
		if cv := a.runtimesView(); cv != nil {
			return a, cv.Update(msg)
		}
		return a, nil

	// The dashboard's messages go to it whichever view is showing: a
	// listing that landed on another view would leave its single-flight
	// guard set for good, and an event count dropped would end its drain.
	case views.PulsesListMsg, views.PulsesStatsMsg, views.PulsesDiskMsg, views.PulsesEventsMsg:
		if !a.splashActive && a.refreshMsgMatchesView(msg) {
			a.loading = false
		}
		if pv := typedView[*views.PulsesView](a, style.ViewPulses); pv != nil {
			return a, pv.Update(msg)
		}
		return a, nil

	case views.SwarmRefreshMsg:
		return a.handleSwarmRefresh(msg)

	// Data refresh messages: clear the spinner when they belong to the
	// active view, then hand them down.
	case views.ContainersRefreshMsg, views.ContainerStatsMsg,
		views.ImagesRefreshMsg, views.VolumesRefreshMsg,
		views.NetworksRefreshMsg, views.ProjectsRefreshMsg,
		views.InspectRefreshMsg, views.LayersRefreshMsg,
		views.ContextsRefreshMsg, views.DiskUsageRefreshMsg, views.PortForwardsRefreshMsg, views.NodeRefreshMsg, views.TopRefreshMsg,
		views.LogBatchMsg, views.LogClosedMsg, views.EventsBatchMsg, views.EventsClosedMsg:
		if !a.splashActive && a.refreshMsgMatchesView(msg) {
			a.loading = false
		}
		cmd := a.updateActiveView(msg)
		if _, ok := msg.(views.ImagesRefreshMsg); ok {
			cmd = tea.Batch(cmd, a.scanNextImage())
		}
		return a, cmd

	// A streamed command's messages go to its view whichever view is
	// showing: one dropped would end its drain and leave the command
	// blocked on a full pipe.
	case views.OutputStartedMsg, views.OutputBatchMsg, views.OutputDoneMsg:
		cmd := a.handleOutputMsg(msg)
		return a, cmd

	// A finished scan is cached whichever view is showing: a `v` scan
	// that completed is worth keeping even if its view was left.
	case views.ScanResultMsg:
		a.recordScan(msg.ImageID, msg.Scanner, msg.Vulns, msg.Err, false)
		return a, a.updateActiveView(msg)

	case views.ImageScanMsg:
		return a.handleImageScan(msg)

	default:
		return a, a.updateActiveView(msg)
	}
}

// shutdown is the single teardown path (ctrl-c, :q).
func (a *App) shutdown() {
	_ = a.saveHistory(a.historyFile) //nolint:errcheck // a convenience; the process is exiting
	a.stopStoppableViews()
	a.stopAllBuilds()
	a.stopAlerts()
	a.stopSessionForwards()
	if a.client != nil {
		_ = a.client.Close() //nolint:errcheck // process is exiting
	}
}

// switchContextMsg carries the result of a context switch.
type switchContextMsg struct {
	err    error
	client *docker.Client
	name   string
	// keepView leaves the user where they are rather than landing them on
	// containers: a reconnect after starting a colima profile happens while
	// they are looking at the profiles, possibly to start another.
	keepView bool
	// land, from `:<view> @context`, is the view (and filter) the switch
	// opens instead of containers.
	land *landing
}

// landing is where a context switch puts the user: a view and filter, or
// a command that opens one (`:xray @prod`), run once the switch is done.
type landing struct {
	filter  string
	command string
	view    style.ViewType
}

// applySwitchContext swaps in a client for a different docker context and
// rebuilds every view against it. The old client is closed; the views are
// rebuilt rather than mutated because each holds its own cached rows, and
// showing one daemon's containers under another daemon's name for a tick
// is exactly the kind of thing that gets the wrong container killed.
func (a *App) applySwitchContext(msg switchContextMsg) (tea.Model, tea.Cmd) {
	a.logContextSwitch(msg)
	if msg.err != nil {
		a.errFlash = docker.FormatUserError(msg.err).Error()
		return a, nil
	}

	a.stopStoppableViews()
	if a.client != nil {
		_ = a.client.Close() //nolint:errcheck // replaced client; close error is not actionable
	}
	if msg.client != nil {
		msg.client.RequestTimeout = a.requestTimeout
	}
	a.client = msg.client
	// The context's skin and readOnly, or the top-level ones (#55).
	a.applyContextSettings(msg.name)

	// The runtimes view survives the rebuild: it lists VMs, not daemon
	// objects, and dropping it would lose the busy state of a machine that
	// is still mid-start.
	cv := a.runtimesView()
	if cv == nil {
		cv = views.NewRuntimesView(nil, "")
	}
	cv.SetConnectedHost(a.client.Host)

	a.viewMap = rootViews(
		a.client,
		Options{ShowAll: a.showAll, NoStats: !a.statsOn, Thresholds: a.thresholds},
		cv,
		a.statsOn,
		a.refresh,
	)
	a.applyImageScans(a.imageScans)
	// A compose build keeps running across the switch; coming back to its
	// context shows its project busy again.
	a.markBuildsBusy()
	a.flash = fmt.Sprintf("switched to context %s", msg.name)
	if a.applied.readOnlyFromContext(msg.name) {
		a.flash += " — readonly (its contexts: setting)"
	}
	// The alert watcher follows the client, with the new context's settings.
	alertCmd := a.restartAlerts()
	if msg.keepView && a.view == style.ViewRuntimes {
		a.viewStack = nil
		a.resizeActiveView()
		return a, tea.Batch(cv.Refresh(), alertCmd)
	}
	if msg.land == nil {
		// :ctx, the picker: the context's own defaultView, else the view
		// last open on it.
		msg.land = a.contextLanding(msg.name)
	}
	cmd := a.landAfterSwitch(msg.land)
	return a, tea.Batch(cmd, alertCmd)
}

// landAfterSwitch opens the view a context switch lands on, with its filter,
// or the containers view, then runs the landing's command if it has one.
func (a *App) landAfterSwitch(land *landing) tea.Cmd {
	if land != nil && land.command == "" && land.view != style.ViewContainers {
		cmd := a.switchView(land.view)
		a.filter = land.filter
		a.setActiveFilter(a.filter)
		return cmd
	}
	a.viewStack = nil
	a.view = style.ViewContainers
	a.filter = ""
	a.closeAllBars()
	if land != nil {
		a.filter = land.filter
		a.setActiveFilter(a.filter)
	}
	a.resizeActiveView()
	initCmd := a.viewMap[style.ViewContainers].Init()
	if land != nil && land.command != "" {
		errMsg, cmd := a.dispatchCommand(land.command)
		if errMsg != "" {
			a.errFlash = errMsg
		}
		return tea.Batch(initCmd, cmd)
	}
	return initCmd
}

// doSwitchContext dials a context's endpoint on a background goroutine.
func doSwitchContext(name, host string) tea.Cmd { return doSwitchContextKeep(name, host, false) }

// doSwitchContextKeep is doSwitchContext with control over whether the
// switch lands the user on the containers view.
func doSwitchContextKeep(name, host string, keepView bool) tea.Cmd {
	return dialContext(switchContextMsg{name: name, keepView: keepView}, host)
}

// doSwitchContextTo is doSwitchContext landing on land rather than on
// containers: `:<view> @context`.
func doSwitchContextTo(name, host string, land *landing) tea.Cmd {
	return dialContext(switchContextMsg{name: name, land: land}, host)
}

// dialContext dials msg.name's endpoint and returns msg with the client,
// or the error, filled in.
func dialContext(msg switchContextMsg, host string) tea.Cmd {
	return func() tea.Msg {
		c, err := docker.NewForContext(msg.name, host)
		if err != nil {
			msg.err = err
			return msg
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := c.Negotiate(ctx); err != nil {
			_ = c.Close() //nolint:errcheck // dial failed; nothing to salvage
			msg.err = err
			return msg
		}
		c.ContextName = msg.name
		msg.client = c
		return msg
	}
}

// hostOf is the endpoint a client dials, or "" for none.
func hostOf(c *docker.Client) string {
	if c == nil {
		return ""
	}
	return c.Host
}

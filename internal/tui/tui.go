// Package tui is cria's program frame: the screen bare `cria` opens, and the
// three things that are true in every view of it — the status box at the top,
// the grouped keybar at the bottom, and the preferences the two of them
// remember between launches (docs/specs/TUI.md).
//
// The frame holds no serving state of its own. Everything the status box shows
// is one observation of what serve reports, taken on a ticker and thrown away
// on the next one; the only state cria writes from here is the UI's own memory,
// and it goes to the state directory rather than the config tree.
//
// The screens hang on this frame: the serve view — the entry list, its detail
// pane and the log tail — and the cache view. What lives here is only what does
// not belong to any one of them.
package tui

import (
	"context"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/progress"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"cria/internal/backup"
	"cria/internal/config"
	"cria/internal/hubcache"
	"cria/internal/picks"
	"cria/internal/procs"
	"cria/internal/serve"
	"cria/internal/tools"
)

// refreshInterval is how often the frame re-reads the world. An observation
// costs one health probe and one `ps` per record (docs/specs/SERVE.md), plus one
// read of the config tree and — only while the entry list is on screen or a
// download is running — one cache walk, and two seconds is fast enough that a
// phase change is seen as it happens while leaving the host alone in between.
// Nothing pushes here: a detached server has no channel back to the TUI, so
// observation on a ticker is the correct mechanism rather than a substitute for
// one (CODING-RULES §6).
const refreshInterval = 2 * time.Second

// servers is the part of serve.Manager the frame drives: one observation of
// every record cria holds, the lifecycle actions the keys fire, and the port
// question a start has to ask first. Naming it on the consumer's side is what
// lets the whole frame — every display state, every contextual key, every
// refusal — be exercised with no state directory, no process table and no
// server on the host.
type servers interface {
	Snapshots() (serve.StatusListing, error)
	Running(entryID string) (serve.Server, bool, error)
	Start(entry config.Entry, selection config.Selection, report tools.Report) (serve.Record, error)
	Stop(record serve.Record) (killed bool, err error)
	Kill(record serve.Record) (killed bool, err error)
	Dismiss(record serve.Record) error
	Warm(record serve.Record) error
	Bench(record serve.Record, spec serve.BenchSpec, report func(serve.BenchStep)) serve.BenchResult
	PortUse(port int) (serve.PortUse, error)
	KillHolder(holder serve.Holder) error

	// The router: its record and one observation of it, what the store and the
	// tree compose it to serve, what the running one says it holds
	// (routerview.go), and the start its own view fires. Stopping it is the same
	// stop every server shares; starting it is its own call because the router is
	// composed from the whole tree rather than from one entry
	// (docs/specs/SERVE.md).
	RouterServer() (serve.Server, bool, error)
	StartRouter(tree *config.Tree, report tools.Report) (serve.Record, serve.RouterModels, error)
	RouterSnapshot(record serve.Record) (serve.Status, error)
	RouterModels(tree *config.Tree) (serve.RouterModels, error)
	RouterChildren(record serve.Record) serve.RouterChildren
}

// host is everything the frame reads this machine through: the lifecycle, the
// config tree it lists, the tool check that says what may be launched, and the
// hub cache that says what is already on disk — read by the walk, written by the
// surgery. One value, wired in Run and replaced wholesale by the tests.
type host struct {
	servers servers
	entries func() (*config.Tree, error)
	tools   func(config.Settings) tools.Report
	cache   func() (*hubcache.Cache, error)
	surgery surgery

	// backup reads the backup folder backup_dir names, checked against the
	// cache's own volume (internal/backup). It reads a network share, so it is
	// never called on the tick (backupview.go).
	backup func(dir string) (*backup.Folder, error)
	// jobs is the host's one backup job: its record and lock are local state,
	// read on the tick (backupjob.go).
	jobs jobs
	// shelf deletes from the backup folder, and reads one repository of it for
	// the cache view's delete confirmation (backupdelete.go).
	shelf shelf
}

// surgery is the deletion half of hubcache as the cache view drives it: one
// planner per unit docs/specs/CACHE.md makes deletable, and the execute that
// carries a plan out. Each is hubcache's own call rather than a dispatcher over
// them (CODING-RULES §1); naming them here is what lets the whole delete flow —
// the refusal, the confirmation, the drift — be exercised with no cache on disk.
type surgery struct {
	quant      func(repo *hubcache.Repo, quant string, served []hubcache.Served) (*hubcache.Plan, error)
	repo       func(repo *hubcache.Repo, served []hubcache.Served) (*hubcache.Plan, error)
	partials   func(repo *hubcache.Repo, served []hubcache.Served) (*hubcache.Plan, error)
	superseded func(repo *hubcache.Repo, quant string, served []hubcache.Served) (*hubcache.Plan, error)
	execute    func(ctx context.Context, plan *hubcache.Plan, served []hubcache.Served, hf string) (int64, error)
}

// view names the screen the frame is routed to: the entries, the cache and the
// backup folder (docs/specs/TUI.md), each opened by a global key.
type view int

const (
	viewServe view = iota
	viewCache
	viewBackup
)

// alert is the one line under the status box, and it carries what the boxes
// cannot show: a refusal, an error, an outcome that leaves no trace on screen —
// bytes reclaimed, a port that has just come free — and the question a server
// key asks when several servers could answer it (pick.go). It never restates
// visible state. "started qwen", "stopped qwen", "backend mlx" are all readable
// from the status box and the pane titles a moment later, and a line repeating
// them is one more thing to read that is already true, still sitting there three
// keypresses on. An action cria is in the middle of is no different: what it
// will have changed is what the box says when it lands.
type alert struct {
	text string
	bad  bool // cria could not do the thing, rather than merely did it
}

// The messages the frame runs on: the refresh tick, and every answer that comes
// back off the UI thread.
type (
	tickMsg     time.Time
	snapshotMsg struct {
		listing serve.StatusListing
		router  routerState
		err     error
	}
	// entriesMsg is one read of the config tree and — when a list that draws it
	// is on screen — one walk of the hub cache. The two travel together because
	// what either list says about a model is the two of them joined.
	entriesMsg struct {
		tree     *config.Tree
		err      error
		report   tools.Report
		reported bool             // the tool check ran; it runs once, on the first tree read
		programs map[string]error // why cria cannot run each program an entry names; nil when it can
		read     *hubcache.Cache
		walked   bool // the cache was read, so read is the whole answer
		cacheErr error
	}
)

// model is the whole program state.
type model struct {
	host host
	root string // the state root, where the preferences file is written back

	prefs prefs
	view  view

	// The option picked on each of an entry's choices, as the store held them
	// when cria opened (internal/picks). It is read once, beside the
	// preferences, and written back by the picker: this frame is the only thing
	// that writes the file, so a re-read every tick would only re-read what the
	// frame already knows (docs/specs/CONFIG.md — picks are state, not config).
	stored picks.Picks

	listing serve.StatusListing
	failure error // the last refresh that failed, held until one succeeds
	alert   alert

	// This host's router as the last observation saw it: its own status, the
	// models the store and the tree compose it to serve, and what the running
	// one says it holds (routerview.go). Its status is also appended to the
	// listing above, because the box shows every server cria started and the
	// router is one of them.
	router routerState

	// What cria is doing to an entry between the keypress and the answer, drawn
	// in the box where a server's state is read (lifecycle.go).
	pending pendingActions

	// What the config tree declares, and what the host holds for it. Each is
	// held with the reason it could not be read, which stays on screen until a
	// read succeeds — for the same reason a failed observation does.
	tree     *config.Tree
	treeErr  error
	report   tools.Report
	reported bool
	// Why cria cannot run each program an entry names, by path, and nil for one
	// it can. The read of the tree looks at the files, so drawing never waits on
	// a disk.
	programs map[string]error
	cache    *hubcache.Cache
	cacheErr error

	// The backup folder as its last read found it, and the read in flight
	// (backupview.go).
	backupFolder folderRead
	// The backup job as the tick last read it (backupjob.go).
	job    backup.Status
	jobErr error
	// ownJob is when the job this frame started began, until its end is
	// announced: what lets a job that ends before any tick sees it still land on
	// the notice line.
	ownJob time.Time

	// Each list keeps its own cursor: the entry list, the cache list and the
	// router's model list hold different things, and coming back to one lands
	// where it was left.
	selected       int
	cacheSelected  int
	routerSelected int
	backupSelected int

	modal     *modal    // the refusal a start came back with; nil when there is none
	confirm   *deletion // the delete waiting for its answer; nil when none is
	pick      *pick     // the server key waiting for the server it means; nil when none is
	move      *move     // the entry waiting for the group it is filed into; nil when none is
	manage    *manage   // the groups being reordered, renamed and disbanded; nil when none are
	picker    *picker   // the entry whose choices are being picked over; nil when none is
	naming    *naming   // the name being typed on the notice line; nil when none is
	toolsOpen bool      // the tools report is up, over whichever view is behind it
	log       logScreen

	// This session's benchmarks: the pane that shows them, every sweep that has
	// finished, and the one still running (benchpane.go). They live as long as
	// this cria does — a measurement is of this machine at this moment, and
	// nothing about it is written down.
	benchOpen bool
	benchLog  []serve.BenchResult
	benching  *benchRun

	width  int
	height int

	keys keymap
	bar  progress.Model

	// The refresh interval, held rather than read from the constant so a test
	// can drive a whole tick without waiting one out.
	interval time.Duration
}

// Run opens the TUI on this host: the real state directory, the real process
// table, the real config tree, and whatever preferences a previous session left
// behind.
func Run() error {
	root, err := serve.Root()
	if err != nil {
		return err
	}

	// Neither of cria's two memory files stops the program when it cannot be
	// read — they are cria's own memory, not its instructions. The frame starts
	// on the defaults and carries the reason on screen (loadPrefs, picks.Load).
	//
	// The line under the box holds one message, so the preferences go first:
	// they decide what the frame draws at all, where a picks store cria could
	// not read costs only the picks and every entry still starts on its config
	// defaults.
	saved, prefsErr := loadPrefs(root)
	stored, picksErr := picks.Load(root)
	memoryErr := prefsErr
	if memoryErr == nil {
		memoryErr = picksErr
	}

	program := tea.NewProgram(newModel(machine(root), root, saved, stored, memoryErr))
	_, err = program.Run()
	return err
}

// machine wires the frame to this host. Each subsystem is reached through its
// own entry point and nothing else (docs/ARCHITECTURE.md, Repo layout &
// subsystem boundaries); composing the two-call lookups — where the config tree
// lives, where the hub cache lives — is this wiring's job rather than a
// subsystem's.
func machine(root string) host {
	jobs := &backup.Jobs{
		Root: root, Disk: backup.SystemDisk(), Now: time.Now, ReadCache: hubcache.Read,
		Spawn: backup.SpawnSelf, Terminate: procs.System{}.TerminateGroup,
	}
	return host{
		servers: serve.New(root, procs.System{}),
		entries: readTree,
		tools:   tools.Check,
		cache:   readCache,
		backup:  readBackup,
		jobs:    jobs,
		shelf: shelf{
			plan: func(dir, cacheRoot string, target backup.DeleteTarget) (*backup.DeletePlan, error) {
				return jobs.PlanDelete(context.Background(), dir, cacheRoot, target)
			},
			delete: func(plan *backup.DeletePlan) (backup.Deleted, error) {
				return jobs.Delete(context.Background(), plan)
			},
			repo: func(dir, cacheRoot, id string, repoType hubcache.RepoType) (*backup.Repo, error) {
				return backup.ReadRepo(context.Background(), dir, cacheRoot, backup.SystemDisk(), id, repoType)
			},
		},
		surgery: surgery{
			quant:      hubcache.PlanQuant,
			repo:       hubcache.PlanRepo,
			partials:   hubcache.PlanPartials,
			superseded: hubcache.PlanSuperseded,
			execute:    hubcache.Execute,
		},
	}
}

// readTree reads the config tree from its one location (docs/specs/CONFIG.md).
func readTree() (*config.Tree, error) {
	root, err := config.Root()
	if err != nil {
		return nil, err
	}
	return config.Load(root)
}

// readCache reads the hub cache where huggingface_hub itself puts it — the
// single source of truth for what is already on disk (docs/cria.md, principle 2).
func readCache() (*hubcache.Cache, error) {
	root, err := hubcache.Root()
	if err != nil {
		return nil, err
	}
	return hubcache.Read(root)
}

// readBackup reads the backup folder against the hub cache's own volume: a
// folder on the cache's disk is a share that is not mounted (docs/specs/BACKUP.md).
func readBackup(dir string) (*backup.Folder, error) {
	root, err := hubcache.Root()
	if err != nil {
		return nil, err
	}
	return backup.Read(context.Background(), dir, root, backup.SystemDisk())
}

// newModel builds the frame around the host it drives, its preferences and the
// picks it launches entries under. memoryErr is whichever of the two files cria
// could not read, already reduced to the one the line can carry (Run).
func newModel(driven host, root string, saved prefs, stored picks.Picks, memoryErr error) model {
	frame := model{
		host:     driven,
		root:     root,
		prefs:    saved,
		stored:   stored,
		width:    defaultWidth,
		keys:     newKeymap(),
		bar:      newProgressBar(),
		interval: refreshInterval,
	}
	if memoryErr != nil {
		frame.alert = alert{text: memoryErr.Error(), bad: true}
	}
	frame.keys.retarget(targetOf(frame.listing, frame.prefs))
	return frame.reselect(0)
}

// Init starts the refresh loop: one observation and one read of the tree now, so
// the box and the list are true before the first tick, and the ticker that keeps
// them true after.
func (m model) Init() tea.Cmd {
	return tea.Batch(m.refresh, m.readEntries, m.scheduleRefresh())
}

// Update is the whole frame's response to the world.
func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil
	case tickMsg:
		return m, tea.Batch(m.tickWork()...)
	case snapshotMsg:
		return m.observed(msg), nil
	case entriesMsg:
		return m.loaded(msg).askFolderIfMoved()
	case folderMsg:
		return m.folderAnswered(msg)
	case jobMsg:
		return m.jobObserved(msg)
	case jobStartedMsg:
		return m.jobStarted(msg)
	case jobStoppedMsg:
		return m.jobStopped(msg)
	case startedMsg:
		return m.started(msg)
	case routerStartedMsg:
		return m.routerStarted(msg)
	case actedMsg:
		return m.acted(msg)
	case warmedMsg:
		return m.warmed(msg), nil
	case holderKilledMsg:
		return m.holderKilled(msg), nil
	case plannedMsg:
		return m.planned(msg)
	case deletedMsg:
		return m.deleted(msg)
	case keptPlannedMsg:
		return m.keptPlanned(msg), nil
	case keptDeletedMsg:
		return m.keptDeleted(msg)
	case backupCheckedMsg:
		return m.backupChecked(msg), nil
	case toolsMsg:
		m.report, m.reported = msg.report, true
		return m, nil
	case benchStepMsg:
		return m.benchStepped(msg)
	case benchedMsg:
		return m.benched(msg)
	case logMsg:
		m.log = m.log.read(msg)
		return m, nil
	case tea.KeyPressMsg:
		return m.press(msg)
	}
	return m, nil
}

// tickWork is what one tick asks the host: the servers, the config tree, the
// log file while it is on screen — and the next tick.
func (m model) tickWork() []tea.Cmd {
	work := []tea.Cmd{m.refresh, m.readEntries, m.readJob, m.scheduleRefresh()}
	if m.log.open {
		work = append(work, m.readLog)
	}
	return work
}

// observed takes one refresh's answer.
//
// A failed observation keeps the last good listing on screen and states what
// could not be read: an empty box would say "nothing is running", which is a
// plausible-looking lie about a host cria could not ask (CODING-RULES §4). The
// failure is held until an observation succeeds — no timer takes it away, and
// every failing tick keeps it there — because it describes the box's own truth,
// and the next successful reading is the only thing that supersedes it.
func (m model) observed(msg snapshotMsg) model {
	if msg.err != nil {
		m.failure = msg.err
		return m
	}
	m.listing, m.failure = msg.listing, nil
	m.router = msg.router
	// The router is a server cria started, so the box shows it: last, after the
	// entries', because it is the one row that serves no single model. The keys
	// that act on the box act on it too — a stop is a stop — with the two that
	// mean something only for an entry's server skipping it (pick.go).
	if m.router.found {
		m.listing.Servers = append(m.listing.Servers, m.router.status)
	}
	m.keys.retarget(targetOf(m.listing, m.prefs))
	return m.reselect(m.cursor())
}

// loaded takes one read of the config tree, and the cache walk when the read
// carried one. A tree that could not be read is held on screen the same way a
// failed observation is, and the last good listing stays: the entries cria knew
// about are still the entries the host declares.
func (m model) loaded(msg entriesMsg) model {
	if msg.err != nil {
		m.treeErr = msg.err
		return m
	}
	m.tree, m.treeErr = msg.tree, nil
	m.programs = msg.programs
	if msg.reported {
		m.report, m.reported = msg.report, true
	}
	if msg.walked {
		m.cache, m.cacheErr = msg.read, nil
	}
	if msg.cacheErr != nil {
		m.cacheErr = msg.cacheErr
	}
	return m.closeStalePicker().reselect(m.cursor())
}

// press routes one keystroke. A modal, the tools report, the log screen, a key
// waiting for its target — a server for a server key, a group for an entry — and
// the mode the groups are rearranged in each take the keyboard while they are
// up: what they offer is what the bar draws, and every other key would act on
// something the user is no longer looking at — or answer a question they are in
// the middle of.
//
// A name being typed takes the keyboard before any of them (naming.go). Every
// printable key is a character there, and a keybind firing on one would act on
// the list behind the line the name is being typed on.
func (m model) press(pressed tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	// esc means what is on screen right now, whatever path set the alert.
	m = m.syncEscScope()
	switch {
	case m.naming != nil:
		return m.pressInNaming(pressed)
	case m.modal != nil:
		return m.pressInModal(pressed)
	case m.confirm != nil:
		return m.pressInConfirm(pressed)
	case m.toolsOpen:
		return m.pressInTools(pressed)
	case m.log.open:
		return m.pressInLog(pressed)
	case m.move != nil:
		// An entry waiting for its group holds the keyboard over the list it is
		// asked on, the way an armed server key holds it over the box
		// (grouppick.go).
		return m.pressInMove(pressed)
	case m.manage != nil:
		// The groups being rearranged hold it for the same reason, over the same
		// list: the headings are what the keys mean while it is up
		// (managegroups.go).
		return m.pressInManage(pressed)
	case m.picker != nil:
		// One entry's choices hold it while they are being picked over: the
		// picker floats over the list, and the keys that read a row would read
		// the row it is floating on (choicepick.go).
		return m.pressInPicker(pressed)
	case m.pick != nil:
		// The pick comes before the bench pane rather than after it: ⏎ in that
		// pane is what arms the pick, and the question is answered in the status
		// box above the pane it was asked from.
		return m.pressInPick(pressed)
	case m.benchOpen:
		return m.pressInBench(pressed)
	}

	switch {
	case key.Matches(pressed, m.keys.quit):
		return m, tea.Quit
	case key.Matches(pressed, m.keys.backend):
		return m.switchBackend(), nil
	case key.Matches(pressed, m.keys.cache):
		return m.show(viewCache), nil
	case key.Matches(pressed, m.keys.backup):
		return m.openBackup()
	case key.Matches(pressed, m.keys.manageGroups):
		return m.openGroups(), nil
	case key.Matches(pressed, m.keys.clearAlert):
		// esc answers the alert before it leads anywhere: the line is the
		// newest thing on screen, and dismissing it is §5's user-dismiss. The
		// sticky observation failures re-state themselves every failing tick,
		// so esc has nothing lasting to say to them.
		m.alert = alert{}
		return m.syncEscScope(), nil
	case key.Matches(pressed, m.keys.back):
		return m.show(viewServe), nil
	case key.Matches(pressed, m.keys.tools):
		return m.openTools()
	case key.Matches(pressed, m.keys.bench):
		return m.openBench()
	case key.Matches(pressed, m.keys.up):
		return m.reselect(m.cursor() - 1), nil
	case key.Matches(pressed, m.keys.down):
		return m.reselect(m.cursor() + 1), nil
	case key.Matches(pressed, m.keys.start):
		return m.startSelected()
	case key.Matches(pressed, m.keys.startRouter):
		return m.startRouter()
	case key.Matches(pressed, m.keys.includeModel), key.Matches(pressed, m.keys.excludeModel):
		return m.toggleRouterInclusion(), nil
	case key.Matches(pressed, m.keys.pickChoices):
		return m.openPicker(), nil
	case key.Matches(pressed, m.keys.moveEntry):
		return m.aimMove()
	case key.Matches(pressed, m.keys.remove):
		return m.deleteSelected()
	case key.Matches(pressed, m.keys.backUp):
		return m.backUpSelected()
	case key.Matches(pressed, m.keys.restore):
		return m.restoreSelected()
	case key.Matches(pressed, m.keys.stopJob):
		return m.stopJob()
	case key.Matches(pressed, m.keys.stop):
		return m.aim(pickStop)
	case key.Matches(pressed, m.keys.forceKill):
		return m.aim(pickKill)
	case key.Matches(pressed, m.keys.log):
		return m.aim(pickLog)
	case key.Matches(pressed, m.keys.restart):
		return m.aimRestart()
	case key.Matches(pressed, m.keys.dismiss):
		return m.aim(pickDismiss)
	}
	return m, nil
}

// switchBackend moves to the next backend and records it: the choice is sticky
// across launches, which is the whole reason it is written down
// (docs/specs/TUI.md). The list is another backend's now, so the cursor starts
// at its top.
//
// The toggle reports nothing: the serve pane's title already names the backend
// it is showing, in that backend's own colour, and a line under the status box
// would say the same thing while sitting there long after the change
// (docs/specs/TUI.md). A write that fails is not the toggle succeeding, so that
// one still speaks — the session has the backend the user asked for, and what
// was lost is cria's memory of it.
func (m model) switchBackend() model {
	m.prefs.Backend = m.prefs.next()
	m.alert = alert{}
	if err := savePrefs(m.root, m.prefs); err != nil {
		m.alert = alert{text: err.Error(), bad: true}
	}
	// The list is another engine's now, so its cursor starts at the top — both
	// lists the toggle walks between, since the router's is not the entry list
	// filtered. The cache list holds the same models either way and keeps its
	// place.
	m.selected, m.routerSelected = 0, 0
	return m.reselect(m.cursor())
}

// show routes the frame to one screen: c goes to the cache, esc comes back
// (docs/specs/TUI.md). The alert goes with the old screen — it reported what a
// keypress did there, and the answer to it is no longer on screen — and the
// cursor is re-matched to the list that is, each view keeping its own place.
func (m model) show(showing view) model {
	m.view = showing
	m.alert = alert{}
	return m.reselect(m.cursor())
}

// reselect moves the visible list's cursor to a row that exists and matches the
// selection keys to what it now points at. Every change that can move a list
// under its cursor — a keypress, a re-read of the tree, a cache walk, a backend
// switch, a view switch — goes through here, so a cursor never points past the
// end of its list and the bar never offers an action there is no row for.
func (m model) reselect(to int) model {
	switch {
	case m.view == viewCache:
		m.cacheSelected = clamped(to, len(m.cacheRows()))
	case m.view == viewBackup:
		m.backupSelected = clamped(to, len(m.backupRows()))
	case m.onRouter():
		m.routerSelected = clamped(to, len(m.routerRows()))
	default:
		m.selected = clamped(to, len(m.rows()))
	}
	return m.rebindContext()
}

// clamped keeps a cursor on a row that exists.
func clamped(to, rows int) int {
	switch {
	case to < 0 || rows == 0:
		return 0
	case to >= rows:
		return rows - 1
	}
	return to
}

// cursor is where the visible list's cursor sits.
func (m model) cursor() int {
	switch {
	case m.view == viewCache:
		return m.cacheSelected
	case m.view == viewBackup:
		return m.backupSelected
	case m.onRouter():
		return m.routerSelected
	}
	return m.selected
}

// rebindContext matches every key that depends on where the user is standing to
// the screen in front of them: the selection keys to the row the cursor is on,
// and the two navigation keys to the view they lead out of. Each view has its
// own selection and its own key — the entry list starts what it highlights, the
// cache list deletes it (docs/specs/CACHE.md) — and a key the bar does not draw
// does nothing when pressed.
func (m model) rebindContext() model {
	entry, hasEntry := m.selectedRow()
	cached, hasCached := m.selectedCacheRow()
	model, hasModel := m.selectedRouterRow()
	onEntryList := m.view == viewServe && !m.onRouter() && hasEntry
	onCacheList := m.view == viewCache && hasCached
	kept, hasKept := m.selectedBackupRow()
	onBackupList := m.view == viewBackup && hasKept
	// The router's list is walked, checked and picked over: the mark in front of
	// a row is set here, and the combination behind it is edited here
	// (routerview.go). Loading a model is still a CLI verb — it is a deliberate
	// request about memory whose refusal needs an override this screen has no
	// vocabulary for (docs/specs/CLI.md).
	onRouterList := m.onRouter() && hasModel
	pickableModel := onRouterList && model.included && m.entryHasChoices(model.id)

	m.keys.up.SetEnabled(onEntryList || onCacheList || onRouterList || onBackupList)
	m.keys.down.SetEnabled(onEntryList || onCacheList || onRouterList || onBackupList)
	m.keys.start.SetEnabled(onEntryList && entry.broken == nil)
	// The router is started from its own view, and only while there is none
	// running: the list is about a server that has to exist before its rows mean
	// anything (lifecycle.go, startRouter).
	m.keys.startRouter.SetEnabled(m.onRouter() && m.tree != nil && !m.router.live())
	// The checkbox needs to know which side it is on, so a store cria could not
	// read offers neither spelling — the row's mark is "·" there, and toggling
	// from an unknown state would be a guess about what the user meant. A refused
	// file cannot be included for the reason it cannot be started, and an
	// inclusion whose profile is gone can only come out.
	m.keys.includeModel.SetEnabled(onRouterList && m.router.composed && !model.included && model.includable())
	m.keys.excludeModel.SetEnabled(onRouterList && m.router.composed && model.included)
	// The picker needs axes to pick between: a flat entry offers none, so the
	// key is not on the bar and does nothing when pressed (docs/specs/TUI.md,
	// choicepick.go). A refused file has no choices cria could read either.
	m.keys.pickChoices.SetEnabled(pickableModel || (onEntryList && entry.broken == nil && len(entry.entry.Choices) > 0))
	// Filing an entry file cria refused is impossible for the same reason
	// starting one is: the key that would sort it under a group is exactly the
	// key that could not be read (groups.go).
	m.keys.moveEntry.SetEnabled(onEntryList && entry.broken == nil)
	// x deletes in both lists: from the cache in its view, from the folder in
	// the backup's, where a repository that could not be read offers nothing to
	// delete — its manifest is the only record of what the files are.
	m.keys.remove.SetEnabled(onCacheList || (onBackupList && kept.repo.Err == nil))
	m.keys.backUp.SetEnabled(onCacheList && (cached.kind == itemRow || cached.kind == repoRow))
	m.keys.stopJob.SetEnabled(m.view == viewBackup && m.job.Running)
	// Only an item's current copy is restored: never an older copy, nor a
	// repository that could not be read or holds no finished copy.
	m.keys.restore.SetEnabled(onBackupList && kept.kind != keptOlderRow && kept.repo.Err == nil && len(kept.repo.Items) > 0)
	// Managing groups needs a group to manage — they come into being through the
	// move and only through it — and a drawn list to manage them on: the mode
	// stands on the headings, and a list with no rows draws none
	// (managegroups.go).
	m.keys.manageGroups.SetEnabled(onEntryList && len(m.prefs.Groups) > 0)

	// c goes to the cache and n to the backup folder, from wherever they are
	// not already up, and esc comes back. esc closes whatever has the keyboard
	// first — a screen over the view is what the key is reached for there
	// (press) — then a visible alert, then the way back (syncEscScope).
	m.keys.cache.SetEnabled(m.view != viewCache)
	m.keys.backup.SetEnabled(m.view != viewBackup)
	return m.syncEscScope()
}

// entryHasChoices reports whether the tree declares axes for one id — what the
// picker needs before it is worth opening on a row (choicepick.go).
func (m model) entryHasChoices(id string) bool {
	entry, found := m.entryNamed(id)
	return found && len(entry.Choices) > 0
}

// syncEscScope points esc at what it answers right now, in its settled order: a
// name being typed, an entry waiting for its group, the groups being rearranged
// and an entry's choices being picked over each own the key outright, an overlay
// is press's to close, a visible alert is dismissed next, and only then does esc
// lead back out of the cache view. The bar draws whichever of the two is live,
// so the key's next meaning is always the one on screen.
func (m model) syncEscScope() model {
	// Each of those stands in front of the alert line rather than replacing what
	// it says — the name input over it, the move's question written on it, the
	// manage mode and the picker leaving it to whatever a disband or a failed
	// write reported — so esc there belongs to the mode: neither the line
	// underneath nor the way out of a view is what the key means while one of
	// them is up.
	asking := m.naming != nil || m.move != nil || m.manage != nil || m.picker != nil
	m.keys.clearAlert.SetEnabled(!asking && m.alert.text != "")
	m.keys.back.SetEnabled(!asking && m.view != viewServe && m.alert.text == "")
	return m
}

// refresh is one observation, taken as a command so the probes and the `ps`
// calls it costs run off the UI thread.
//
// The router is observed beside the entries' servers rather than among them: its
// record lives with its engine and its phase is derived without the cache, since
// it holds no model of its own (docs/specs/SERVE.md). What it comes back with
// joins the listing all the same — the box shows what cria started, and the
// router is one of the things cria started.
func (m model) refresh() tea.Msg {
	listing, err := m.host.servers.Snapshots()
	if err != nil {
		return snapshotMsg{err: err}
	}
	return snapshotMsg{listing: listing, router: m.observeRouter()}
}

// observeRouter is the router's whole reading: the record, one look at the
// process and its port, the composition the store and the tree come to, and —
// from a router that is actually there — the models it says it holds.
//
// Nothing here fails the refresh. A router is optional on a host, its store is
// read at every tick because a `cria router include` while the TUI is open is
// the expected way one changes (docs/cria.md, principle 5), and a store that
// cannot be read costs the view its list and nothing else.
func (m model) observeRouter() routerState {
	var held routerState
	if m.tree != nil {
		// The tree has not been read on the very first refresh, and there is
		// nothing to compose a model list against until it has.
		held.models, held.failure = m.host.servers.RouterModels(m.tree)
		held.composed = held.failure == nil
	}

	server, found, err := m.host.servers.RouterServer()
	if err != nil {
		held.failure = err
		return held
	}
	if !found {
		return held
	}

	status, err := m.host.servers.RouterSnapshot(server.Record)
	if err != nil {
		held.failure = err
		return held
	}
	held.found, held.status = true, status
	if status.Phase != serve.PhaseExited {
		held.children = m.host.servers.RouterChildren(status.Record)
	}
	return held
}

// readEntries re-reads what the config tree declares — an agent writing an entry
// while the TUI is open is the expected way one arrives (docs/cria.md, principle
// 5) — and walks the cache the two lists are drawn from.
//
// The tool check runs once: it execs `llama-server --version`, and asking again
// every two seconds would put an exec between the display and every frame. A
// start asks for its own fresh report, because that is the moment the answer has
// to be current (docs/specs/SERVE.md). A program an entry names is looked at on
// every read instead, like the rest of the tree: that is one stat, and a build
// that has just landed or gone shows on the next tick (docs/specs/TOOLS.md).
func (m model) readEntries() tea.Msg {
	tree, err := m.host.entries()
	if err != nil {
		return entriesMsg{err: err}
	}

	msg := entriesMsg{tree: tree, programs: namedPrograms(tree)}
	if !m.reported {
		msg.report, msg.reported = m.host.tools(tree.Settings), true
	}
	if !m.walksTheCache() {
		return msg
	}

	read, err := m.host.cache()
	if err != nil {
		msg.cacheErr = err
		return msg
	}
	msg.read, msg.walked = read, true
	return msg
}

// namedPrograms looks at every program the tree's entries and their options name,
// once each: whichever option is picked next, its program has been looked at.
func namedPrograms(tree *config.Tree) map[string]error {
	programs := map[string]error{}
	look := func(program string) {
		if _, looked := programs[program]; looked || program == "" {
			return
		}
		programs[program] = tools.Runnable(program)
	}
	for _, entry := range tree.Entries {
		look(entry.Program)
		for _, choice := range entry.Choices {
			for _, option := range choice.Options {
				look(option.Program)
			}
		}
	}
	return programs
}

// walksTheCache reports whether this tick has a reason to walk the cache. The
// walk sizes every blob on disk, so it is paid only where its answer is read:
// whichever list is on screen — the entry list's cached dots, the cache view
// itself — and a download's progress wherever the user is standing
// (docs/specs/SERVE.md, docs/specs/CACHE.md).
//
// A screen that has taken the keyboard is drawn over both lists, so nothing on
// it reads a walk. The delete confirmation is one of those, and doubly so: it
// renders a plan made against the cache as it was, and the plan's own
// re-derivation is what checks that against the cache as it is.
func (m model) walksTheCache() bool {
	if !m.log.open && !m.toolsOpen && !m.benchOpen && m.modal == nil && m.confirm == nil {
		return true
	}
	for _, status := range m.listing.Servers {
		if status.Phase == serve.PhaseDownloading {
			return true
		}
	}
	return false
}

// scheduleRefresh arms the next tick.
func (m model) scheduleRefresh() tea.Cmd {
	return tea.Tick(m.interval, func(at time.Time) tea.Msg { return tickMsg(at) })
}

// View draws the frame. The alternate screen is the whole point of a program
// that is entered and left: the terminal it was opened from comes back
// untouched.
func (m model) View() tea.View {
	drawn := tea.NewView(m.frame())
	drawn.AltScreen = true
	return drawn
}

// frame composes the screen: the status box, whatever the last refresh and the
// last keypress had to say, the current view, and the keybar.
//
// The view pane gets the room the other three leave. A terminal too short to
// leave it any loses it: the status box and the keybar are true everywhere — one
// says what is running, the other says what works right now — and a frame
// missing either is unreadable rather than merely smaller.
func (m model) frame() string {
	width := m.frameWidth()
	top := append([]string{pane(paneTitle(statusTitle), width, statusLines(m.listing, m.pending, m.prefs, m.bar, m.boxCursor()))}, m.notes(width)...)
	bar := renderKeybar(width, m.groups()...)

	rows := m.screenRows(top, bar)
	if rows < minPaneRows {
		return strings.Join(append(top, bar), "\n")
	}
	return strings.Join(append(append([]string{}, top...), m.screen(width, rows), bar), "\n")
}

// screenRows is how many terminal rows are left for the view pane once the box,
// the notes and the bar have had theirs. A terminal that has not said how tall
// it is gets the default: the first render happens before the first
// WindowSizeMsg arrives.
func (m model) screenRows(top []string, bar string) int {
	if m.height <= 0 {
		return defaultRows
	}
	return m.height - lipgloss.Height(strings.Join(append(append([]string{}, top...), bar), "\n"))
}

// notes are the lines between the box and the view: what could not be observed,
// what the last keypress did, and — while one is being typed — the name the
// notice line is taking (naming.go). Each is one line and none is a box: they
// are commentary on the box above them.
func (m model) notes(width int) []string {
	var notes []string
	for _, failed := range []struct {
		what string
		err  error
	}{
		{"cannot read the servers: ", m.failure},
		{"cannot read the config tree: ", m.treeErr},
		{"cannot read the model cache: ", m.cacheErr},
		{"cannot read the router: ", m.router.failure},
	} {
		if failed.err != nil {
			notes = append(notes, fit(alarmStyle.Render(failed.what+failed.err.Error()), width))
		}
	}
	switch {
	case m.naming != nil:
		// The name takes the line for as long as it is being typed: what the
		// last keypress did is behind the question the user is answering, and
		// comes back the moment the name is confirmed or cancelled.
		notes = append(notes, fit(m.naming.line(), width))
	case m.alert.text != "":
		style := noticeStyle
		if m.alert.bad {
			style = alarmStyle
		}
		notes = append(notes, fit(style.Render(m.alert.text), width))
	}
	if len(notes) == 0 {
		// The row is reserved even when it has nothing to say: a line that
		// appears and disappears would shift everything under it on every
		// notice (docs/specs/TUI.md).
		notes = append(notes, fit("", width))
	}
	return notes
}

// screen is the view the frame is routed to, drawn into the rows it was left.
// A modal and the log tail are drawn in the view's place rather than over it:
// the status box above them keeps saying what is running, which is the fact
// either one is read against.
func (m model) screen(width, rows int) string {
	switch {
	case m.log.open:
		return m.log.panel(width, rows)
	case m.toolsOpen:
		return m.toolsPanel(width, rows)
	case m.benchOpen:
		return m.benchPanel(width, rows)
	case m.modal != nil:
		return m.modal.panel(width, rows)
	case m.confirm != nil:
		return m.confirmPanel(width, rows)
	case m.view == viewCache:
		return m.cacheScreen(width, rows)
	case m.view == viewBackup:
		return m.backupScreen(width, rows)
	case m.onRouter():
		// The toggle's third position is not a filtered entry list: the router
		// declares no entries, and what it serves is state of its own
		// (routerview.go).
		return m.routerScreen(width, rows)
	}
	return m.serveScreen(width, rows)
}

// groups is the keybar's content: the three scopes, in the order they are read
// — what the highlighted item does, what the running server does, where to go
// (docs/specs/TUI.md).
//
// A modal, the log tail, an armed server key and a name being typed hold the
// keyboard, so the bar reads what they offer: the bar is the map of what works
// right now, and it must never draw a key the screen in front of the user does
// not answer to.
func (m model) groups() []keyGroup {
	// The bar is drawn from this frame's truth, whatever path set the alert.
	m = m.syncEscScope()
	global := keyGroup{label: globalScope, bindings: []key.Binding{m.keys.quit}}
	switch {
	case m.naming != nil:
		// Every printable key is a character while a name is being typed, q
		// included, so the bar spells the one key that still leaves (naming.go).
		return []keyGroup{
			{label: namingScope, bindings: []key.Binding{m.keys.confirmName, m.keys.cancelName}},
			{label: globalScope, bindings: []key.Binding{m.keys.quitTyping}},
		}
	case m.modal != nil:
		return []keyGroup{{label: modalScope, bindings: []key.Binding{m.keys.killHolder, m.keys.leaveModal}}, global}
	case m.confirm != nil:
		return []keyGroup{{label: deleteScope, bindings: []key.Binding{m.keys.confirmDelete, m.keys.cancelDelete}}, global}
	case m.toolsOpen:
		return []keyGroup{{label: toolsScope, bindings: []key.Binding{m.keys.leaveTools}}, global}
	case m.log.open:
		return []keyGroup{{label: logScope, bindings: []key.Binding{m.keys.leaveLog}}, global}
	case m.move != nil:
		return []keyGroup{{label: moveScope, bindings: []key.Binding{m.keys.runMove, m.keys.cancelMove}}, global}
	case m.manage != nil:
		if m.manage.carrying {
			return []keyGroup{{label: manageScope, bindings: []key.Binding{m.keys.placeGroup, m.keys.dropGroup}}, global}
		}
		return []keyGroup{{label: manageScope, bindings: []key.Binding{
			m.keys.grabGroup, m.keys.renameGroup, m.keys.disbandGroup, m.keys.leaveGroups}}, global}
	case m.picker != nil:
		return []keyGroup{{label: picksScope, bindings: []key.Binding{
			m.keys.nextOption, m.keys.closePicks, m.keys.leavePicks}}, global}
	case m.pick != nil:
		return []keyGroup{{label: m.pick.action.scope(), bindings: []key.Binding{m.keys.runPick, m.keys.cancelPick}}, global}
	case m.benchOpen:
		return []keyGroup{{label: benchScope, bindings: []key.Binding{m.keys.runBench, m.keys.leaveBench}}, global}
	}

	return []keyGroup{
		{label: selectionScope, bindings: []key.Binding{
			m.keys.start, m.keys.restore, m.keys.includeModel, m.keys.excludeModel, m.keys.pickChoices, m.keys.moveEntry, m.keys.backUp, m.keys.remove}},
		// Starting the router is a server key rather than a selection one: it acts
		// on the engine the screen is about, whatever row the cursor is on, and it
		// reads as the pair of the stop beside it.
		{label: serverScope, bindings: []key.Binding{
			m.keys.startRouter, m.keys.stop, m.keys.forceKill, m.keys.log, m.keys.restart, m.keys.dismiss}},
		{label: jobScope, bindings: []key.Binding{m.keys.stopJob}},
		{label: globalScope, bindings: []key.Binding{m.keys.backend, m.keys.cache, m.keys.backup, m.keys.manageGroups, m.keys.clearAlert, m.keys.back, m.keys.tools, m.keys.bench, m.keys.quit}},
	}
}

// frameWidth is what the frame draws at: the terminal's width, once it has said
// what that is, and never narrower than a box can be drawn in.
func (m model) frameWidth() int {
	switch {
	case m.width <= 0:
		return defaultWidth
	case m.width < minWidth:
		return minWidth
	}
	return m.width
}

// keymap is every key the frame binds, in the three scopes the bar groups them
// by plus the two a screen taking the keyboard offers.
type keymap struct {
	start        key.Binding
	startRouter  key.Binding
	includeModel key.Binding
	excludeModel key.Binding
	pickChoices  key.Binding
	moveEntry    key.Binding
	remove       key.Binding
	backUp       key.Binding
	restore      key.Binding
	stopJob      key.Binding
	up           key.Binding
	down         key.Binding

	stop      key.Binding
	forceKill key.Binding
	log       key.Binding
	restart   key.Binding
	dismiss   key.Binding

	backend      key.Binding
	cache        key.Binding
	backup       key.Binding
	manageGroups key.Binding
	back         key.Binding
	clearAlert   key.Binding
	tools        key.Binding
	bench        key.Binding
	quit         key.Binding

	killHolder    key.Binding
	leaveModal    key.Binding
	confirmDelete key.Binding
	cancelDelete  key.Binding
	leaveTools    key.Binding
	leaveLog      key.Binding
	runBench      key.Binding
	leaveBench    key.Binding

	pickUp     key.Binding
	pickDown   key.Binding
	runPick    key.Binding
	cancelPick key.Binding

	runMove    key.Binding
	cancelMove key.Binding

	grabGroup    key.Binding
	placeGroup   key.Binding
	dropGroup    key.Binding
	renameGroup  key.Binding
	disbandGroup key.Binding
	leaveGroups  key.Binding

	prevOption key.Binding
	nextOption key.Binding
	closePicks key.Binding
	leavePicks key.Binding

	confirmName key.Binding
	cancelName  key.Binding
	eraseName   key.Binding
	quitTyping  key.Binding
}

// newKeymap is the frame's keys as they are bound and as the bar spells them.
// The cursor keys are bound but never drawn: arrows and jk are what a list is
// moved with everywhere, and spelling them out would push the keys that are not
// obvious off a narrow bar. An armed key has its own pair rather than sharing
// the list's: the list's is live only where a list has rows, and a key that is
// asking is a picker whether or not what is behind it has any — the move over
// the entry list's headings takes that same pair, being a question like the
// box's (pick.go, grouppick.go).
//
// What ⏎ answers while a key is armed is that key's own word, so the binding is
// spelled when the action is armed rather than here.
//
// A group is reordered by picking it up: ⏎ takes the group under the cursor,
// the cursor pair carries it, and ⏎ sets it down — so moving the group is
// literally moving the cursor with the group held, and grab and place are two
// spellings of the one ⏎ because the bar's word is the state's. esc while
// carrying places too, one level out at a time; in the mode's own state it
// says "done" rather than "cancel" — every change is already written by the
// time it is pressed, so there is nothing for either to undo
// (managegroups.go).
//
// ␣ is the router list's checkbox, and include and exclude are its two
// spellings for the same reason grab and place are ⏎'s: the bar's word is the
// state of the row under the cursor, so the key always says what pressing it
// would do (routerview.go). ⏎ has a second spelling of its own there — the
// router's list has no row to start, so the key starts the router the list is
// about, and it is drawn only while there is none running (lifecycle.go).
//
// The picker's ←/→ is the exception to the cursor-key rule: it is the gesture
// that picks rather than the one that moves, and nothing else in cria is bound
// to those keys — so the bar spells the pair once, on the binding that walks
// forward, and its partner carries no help of its own (choicepick.go). ⏎ and esc
// there are two spellings of the one way out, exactly as they are while a group
// is in the air.
//
// Backspace is bound and never drawn for the same reason the cursor keys are.
// Quit has a second binding beside it: while a name is being typed q is a
// letter, so ctrl+c is the only key that still leaves and the bar says so
// (naming.go).
func newKeymap() keymap {
	return keymap{
		start:         key.NewBinding(key.WithKeys("enter"), key.WithHelp("⏎", "start")),
		startRouter:   key.NewBinding(key.WithKeys("enter"), key.WithHelp("⏎", "start router")),
		includeModel:  key.NewBinding(key.WithKeys("space"), key.WithHelp("␣", "include")),
		excludeModel:  key.NewBinding(key.WithKeys("space"), key.WithHelp("␣", "exclude")),
		pickChoices:   key.NewBinding(key.WithKeys("p"), key.WithHelp("p", "picks")),
		moveEntry:     key.NewBinding(key.WithKeys("m"), key.WithHelp("m", "move")),
		remove:        key.NewBinding(key.WithKeys("x"), key.WithHelp("x", "delete")),
		backUp:        key.NewBinding(key.WithKeys("u"), key.WithHelp("u", "back up")),
		restore:       key.NewBinding(key.WithKeys("enter"), key.WithHelp("⏎", "restore")),
		stopJob:       key.NewBinding(key.WithKeys("z"), key.WithHelp("z", "stop")),
		up:            key.NewBinding(key.WithKeys("up", "k")),
		down:          key.NewBinding(key.WithKeys("down", "j")),
		stop:          key.NewBinding(key.WithKeys("s"), key.WithHelp("s", "stop")),
		forceKill:     key.NewBinding(key.WithKeys("K"), key.WithHelp("K", "kill")),
		log:           key.NewBinding(key.WithKeys("l"), key.WithHelp("l", "log")),
		restart:       key.NewBinding(key.WithKeys("r"), key.WithHelp("r", "restart")),
		dismiss:       key.NewBinding(key.WithKeys("d"), key.WithHelp("d", "dismiss")),
		backend:       key.NewBinding(key.WithKeys("tab"), key.WithHelp("⇥", "backend")),
		cache:         key.NewBinding(key.WithKeys("c"), key.WithHelp("c", "cache")),
		backup:        key.NewBinding(key.WithKeys("n"), key.WithHelp("n", "backup")),
		manageGroups:  key.NewBinding(key.WithKeys("g"), key.WithHelp("g", "groups")),
		back:          key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "back")),
		clearAlert:    key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "dismiss")),
		tools:         key.NewBinding(key.WithKeys("t"), key.WithHelp("t", "tools")),
		bench:         key.NewBinding(key.WithKeys("b"), key.WithHelp("b", "bench")),
		quit:          key.NewBinding(key.WithKeys("q", "ctrl+c"), key.WithHelp("q", "quit")),
		killHolder:    key.NewBinding(key.WithKeys("k"), key.WithHelp("k", "kill it")),
		leaveModal:    key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "leave it alone")),
		confirmDelete: key.NewBinding(key.WithKeys("y"), key.WithHelp("y", "delete")),
		cancelDelete:  key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "cancel")),
		leaveTools:    key.NewBinding(key.WithKeys("esc", "t"), key.WithHelp("esc", "close")),
		leaveLog:      key.NewBinding(key.WithKeys("esc", "l"), key.WithHelp("esc", "close")),
		runBench:      key.NewBinding(key.WithKeys("enter"), key.WithHelp("⏎", "bench")),
		leaveBench:    key.NewBinding(key.WithKeys("esc", "b"), key.WithHelp("esc", "close")),
		pickUp:        key.NewBinding(key.WithKeys("up", "k")),
		pickDown:      key.NewBinding(key.WithKeys("down", "j")),
		runPick:       key.NewBinding(key.WithKeys("enter")),
		cancelPick:    key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "cancel")),
		runMove:       key.NewBinding(key.WithKeys("enter"), key.WithHelp("⏎", "move")),
		cancelMove:    key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "cancel")),
		grabGroup:     key.NewBinding(key.WithKeys("enter"), key.WithHelp("⏎", "move")),
		placeGroup:    key.NewBinding(key.WithKeys("enter"), key.WithHelp("⏎", "place")),
		dropGroup:     key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "place")),
		renameGroup:   key.NewBinding(key.WithKeys("r"), key.WithHelp("r", "rename")),
		disbandGroup:  key.NewBinding(key.WithKeys("d"), key.WithHelp("d", "disband")),
		leaveGroups:   key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "done")),
		prevOption:    key.NewBinding(key.WithKeys("left", "h")),
		nextOption:    key.NewBinding(key.WithKeys("right", "l"), key.WithHelp("←→", "pick")),
		closePicks:    key.NewBinding(key.WithKeys("enter"), key.WithHelp("⏎", "done")),
		leavePicks:    key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "done")),
		confirmName:   key.NewBinding(key.WithKeys("enter"), key.WithHelp("⏎", "confirm")),
		cancelName:    key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "cancel")),
		eraseName:     key.NewBinding(key.WithKeys("backspace")),
		quitTyping:    key.NewBinding(key.WithKeys("ctrl+c"), key.WithHelp("^C", "quit")),
	}
}

// retarget matches the server keys to what the status box is showing. A
// disabled binding is neither drawn nor fired, so the bar and the keyboard say
// the same thing about what works right now.
//
// Restart is the one that survives an empty state directory: it acts on what
// the box shows, and the box shows the last-started entry when nothing is
// running (docs/specs/TUI.md).
func (k *keymap) retarget(target boxTarget) {
	k.stop.SetEnabled(target.live)
	k.forceKill.SetEnabled(target.live)
	k.log.SetEnabled(target.live || target.exited)
	k.restart.SetEnabled(target.replayable)
	k.dismiss.SetEnabled(target.exited)
}

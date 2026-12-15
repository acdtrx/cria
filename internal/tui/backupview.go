package tui

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"cria/internal/backup"
	"cria/internal/format"
	"cria/internal/hubcache"
)

// The backup view (docs/specs/TUI.md): the backup folder's repositories with
// their items nested, laid out as the cache view is — a list with a details
// panel. Each view shows one place: this list is a truthful reading of the
// folder, and what the cache holds is only a mark on it.
const (
	backupTitle       = "backup"
	backupDetailTitle = "details"
)

// The marks a backup row carries: the cache holds this copy too, or the copy
// does not count — a file missing, of the wrong size, never verified, or the
// repository's manifest unreadable (docs/specs/BACKUP.md).
const (
	cachedWords     = cachedMark + " cached"
	incompleteWords = partialMark + " incomplete"
	unreadableWords = partialMark + " unreadable"
)

// noFinishedWords is a repository folder holding no finished copy yet.
const noFinishedWords = "no finished copies"

// backedMark is the cache view's and the entry list's sign that the folder holds
// a complete, verified copy: of the row, in the cache view; of the model an
// entry would serve, on the entry list, where it reads "restore first"
// (docs/specs/TUI.md).
const (
	backedMark  = "◐"
	backedWords = backedMark + " backed up"
)

// configFileName is where backup_dir is set, named only to say so.
const configFileName = "config.toml"

// folderMsg is one read of the backup folder, for the backup_dir it was asked
// for.
type folderMsg struct {
	dir    string
	folder *backup.Folder
	err    error
}

// folderRead is what the frame knows of the backup folder. The folder is a
// network share, so it is read when it is asked about — when cria opens, when
// the backup view opens, when backup_dir changes — and never on the tick: a
// share that stops answering must cost a stale mark, not a frozen screen
// (docs/specs/BACKUP.md, The folder). One read is in flight at a time; asking
// again while one is out only says the next one is wanted, so a share that hangs
// holds one goroutine and never piles them up.
type folderRead struct {
	dir     string         // the backup_dir the frame last asked about; empty while it is not set
	folder  *backup.Folder // the last answer for dir; nil before one came back or after one failed
	err     error          // why the last read for dir failed
	reading bool           // a read is out
	again   bool           // another was asked for while it was
}

// askFolder asks for a read of the folder the tree names now. A tree with no
// backup_dir has nothing to read, and what was read for an earlier one no longer
// answers anything.
func (m model) askFolder() (model, tea.Cmd) {
	dir := ""
	if m.tree != nil {
		dir = m.tree.Settings.BackupDir
	}
	if dir != m.backupFolder.dir {
		m.backupFolder.folder, m.backupFolder.err = nil, nil
	}
	m.backupFolder.dir = dir
	if dir == "" {
		return m, nil
	}
	if m.backupFolder.reading {
		m.backupFolder.again = true
		return m, nil
	}
	m.backupFolder.reading = true
	read := m.host.backup
	return m, func() tea.Msg {
		folder, err := read(dir)
		return folderMsg{dir: dir, folder: folder, err: err}
	}
}

// askFolderIfMoved asks for a read when backup_dir is not the one last asked
// about: the first tree read, which is when cria opens, and an edit of
// config.toml while it is open.
func (m model) askFolderIfMoved() (model, tea.Cmd) {
	if m.tree == nil || m.tree.Settings.BackupDir == m.backupFolder.dir {
		return m, nil
	}
	return m.askFolder()
}

// folderAnswered takes one read's answer. One asked for a backup_dir the tree
// has since moved away from is dropped; a read asked for while it was out goes
// out now.
func (m model) folderAnswered(msg folderMsg) (model, tea.Cmd) {
	m.backupFolder.reading = false
	if msg.dir == m.backupFolder.dir {
		m.backupFolder.folder, m.backupFolder.err = msg.folder, msg.err
	}
	m = m.reselect(m.cursor())
	if m.backupFolder.again || msg.dir != m.backupFolder.dir {
		m.backupFolder.again = false
		return m.askFolder()
	}
	return m, nil
}

// openBackup is the global key: the view, and a fresh read of what it lists.
func (m model) openBackup() (model, tea.Cmd) {
	return m.show(viewBackup).askFolder()
}

// folder is the last good read, or nil.
func (m model) folder() *backup.Folder { return m.backupFolder.folder }

// backupRowKind is what one row of the backup list stands for.
type backupRowKind int

const (
	keptRepoRow  backupRowKind = iota // a repository: a GGUF one's header, or any other whole
	keptItemRow                       // one quant of a GGUF repository
	keptOlderRow                      // a copy an older revision left, under the unit it is a copy of
)

// backupRow is one line of the list, pointing into the read it was built from.
type backupRow struct {
	kind  backupRowKind
	repo  *backup.Repo
	item  *backup.Item // the unit: a quant, or the whole of a repository that is one; nil on a GGUF header and an unreadable repository
	older *backup.Copy // the older copy, on its row
}

// copyOf is the copy a row is about: the older one on its row, the unit's
// current one otherwise.
func (r backupRow) copyOf() (backup.Copy, bool) {
	switch {
	case r.older != nil:
		return *r.older, true
	case r.item != nil:
		return r.item.Current, true
	}
	return backup.Copy{}, false
}

// backupRows is the list: every repository the folder holds, a GGUF one's quants
// under it, each unit's older copies under the unit.
func (m model) backupRows() []backupRow {
	folder := m.folder()
	if folder == nil {
		return nil
	}
	var rows []backupRow
	for i := range folder.Repos {
		repo := &folder.Repos[i]
		// A repository with no item still has a row: an unreadable one, and one
		// whose first backup has not finished a file yet — a manifest with no
		// records and bytes in partial/, which the header already counts.
		if repo.Err != nil || repo.Kind == hubcache.KindGGUF || len(repo.Items) == 0 {
			rows = append(rows, backupRow{kind: keptRepoRow, repo: repo})
			for j := range repo.Items {
				rows = append(rows, backupRow{kind: keptItemRow, repo: repo, item: &repo.Items[j]})
				rows = append(rows, olderRows(repo, &repo.Items[j])...)
			}
			continue
		}
		for j := range repo.Items {
			rows = append(rows, backupRow{kind: keptRepoRow, repo: repo, item: &repo.Items[j]})
			rows = append(rows, olderRows(repo, &repo.Items[j])...)
		}
	}
	return rows
}

// olderRows is one unit's older copies, each a row of its own.
func olderRows(repo *backup.Repo, item *backup.Item) []backupRow {
	rows := make([]backupRow, 0, len(item.Older))
	for k := range item.Older {
		rows = append(rows, backupRow{kind: keptOlderRow, repo: repo, item: item, older: &item.Older[k]})
	}
	return rows
}

// selectedBackupRow is what the backup cursor is on, if the list has anything.
func (m model) selectedBackupRow() (backupRow, bool) {
	rows := m.backupRows()
	if m.backupSelected < 0 || m.backupSelected >= len(rows) {
		return backupRow{}, false
	}
	return rows[m.backupSelected], true
}

// backupScreen draws the list and its details the way the cache view does.
func (m model) backupScreen(width, rows int) string {
	if width >= sideBySideWidth {
		listWidth := width / 2
		detailWidth := width - listWidth
		return lipgloss.JoinHorizontal(lipgloss.Top,
			pane(paneTitle(backupTitle), listWidth, m.backupListLines(listWidth-4, rows-2)),
			pane(paneTitle(backupDetailTitle), detailWidth, m.backupDetailLines(detailWidth-4, rows-2)))
	}
	detailRows := rows / 2
	listRows := rows - detailRows
	if detailRows < minPaneRows || listRows < minPaneRows {
		return pane(paneTitle(backupTitle), width, m.backupListLines(width-4, rows-2))
	}
	return pane(paneTitle(backupTitle), width, m.backupListLines(width-4, listRows-2)) + "\n" +
		pane(paneTitle(backupDetailTitle), width, m.backupDetailLines(width-4, detailRows-2))
}

// backupListLines is the header the folder is read against, then the rows — or,
// where there is no folder to list, the reason and what to do about it.
func (m model) backupListLines(inner, capacity int) []string {
	read := m.backupFolder
	switch {
	case m.tree == nil:
		return sizeLines([]string{quietStyle.Render("reading the config tree…")}, capacity)
	case read.dir == "":
		return sizeLines([]string{
			noticeStyle.Render("no backup folder: backup_dir is not set"),
			quietStyle.Render("set backup_dir in " + filepath.Join(m.tree.Root, configFileName) + " to a folder on another disk"),
			quietStyle.Render("cria docs lists the key"),
		}, capacity)
	case read.err != nil:
		lines := []string{quietStyle.Render(read.dir), alarmStyle.Render(read.err.Error())}
		var unusable *backup.UnusableError
		if errors.As(read.err, &unusable) {
			lines = append(lines, quietStyle.Render(unusable.Remedy()))
		}
		return sizeLines(lines, capacity)
	case read.folder == nil:
		return sizeLines([]string{quietStyle.Render(read.dir), quietStyle.Render("reading the backup folder…")}, capacity)
	}

	header := m.backupHeaderLines()
	if len(read.folder.Repos) == 0 {
		return sizeLines(append(header, quietStyle.Render("the backup folder holds no model yet")), capacity)
	}
	rows := m.backupRows()
	column := 0
	for _, listed := range rows {
		column = max(column, lipgloss.Width(format.Bytes(backupRowBytes(listed))))
	}
	lines := make([]string, 0, len(rows))
	for i, listed := range rows {
		paint := paintFor(i == m.backupSelected)
		lines = append(lines, sizedLine(paint.marker()+m.backupRowFacts(listed, paint),
			paint.size().Render(format.Bytes(backupRowBytes(listed))), inner, column, paint))
	}
	return sizeLines(append(header, window(lines, m.backupSelected, capacity-len(header))...), capacity)
}

// backupHeaderLines is where the folder is, what it holds in total and what its
// volume has free (docs/specs/TUI.md).
func (m model) backupHeaderLines() []string {
	folder := m.folder()
	totals := []string{
		sizeStyle.Render(format.Bytes(folder.Bytes)) + quietStyle.Render(" held"),
		sizeStyle.Render(format.Bytes(folder.Free)) + quietStyle.Render(" free"),
		quietStyle.Render(fmt.Sprintf("%d repos", len(folder.Repos))),
	}
	return []string{quietStyle.Render(folder.Dir), strings.Join(totals, factSeparator)}
}

// backupRowFacts is what one row says about itself.
func (m model) backupRowFacts(listed backupRow, paint rowPaint) string {
	var facts []string
	switch listed.kind {
	case keptItemRow:
		facts = append(facts, paint.pad(itemIndent)+paint.name().Render(listed.item.Label))
	case keptOlderRow:
		indent := itemIndent
		if listed.repo.Kind == hubcache.KindGGUF {
			indent += itemIndent
		}
		facts = append(facts, paint.pad(indent)+paint.quiet().Render(
			"older copy"+detailSeparator+shortRevision(listed.older.Revision)+detailSeparator+verifiedDay(*listed.older)))
	default:
		facts = append(facts, paint.name().Render(listed.repo.ID))
		if listed.repo.Err != nil {
			// Nothing was read, so nothing says what kind it is.
			return paint.join(append(facts, paint.notice().Render(unreadableWords))...)
		}
		if len(listed.repo.Items) == 0 {
			return paint.join(append(facts, paint.quiet().Render(noFinishedWords))...)
		}
		facts = append(facts, paint.quiet().Render(keptKindWords(listed.repo)))
	}

	held, isCopy := listed.copyOf()
	if !isCopy {
		return paint.join(facts...)
	}
	if revision, cached := m.cacheHolds(listed.repo, listed.item.Label); cached && revision == held.Revision {
		facts = append(facts, paint.ready().Render(cachedWords))
	}
	if !held.Complete {
		facts = append(facts, paint.notice().Render(incompleteWords))
	}
	return paint.join(facts...)
}

// backupRowBytes is what one row's copy holds; a repository row, what its folder
// occupies.
func backupRowBytes(listed backupRow) int64 {
	if listed.kind == keptRepoRow && listed.item == nil {
		return listed.repo.Bytes
	}
	held, _ := listed.copyOf()
	return held.Bytes
}

// keptKindWords says what a backed-up repository is, as the cache view says it.
func keptKindWords(repo *backup.Repo) string {
	if repo.Type != hubcache.RepoModel {
		return repo.Kind.String() + " " + string(repo.Type)
	}
	return repo.Kind.String()
}

// cacheHolds is the revision the cache holds a unit whole and complete in — the
// fact a backup row's "cached" mark and its details say.
func (m model) cacheHolds(repo *backup.Repo, label string) (string, bool) {
	if m.cache == nil {
		return "", false
	}
	cached, found := m.cache.Repo(repo.ID)
	if !found || cached.Type != repo.Type {
		return "", false
	}
	files, complete := unitFiles(cached, label)
	if !complete {
		return "", false
	}
	return cached.CurrentRevision(files)
}

// unitFiles is a cached unit's files and whether the walk calls it complete: a
// quant of a GGUF repository, or the repository whole.
func unitFiles(repo *hubcache.Repo, label string) ([]hubcache.File, bool) {
	if label == "" {
		return repo.Files, repo.Complete && len(repo.Files) > 0
	}
	for i := range repo.Items {
		if repo.Items[i].Label == label {
			return repo.Items[i].Files, repo.Items[i].Complete
		}
	}
	return nil, false
}

// backupDetailLines is the highlighted row in full: the revision, the files
// with their sizes, when the copy was verified, and why it does not count where
// it does not.
func (m model) backupDetailLines(inner, capacity int) []string {
	selected, ok := m.selectedBackupRow()
	if !ok {
		return sizeLines(nil, capacity)
	}
	detail := &details{inner: inner}
	repo := selected.repo
	detail.add("repo", repo.ID, factStyle)
	if repo.Err != nil {
		detail.add("state", "unreadable — "+repo.Err.Error(), alarmStyle)
		detail.add("dir", repo.Dir, factStyle)
		return sizeLines(detail.lines, capacity)
	}
	if repo.FromPrev {
		detail.add("manifest", "manifest.json could not be read; this is manifest.json.prev", noticeStyle)
	}
	if len(repo.Items) == 0 {
		detail.add("state", noFinishedWords+" — a backup that has not finished a file yet", noticeStyle)
		detail.add("size", format.Bytes(repo.Bytes)+" on disk", sizeStyle)
		detail.add("dir", repo.Dir, factStyle)
		return sizeLines(detail.lines, capacity)
	}
	detail.add("kind", keptKindWords(repo), factStyle)

	held, isCopy := selected.copyOf()
	if !isCopy {
		detail.add("size", format.Bytes(repo.Bytes)+" on disk", sizeStyle)
		detail.add("quants", fmt.Sprintf("%d", len(repo.Items)), factStyle)
		detail.add("dir", repo.Dir, factStyle)
		return sizeLines(detail.lines, capacity)
	}

	if selected.item.Label != "" {
		detail.add("quant", selected.item.Label, factStyle)
	}
	detail.add("revision", held.Revision, factStyle)
	if selected.older != nil {
		detail.add("copy", "an older copy — the current one is "+shortRevision(selected.item.Current.Revision), quietStyle)
	}
	detail.add("size", format.Bytes(held.Bytes), sizeStyle)
	if held.Complete {
		detail.add("verified", stamp(held.Verified.Local()), factStyle)
	} else {
		detail.add("state", "incomplete — not restored from, and no reason a cached file is safe to delete", alarmStyle)
	}
	detail.add("cache", m.cacheWords(repo, selected.item.Label, held), factStyle)
	for i, r := range held.Records {
		label := "files"
		if i > 0 {
			label = ""
		}
		line := r.Path + detailSeparator + format.Bytes(r.Size)
		style := factStyle
		if !r.Counts() {
			line += detailSeparator + r.Problem
			style = noticeStyle
		}
		detail.add(label, line, style)
	}
	return sizeLines(detail.lines, capacity)
}

// cacheWords says what the cache holds of this unit, against this copy.
func (m model) cacheWords(repo *backup.Repo, label string, held backup.Copy) string {
	revision, cached := m.cacheHolds(repo, label)
	switch {
	case !cached:
		return "not in the cache"
	case revision == held.Revision:
		return "the cache holds this copy"
	}
	return "the cache holds revision " + shortRevision(revision)
}

// verifiedDay is when a copy was verified, at a list row's resolution, or why it
// was not.
func verifiedDay(held backup.Copy) string {
	if !held.Complete {
		return "incomplete"
	}
	return day(held.Verified.Local())
}

// shortRevision is a revision at the length people read commits at.
func shortRevision(revision string) string {
	if len(revision) > 8 {
		return revision[:8]
	}
	return revision
}

// backedCopy is the folder's complete, verified copy of one cache row's unit,
// for the row's mark and its details: a quant, or a repository that is one unit.
// A GGUF repository's own row is backed up when every one of its quants is.
func (m model) backedCopy(listed cacheRow) (backup.Copy, bool) {
	folder := m.folder()
	switch {
	case folder == nil:
		return backup.Copy{}, false
	case listed.kind == itemRow:
		return folder.CopyOf(listed.repo, listed.item.Label, listed.item.Files)
	case listed.kind != repoRow:
		return backup.Copy{}, false
	case listed.repo.Kind != hubcache.KindGGUF:
		return folder.CopyOf(listed.repo, "", listed.repo.Files)
	}
	if len(listed.repo.Items) == 0 {
		return backup.Copy{}, false
	}
	for i := range listed.repo.Items {
		if _, backed := folder.CopyOf(listed.repo, listed.repo.Items[i].Label, listed.repo.Items[i].Files); !backed {
			return backup.Copy{}, false
		}
	}
	return backup.Copy{}, true
}

// backupDetail is the cache details panel's line about the backup: which
// revision is backed up and when it was verified (docs/specs/CACHE.md). It says
// nothing while backup_dir is unset, and why when the folder could not be read.
func (m model) backupDetail(detail *details, listed cacheRow) {
	read := m.backupFolder
	switch {
	case read.dir == "":
		return
	case read.err != nil:
		detail.add("backup", "cannot tell — "+read.err.Error(), quietStyle)
		return
	case read.folder == nil:
		detail.add("backup", "reading the backup folder…", quietStyle)
		return
	}
	held, backed := m.backedCopy(listed)
	switch {
	case !backed && listed.kind == repoRow && listed.repo.Kind == hubcache.KindGGUF:
		detail.add("backup", "not every quant has a verified copy", quietStyle)
		return
	case !backed:
		detail.add("backup", "no verified copy of this revision", quietStyle)
		return
	case listed.kind == repoRow && listed.repo.Kind == hubcache.KindGGUF:
		detail.add("backup", "every quant has a verified copy", backedStyle)
		return
	}
	detail.add("backup", "revision "+held.Revision+detailSeparator+"verified "+stamp(held.Verified.Local()), backedStyle)
}

package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"cria/internal/backup"
	"cria/internal/format"
	"cria/internal/hubcache"
)

// Deleting from the backup (docs/specs/BACKUP.md, Delete), and what the cache
// view's own delete says about the backup. Both read the share, so both run off
// the UI thread: the backup view's plan and execute, and the one repository the
// cache view's confirmation reads again as it opens (docs/specs/CACHE.md).

// shelf is the backup folder's half of deletion as the frame drives it: the
// plan, the execute, and the read of one repository the cache view's
// confirmation asks for. Each is internal/backup's own call.
type shelf struct {
	plan   func(dir, cacheRoot string, target backup.DeleteTarget) (*backup.DeletePlan, error)
	delete func(plan *backup.DeletePlan) (backup.Deleted, error)
	repo   func(dir, cacheRoot, id string, repoType hubcache.RepoType) (*backup.Repo, error)
}

// The answers the backup's delete comes back with.
type (
	keptPlannedMsg struct {
		plan *backup.DeletePlan
		err  error
	}
	keptDeletedMsg struct {
		target  backup.DeleteTarget
		deleted backup.Deleted
		err     error
	}
	// backupCheckedMsg is the backup's answer for the cache delete being
	// confirmed: the repository's record read again, or why it could not be.
	backupCheckedMsg struct {
		plan *hubcache.Plan // the plan it was asked for, which it answers only while that one is up
		repo *backup.Repo   // nil when the folder holds no backup of the repository
		err  error
	}
)

// keptTarget is the unit a backup row stands for: an older copy on its row, an
// item's current copy on a quant's, and a repository whole on a repository's.
func keptTarget(selected backupRow) backup.DeleteTarget {
	target := backup.DeleteTarget{Repo: selected.repo.ID, Type: selected.repo.Type, Kind: backup.DeleteRepo}
	switch selected.kind {
	case keptOlderRow:
		target.Kind, target.Label, target.Revision = backup.DeleteOlder, selected.item.Label, selected.older.Revision
	case keptItemRow:
		target.Kind, target.Label, target.Revision = backup.DeleteCurrent, selected.item.Label, selected.item.Current.Revision
	}
	return target
}

// deleteKeptSelected is x in the backup view: plan deleting the highlighted
// row. A job working on the repository refuses here, as it does again at the
// confirmation and in the execute.
func (m model) deleteKeptSelected() (tea.Model, tea.Cmd) {
	selected, ok := m.selectedBackupRow()
	folder := m.folder()
	if !ok || folder == nil {
		return m, nil
	}
	if m.cache == nil {
		m.alert = alert{text: "the hub cache has not been read yet; try again in a moment", bad: true}
		return m, nil
	}
	target := keptTarget(selected)
	if err := m.jobRefusesDelete(target); err != nil {
		m.alert = alert{text: err.Error(), bad: true}
		return m, nil
	}
	// The plan walks the cache itself to say whether this is the only copy: the
	// frame's last walk may be from before a delete in the cache view.
	plan, dir, root := m.host.shelf.plan, folder.Dir, m.cache.Root
	return m, func() tea.Msg {
		made, err := plan(dir, root, target)
		return keptPlannedMsg{plan: made, err: err}
	}
}

// jobRefusesDelete asks the job's state now — local, so the key can — whether
// a running job refuses this delete.
func (m model) jobRefusesDelete(target backup.DeleteTarget) error {
	status, err := m.host.jobs.Status()
	if err != nil && status.Running {
		return fmt.Errorf("a backup job is running and its record cannot be read (%v); a delete from the backup waits for it", err)
	}
	return status.DeleteRefusal(target.Repo, target.Type)
}

// keptPlanned takes the plan: the confirmation, or why there is none.
func (m model) keptPlanned(msg keptPlannedMsg) model {
	if msg.err != nil {
		m.alert = alert{text: msg.err.Error(), bad: true}
		return m
	}
	m.confirm = &deletion{kept: msg.plan}
	m.alert = alert{}
	return m
}

// executeKept is y on a backup delete: the job asked again, then the execute,
// which re-reads the manifest and refuses when it no longer matches the plan.
func (m model) executeKept() (tea.Model, tea.Cmd) {
	plan := m.confirm.kept
	if err := m.jobRefusesDelete(plan.Target); err != nil {
		m.confirm = nil
		m.alert = alert{text: err.Error(), bad: true}
		return m, nil
	}
	deleting := *m.confirm
	deleting.note = "deleting…"
	m.confirm = &deleting
	execute := m.host.shelf.delete
	return m, func() tea.Msg {
		deleted, err := execute(plan)
		return keptDeletedMsg{target: plan.Target, deleted: deleted, err: err}
	}
}

// keptDeleted takes the execute's answer and reads the folder again either way:
// what is on screen described a folder that has just changed, or one that had
// already changed under the plan.
func (m model) keptDeleted(msg keptDeletedMsg) (model, tea.Cmd) {
	m.confirm = nil
	var changed *backup.ChangedError
	reclaimed := fmt.Sprintf("reclaimed %s from %s", format.Bytes(msg.deleted.Reclaimed), msg.target)
	switch {
	case errors.As(msg.err, &changed):
		m.alert = alert{text: changed.Error() + " — showing it fresh"}
	case msg.err != nil:
		text := msg.err.Error()
		if msg.deleted.Reclaimed > 0 {
			text += fmt.Sprintf(" (%s came back before it stopped)", format.Bytes(msg.deleted.Reclaimed))
		}
		m.alert = alert{text: text, bad: true}
	case len(msg.deleted.Stays) > 0:
		m.alert = alert{text: reclaimed + "; left: " + strings.Join(msg.deleted.Stays, "; ")}
	default:
		m.alert = alert{text: reclaimed}
	}
	return m.askFolder()
}

// keptConfirmPanel renders a backup delete's plan: what it reclaims, what it
// removes, whether it is the only copy, and what it leaves.
func (m model) keptConfirmPanel(width, rows int) string {
	plan := m.confirm.kept
	detail := &details{inner: width - 4}
	detail.lines = []string{noticeStyle.Render("delete " + plan.Target.String() + "?")}
	detail.add("reclaims", format.Bytes(plan.Bytes), factStyle)
	removes := fmt.Sprintf("%d records, %s", len(plan.Records), files(len(plan.Files)))
	if plan.Whole {
		removes = fmt.Sprintf("%d records, every file, and the repository's folder", len(plan.Records))
	}
	detail.add("removes", removes, factStyle)
	if len(plan.Only) > 0 {
		detail.add("only copy", "the only copy of "+strings.Join(plan.Only, ", ")+": the cache does not hold it whole at that revision", alarmStyle)
	} else {
		detail.add("cache", "the cache holds what this removes, whole at the same revision", quietStyle)
	}
	for i, name := range plan.Stays {
		label := "stays"
		if i > 0 {
			label = ""
		}
		detail.add(label, name+": cria did not write it, so it stays, and the folder with it", noticeStyle)
	}
	tail := []string{"", quietStyle.Render("y deletes it; esc leaves it alone.")}
	if m.confirm.note != "" {
		tail = append(tail, noticeStyle.Render(m.confirm.note))
	}
	capacity := rows - 2
	body := detail.lines
	if over := len(body) + len(tail) - capacity; over > 0 {
		body = body[:max(len(body)-over, 0)]
	}
	return pane(paneTitle(deleteScope), width, sizeLines(append(body, tail...), capacity))
}

// checksBackup says whether a cache delete's confirmation carries the backup's
// line: a quant, a repository and a re-upload's old copies are what the folder
// can hold a copy of; an unfinished download is not.
func checksBackup(plan *hubcache.Plan) bool {
	switch plan.Target.Kind {
	case hubcache.TargetQuant, hubcache.TargetRepo, hubcache.TargetSuperseded:
		return true
	}
	return false
}

// checkBackup asks the folder about the repository a cache delete takes from,
// as its confirmation opens.
func (m model) checkBackup(plan *hubcache.Plan) tea.Cmd {
	if m.tree == nil || m.tree.Settings.BackupDir == "" || m.cache == nil || !checksBackup(plan) {
		return nil
	}
	cached, found := m.cache.Repo(plan.Target.Repo)
	if !found {
		return nil
	}
	read, dir, root, id, repoType := m.host.shelf.repo, m.tree.Settings.BackupDir, m.cache.Root, cached.ID, cached.Type
	return func() tea.Msg {
		repo, err := read(dir, root, id, repoType)
		return backupCheckedMsg{plan: plan, repo: repo, err: err}
	}
}

// backupChecked takes the folder's answer, while the delete it was asked for is
// still the one up.
func (m model) backupChecked(msg backupCheckedMsg) model {
	if m.confirm == nil || m.confirm.plan != msg.plan {
		return m
	}
	answered := *m.confirm
	answered.checked = &msg
	m.confirm = &answered
	return m
}

// backupLine is the cache delete confirmation's line about the backup: whether
// a verified copy of what it removes is there, and which. It says it is
// checking until the folder answers.
func (m model) backupLine(detail *details) {
	plan := m.confirm.plan
	if m.tree == nil || m.tree.Settings.BackupDir == "" || !checksBackup(plan) {
		return
	}
	checked := m.confirm.checked
	switch {
	case checked == nil:
		detail.add("backup", "checking the backup…", quietStyle)
		return
	case checked.err != nil:
		detail.add("backup", "cannot tell — "+checked.err.Error(), noticeStyle)
		return
	}
	cached, found := m.cache.Repo(plan.Target.Repo)
	if !found {
		return
	}
	folder := &backup.Folder{}
	if checked.repo != nil {
		folder.Repos = []backup.Repo{*checked.repo}
	}
	words, backed := backupWords(folder, cached, plan.Target)
	style := noticeStyle
	if backed {
		style = backedStyle
	}
	detail.add("backup", words, style)
}

// backupWords says what the folder holds of what a cache delete removes, and
// whether all of it has a verified copy there.
func backupWords(folder *backup.Folder, cached *hubcache.Repo, target hubcache.Target) (string, bool) {
	switch target.Kind {
	case hubcache.TargetQuant:
		return unitWords(folder, cached, target.Quant)
	case hubcache.TargetSuperseded:
		return oldCopiesWords(folder, cached, target.Quant)
	}
	if cached.Kind != hubcache.KindGGUF {
		return unitWords(folder, cached, "")
	}
	var missing []string
	for _, item := range cached.Items {
		if _, backed := folder.CopyOf(cached, item.Label); !backed {
			missing = append(missing, item.Label)
		}
	}
	switch {
	case len(cached.Items) == 0:
		return "no verified copy of it is in the backup", false
	case len(missing) == 0:
		return "every quant has a verified copy in the backup", true
	case len(missing) == len(cached.Items):
		return "no verified copy of any quant is in the backup", false
	}
	return "no verified copy of " + strings.Join(missing, ", ") + " is in the backup", false
}

// unitWords is one unit's line: the copy's revision and when it was verified.
func unitWords(folder *backup.Folder, cached *hubcache.Repo, label string) (string, bool) {
	held, backed := folder.CopyOf(cached, label)
	if !backed {
		return "no verified copy of this revision is in the backup", false
	}
	return "a verified copy is in the backup: revision " + shortRevision(held.Revision) +
		detailSeparator + "verified " + day(held.Verified.Local()), true
}

// oldCopiesWords is a re-upload's old copies' line: whether the backup holds
// each revision they are files of, whole.
func oldCopiesWords(folder *backup.Folder, cached *hubcache.Repo, label string) (string, bool) {
	files := cached.Superseded
	if label != "" {
		if item, found := cached.Item(label); found {
			files = item.Superseded
		}
	}
	byRevision := map[string][]hubcache.File{}
	for _, file := range files {
		for _, revision := range file.Revisions {
			byRevision[revision] = append(byRevision[revision], file)
		}
	}
	revisions := make([]string, 0, len(byRevision))
	for revision := range byRevision {
		revisions = append(revisions, revision)
	}
	slices.Sort(revisions)
	var held, missing []string
	for _, revision := range revisions {
		if _, backed := folder.CopyAt(cached.ID, cached.Type, label, revision, byRevision[revision]); backed {
			held = append(held, shortRevision(revision))
		} else {
			missing = append(missing, shortRevision(revision))
		}
	}
	switch {
	case len(revisions) == 0 || len(held) == 0:
		return "no verified copy of these old copies is in the backup", false
	case len(missing) == 0:
		return "a verified copy of revision " + strings.Join(held, ", ") + " is in the backup", true
	}
	return "a verified copy of revision " + strings.Join(held, ", ") + " is in the backup; none of " + strings.Join(missing, ", "), false
}

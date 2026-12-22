package cli

import (
	"encoding/json"
	"strings"
	"time"

	"cria/internal/format"
	"cria/internal/serve"
	"cria/internal/statusdoc"
)

// status runs `cria status [--json]`.
//
// Both faces report the same facts — the ones the TUI's status box shows
// (docs/specs/SERVE.md) — for every record cria holds, live or exited, plus the
// record files it could not read. The exit code is the question a script asks
// with it: zero when at least one server is live, non-zero when none is
// (docs/specs/CLI.md).
//
// This host's router is one of those servers, and it is reported here for that
// reason alone: cria started it and holds its record. It reads differently
// because it is a different thing — no entry, no model reference, and the models
// it holds are its own to report — so it is a block of its own rather than a row
// among the entries' (docs/specs/SERVE.md, The router).
func (a *app) status(args []string) int {
	rest, asJSON, unknown := splitFlag(args, jsonFlag)
	if unknown != "" {
		return a.usage("status: unknown flag %s; usage: cria status [%s]", unknown, jsonFlag)
	}
	if len(rest) > 0 {
		return a.usage("status: takes no arguments (got %s); usage: cria status [%s]",
			strings.Join(rest, ", "), jsonFlag)
	}

	manager, err := a.servers()
	if err != nil {
		return a.fail("status: %v", err)
	}
	listing, err := manager.Snapshots()
	if err != nil {
		return a.fail("status: %v", err)
	}
	router, err := statusdoc.ObserveRouter(manager)
	if err != nil {
		return a.fail("status: %v", err)
	}

	if asJSON {
		document, err := json.MarshalIndent(statusdoc.Of(listing, router), "", "  ")
		if err != nil {
			return a.fail("status: cannot encode the status document: %v", err)
		}
		a.printf("%s\n", document)
	} else {
		a.reportStatus(listing, router)
	}

	for _, server := range listing.Servers {
		if server.Phase != serve.PhaseExited {
			return exitOK
		}
	}
	if router.Found && router.Status.Phase != serve.PhaseExited {
		return exitOK
	}
	return exitFailure
}

// reportStatus writes the human report: one block per record, then the records
// cria refused, then the router this host runs.
func (a *app) reportStatus(listing serve.StatusListing, router statusdoc.RouterObservation) {
	if len(listing.Servers) == 0 && len(listing.Broken) == 0 && !router.Found {
		a.printf("no servers: cria holds no state records; start one with `cria start <id>`\n")
		return
	}

	blocks := 0
	for _, server := range listing.Servers {
		if blocks > 0 {
			a.printf("\n")
		}
		a.reportServer(server)
		blocks++
	}
	for _, broken := range listing.Broken {
		if blocks > 0 {
			a.printf("\n")
		}
		a.printf("%s  unreadable record  %s\n", broken.EntryID, broken.Path)
		a.printf("  %v\n", broken.Err)
		a.printf("  delete that file once the pid it names is gone\n")
		blocks++
	}
	if router.Found {
		if blocks > 0 {
			a.printf("\n")
		}
		a.reportRouter(router.Status)
		if router.Status.Phase != serve.PhaseExited {
			a.reportRouterChildren(router.Children)
		}
	}
}

// reportServer is one server's block. An exited record is a crash report rather
// than a server, so nothing is claimed about what it costs or what it answers —
// it carries its launch, its command and its log, which is what a crash is read
// from (docs/specs/SERVE.md).
func (a *app) reportServer(status serve.Status) {
	a.printf("%s  %s  %s  %s\n", status.EntryID, status.Phase, status.Backend,
		format.HubReference(status.Repo, status.Quant))

	if status.Phase == serve.PhaseExited {
		a.printf("  pid %d on %s is gone; launched %s\n",
			status.PID, address(status.Record), status.LaunchedAt.Format(time.DateTime))
	} else {
		a.printf("  pid %d on %s, up %s\n", status.PID, address(status.Record), status.Uptime.Round(time.Second))
		if status.Stats.RSSBytes > 0 || status.Stats.CPUPercent > 0 {
			a.printf("  memory %s, cpu %.1f%%\n", format.Bytes(status.Stats.RSSBytes), status.Stats.CPUPercent)
		}
		a.printf("  health %s: %s\n", status.Health.URL, status.Health.Detail)
		if status.Phase == serve.PhaseDownloading {
			a.printf("  downloading %s\n", downloaded(status.Progress))
		}
	}

	// The picks sit against the command they composed: a combination is what the
	// server is, and the line below is what that came to (docs/specs/SERVE.md).
	// A flat entry picked nothing, so there is no line — its block is the one it
	// always was.
	if len(status.Selection) > 0 {
		a.printf("  picks %s\n", format.Picks(status.Selection))
	}
	a.printf("  command %s\n", strings.Join(status.Command, " "))
	a.printf("  log %s\n", status.LogPath)
}

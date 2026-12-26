package serve

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"cria/internal/config"
	"cria/internal/picks"
)

// clientEntry is the entry with choices, saying what its clients need: the long
// context changes one of the entry's keys and adds one.
func clientEntry() config.Entry {
	entry := choicesEntry()
	entry.Client = map[string]any{"context_window": int64(131072), "reasoning": true}
	entry.Choices[1].Options[1].Client = map[string]any{"context_window": int64(9007199254740993), "levels": []any{"high"}}
	return entry
}

// recordedClient is the client table a later invocation reads for one entry.
func recordedClient(t *testing.T, manager *Manager, id string) map[string]any {
	t.Helper()
	record, found, err := manager.loadRecord(id)
	if err != nil || !found {
		t.Fatalf("reading the record of %s back: found=%v, %v", id, found, err)
	}
	return record.Client
}

// Every start records the client table its picks resolve to, and a number comes
// back as it was written (docs/specs/SERVE.md, State records).
func TestAStartRecordsTheClientTableOfItsPicks(t *testing.T) {
	host := &fakeHost{}
	manager := newManager(t, host)
	entry := clientEntry()

	startPicked(t, manager, host, entry, config.Selection{"quant": "q4", "context": "long"}, 4242)

	want := map[string]any{"context_window": json.Number("9007199254740993"), "reasoning": true, "levels": []any{"high"}}
	if got := recordedClient(t, manager, entry.ID); !reflect.DeepEqual(got, want) {
		t.Errorf("the record's client table is %v, want %v", got, want)
	}
}

// A start of an entry that declares none writes no key, and a record without one
// — an older cria's too — reads as an empty table and is not refused.
func TestARecordWithoutAClientTableReadsAsEmpty(t *testing.T) {
	host := &fakeHost{}
	manager := newManager(t, host)
	startOne(t, manager, host, llamaEntry(), 4242)

	if written := readFile(t, manager.recordPath("qwen")); strings.Contains(written, "client") {
		t.Errorf("the record of an entry with no client table carries one:\n%s", written)
	}
	writeRecordFile(t, manager, "older", strings.ReplaceAll(validRecord, `"qwen"`, `"older"`))
	for _, id := range []string{"qwen", "older"} {
		if client := recordedClient(t, manager, id); len(client) != 0 {
			t.Errorf("the record of %s has the client table %v, want none", id, client)
		}
	}
}

// A restore is a start of today's entry under the held picks, so what it records
// is today's table under those picks.
func TestARestoreRecordsTheClientTableOfTheEntryItStarts(t *testing.T) {
	host := &fakeHost{dieOnTerm: true}
	manager := newManager(t, host)
	entry := clientEntry()
	picked := config.Selection{"quant": "q6", "context": "long"}
	running, _ := startPicked(t, manager, host, entry, picked, 4242)
	held, _, err := manager.Displace(running)
	if err != nil {
		t.Fatalf("displacing %s: %v", running.EntryID, err)
	}

	entry.Client = map[string]any{"reasoning": false}
	manager.spawn = (&fakeSpawner{pid: 4343}).launch
	host.alive[4343] = identityOf(strings.Join(composedFor(t, entry, picked), " "))
	if _, err := manager.Restore(treeOf(entry), held, usableReport()); err != nil {
		t.Fatalf("putting %s back: %v", held.EntryID, err)
	}

	want := map[string]any{"context_window": json.Number("9007199254740993"), "reasoning": false, "levels": []any{"high"}}
	if got := recordedClient(t, manager, entry.ID); !reflect.DeepEqual(got, want) {
		t.Errorf("the restored record's client table is %v, want %v", got, want)
	}
}

// The router serves no one entry: a client table on one it holds changes neither
// the preset nor the router's record.
func TestTheRouterCarriesNoClientTable(t *testing.T) {
	started := func(entry config.Entry) (string, Record) {
		host := &fakeHost{}
		manager := newManager(t, host)
		held := picks.Router{}
		held.Include(entry.ID, config.Selection{"quant": "q4", "context": "long"})
		routerStore(t, manager, held)
		record, models := startRouterFor(t, manager, host, routerTree(routerConfig(), entry), 4242)
		if len(models.Served) != 1 {
			t.Fatalf("the router serves %+v, want the one entry it holds", models)
		}
		return readFile(t, record.Preset), record
	}

	without, _ := started(choicesEntry())
	with, record := started(clientEntry())
	if with != without {
		t.Errorf("the preset with a client table is\n%s\nwant it unchanged:\n%s", with, without)
	}
	if record.Client != nil {
		t.Errorf("the router's record carries the client table %v", record.Client)
	}
}

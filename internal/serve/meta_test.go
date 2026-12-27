package serve

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"cria/internal/config"
	"cria/internal/picks"
)

// metaEntry is the entry with choices, with a meta table: the long
// context changes one of the entry's keys and adds one.
func metaEntry() config.Entry {
	entry := choicesEntry()
	entry.Meta = map[string]any{"context_window": int64(131072), "reasoning": true}
	entry.Choices[1].Options[1].Meta = map[string]any{"context_window": int64(9007199254740993), "levels": []any{"high"}}
	return entry
}

// recordedMeta is the meta table a later invocation reads for one entry.
func recordedMeta(t *testing.T, manager *Manager, id string) map[string]any {
	t.Helper()
	record, found, err := manager.loadRecord(id)
	if err != nil || !found {
		t.Fatalf("reading the record of %s back: found=%v, %v", id, found, err)
	}
	return record.Meta
}

// Every start records the meta table its picks resolve to, and a number comes
// back as it was written (docs/specs/SERVE.md, State records).
func TestAStartRecordsTheMetaTableOfItsPicks(t *testing.T) {
	host := &fakeHost{}
	manager := newManager(t, host)
	entry := metaEntry()

	startPicked(t, manager, host, entry, config.Selection{"quant": "q4", "context": "long"}, 4242)

	want := map[string]any{"context_window": json.Number("9007199254740993"), "reasoning": true, "levels": []any{"high"}}
	if got := recordedMeta(t, manager, entry.ID); !reflect.DeepEqual(got, want) {
		t.Errorf("the record's meta table is %v, want %v", got, want)
	}
	var written map[string]any
	if err := json.Unmarshal([]byte(readFile(t, manager.recordPath(entry.ID))), &written); err != nil {
		t.Fatal(err)
	}
	if table, ok := written["meta"].(map[string]any); !ok || len(table) != len(want) {
		t.Errorf("the record file holds %v under meta, want the table", written["meta"])
	}
}

// A number is read the same off the record a start returns and off the file, and what
// is not an integer is not one.
func TestARecordsMetaIntegerIsReadAsTheEntryWroteIt(t *testing.T) {
	host := &fakeHost{}
	manager := newManager(t, host)
	entry := metaEntry()
	entry.Meta["slots"], entry.Meta["temperature"] = "two", 1.5
	started, _ := startPicked(t, manager, host, entry, config.Selection{"quant": "q4", "context": "long"}, 4242)
	read, _, err := manager.loadRecord(entry.ID)
	if err != nil {
		t.Fatal(err)
	}

	for name, record := range map[string]Record{"started": started, "read back": read} {
		if tokens, set := record.MetaInteger(config.MetaContextWindow); !set || tokens != 9007199254740993 {
			t.Errorf("%s: the context window is %d (%v)", name, tokens, set)
		}
		for _, key := range []string{config.MetaSlots, "temperature", "nothing"} {
			if number, set := record.MetaInteger(key); set {
				t.Errorf("%s: %s reads as the integer %d", name, key, number)
			}
		}
	}
}

// A number no int64 holds, which a record edited by hand can carry, is not read as the
// nearest one that fits.
func TestARecordsMetaIntegerOutOfRangeIsNone(t *testing.T) {
	for _, written := range []string{"99999999999999999999", "-99999999999999999999"} {
		record := Record{Meta: map[string]any{config.MetaSlots: json.Number(written)}}
		if number, set := record.MetaInteger(config.MetaSlots); set || number != 0 {
			t.Errorf("%s reads as %d (%v), want 0 and not set", written, number, set)
		}
	}
}

// A start of an entry that declares none writes no key, and a record without one
// — an older cria's too — reads as an empty table and is not refused.
func TestARecordWithoutAMetaTableReadsAsEmpty(t *testing.T) {
	host := &fakeHost{}
	manager := newManager(t, host)
	startOne(t, manager, host, llamaEntry(), 4242)

	if written := readFile(t, manager.recordPath("qwen")); strings.Contains(written, `"meta"`) {
		t.Errorf("the record of an entry with no meta table carries one:\n%s", written)
	}
	writeRecordFile(t, manager, "older", strings.ReplaceAll(validRecord, `"qwen"`, `"older"`))
	for _, id := range []string{"qwen", "older"} {
		if meta := recordedMeta(t, manager, id); len(meta) != 0 {
			t.Errorf("the record of %s has the meta table %v, want none", id, meta)
		}
	}
}

// A restore is a start of today's entry under the held picks, so what it records
// is today's table under those picks.
func TestARestoreRecordsTheMetaTableOfTheEntryItStarts(t *testing.T) {
	host := &fakeHost{dieOnTerm: true}
	manager := newManager(t, host)
	entry := metaEntry()
	picked := config.Selection{"quant": "q6", "context": "long"}
	running, _ := startPicked(t, manager, host, entry, picked, 4242)
	held, _, err := manager.Displace(running)
	if err != nil {
		t.Fatalf("displacing %s: %v", running.EntryID, err)
	}

	entry.Meta = map[string]any{"reasoning": false}
	manager.spawn = (&fakeSpawner{pid: 4343}).launch
	host.alive[4343] = identityOf(strings.Join(composedFor(t, entry, picked), " "))
	if _, err := manager.Restore(treeOf(entry), held, usableReport()); err != nil {
		t.Fatalf("putting %s back: %v", held.EntryID, err)
	}

	want := map[string]any{"context_window": json.Number("9007199254740993"), "reasoning": false, "levels": []any{"high"}}
	if got := recordedMeta(t, manager, entry.ID); !reflect.DeepEqual(got, want) {
		t.Errorf("the restored record's meta table is %v, want %v", got, want)
	}
}

// The router serves no one entry: a meta table on one it holds changes neither
// the preset nor the router's record.
func TestTheRouterCarriesNoMetaTable(t *testing.T) {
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
	with, record := started(metaEntry())
	if with != without {
		t.Errorf("the preset with a meta table is\n%s\nwant it unchanged:\n%s", with, without)
	}
	if record.Meta != nil {
		t.Errorf("the router's record carries the meta table %v", record.Meta)
	}
}

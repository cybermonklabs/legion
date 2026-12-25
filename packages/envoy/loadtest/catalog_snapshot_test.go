package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestACatalogSnapshotRefusesAFieldOrValueOutsideItsForm: a snapshot holding a field outside the
// form, at the top or in a table, is refused naming the field, so no row's value reaches the
// harness; so is one with no time or a time in the future, a state outside read, not_readable and
// missed, a database named twice or with no name, a relation named twice in one schema, a negative
// size or counter, and a database not read with no reason or holding what only a read holds; the
// templates are dropped whatever they hold, and one table name in two schemas is two tables.
func TestACatalogSnapshotRefusesAFieldOrValueOutsideItsForm(t *testing.T) {
	at := catalogTestNow.Add(-time.Hour).Format(time.RFC3339)
	valid := func(databases string) string {
		return fmt.Sprintf(`{"started_at":%q,"complete":true,"databases":[%s]}`, at, databases)
	}
	table := func(schema, name, extra string) string {
		return fmt.Sprintf(`{"schema":%q,"name":%q,"bytes":8192,"columns":[{"name":"id","type":"bigint","not_null":true}],"n_tup_ins":1,"n_tup_upd":0,"n_tup_del":0%s}`, schema, name, extra)
	}
	read := func(tables, extra string) string {
		return fmt.Sprintf(`{"name":"ledger","state":"read","total_bytes":81920,"tables":[%s]%s}`, tables, extra)
	}
	for _, c := range []struct{ what, body, want string }{
		{"a field outside the form", fmt.Sprintf(`{"started_at":%q,"complete":true,"databases":[],"rows":[["a"]]}`, at), `"rows"`},
		{"a row's value in a table", valid(read(table("public", "t", `,"sample":"a value"`), "")), `"sample"`},
		{"no time", `{"complete":true,"databases":[]}`, "started_at"},
		{"a time in the future", fmt.Sprintf(`{"started_at":%q,"complete":true,"databases":[]}`, catalogTestNow.Add(time.Second).Format(time.RFC3339)), "future"},
		{"a state outside the form", valid(`{"name":"ledger","state":"partial","reason":"timeout"}`), `"partial"`},
		{"a database named twice", valid(`{"name":"broker","state":"read"},{"name":"broker","state":"read"}`), `"broker" twice`},
		{"a database with no name", valid(`{"name":"","state":"read"}`), "no name"},
		{"a table named twice in one schema", valid(read(table("public", "t", "")+","+table("public", "t", ""), "")), "public.t twice"},
		{"an index named as a table of its schema", valid(read(table("public", "t", ""),
			`,"indexes":[{"schema":"public","name":"t","table":"t","bytes":8192,"definition":"CREATE INDEX t ON public.t USING btree (id)"}]`)), "public.t twice"},
		{"a negative table size", valid(read(strings.Replace(table("public", "t", ""), `"bytes":8192`, `"bytes":-1`, 1), "")), "negative bytes"},
		{"a negative index size", valid(read(table("public", "t", ""),
			`,"indexes":[{"schema":"public","name":"t_pkey","table":"t","bytes":-8192,"definition":"CREATE UNIQUE INDEX t_pkey ON public.t USING btree (id)"}]`)), "negative bytes"},
		{"a negative counter", valid(read(strings.Replace(table("public", "t", ""), `"n_tup_del":0`, `"n_tup_del":-3`, 1), "")), "negative n_tup_del"},
		{"a negative total size", valid(`{"name":"ledger","state":"read","total_bytes":-5}`), "negative total_bytes"},
		{"a database not readable with no reason", valid(`{"name":"ledger","state":"not_readable"}`), "with no reason"},
		{"a missed database with no reason", valid(`{"name":"ledger","state":"missed"}`), "with no reason"},
		{"a database not readable holding tables", valid(`{"name":"ledger","state":"not_readable","reason":"no_connect","tables":[` + table("public", "t", "") + `]}`), "holds tables"},
		{"a missed database holding misses", valid(`{"name":"ledger","state":"missed","reason":"timeout","misses":[{"schema":"public","name":"t","reason":"locked"}]}`), "holds misses"},
		{"a database not readable holding constraints", valid(`{"name":"ledger","state":"not_readable","reason":"no_connect","constraints":[{"schema":"public","table":"t","name":"t_pkey","definition":"PRIMARY KEY (id)"}]}`), "holds constraints"},
	} {
		path := filepath.Join(t.TempDir(), catalogTestFileName(catalogTestNow.Add(-time.Hour)))
		if err := os.WriteFile(path, []byte(c.body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readCatalogSnapshot(path, catalogTestNow); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s answered %v, want a refusal naming %q", c.what, err, c.want)
		}
	}
	path := filepath.Join(t.TempDir(), catalogTestFileName(catalogTestNow.Add(-time.Hour)))
	body := valid(`{"name":"template0","state":"bogus"},{"name":"template1","state":"read","tables":[{"schema":"public","name":"t","bytes":-1}]},` +
		read(table("public", "t", "")+","+table("acct", "t", ""), ""))
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := readCatalogSnapshot(path, catalogTestNow)
	if err != nil {
		t.Fatalf("a snapshot whose templates hold anything, with one table name in two schemas: %v", err)
	}
	if len(f.snapshot.Databases) != 1 || f.snapshot.Databases[0].Name != "ledger" || len(f.snapshot.Databases[0].Tables) != 2 {
		t.Errorf("the snapshot holds %+v, want ledger alone with its two tables, the templates dropped", f.snapshot.Databases)
	}
	sum := sha256.Sum256([]byte(body))
	if f.sha256 != hex.EncodeToString(sum[:]) {
		t.Errorf("the snapshot's hash is %s, want the SHA-256 of its file's bytes, %x", f.sha256, sum)
	}
}

// TestTheCatalogPairIsTheNewestUsableSnapshotAndTheNewestUsableOne50To70MinutesBeforeIt: the newer
// is the newest usable snapshot and the older the newest usable one started 50 to 70 minutes
// before it, both bounds inclusive; 49 and 71 minutes give no pair, and the refusal says what is
// missing; a snapshot published as failed (not complete), partial (a database missed) or with a
// relation it could not read is never used and is named with why it was skipped; and one that
// names a database as not readable is usable.
func TestTheCatalogPairIsTheNewestUsableSnapshotAndTheNewestUsableOne50To70MinutesBeforeIt(t *testing.T) {
	type snap struct {
		ago  int
		kind string
	}
	snapshot := func(s snap) catalogSnapshot {
		at := catalogTestNow.Add(-time.Duration(s.ago) * time.Minute)
		out := catalogTestSnapshot(at, catalogTestRead("broker", catalogTestTable("public", "requests", 8192, 1, 0, 0)), catalogTestRead("legion_infra"))
		switch s.kind {
		case "failed":
			out.Complete = false
		case "missed":
			out.Databases[1] = catalogSnapshotDatabase{Name: "legion_infra", State: catalogStateMissed, Reason: "statement_timeout"}
		case "miss":
			out.Databases[0].Misses = []catalogSnapshotMiss{{Schema: "public", Name: "requests", Reason: "lock_timeout"}}
		case "unreadable":
			out.Databases[1] = catalogTestUnreadable("legion_infra", "no_connect")
		}
		return out
	}
	why := map[string]string{"failed": "not complete", "missed": "legion_infra missed (statement_timeout)", "miss": "broker could not read public.requests (lock_timeout)"}
	for _, c := range []struct {
		what         string
		snaps        []snap
		newer, older int
		refusal      string
	}{
		{"two usable snapshots 60 minutes apart", []snap{{10, "ok"}, {70, "ok"}}, 10, 70, ""},
		{"50 minutes apart, the least", []snap{{10, "ok"}, {60, "ok"}}, 10, 60, ""},
		{"70 minutes apart, the most", []snap{{10, "ok"}, {80, "ok"}}, 10, 80, ""},
		{"49 minutes apart", []snap{{10, "ok"}, {59, "ok"}}, 0, 0, "50 to 70 minutes before"},
		{"71 minutes apart", []snap{{10, "ok"}, {81, "ok"}}, 0, 0, "50 to 70 minutes before"},
		{"the newest of several in the window", []snap{{10, "ok"}, {30, "ok"}, {65, "ok"}, {75, "ok"}, {120, "ok"}}, 10, 65, ""},
		{"a failed newest skipped", []snap{{5, "failed"}, {10, "ok"}, {70, "ok"}}, 10, 70, ""},
		{"a partial one in the window skipped", []snap{{10, "ok"}, {60, "missed"}, {75, "ok"}}, 10, 75, ""},
		{"one that could not read a relation skipped", []snap{{10, "ok"}, {60, "miss"}, {75, "ok"}}, 10, 75, ""},
		{"databases not readable are complete", []snap{{10, "unreadable"}, {70, "unreadable"}}, 10, 70, ""},
		{"no usable snapshot in the window", []snap{{10, "ok"}, {70, "failed"}}, 0, 0, "50 to 70 minutes before"},
		{"no usable snapshot at all", []snap{{10, "failed"}, {70, "missed"}}, 0, 0, "no usable catalog snapshot"},
	} {
		dir := t.TempDir()
		var skipped []snap
		for _, s := range c.snaps {
			writeCatalogTestSnapshots(t, dir, snapshot(s))
			if why[s.kind] != "" {
				skipped = append(skipped, s)
			}
		}
		pair, err := chooseCatalogPair(dir, catalogTestNow)
		said := ""
		switch {
		case c.refusal != "" && (err == nil || !strings.Contains(err.Error(), c.refusal)):
			t.Errorf("%s: answered %v, want a refusal naming %q", c.what, err, c.refusal)
			continue
		case c.refusal != "":
			said = err.Error()
		case err != nil:
			t.Errorf("%s: %v", c.what, err)
			continue
		default:
			newer, older := catalogTestNow.Add(-time.Duration(c.newer)*time.Minute), catalogTestNow.Add(-time.Duration(c.older)*time.Minute)
			if !pair.newer.snapshot.StartedAt.Equal(newer) || !pair.older.snapshot.StartedAt.Equal(older) {
				t.Errorf("%s: the pair is %s and %s, want %s and %s", c.what, pair.newer.snapshot.StartedAt, pair.older.snapshot.StartedAt, newer, older)
			}
			said = pair.reason()
		}
		for _, s := range skipped {
			name := catalogTestFileName(catalogTestNow.Add(-time.Duration(s.ago) * time.Minute))
			if !strings.Contains(said, name+": "+why[s.kind]) {
				t.Errorf("%s: %q does not name %s skipped as %s", c.what, said, name, why[s.kind])
			}
		}
	}
	if _, err := chooseCatalogPair(t.TempDir(), catalogTestNow); err == nil || !strings.Contains(err.Error(), "holds no catalog snapshot") {
		t.Errorf("an empty directory answered %v, want it refused", err)
	}
}

// TestTheCatalogPairsAgeIsItsOwnCheck: both snapshots may be 7 days old at the moment the check is
// given, and one a second older is refused, naming it; choosing the pair never refuses it for its
// age, so a later step does not refuse the pair its start took.
func TestTheCatalogPairsAgeIsItsOwnCheck(t *testing.T) {
	older := catalogTestNow.Add(-7 * 24 * time.Hour)
	dir := writeCatalogTestSnapshots(t, "", catalogTestSnapshot(older, catalogTestRead("broker")), catalogTestSnapshot(older.Add(time.Hour), catalogTestRead("broker")))
	pair, err := chooseCatalogPair(dir, catalogTestNow.Add(30*24*time.Hour))
	if err != nil {
		t.Fatalf("a pair a month old chosen: %v", err)
	}
	if err := pair.checkAge(catalogTestNow); err != nil {
		t.Errorf("a pair whose older snapshot is 7 days old: %v", err)
	}
	if err := pair.checkAge(catalogTestNow.Add(time.Second)); err == nil || !strings.Contains(err.Error(), catalogTestFileName(older)) || !strings.Contains(err.Error(), "7 days") {
		t.Errorf("a pair whose older snapshot is 7 days and a second old answered %v, want it refused naming that snapshot", err)
	}
}

// TestTheCatalogPairsSummaryNamesItsSnapshotsAndDatabasesAndNoCatalogText: the summary gives each
// snapshot's time, completeness and hash, and each database it names with its state and reason,
// and none of its tables, columns, types or definitions.
func TestTheCatalogPairsSummaryNamesItsSnapshotsAndDatabasesAndNoCatalogText(t *testing.T) {
	newer, older := catalogTestNow.Add(-10*time.Minute), catalogTestNow.Add(-70*time.Minute)
	broker := catalogTestRead("broker", catalogSnapshotTable{Schema: "public", Name: "requests_hidden", Bytes: 8192,
		Columns: []catalogSnapshotColumn{{Name: "enrollment_hidden", Type: "hidden_type", NotNull: true}}})
	broker.Indexes = []catalogSnapshotIndex{{Schema: "public", Name: "requests_pkey", Table: "requests_hidden", Bytes: 8192, Definition: "CREATE UNIQUE INDEX requests_pkey ON public.requests_hidden USING btree (hidden_column)"}}
	dir := writeCatalogTestSnapshots(t, "", catalogTestSnapshot(newer, broker, catalogTestUnreadable("ledger", "no_connect")),
		catalogTestSnapshot(older, broker, catalogTestUnreadable("ledger", "no_connect")))
	pair, err := chooseCatalogPair(dir, catalogTestNow)
	if err != nil {
		t.Fatal(err)
	}
	summary := pair.summary()
	for _, at := range []time.Time{newer, older} {
		b, err := os.ReadFile(filepath.Join(dir, catalogTestFileName(at)))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(b)
		if !strings.Contains(summary, at.Format(time.RFC3339)) || !strings.Contains(summary, hex.EncodeToString(sum[:])) {
			t.Errorf("the summary %q does not give the snapshot of %s with its hash %x", summary, at, sum)
		}
	}
	for _, want := range []string{"complete", "broker read", "ledger not_readable (no_connect)"} {
		if !strings.Contains(summary, want) {
			t.Errorf("the summary %q does not say %q", summary, want)
		}
	}
	for _, text := range []string{"requests_hidden", "enrollment_hidden", "hidden_type", "hidden_column", "requests_pkey"} {
		if strings.Contains(summary, text) {
			t.Errorf("the summary %q holds the catalog's %q", summary, text)
		}
	}
}

// TestTheCatalogPairGivesTheNewerSizesAndEachTablesWritesBetweenItsSnapshots: a database's
// relations are the newer snapshot's tables and indexes at their bytes, named bare in public and
// schema.name outside it; its write counts are each table's newer counters less its older ones,
// a table the older lacks counting from 0 and one the newer lacks carrying nothing, between the
// two snapshots' times; a counter that falls is refused naming the database, the table and the
// counter; and a database the older snapshot does not read divides no writes, said why.
func TestTheCatalogPairGivesTheNewerSizesAndEachTablesWritesBetweenItsSnapshots(t *testing.T) {
	newerAt, olderAt := catalogTestNow.Add(-10*time.Minute), catalogTestNow.Add(-70*time.Minute)
	newer := catalogTestRead("ledger", catalogTestTable("public", "entries", 40960, 40, 5, 3), catalogTestTable("acct", "postings", 81920, 150, 0, 0),
		catalogTestTable("public", "added", 8192, 7, 0, 0))
	newer.Indexes = []catalogSnapshotIndex{{Schema: "public", Name: "entries_pkey", Table: "entries", Bytes: 16384, Definition: "CREATE UNIQUE INDEX entries_pkey ON public.entries USING btree (id)"},
		{Schema: "acct", Name: "postings_idx", Table: "postings", Bytes: 24576, Definition: "CREATE INDEX postings_idx ON acct.postings USING btree (id)"}}
	older := catalogTestRead("ledger", catalogTestTable("public", "entries", 32768, 10, 5, 0), catalogTestTable("acct", "postings", 65536, 100, 0, 0),
		catalogTestTable("public", "dropped", 8192, 900, 900, 900))
	pairOf := func(newer, older catalogSnapshotDatabase) *catalogSnapshotPair {
		t.Helper()
		dir := writeCatalogTestSnapshots(t, "", catalogTestSnapshot(newerAt, newer), catalogTestSnapshot(olderAt, older))
		pair, err := chooseCatalogPair(dir, catalogTestNow)
		if err != nil {
			t.Fatal(err)
		}
		return pair
	}
	pair := pairOf(newer, older)
	want := []neighbourRelation{{Name: "entries", Kind: "table", Bytes: 40960}, {Name: "acct.postings", Kind: "table", Bytes: 81920},
		{Name: "added", Kind: "table", Bytes: 8192}, {Name: "entries_pkey", Kind: "index", Bytes: 16384}, {Name: "acct.postings_idx", Kind: "index", Bytes: 24576}}
	if got := pair.relations("ledger"); !slices.Equal(got, want) {
		t.Errorf("ledger's relations are %+v, want %+v", got, want)
	}
	tw, why, err := pair.tableWrites("ledger")
	if err != nil || tw == nil {
		t.Fatalf("ledger's writes: %+v, %q, %v", tw, why, err)
	}
	if !tw.first.Equal(olderAt) || !tw.second.Equal(newerAt) {
		t.Errorf("the writes run from %s to %s, want from the older snapshot's %s to the newer's %s", tw.first, tw.second, olderAt, newerAt)
	}
	for op, want := range map[string]map[string]int64{"INSERT": {"entries": 30, "acct.postings": 50, "added": 7}, "DELETE": {"entries": 3}} {
		if !maps.Equal(tw.byOp[op], want) {
			t.Errorf("ledger's %s counts are %v, want %v", op, tw.byOp[op], want)
		}
	}
	if len(tw.byOp["UPDATE"]) != 0 {
		t.Errorf("ledger's UPDATE counts are %v, want none: no table's n_tup_upd rose", tw.byOp["UPDATE"])
	}
	fell := older
	fell.Tables = slices.Clone(older.Tables)
	fell.Tables[0].Updates = 6
	if _, _, err := pairOf(newer, fell).tableWrites("ledger"); err == nil || !strings.Contains(err.Error(), "ledger") ||
		!strings.Contains(err.Error(), "entries") || !strings.Contains(err.Error(), "n_tup_upd") {
		t.Errorf("an n_tup_upd that fell answered %v, want it refused naming ledger, entries and n_tup_upd", err)
	}
	tw, why, err = pairOf(newer, catalogTestUnreadable("ledger", "no_connect")).tableWrites("ledger")
	if err != nil || tw != nil || !strings.Contains(why, "older") {
		t.Errorf("a database the older snapshot does not read gave writes %+v, %q, %v; want none, said why", tw, why, err)
	}
}

// TestTheCatalogSnapshotsDDLRefusesAPartitionOfATableItDoesNotHold: a partition is made after its
// parent, so a partition of a table the snapshot does not hold is refused, naming it.
func TestTheCatalogSnapshotsDDLRefusesAPartitionOfATableItDoesNotHold(t *testing.T) {
	db := catalogTestRead("ledger", catalogSnapshotTable{Schema: "public", Name: "entries_2026", PartitionOf: "public.entries",
		PartitionBound: "FOR VALUES FROM ('2026-01-01') TO ('2027-01-01')"})
	if _, err := catalogSnapshotDDL(db); err == nil || !strings.Contains(err.Error(), "public.entries") {
		t.Errorf("a partition of a table the snapshot lacks answered %v, want it refused naming the table", err)
	}
}

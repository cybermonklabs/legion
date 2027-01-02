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

func TestACatalogSnapshotOutsideItsFormIsUnusableAndNamed(t *testing.T) {
	newer, older, badAt := catalogTestNow.Add(-10*time.Minute), catalogTestNow.Add(-70*time.Minute), catalogTestNow.Add(-5*time.Minute)
	at, ended := badAt.Format(time.RFC3339), badAt.Add(catalogTestRunFor).Format(time.RFC3339)
	valid := func(databases string) string {
		return fmt.Sprintf(`{"started":%q,"ended":%q,"complete":true,"statement_ms":85.5,"databases":[%s]}`, at, ended, databases)
	}
	relation := func(schema, name, extra string) string {
		return fmt.Sprintf(`{"schema":%q,"name":%q,"kind":"table","size":8192,"inserts":1,"updates":0,"deletes":0,"columns":[{"name":"id","type":"bigint","not_null":true}]%s}`, schema, name, extra)
	}
	read := func(relations, extra string) string {
		return fmt.Sprintf(`{"name":"ledger","state":"read","size":81920,"statement_ms":4.5,"relations":[%s]%s}`, relations, extra)
	}
	index := func(name, size string) string {
		return fmt.Sprintf(`,"indexes":[{"schema":"public","name":%q,"table":"t","size":%s,"definition":"CREATE INDEX x ON public.t USING btree (id)"}]`, name, size)
	}
	for _, c := range []struct{ what, body, want string }{
		{"a field outside the form", fmt.Sprintf(`{"started":%q,"complete":true,"databases":[],"rows":[["a"]]}`, at), `does not decode: json: unknown field "rows"`},
		{"a row's value in a relation", valid(read(relation("public", "t", `,"sample":"a value"`), "")), `unknown field "sample"`},
		{"an old field name", fmt.Sprintf(`{"started_at":%q,"complete":true,"databases":[]}`, at), `unknown field "started_at"`},
		{"no JSON object", `{"started":`, "does not decode"},
		{"no start", `{"complete":true,"databases":[]}`, "holds no started"},
		{"a start in the future", fmt.Sprintf(`{"started":%q,"complete":true,"databases":[]}`, catalogTestNow.Add(time.Second).Format(time.RFC3339)), "in the future"},
		{"a state outside the form", valid(`{"name":"ledger","state":"partial","reason":"read_failed"}`), `"partial"`},
		{"a reason not readable takes no such word", valid(`{"name":"ledger","state":"not_readable","reason":"lock_timeout"}`), `"lock_timeout"`},
		{"a reason a miss takes no such word", valid(`{"name":"ledger","state":"missed","reason":"private"}`), `"private"`},
		{"a database named twice", valid(`{"name":"broker","state":"not_readable","reason":"no_connect"},{"name":"broker","state":"not_readable","reason":"no_connect"}`), `"broker" twice`},
		{"a database with no name", valid(`{"name":"","state":"not_readable","reason":"no_connect"}`), "no name"},
		{"a relation named twice in one schema", valid(read(relation("public", "t", "")+","+relation("public", "t", ""), "")), "public.t twice"},
		{"an index named as a relation of its schema", valid(read(relation("public", "t", ""), index("t", "8192"))), "public.t twice"},
		{"a kind outside the form", valid(read(strings.Replace(relation("public", "t", ""), `"kind":"table"`, `"kind":"view"`, 1), "")), `kind "view"`},
		{"a negative relation size", valid(read(strings.Replace(relation("public", "t", ""), `"size":8192`, `"size":-1`, 1), "")), "negative size"},
		{"a negative counter", valid(read(strings.Replace(relation("public", "t", ""), `"deletes":0`, `"deletes":-3`, 1), "")), "negative deletes"},
		{"a negative index size", valid(read(relation("public", "t", ""), index("t_pkey", "-8192"))), "negative size"},
		{"a negative database size", valid(`{"name":"ledger","state":"not_readable","reason":"no_connect","size":-5}`), "ledger holds negative size"},
		{"a database not readable with no reason", valid(`{"name":"ledger","state":"not_readable"}`), "with no reason"},
		{"a missed database with no reason", valid(`{"name":"ledger","state":"missed"}`), "with no reason"},
		{"a database not readable holding relations", valid(`{"name":"ledger","state":"not_readable","reason":"no_connect","relations":[` + relation("public", "t", "") + `]}`), "holds relations"},
		{"a missed database holding constraints", valid(`{"name":"ledger","state":"missed","reason":"read_failed","constraints":[{"schema":"public","name":"t_pkey","table":"t","definition":"PRIMARY KEY (id)"}]}`), "holds constraints"},
		{"a database read holding a reason", valid(read(relation("public", "t", ""), `,"reason":"no_connect"`)), "is read and holds reason"},
	} {
		dir := writeCatalogTestSnapshots(t, "", catalogTestSnapshot(newer, catalogTestRead("broker")), catalogTestSnapshot(older, catalogTestRead("broker")))
		if err := os.WriteFile(filepath.Join(dir, catalogTestFileName(badAt)), []byte(c.body), 0o600); err != nil {
			t.Fatal(err)
		}
		pair, err := chooseCatalogPair(dir, catalogTestNow)
		if err != nil {
			t.Errorf("%s: %v, want the pair chosen from the others", c.what, err)
			continue
		}
		_, why, _ := strings.Cut(pair.reason(), catalogTestFileName(badAt)+": ")
		why, _, _ = strings.Cut(why, "; ")
		if !pair.newer.snapshot.Started.Equal(newer) || !strings.Contains(why, c.want) {
			t.Errorf("%s: the pair's newer snapshot started %s and the snapshot of %s is named as not usable with %q; want %s, and %q",
				c.what, pair.newer.snapshot.Started, badAt, why, newer, c.want)
		}
	}
	dir := t.TempDir()
	body := valid(`{"name":"broker","state":"not_readable","reason":"no_connect","size":2048},{"name":"template0","state":"bogus"},{"name":"template1","state":"read","relations":[{"schema":"public","name":"t","size":-1}]},` +
		read(relation("public", "t", "")+","+relation("acct", "t", ""), ""))
	if err := os.WriteFile(filepath.Join(dir, catalogTestFileName(badAt)), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	writeCatalogTestSnapshots(t, dir, catalogTestSnapshot(badAt.Add(-time.Hour), catalogTestRead("broker")))
	pair, err := chooseCatalogPair(dir, catalogTestNow)
	if err != nil {
		t.Fatalf("a snapshot whose templates hold anything, with one relation name in two schemas and a size not read: %v", err)
	}
	dbs := pair.newer.snapshot.Databases
	if len(dbs) != 2 || dbs[0].Name != "broker" || *dbs[0].Size != 2048 || dbs[1].Name != "ledger" || len(dbs[1].Relations) != 2 {
		t.Errorf("the snapshot holds %+v, want broker's size and ledger with its two relations, the templates dropped", dbs)
	}
	sum := sha256.Sum256([]byte(body))
	if pair.newer.sha256 != hex.EncodeToString(sum[:]) {
		t.Errorf("the snapshot's hash is %s, want the SHA-256 of its file's bytes, %x", pair.newer.sha256, sum)
	}
}

func TestARelationReadWithNoSizeOrCounterMakesItsSnapshotUnusable(t *testing.T) {
	newest, newer, older := catalogTestNow.Add(-5*time.Minute), catalogTestNow.Add(-10*time.Minute), catalogTestNow.Add(-70*time.Minute)
	for _, c := range []struct {
		what string
		edit func(d *catalogSnapshotDatabase)
		want string
	}{
		{"no size", func(d *catalogSnapshotDatabase) { d.Relations[0].Size = nil }, "broker's public.requests has no size"},
		{"no inserts", func(d *catalogSnapshotDatabase) { d.Relations[0].Inserts = nil }, "broker's public.requests has no inserts"},
		{"no deletes", func(d *catalogSnapshotDatabase) { d.Relations[0].Deletes = nil }, "broker's public.requests has no deletes"},
		{"an index with no size", func(d *catalogSnapshotDatabase) { d.Indexes[0].Size = nil }, "broker's index public.requests_pkey has no size"},
	} {
		broker := func() catalogSnapshotDatabase {
			d := catalogTestRead("broker", catalogTestRelation("public", "requests", 8192, 1, 0, 0))
			d.Indexes = []catalogSnapshotIndex{catalogTestIndex("public", "requests_pkey", "requests", 8192, "CREATE UNIQUE INDEX requests_pkey ON public.requests USING btree (id)")}
			return d
		}
		gap := broker()
		c.edit(&gap)
		dir := writeCatalogTestSnapshots(t, "", catalogTestSnapshot(newest, gap), catalogTestSnapshot(newer, broker()), catalogTestSnapshot(older, broker()))
		pair, err := chooseCatalogPair(dir, catalogTestNow)
		if err != nil || !pair.newer.snapshot.Started.Equal(newer) || !strings.Contains(pair.reason(), catalogTestFileName(newest)+": "+c.want) {
			t.Errorf("%s: chose %+v (%v), want the next pair and the newest snapshot named as not usable with %q", c.what, pair, err, c.want)
		}
	}
}

func TestTheCatalogPairIsTheNewestUsableSnapshotAndTheNewestUsableOne50To70MinutesBeforeIt(t *testing.T) {
	type snap struct {
		ago  int
		kind string
	}
	snapshot := func(s snap) catalogSnapshot {
		at := catalogTestNow.Add(-time.Duration(s.ago) * time.Minute)
		out := catalogTestSnapshot(at, catalogTestRead("broker", catalogTestRelation("public", "requests", 8192, 1, 0, 0)), catalogTestRead("legion_infra"))
		switch s.kind {
		case "failed":
			out.Complete = false
		case "missed":
			out.Complete = false
			missed := catalogTestMissed("legion_infra", "read_failed")
			missed.SQLState, missed.ExitStatus = "55P03", new(1)
			out.Databases[1] = missed
		case "unsized":
			out.Databases[0].Relations[0].Size = nil
		case "unreadable":
			out.Databases[1] = catalogTestUnreadable("legion_infra", "no_connect")
		}
		return out
	}
	why := map[string]string{"failed": "not complete", "missed": "not complete, legion_infra missed (read_failed, sqlstate 55P03, exit status 1)",
		"unsized": "broker's public.requests has no size"}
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
		{"one with a relation read with no size skipped", []snap{{10, "ok"}, {60, "unsized"}, {75, "ok"}}, 10, 75, ""},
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
			if !pair.newer.snapshot.Started.Equal(newer) || !pair.older.snapshot.Started.Equal(older) {
				t.Errorf("%s: the pair is %s and %s, want %s and %s", c.what, pair.newer.snapshot.Started, pair.older.snapshot.Started, newer, older)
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

func TestACatalogPairWhoseCounterFellIsPassedOverForTheNextPair(t *testing.T) {
	at := func(ago int) time.Time { return catalogTestNow.Add(-time.Duration(ago) * time.Minute) }
	snapshot := func(ago int, inserts int64, extra ...catalogSnapshotDatabase) catalogSnapshot {
		return catalogTestSnapshot(at(ago), append([]catalogSnapshotDatabase{catalogTestRead("broker", catalogTestRelation("public", "requests", 8192, inserts, 0, 0))}, extra...)...)
	}
	fell := func(newer, older int, from, to int64) string {
		return fmt.Sprintf("%s after %s: broker's requests inserts fell from %d to %d", catalogTestFileName(at(newer)), catalogTestFileName(at(older)), from, to)
	}
	for _, c := range []struct {
		what         string
		snaps        []catalogSnapshot
		newer, older int
		passed       []string
	}{
		{"an earlier older one for the same newer", []catalogSnapshot{snapshot(10, 40), snapshot(65, 50), snapshot(75, 30)}, 10, 75, []string{fell(10, 65, 50, 40)}},
		{"the next newer one", []catalogSnapshot{snapshot(10, 5), snapshot(20, 40), snapshot(65, 50), snapshot(80, 30)}, 20, 80,
			[]string{fell(10, 65, 50, 5), fell(10, 80, 30, 5)}},
		{"a table the older lacks and a database one does not read",
			[]catalogSnapshot{snapshot(10, 40, catalogTestRead("ledger", catalogTestRelation("public", "entries", 8192, 1, 0, 0))),
				catalogTestSnapshot(at(70), catalogTestRead("broker", catalogTestRelation("public", "requests", 8192, 30, 0, 0), catalogTestRelation("public", "retired", 8192, 900, 0, 0)),
					catalogTestUnreadable("ledger", "no_connect"))}, 10, 70, nil},
	} {
		pair, err := chooseCatalogPair(writeCatalogTestSnapshots(t, "", c.snaps...), catalogTestNow)
		if err != nil {
			t.Errorf("%s: %v", c.what, err)
			continue
		}
		if !pair.newer.snapshot.Started.Equal(at(c.newer)) || !pair.older.snapshot.Started.Equal(at(c.older)) {
			t.Errorf("%s: the pair is %s and %s, want %s and %s", c.what, pair.newer.snapshot.Started, pair.older.snapshot.Started, at(c.newer), at(c.older))
		}
		for _, p := range c.passed {
			if !strings.Contains(pair.reason(), p) {
				t.Errorf("%s: the reason %q does not name %q", c.what, pair.reason(), p)
			}
		}
	}
	_, err := chooseCatalogPair(writeCatalogTestSnapshots(t, "", snapshot(10, 5), snapshot(60, 50), snapshot(70, 40)), catalogTestNow)
	if err == nil || !strings.Contains(err.Error(), fell(10, 60, 50, 5)) || !strings.Contains(err.Error(), fell(10, 70, 40, 5)) {
		t.Errorf("every pair falling answered %v, want no pair, each named", err)
	}
}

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

func TestTheCatalogPairsSummaryNamesItsSnapshotsAndDatabasesAndNoCatalogText(t *testing.T) {
	newer, older := catalogTestNow.Add(-10*time.Minute), catalogTestNow.Add(-70*time.Minute)
	requests := catalogTestRelation("public", "requests_hidden", 8192, 0, 0, 0)
	requests.Columns = []catalogSnapshotColumn{{Name: "enrollment_hidden", Type: "hidden_type", NotNull: true}}
	broker := catalogTestRead("broker", requests)
	broker.Indexes = []catalogSnapshotIndex{catalogTestIndex("public", "requests_pkey", "requests_hidden", 8192, "CREATE UNIQUE INDEX requests_pkey ON public.requests_hidden USING btree (hidden_column)")}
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
		for _, want := range []string{"started " + at.Format(time.RFC3339), "ended " + at.Add(catalogTestRunFor).Format(time.RFC3339), hex.EncodeToString(sum[:])} {
			if !strings.Contains(summary, want) {
				t.Errorf("the summary %q does not give the snapshot of %s with %q", summary, at, want)
			}
		}
	}
	for _, want := range []string{"statement time 85.5 ms", "complete", "broker read (statement time 12.5 ms)", "ledger not_readable (no_connect)"} {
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

func TestTheCatalogPairGivesTheNewerSizesAndEachTablesWritesBetweenItsSnapshots(t *testing.T) {
	newerAt, olderAt := catalogTestNow.Add(-10*time.Minute), catalogTestNow.Add(-70*time.Minute)
	postings, balances := catalogTestRelation("acct", "postings", 0, 0, 0, 0), catalogTestRelation("acct", "balances", 4096, 0, 0, 0)
	postings.Kind, postings.PartitionKey, balances.Kind = catalogKindPartitioned, "RANGE (booked_on)", catalogKindMatview
	newer := catalogTestRead("ledger", catalogTestRelation("public", "entries", 40960, 40, 5, 3), postings, catalogTestRelation("acct", "postings_2026", 81920, 150, 0, 0),
		balances, catalogTestRelation("public", "added", 8192, 7, 0, 0))
	newer.Indexes = []catalogSnapshotIndex{catalogTestIndex("public", "entries_pkey", "entries", 16384, "CREATE UNIQUE INDEX entries_pkey ON public.entries USING btree (id)"),
		catalogTestIndex("acct", "postings_2026_idx", "postings_2026", 24576, "CREATE INDEX postings_2026_idx ON acct.postings_2026 USING btree (id)")}
	older := catalogTestRead("ledger", catalogTestRelation("public", "entries", 32768, 10, 5, 0), catalogTestRelation("acct", "postings_2026", 65536, 100, 0, 0),
		catalogTestRelation("public", "dropped", 8192, 900, 900, 900))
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
	want := []neighbourRelation{{Name: "entries", Kind: "table", Bytes: 40960, Rows: 37, Churn: 8.0 / 37}, {Name: "acct.postings", Kind: "table", Bytes: 0},
		{Name: "acct.postings_2026", Kind: "table", Bytes: 81920, Rows: 150}, {Name: "acct.balances", Kind: "table", Bytes: 4096}, {Name: "added", Kind: "table", Bytes: 8192, Rows: 7},
		{Name: "entries_pkey", Kind: "index", Bytes: 16384}, {Name: "acct.postings_2026_idx", Kind: "index", Bytes: 24576}}
	if got := pair.relations("ledger"); !slices.Equal(got, want) {
		t.Errorf("ledger's relations are %+v, want %+v", got, want)
	}
	tw, why := pair.tableWrites("ledger")
	if tw == nil {
		t.Fatalf("ledger divides no writes: %q", why)
	}
	if !tw.first.Equal(olderAt) || !tw.second.Equal(newerAt) {
		t.Errorf("the writes run from %s to %s, want from the older snapshot's %s to the newer's %s", tw.first, tw.second, olderAt, newerAt)
	}
	for op, want := range map[string]map[string]int64{"INSERT": {"entries": 30, "acct.postings_2026": 50, "added": 7}, "DELETE": {"entries": 3}} {
		if !maps.Equal(tw.byOp[op], want) {
			t.Errorf("ledger's %s counts are %v, want %v", op, tw.byOp[op], want)
		}
	}
	if len(tw.byOp["UPDATE"]) != 0 {
		t.Errorf("ledger's UPDATE counts are %v, want none: no relation's updates rose", tw.byOp["UPDATE"])
	}
	if tw, why = pairOf(newer, catalogTestUnreadable("ledger", "no_connect")).tableWrites("ledger"); tw != nil || !strings.Contains(why, "older") {
		t.Errorf("a database the older snapshot does not read gave writes %+v, %q; want none, said why", tw, why)
	}
}

func TestTheCatalogSnapshotsDDLRefusesAPartitionOfATableItDoesNotHold(t *testing.T) {
	partition := catalogTestRelation("public", "entries_2026", 8192, 0, 0, 0)
	partition.PartitionOf, partition.PartitionBound = "public.entries", "FOR VALUES FROM ('2026-01-01') TO ('2027-01-01')"
	if _, err := catalogSnapshotDDL(catalogTestRead("ledger", partition)); err == nil || !strings.Contains(err.Error(), "public.entries") {
		t.Errorf("a partition of a table the snapshot lacks answered %v, want it refused naming the table", err)
	}
}

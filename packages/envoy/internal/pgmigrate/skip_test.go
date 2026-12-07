package pgmigrate

import (
	"context"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testpg"
)

// The files of the skip tests' sets. 0001_t creates t. L, 0002_l, makes a marker table and
// alters t, and keeps the text it first landed with in a replaces line, so the identity a runner
// records of it (its first, Migration.RecordedIdentity) is not its own: a skip that recorded L's
// own identity would show. N, 0003_n, supersedes L and touches nothing of t; skipNUnlined is N's
// statement with no supersedes line, the controls' N.
const (
	skipFirstName = "0001_t.up.sql"
	skipLName     = "0002_l.up.sql"
	skipNName     = "0003_n.up.sql"
	skipFirst     = "create table t (id integer primary key);\n"
	skipLFirst    = "create table l_marker (id integer);\nalter table t add column extra text;\n"
	skipNUnlined  = "create table n_made (id integer);\n"
)

var (
	skipL = "-- The marker table goes first.\n" + skipLFirst + "-- replaces: " + skipLName + " sha256:" + sha256Hex(skipLFirst) + "\n"
	skipN = "-- pgmigrate:supersedes " + skipLName + " sha256:" + sha256Hex(skipL) + "\n" + skipNUnlined
)

// skipFiles are the files named, each of 0001_t, L and N, with its text.
func skipFiles(names ...string) map[string]string {
	texts := map[string]string{skipFirstName: skipFirst, skipLName: skipL, skipNName: skipN}
	files := make(map[string]string, len(names))
	for _, name := range names {
		files[name] = texts[name]
	}
	return files
}

// A release whose set holds neither L nor the migration that supersedes it, N, as the release
// before both does, boots on a database that skipped L and applied N: Reconcile refuses nothing
// and fixes nothing, and leaves both rows as they are, since no file of its set has their
// versions. A release whose set holds L and not N, the release before N, accepts L's skip row as
// its file's (matching) and leaves N's row as it is, and a set that holds both matches every row.
// The control is L's skip row recording a text L's file does not name, which the set holding L
// refuses, so the rule reads the skip row's applied text and the passes are not vacuous.
func TestAReleaseWithNeitherFileBootsOnASkip(t *testing.T) {
	t.Parallel()
	full := loadSet(t, skipFiles(skipFirstName, skipLName, skipNName))
	first, l, n := full[0], full[1], full[2]
	skipped := Recorded{Version: l.Version, Identity: l.RecordedIdentity(), SupersededBy: n.Version}
	recorded := []Recorded{
		{Version: first.Version, Identity: first.RecordedIdentity(), Applied: first.Checksum},
		skipped,
		{Version: n.Version, Identity: n.RecordedIdentity(), Applied: n.Checksum},
	}
	another := sha256Hex("a text no file of the set holds")
	textRefused := slices.Clone(recorded)
	textRefused[1].Applied = another
	for _, row := range []struct {
		name     string
		files    []string
		recorded []Recorded
		matching int
		noFile   []int
		// refused is what the one refusal says; "" where Reconcile refuses nothing.
		refused string
	}{
		{name: "a set that holds neither L nor N", files: []string{skipFirstName}, recorded: recorded, matching: 1, noFile: []int{l.Version, n.Version}},
		{name: "a set that holds L and not N", files: []string{skipFirstName, skipLName}, recorded: recorded, matching: 2, noFile: []int{n.Version}},
		{name: "a set that holds both", files: []string{skipFirstName, skipLName, skipNName}, recorded: recorded, matching: 3},
		{name: "control: the skip row records a text L's file does not name", files: []string{skipFirstName, skipLName}, recorded: textRefused, matching: 1, noFile: []int{n.Version},
			refused: "the text applied under it has sha256 " + another},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			set := loadSet(t, skipFiles(row.files...))
			fixes, err := Reconcile(set, row.recorded)
			switch {
			case row.refused == "" && (err != nil || len(fixes) != 0):
				t.Errorf("Reconcile = %+v, %v; want no refusal and no fix", fixes, err)
			case row.refused != "" && (!IsRefusal(err) || !strings.Contains(err.Error(), row.refused) || fixes != nil):
				t.Errorf("Reconcile = %+v, %v; want one refusal saying %q and no fix", fixes, err, row.refused)
			}
			check := judge(set, row.recorded)
			if check.Matching != row.matching || !slices.Equal(check.NoFile, row.noFile) || len(check.Backfills) != 0 || len(check.Replaced) != 0 {
				t.Errorf("judge: %d matching, no file %v, fills %+v, replaced %+v; want %d matching, no file %v, and no fill or replaced row",
					check.Matching, check.NoFile, check.Backfills, check.Replaced, row.matching, row.noFile)
			}
		})
	}
}

// SkipSuperseded, in a runner's transaction on a version table made with IdentityColumns, records
// L, which N supersedes, in place of applying it: the one row it writes holds L's version, the
// identity a runner records of L (the first one, which L's replaces line names, not L's own), a
// null applied_checksum and N's version as superseded_by, and it runs none of L's text, so the
// marker table does not exist. For a migration nothing supersedes, 0001_t and N itself, it writes
// nothing and answers false. It logs nothing itself; once the transaction has committed, LogSkips
// logs one line, naming the table, L and N. The control of the row as the columns read it is
// ReadRecorded's read of it, the one CheckVersions makes, which must give the same.
func TestASupersededMigrationIsSkippedAndRecordedWithTheVersionThatSupersedesIt(t *testing.T) {
	// Not parallel: it reads LogSkips' line through the process's default logger, which
	// logtest.SetDefault replaces for the test's lifetime.
	ctx := context.Background()
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	conn := connect(t, ctx, testpg.URL(t))
	const table = "versions_skip"
	if _, err := conn.Exec(ctx, skipFirst+"create table "+table+" (version bigint primary key, applied_at timestamptz not null default now(), "+IdentityColumns+")"); err != nil {
		t.Fatalf("create t and %s: %v", table, err)
	}
	set := loadSet(t, skipFiles(skipFirstName, skipLName, skipNName))
	first, l, n := set[0], set[1], set[2]
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, migration := range []Migration{first, n} {
		if skip, skipped, err := SkipSuperseded(ctx, tx, table, set, migration); err != nil || skipped || !reflect.DeepEqual(skip, Skip{}) {
			t.Errorf("SkipSuperseded of %s, which nothing supersedes = %+v, %v, %v; want no skip and no error", migration.Name, skip, skipped, err)
		}
	}
	skip, skipped, err := SkipSuperseded(ctx, tx, table, set, l)
	if err != nil || !skipped || skip.Migration.Name != skipLName || skip.By.Name != skipNName {
		t.Fatalf("SkipSuperseded of %s = %+v, %v, %v; want it skipped, superseded by %s", skipLName, skip, skipped, err, skipNName)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the skip: %v", err)
	}
	if logged := skipLines(records); len(logged) != 0 {
		t.Errorf("SkipSuperseded logged %v; want nothing until the runner calls LogSkips after the commit", logged)
	}

	var version, supersededBy int
	var name, checksum, applied string
	var appliedNull bool
	var rows int
	if err := conn.QueryRow(ctx, "select version, name, checksum, applied_checksum is null, coalesce(applied_checksum, ''), superseded_by, (select count(*) from "+table+") from "+table+" order by version limit 1").
		Scan(&version, &name, &checksum, &appliedNull, &applied, &supersededBy, &rows); err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	if rows != 1 || version != 2 || name != skipLName || checksum != sha256Hex(skipLFirst) || !appliedNull || supersededBy != 3 {
		t.Errorf("%s holds %d rows, the first version %d, name %q, checksum %s, applied_checksum %q (null %v), superseded_by %d; want one row: version 2, %s sha256:%s, the identity L first landed with, a null applied_checksum and superseded_by 3",
			table, rows, version, name, checksum, applied, appliedNull, supersededBy, skipLName, sha256Hex(skipLFirst))
	}
	read, err := ReadRecorded(ctx, conn, table)
	if err != nil {
		t.Fatalf("ReadRecorded: %v", err)
	}
	if want := []Recorded{{Version: 2, Identity: Identity{Name: skipLName, Checksum: sha256Hex(skipLFirst)}, SupersededBy: 3}}; !reflect.DeepEqual(read, want) {
		t.Errorf("ReadRecorded = %+v, want %+v", read, want)
	}
	var marker bool
	if err := conn.QueryRow(ctx, "select to_regclass('l_marker') is not null").Scan(&marker); err != nil {
		t.Fatal(err)
	}
	if marker {
		t.Error("l_marker exists: the skip ran L's text")
	}

	LogSkips(table, skip)
	want := map[string]string{"table": table, "version": "2", "name": skipLName, "superseded_by": "3", "superseded_by_name": skipNName}
	if logged := skipLines(records); len(logged) != 1 || !reflect.DeepEqual(logged[0], want) {
		t.Errorf("LogSkips logged %v; want one line %q with %v", logged, SkipMessage, want)
	}
}

// skipLines are the attributes of each line records holds whose message is SkipMessage.
func skipLines(records *logtest.Recorder) []map[string]string {
	var lines []map[string]string
	for _, record := range records.Records() {
		if record.Message != SkipMessage {
			continue
		}
		attrs := map[string]string{}
		record.Attrs(func(attr slog.Attr) bool {
			attrs[attr.Key] = attr.Value.String()
			return true
		})
		lines = append(lines, attrs)
	}
	return lines
}

// CheckVersions names each row that records a skip, and each unrecorded file the next boot skips,
// on a line of its own, and keeps every other fact as it was. Over a database at version 1, the
// set holding L and N names L as skipped at the next boot, by N, and N alone as pending; the
// control is the same set with N's supersedes line taken out, under which L and N are pending and
// no line names a skip. Over a database that skipped L and applied N, the set holding both reads
// OK with every row matching, and prints L's skip row with the identity it records and N's
// version; the set holding L and not N, the release before N, reads L's row as its file's
// (matching), prints the same skip line, and names N's version as having no file, as it names
// any version a later release applied. A table from before the column reads every row as
// recording no skip, so the check reads it without one. An empty table under the set holding L and
// N reads as nothing checked, says the next boot would skip each migration another supersedes
// rather than apply every one, and names L's skip; the control, the set with N's supersedes line
// taken out, keeps the line that says the next boot would apply every migration.
func TestCheckVersionsNamesEachSkipAndEachFileTheNextBootSkips(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const table = "versions_skip_check"
	create := "create table " + table + " (version bigint primary key, applied_at timestamptz not null default now(), " + IdentityColumns + ")"
	before := "create table " + table + " (version bigint primary key, applied_at timestamptz not null default now(), " + strings.Join(IdentityColumnNames, " text, ") + " text)"
	appliedFirst := "insert into " + table + " (version, name, checksum, applied_checksum) values (1, '" + skipFirstName + "', '" + sha256Hex(skipFirst) + "', '" + sha256Hex(skipFirst) + "')"
	skippedL := "insert into " + table + " (version, name, checksum, superseded_by) values (2, '" + skipLName + "', '" + sha256Hex(skipLFirst) + "', 3)"
	appliedN := "insert into " + table + " (version, name, checksum, applied_checksum) values (3, '" + skipNName + "', '" + sha256Hex(skipN) + "', '" + sha256Hex(skipN) + "')"
	skipLine := "versions: version 2 records " + skipLName + " sha256:" + sha256Hex(skipLFirst) + " as skipped: version 3 supersedes it, so the runner that recorded it ran none of its text\n"
	nextBoot := "versions: skipped at the next boot, superseded: " + skipLName + " by " + skipNName + "\n"
	for _, row := range []struct {
		name  string
		setup []string
		files map[string]string
		ok    bool
		// matching, noFile, skipped, pending and toSkip are the check's counts and lists, toSkip
		// as the superseded and the superseding names, "L by N".
		matching int
		noFile   []int
		skipped  []int
		pending  []string
		toSkip   []string
		// lines are what the report says; absent what it must not.
		lines  []string
		absent []string
	}{
		{name: "a database at the version before L, under the set holding L and N", setup: []string{create, appliedFirst}, files: skipFiles(skipFirstName, skipLName, skipNName),
			ok: true, matching: 1, pending: []string{skipNName}, toSkip: []string{skipLName + " by " + skipNName},
			lines: []string{nextBoot, "versions: pending, applied at the next boot: " + skipNName + "\n"}, absent: []string{" as skipped: "}},
		{name: "control: the same database under the set with N's supersedes line taken out", setup: []string{create, appliedFirst},
			files: map[string]string{skipFirstName: skipFirst, skipLName: skipL, skipNName: skipNUnlined},
			ok:    true, matching: 1, pending: []string{skipLName, skipNName},
			lines: []string{"versions: pending, applied at the next boot: " + skipLName + ", " + skipNName + "\n"}, absent: []string{"skipped"}},
		{name: "a database that skipped L and applied N, under the set holding both", setup: []string{create, appliedFirst, skippedL, appliedN}, files: skipFiles(skipFirstName, skipLName, skipNName),
			ok: true, matching: 3, skipped: []int{2}, lines: []string{skipLine, "versions: ok\n"}, absent: []string{"versions: pending", "versions: skipped at the next boot"}},
		{name: "the same database under the set holding L and not N", setup: []string{create, appliedFirst, skippedL, appliedN}, files: skipFiles(skipFirstName, skipLName),
			matching: 2, noFile: []int{3}, skipped: []int{2}, lines: []string{skipLine, "versions: NO FILE version 3: "}, absent: []string{"versions: pending", "versions: skipped at the next boot"}},
		{name: "a table from before the column, under the set holding L and N", setup: []string{before, appliedFirst, "insert into " + table + " (version, name, checksum) values (2, '" + skipLName + "', '" + sha256Hex(skipLFirst) + "')"},
			files: skipFiles(skipFirstName, skipLName, skipNName), ok: true, matching: 2, pending: []string{skipNName}, absent: []string{"skipped"}},
		{name: "an empty table, under the set holding L and N", setup: []string{create}, files: skipFiles(skipFirstName, skipLName, skipNName),
			pending: []string{skipFirstName, skipNName}, toSkip: []string{skipLName + " by " + skipNName},
			lines:  []string{"versions: NOTHING CHECKED: " + table + " records no version or does not exist on this connection's search_path, so no row was compared with a file; the next boot would apply every migration that no other supersedes, and skip each one another supersedes\n", nextBoot, "versions: NOT OK\n"},
			absent: []string{"the next boot would apply every migration\n"}},
		{name: "control: an empty table, under the set with N's supersedes line taken out", setup: []string{create},
			files:   map[string]string{skipFirstName: skipFirst, skipLName: skipL, skipNName: skipNUnlined},
			pending: []string{skipFirstName, skipLName, skipNName},
			lines:   []string{"versions: NOTHING CHECKED: " + table + " records no version or does not exist on this connection's search_path, so no row was compared with a file; the next boot would apply every migration\n", "versions: NOT OK\n"},
			absent:  []string{"skipped", "supersedes"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn := connect(t, ctx, testpg.URL(t))
			for _, statement := range row.setup {
				if _, err := conn.Exec(ctx, statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			check, err := CheckVersions(ctx, conn, loadSet(t, row.files), table)
			if err != nil {
				t.Fatalf("CheckVersions: %v", err)
			}
			var report strings.Builder
			check.Write(&report)
			t.Logf("report:\n%s", report.String())
			skipped := make([]int, len(check.Skipped))
			for i, recorded := range check.Skipped {
				skipped[i] = recorded.Version
			}
			toSkip := make([]string, len(check.ToSkip))
			for i, skip := range check.ToSkip {
				toSkip[i] = skip.Migration.Name + " by " + skip.By.Name
			}
			if check.OK() != row.ok || check.Matching != row.matching || !slices.Equal(check.NoFile, row.noFile) || !slices.Equal(skipped, row.skipped) ||
				!slices.Equal(check.Pending, row.pending) || !slices.Equal(toSkip, row.toSkip) || len(check.Refusals) != 0 {
				t.Errorf("ok %v, %d matching, no file %v, skipped %v, pending %v, to skip %v, refusals %v; want ok %v, %d matching, no file %v, skipped %v, pending %v, to skip %v and no refusal",
					check.OK(), check.Matching, check.NoFile, skipped, check.Pending, toSkip, check.Refusals, row.ok, row.matching, row.noFile, row.skipped, row.pending, row.toSkip)
			}
			for _, want := range row.lines {
				if !strings.Contains(report.String(), want) {
					t.Errorf("the report does not say %q", want)
				}
			}
			for _, unwanted := range row.absent {
				if strings.Contains(report.String(), unwanted) {
					t.Errorf("the report says %q", unwanted)
				}
			}
		})
	}
}

// The census leaves out of its pending migrations a migration the set supersedes whose version the
// table does not record, and names it on a line of its own with the migration that supersedes it:
// the runner records it skipped and runs none of its text, so it locks nothing and its census is
// not run. L alters t and declares a census that counts one row, which refuses L wherever it is
// pending. Over a database at version 1, the census of the set holding L and N reads N alone as
// pending, names L's skip, prints no table of L's and refuses nothing. The control is the same set
// with N's supersedes line taken out: L is pending, touches t, and its census refuses it.
func TestCensusLeavesASupersededMigrationOutOfPendingAndNamesItsSkip(t *testing.T) {
	t.Parallel()
	skipLine := "census: " + skipLName + " is skipped, not pending: " + skipNName + " supersedes it, so the runner runs none of its text, it locks nothing and its census is not run"
	for _, row := range []struct {
		name    string
		n       string
		pending []string
		skipped []string
		lines   []string
		absent  []string
		verdict string
	}{
		{name: "the set holding L and N", n: skipN, pending: []string{skipNName}, skipped: []string{skipLName + " by " + skipNName},
			lines:  []string{"census: schema version 1 (schema_migrations); pending: " + skipNName, skipLine},
			absent: []string{"census: " + skipLName + " touches", "census: REFUSED " + skipLName}, verdict: "census: ok"},
		{name: "control: the same set with N's supersedes line taken out", n: skipNUnlined, pending: []string{skipLName, skipNName},
			lines:  []string{"census: schema version 1 (schema_migrations); pending: " + skipLName + ", " + skipNName, "census: " + skipLName + " touches t: ", "census: REFUSED " + skipLName + ": its census counts 1 (0002_l.census.sql)"},
			absent: []string{"is skipped"}, verdict: "census: REFUSED (1 reason)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			conn := connect(t, ctx, testpg.URL(t))
			if _, err := conn.Exec(ctx, "create table schema_migrations (version bigint primary key); insert into schema_migrations values (1); "+skipFirst); err != nil {
				t.Fatal(err)
			}
			files := skipFiles(skipFirstName, skipLName)
			files[skipNName] = row.n
			files["0002_l.census.sql"] = "select 1"
			report, err := Locking{}.Census(ctx, conn, loadSet(t, files), "schema_migrations", CensusOptions{})
			if err != nil {
				t.Fatalf("census: %v", err)
			}
			var out strings.Builder
			report.Write(&out)
			t.Logf("report:\n%s", out.String())
			pending := make([]string, len(report.Pending))
			for i, entry := range report.Pending {
				pending[i] = entry.Migration.Name
			}
			skipped := make([]string, len(report.Skipped))
			for i, skip := range report.Skipped {
				skipped[i] = skip.Migration.Name + " by " + skip.By.Name
			}
			if !slices.Equal(pending, row.pending) || !slices.Equal(skipped, row.skipped) {
				t.Errorf("the census reads pending %v and skipped %v; want pending %v and skipped %v", pending, skipped, row.pending, row.skipped)
			}
			lines := strings.Split(strings.TrimSpace(out.String()), "\n")
			for _, want := range row.lines {
				if !slices.ContainsFunc(lines, func(line string) bool { return strings.HasPrefix(line, want) }) {
					t.Errorf("the report has no line beginning %q", want)
				}
			}
			for _, unwanted := range row.absent {
				if strings.Contains(out.String(), unwanted) {
					t.Errorf("the report says %q", unwanted)
				}
			}
			if last := lines[len(lines)-1]; last != row.verdict {
				t.Errorf("the report ends %q, want %q", last, row.verdict)
			}
		})
	}
}

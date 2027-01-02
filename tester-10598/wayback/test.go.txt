//go:build twobuild

package main

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

type ledgerRow struct{ name, checksum, applied string }

func readLedger(t *testing.T, db *store.Store) map[int]ledgerRow {
	t.Helper()
	rows, err := db.Pool.Query(testwait.Context(t), `select version, coalesce(name, ''), coalesce(checksum, ''), coalesce(applied_checksum, '') from schema_migrations`)
	if err != nil {
		t.Fatal(err)
	}
	held := map[int]ledgerRow{}
	var version int
	var row ledgerRow
	if _, err := pgx.ForEachRow(rows, []any{&version, &row.name, &row.checksum, &row.applied}, func() error {
		held[version] = row
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return held
}

func recordedRows(t *testing.T, path string) map[int]ledgerRow {
	t.Helper()
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	held := map[int]ledgerRow{}
	for line := range strings.Lines(string(text)) {
		fields := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if len(fields) != 4 {
			t.Fatalf("%s holds the line %q; want version, name, checksum and applied_checksum", path, line)
		}
		version, err := strconv.Atoi(fields[0])
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		for i, field := range fields {
			if field == `\N` {
				fields[i] = ""
			}
		}
		if _, twice := held[version]; twice {
			t.Fatalf("%s holds version %d twice", path, version)
		}
		held[version] = ledgerRow{fields[1], fields[2], fields[3]}
	}
	return held
}

func missingFrom(held, other map[int]ledgerRow) []string {
	var names []string
	for _, version := range slices.Sorted(maps.Keys(held)) {
		if _, ok := other[version]; !ok {
			names = append(names, held[version].name)
		}
	}
	return names
}

func requireRowsKept(t *testing.T, when string, before, after map[int]ledgerRow) {
	t.Helper()
	for _, version := range slices.Sorted(maps.Keys(before)) {
		if after[version] != before[version] {
			t.Errorf("%s, the row of version %d is %v; want %v as before", when, version, after[version], before[version])
		}
	}
}

func execOnLane(t *testing.T, db *store.Store, sql string, arguments ...any) {
	t.Helper()
	if _, err := db.Pool.Exec(testwait.Context(t), sql, arguments...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func readAndWriteAnIssue(t *testing.T, p *dispatchProcess, build, project string, known map[string]string) (issue, document string) {
	t.Helper()
	for key, id := range known {
		p.call(t, http.MethodGet, "/api/v1/issues/"+key, "", http.StatusOK)
		if text := p.documentText(t, id); !strings.Contains(text, "The first block of") {
			t.Errorf("the %s reads the document of %s as %q", build, key, text)
		}
	}
	issue, document = p.createIssueIn(t, project, "An issue of the "+build, "# Spec\n\nThe first block of the "+build+"'s own document.\n")
	p.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", jsonBody(t, map[string]string{"body": "A comment of the " + build + "."}), http.StatusCreated)
	p.call(t, http.MethodPatch, "/api/v1/issues/"+issue, `{"status":"todo"}`, http.StatusOK)
	if body := string(p.call(t, http.MethodGet, "/api/v1/issues/"+issue, "", http.StatusOK)); !strings.Contains(body, "An issue of the "+build) || !strings.Contains(body, `"todo"`) {
		t.Errorf("the %s reads its own issue as %s", build, body)
	}
	if body := string(p.call(t, http.MethodGet, "/api/v1/issues/"+issue+"/comments", "", http.StatusOK)); !strings.Contains(body, "A comment of the "+build) {
		t.Errorf("the %s reads its own comment as %s", build, body)
	}
	for _, page := range []string{"/", "/api/v1/inbox", "/api/v1/projects", "/api/v1/issues?project=" + project, "/api/v1/search?q=block", "/api/v2/issues?project=" + project} {
		if _, err := p.tryCall(http.MethodGet, page, "", http.StatusOK); err != nil {
			t.Errorf("the %s: %v", build, err)
		}
	}
	return issue, document
}

func TestABuildWithANewBaselineGoesOverRecordedRowsAndBack(t *testing.T) {
	path := os.Getenv("DISPATCH_RECORDED_ROWS")
	if path == "" {
		t.Skip("DISPATCH_RECORDED_ROWS names no file of rows")
	}
	control := os.Getenv("WAY_BACK_CONTROL")
	build := openPreviousBuild(t)
	origin := openBuild(t, "DISPATCH_RECORDED_BUILD", "--commit <the build that wrote the rows>")
	b := twoBuildsOn(t, build, twoBuildCurrentBeside(t, build), soloDatabase(t, origin.executable()))
	set, err := store.EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	newest, ok := pgmigrate.NewestBaseline(set)
	if !ok {
		t.Fatal("the new build holds no baseline")
	}

	own, recorded := readLedger(t, b.database), recordedRows(t, path)
	newestOwn := 0
	for version, row := range own {
		if strings.HasSuffix(row.name, "_baseline.up.sql") {
			newestOwn = max(newestOwn, version)
		}
	}
	more := slices.DeleteFunc(missingFrom(recorded, own), func(name string) bool {
		digits, ofBaseline := strings.CutSuffix(name, "_baseline.up.sql")
		version, err := strconv.Atoi(digits)
		return ofBaseline && err == nil && version < newestOwn && recorded[version].name == name
	})
	t.Logf("ROWS: the newest baseline of %s is version %d; older baselines may be recorded", origin.commit, newestOwn)
	if lacks := missingFrom(own, recorded); len(lacks)+len(more) > 0 {
		t.Fatalf("the rows are not those of a database of %s: they lack %q, and they hold %q that it does not", origin.commit, lacks, more)
	}
	if _, already := recorded[newest.Version]; already {
		t.Fatalf("the rows already record %s, so this tree brings no new baseline", newest.Name)
	}
	other := 0
	for version, row := range recorded {
		if own[version] != row {
			other++
			t.Logf("ROWS: version %d has another text than a new database: %v, not %v", version, row, own[version])
		}
	}
	if err := pgx.BeginFunc(testwait.Context(t), b.database.Pool, func(tx pgx.Tx) error {
		ctx := context.WithoutCancel(testwait.Context(t))
		if _, err := tx.Exec(ctx, "delete from schema_migrations"); err != nil {
			return err
		}
		var rows [][]any
		for version, row := range recorded {
			value := func(s string) any {
				if s == "" {
					return nil
				}
				return s
			}
			rows = append(rows, []any{int64(version), value(row.name), value(row.checksum), value(row.applied)})
		}
		_, err := tx.CopyFrom(ctx, pgx.Identifier{"schema_migrations"}, []string{"version", "name", "checksum", "applied_checksum"}, pgx.CopyFromRows(rows))
		return err
	}); err != nil {
		t.Fatalf("put the rows into the database: %v", err)
	}
	t.Logf("STEP 1: a database of %s holds the %d rows of the file; %d of them have another text than a new database", shortCommit(origin.commit), len(recorded), other)

	if origin.commit != build.commit {
		b.migrateLane(t, build.executable())
		between := readLedger(t, b.database)
		requireRowsKept(t, "after the migrate of the way-back build", recorded, between)
		t.Logf("STEP 1b: the migrate of %s added %d rows", shortCommit(build.commit), len(between)-len(recorded))
	}

	const project = "WAYBACK"
	known := map[string]string{}
	old := b.startPrevious(t, nil)
	waitReadyz(t, old)
	old.createProject(t, project, "The way back")
	issue, document := readAndWriteAnIssue(t, old, "way-back build before the upgrade", project, known)
	known[issue] = document
	stop(t, old)
	before := readLedger(t, b.database)
	requireRowsKept(t, "after the way-back build served", recorded, before)

	covered := newest.Baseline.Covers[len(newest.Baseline.Covers)-1]
	switch control {
	case "", "schema":
	case "text":
		execOnLane(t, b.database, "update schema_migrations set checksum = repeat('a', 64), applied_checksum = repeat('a', 64) where version = $1", covered.Version)
	case "row":
		execOnLane(t, b.database, "delete from schema_migrations where version = $1", newest.Baseline.Covers[0].Version)
	default:
		t.Fatalf("WAY_BACK_CONTROL=%q is no control", control)
	}

	page := lanePage(t)
	step := startLaneMigrate(t, b.executable, b.databaseURL(t), page, nil)
	step.WaitExit(t, "the new build's migrate")
	t.Logf("MIGRATE:\n%s", step.Output)
	requireLaneMigrate(t, b.database, page, step)
	after := readLedger(t, b.database)
	requireRowsKept(t, "after the upgrade", before, after)
	var want []string
	files := 0
	for _, m := range set {
		if _, had := before[m.Version]; !had {
			want = append(want, m.Name)
			if m.Baseline == nil {
				files++
			}
		}
	}
	if got := missingFrom(after, before); !slices.Equal(got, want) {
		t.Errorf("the upgrade records %q; want only the files that the database lacked, %q", got, want)
	}
	if after[newest.Version].name != newest.Name {
		t.Errorf("the upgrade records the baseline as %v; want %s", after[newest.Version], newest.Name)
	}
	t.Logf("STEP 2: the new build's migrate exited 0, applied the %d files that the database lacked, and recorded %s: %q", files, newest.Name, want)

	current := b.startCurrent(t, nil)
	issue, document = readAndWriteAnIssue(t, current, "new build", project, known)
	known[issue] = document
	stop(t, current)

	if control == "schema" {
		execOnLane(t, b.database, "alter table issues rename column title to title_gone")
	}
	b.migrateLane(t, build.executable())
	old = b.startPrevious(t, nil)
	waitReadyz(t, old)
	readAndWriteAnIssue(t, old, "way-back build after the upgrade", project, known)
	stop(t, old)
	if final := readLedger(t, b.database); !maps.Equal(final, after) {
		t.Errorf("the way-back build changed the rows: it lacks %q and added %q", missingFrom(after, final), missingFrom(final, after))
	}
	t.Logf("STEP 3: %s migrates, starts and is ready on the upgraded database, reads %d issues of before and writes one: %s", shortCommit(build.commit), len(known), fmt.Sprint(slices.Sorted(maps.Keys(known))))
}

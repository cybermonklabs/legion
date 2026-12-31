package main

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttreefill"
)

// TestACopyMadeInTwoPartsEqualsOneMadeInOne scrubs a source in one run and multiplies it in the next,
// and copies the same source in one run that starts when the second one did. Then every table holds the
// same rows with the same times, those that a copy wrote by its own clock left out. Between the two
// parts, -check-complete and a run with no multiple are refused; after them, another multiple is. The
// first part ends with an error while the server holds another database, and ends once that is gone. A
// copy of the database, taken between the parts as a copy of its disk is, takes a multiple of its own.
func TestACopyMadeInTwoPartsEqualsOneMadeInOne(t *testing.T) {
	t.Parallel()
	for _, imageMigrated := range []bool{false, true} {
		t.Run(fmt.Sprintf("image migrated %t", imageMigrated), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			parts := storetest.Open(t)
			writeResumeCopySource(t, parts)
			writeSmallCopySource(t, parts, "PRVA", 1)
			opts := copyOptions{ScrubOnly: true, PrivateProjects: []string{"PRVA"}, SkipMigrate: true, OutDir: t.TempDir(), BuiltFrom: "the scrub's commit"}
			if imageMigrated {
				opts.ImageMigrated, opts.AfterCopyFills = true, []string{"search_items"}
				writeSupportedLedger(t, parts)
			}
			opts.RecoveryPoint = time.Now().UTC()
			issues := countTable(t, ctx, parts.Pool, "issues")
			created := issueCreated(t, parts)
			whole := storetest.Twin(t, parts)
			copyOf := func(database *store.Store, opts copyOptions, beside ...string) (*copyRecord, error) {
				opts.Probe = ownServerProbe{pgCopyProbe{pool: database.Pool}, beside}
				return copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
			}
			refused := func(what string, err error, want string) {
				t.Helper()
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("%s answered %v, want a refusal with %q", what, err, want)
				}
			}

			// A copy counts its shift in whole seconds, and a first part with a shift of 0 would hide a
			// second part that adds its own shift to the first one's.
			time.Sleep(time.Until(opts.RecoveryPoint.Add(time.Second)))
			_, err := copyOf(parts, opts, copyRankDatabase)
			refused("the scrub alone, beside the ranking copy", err, "the disk still holds "+copyRankDatabase+" unscrubbed")
			scrubbed, err := copyOf(parts, opts)
			if err != nil {
				t.Fatalf("the scrub alone, with the ranking copy dropped: %v", err)
			}
			if scrubbed.TimeShiftSeconds < 1 {
				t.Fatalf("premise: the first part's shift is %v seconds, want 1 or more", scrubbed.TimeShiftSeconds)
			}
			if again, err := copyOf(parts, opts); err != nil || !again.StartedAt.Equal(scrubbed.StartedAt) {
				t.Errorf("the scrub alone, run again, answered %+v, %v; want the same copy", again, err)
			}
			if scrubbed.Multiple != 0 || !strings.Contains(scrubbed.MultipleRule.Rule, "as closed as the dump") || countTable(t, ctx, parts.Pool, "issues") != issues {
				t.Errorf("the scrubbed copy has the multiple %d by the rule %q; want none, no replica, and that it stays as closed as the dump", scrubbed.Multiple, scrubbed.MultipleRule.Rule)
			}
			refused("-check-complete of the scrubbed copy", checkCopyComplete(ctx, parts, scrubbed.CopyID, nil), "ended after its scrub and has no multiple")
			opts.ScrubOnly = false
			_, err = copyOf(parts, opts)
			refused("a run with no multiple", err, "-multiple N")
			larger := opts
			larger.Multiple, larger.MaxMultiple = 3, 2
			_, err = copyOf(parts, larger)
			refused("a multiple above -max-multiple", err, "-max-multiple")
			clone := storetest.Twin(t, parts)

			time.Sleep(time.Until(scrubbed.StartedAt.Add(time.Second)))
			opts.Multiple, opts.BuiltFrom = 2, "the multiply's commit"
			rec, err := copyOf(parts, opts)
			if err != nil {
				t.Fatalf("the multiply of the scrubbed copy: %v", err)
			}
			if rec.CopyID != scrubbed.CopyID || rec.Multiple != 2 || rec.MultipleRule.Rule != copyRuleGivenMultiple || rec.ScrubStartedAt == nil || !rec.ScrubStartedAt.Equal(scrubbed.StartedAt) {
				t.Errorf("the multiplied copy records %s, multiple %d (%s), scrub start %v; want %s, 2, the given one and %s",
					rec.CopyID, rec.Multiple, rec.MultipleRule.Rule, rec.ScrubStartedAt, scrubbed.CopyID, scrubbed.StartedAt)
			}
			builds := copyBuilds{Scrub: []string{"the scrub's commit"}, Multiply: []string{"the multiply's commit"}}
			census, err := copyProgress{pool: parts.Pool, copyID: rec.CopyID}.savedRecord(ctx)
			if err != nil {
				t.Fatal(err)
			}
			written, err := readCopyRecordFile(opts.OutDir)
			if err != nil {
				t.Fatal(err)
			}
			for where, held := range map[string]copyBuilds{"the census": census.Builds, "copy.json": written.Builds} {
				if !reflect.DeepEqual(held, builds) {
					t.Errorf("%s names the builds %q, want %q", where, held, builds)
				}
			}
			if !rec.StartedAt.After(scrubbed.StartedAt) {
				t.Errorf("the multiplied copy starts at %s, want a start of its own after the scrub's at %s", rec.StartedAt, scrubbed.StartedAt)
			}
			shift := rec.StartedAt.Sub(opts.RecoveryPoint)
			if moved := issueCreated(t, parts).Sub(created); moved != shift {
				t.Errorf("the times moved by %s, want once, by the %s from the recovery point to the second run's start", moved, shift)
			}
			other := opts
			other.Multiple = 3
			_, err = copyOf(parts, other)
			refused("another multiple", err, "takes its multiple once")
			other = opts
			other.ScrubOnly, other.Multiple = true, 0
			_, err = copyOf(parts, other)
			refused("-scrub-only of a multiplied copy", err, "without -scrub-only")

			began := *scrubbed
			began.StartedAt, began.TimeShiftSeconds, began.Multiple, began.MultipleRule.Rule = rec.StartedAt, shift.Seconds(), 2, copyRuleGivenMultiple
			progress := copyProgress{pool: whole.Pool, copyID: scrubbed.CopyID}
			if err := progress.ensure(ctx); err != nil {
				t.Fatal(err)
			}
			if err := progress.mark(ctx, whole.Pool, copyStepCensus, "", 0, &began); err != nil {
				t.Fatal(err)
			}
			if _, err := copyOf(whole, opts); err != nil {
				t.Fatalf("the copy in one run: %v", err)
			}
			want := rowsBeforeStart(t, whole, rec.StartedAt)
			for table, got := range rowsBeforeStart(t, parts, rec.StartedAt) {
				if got != want[table] {
					t.Errorf("%s of the copy made in two parts differs from that of the copy made in one:\n%.1500s\nwant\n%.1500s", table, got, want[table])
				}
			}

			opts.Multiple, opts.OutDir = 1, t.TempDir()
			if rec, err := copyOf(clone, opts); err != nil || rec.Multiple != 1 || countTable(t, ctx, clone.Pool, "issues") != issues {
				t.Errorf("the copy of the scrubbed database, multiplied by 1, answered %+v, %v", rec, err)
			}
			for database, multiple := range map[*store.Store]int64{parts: 2, clone: 1} {
				if imageMigrated {
					if err := (copyProgress{pool: database.Pool, copyID: scrubbed.CopyID}).mark(ctx, database.Pool, copyStepSearchFill, "", 0, nil); err != nil {
						t.Fatal(err)
					}
				}
				if err := checkCopyComplete(ctx, database, scrubbed.CopyID, nil); err != nil {
					t.Errorf("-check-complete of the copy multiplied by %d: %v", multiple, err)
				}
			}
		})
	}
}

func writeSupportedLedger(t *testing.T, database *store.Store) {
	t.Helper()
	ledgers, err := supportedCopyLedgers()
	if err != nil {
		t.Fatal(err)
	}
	batch := &pgx.Batch{}
	batch.Queue(`truncate public.schema_migrations`)
	for _, m := range ledgers[0].Migrations {
		batch.Queue(`insert into public.schema_migrations (version, name, checksum) values ($1, $2, $3)`, m.Version, m.Name, m.Checksum)
	}
	if err := database.Pool.SendBatch(t.Context(), batch).Close(); err != nil {
		t.Fatal(err)
	}
}

func issueCreated(t *testing.T, database *store.Store) time.Time {
	t.Helper()
	var at time.Time
	if err := database.Pool.QueryRow(t.Context(), `select created_at from issues where key = 'RES-1'`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

// rowsBeforeStart is each table's rows without the values that differ between any two copies: the ids
// of transactions, the order numbers that the parallel writes of graph_tuples drew, the random client
// and block ids inside a rewritten document's updates, and each time from start on, which a copy wrote
// by its own clock. The text of those documents stands in artifact_versions, which is compared.
func rowsBeforeStart(t *testing.T, database *store.Store, start time.Time) map[string]string {
	t.Helper()
	ctx := t.Context()
	byChance := map[string][]string{
		"graph_tuples": {"seq"}, "search_coverage_issues": {"inputs"}, "search_term_totals": {"snapshot"}, "doc_updates": {"update"},
	}
	meta, err := loadCopyTableMeta(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]string{}
	for _, table := range slices.Sorted(maps.Keys(meta)) {
		if slices.Contains(copyOwnTables, table) {
			continue
		}
		left, times := []string{}, []string{"'{}'::jsonb"}
		for _, column := range meta[table].Columns {
			name := column.Name
			switch {
			case column.TimeTZ:
				times = append(times, fmt.Sprintf("case when t.%s < $2 then jsonb_build_object(%s, t.%s) else '{}' end", quoteIdent(name), store.QuoteLiteral(name), quoteIdent(name)))
				left = append(left, name)
			case column.UDT == "xid8", slices.Contains(byChance[table], name):
				left = append(left, name)
			}
		}
		var held string
		if err := database.Pool.QueryRow(ctx, `select coalesce(string_agg(row, e'\n' order by row), '') from (
			select ((to_jsonb(t) - $1::text[]) || `+strings.Join(times, " || ")+`)::text as row from public.`+quoteIdent(table)+` t where $2::timestamptz is not null) rows`,
			left, start).Scan(&held); err != nil {
			t.Fatalf("read the rows of %s: %v", table, err)
		}
		rows[table] = held
	}
	return rows
}

// TestTheSecondPartMovesTheFirstPartsOwnTimesOnce shifts a table whose times a server or the copy wrote
// after the recovery point, in a copy that was scrubbed two days before it is multiplied. A time of the
// source moves by the shift. One that was written before the first part moves by the two days, so it
// keeps its age. One that the first part wrote moves to the second part's start and never past it, and one
// that the second part wrote stays. A repeated shift moves nothing.
func TestTheSecondPartMovesTheFirstPartsOwnTimesOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	const day = 24 * time.Hour
	recovery := time.Now().Add(-3 * day).UTC().Truncate(time.Second)
	scrub, start := recovery.Add(day), recovery.Add(3*day)
	want := map[string]time.Time{}
	for _, c := range []struct {
		of            string
		written, then time.Time
	}{
		{"the source", recovery.Add(-time.Hour), start.Add(-time.Hour)},
		{"the image's migration", recovery.Add(20 * time.Hour), start.Add(-4 * time.Hour)},
		{"the first part", scrub.Add(time.Minute), start},
		{"the first part, hours later", scrub.Add(9 * time.Hour), start},
		{"the second part", start.Add(time.Minute), start.Add(time.Minute)},
	} {
		if _, err := database.Pool.Exec(ctx, `insert into embedding_window_states (kind, owner_key, block_state, written_at) values ('ask_part', $1, '', $2)`, c.of, c.written); err != nil {
			t.Fatal(err)
		}
		want[c.of] = c.then
	}
	progress := copyProgress{pool: database.Pool, copyID: "own-times"}
	if err := progress.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	meta, err := loadCopyTableMeta(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	mp := copyMultiplier{db: database, progress: progress, meta: meta, rec: &copyRecord{
		StartedAt: start, ScrubStartedAt: &scrub, TimeShiftSeconds: start.Sub(recovery).Seconds(), Clone: copyClone{RecoveryPoint: recovery}}}
	for run, shifts := range []bool{true, false} {
		if shifted, err := mp.shiftTable(ctx, "embedding_window_states"); err != nil || shifted != shifts {
			t.Fatalf("shift %d answered %t, %v; want %t", run+1, shifted, err, shifts)
		}
		rows, err := database.Pool.Query(ctx, `select owner_key, written_at from embedding_window_states`)
		if err != nil {
			t.Fatal(err)
		}
		var of string
		var at time.Time
		if _, err := pgx.ForEachRow(rows, []any{&of, &at}, func() error {
			if !at.Equal(want[of]) {
				t.Errorf("after shift %d the time of %s is %s, want %s", run+1, of, at.UTC(), want[of])
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// TestTheSecondPartRefusesADatabaseOnWhichAServerStarted: the multiply puts the work queues back as they stood
// before the scrub, so a server's work in between would be lost. A server that ran before the first part, and one
// that runs once the multiply has ended, stop nothing, and neither does a stop of the second part.
func TestTheSecondPartRefusesADatabaseOnWhichAServerStarted(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	writeSmallCopySource(t, database, "SRV", 1)
	startServer := func(on *store.Store) {
		t.Helper()
		if err := texttreefill.RecordBuild(ctx, on.Pool, "the-servers-build"); err != nil {
			t.Fatal(err)
		}
	}
	opts := copyOptions{ScrubOnly: true, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}
	run := func(on *store.Store) error {
		opts.Probe = ownServerProbe{pgCopyProbe{pool: on.Pool}, nil}
		_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, on), opts)
		return err
	}
	refused := func(what string, on *store.Store) {
		t.Helper()
		steps := countTable(t, ctx, on.Pool, "loadtest_copy_progress")
		if err := run(on); err == nil || !strings.Contains(err.Error(), "the-servers-build") {
			t.Errorf("%s answered %v, want a refusal that names the server's build", what, err)
		}
		if after := countTable(t, ctx, on.Pool, "loadtest_copy_progress"); after != steps {
			t.Errorf("%s recorded %d steps before its refusal, want none", what, after-steps)
		}
	}

	startServer(database)
	unscrubbed := copyProgress{pool: database.Pool, copyID: "unscrubbed"}
	if err := unscrubbed.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := unscrubbed.refuseServedSinceScrub(ctx); err != nil {
		t.Errorf("a first part that is taken up before its scrub ended: %v", err)
	}
	if err := run(database); err != nil {
		t.Fatalf("the first part, after a server: %v", err)
	}
	served := storetest.Twin(t, database)
	startServer(served)
	opts.ScrubOnly, opts.Multiple, opts.StopAfterSteps = false, 2, 1
	refused("the second part, after a server", served)
	if err := run(database); !errors.Is(err, errCopyStopped) {
		t.Fatalf("the second part, with a server before the first part alone, answered %v, want errCopyStopped", err)
	}
	stopped := storetest.Twin(t, database)
	startServer(stopped)
	opts.StopAfterSteps = 0
	refused("the stopped second part, after a server", stopped)
	if err := run(database); err != nil {
		t.Fatalf("the stopped second part, taken up again: %v", err)
	}
	startServer(database)
	if err := run(database); err != nil {
		t.Errorf("the finished copy, run again beside its server: %v", err)
	}
}

// TestTheSecondPartKeepsTheRankingOfTheScrubbedCopy ranks a scrubbed copy, as its own server does on a copy of the
// disk, and multiplies it with a stop on the way. A ranking that names no copy is of the source from before a scrub,
// whose private keys it holds, and is left out.
func TestTheSecondPartKeepsTheRankingOfTheScrubbedCopy(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	writeSmallCopySource(t, database, "RNK", 1)
	writeSupportedLedger(t, database)
	opts := copyOptions{ScrubOnly: true, PrivateProjects: []string{}, SkipMigrate: true, OutDir: t.TempDir(), RecoveryPoint: time.Now().UTC(),
		ImageMigrated: true, AfterCopyFills: []string{"search_items"}}
	run := func(on *store.Store, opts copyOptions) (*copyRecord, error) {
		opts.Probe = ownServerProbe{pgCopyProbe{pool: on.Pool}, nil}
		return copyDatabase(ctx, newStoreTestCopyTarget(t, on), opts)
	}
	if _, err := run(database, opts); err != nil {
		t.Fatalf("the scrub alone: %v", err)
	}
	clone := storetest.Twin(t, database)
	ranked, err := readCopyRecordFile(opts.OutDir)
	if err != nil {
		t.Fatal(err)
	}
	ranked.Largest = copyLargest{Rule: copyLargestRule, Candidates: 20, Clone: []copyLargeIssue{{Key: "RNK-1", AnswerBytes: 900}}}
	if err := writeCopyRecordFile(opts.OutDir, ranked); err != nil {
		t.Fatal(err)
	}
	opts.ScrubOnly, opts.Multiple, opts.StopAfterSteps = false, 2, 1
	if _, err := run(database, opts); !errors.Is(err, errCopyStopped) {
		t.Fatalf("the stopped multiply answered %v, want errCopyStopped", err)
	}
	opts.StopAfterSteps = 0
	if _, err := run(database, opts); err != nil {
		t.Fatalf("the multiply: %v", err)
	}
	if written, err := readCopyRecordFile(opts.OutDir); err != nil || !reflect.DeepEqual(written.Largest, ranked.Largest) {
		t.Errorf("copy.json holds the ranking %+v, %v after the multiply, want %+v", written.Largest, err, ranked.Largest)
	}

	opts.Multiple, opts.OutDir = 1, t.TempDir()
	if err := writeCopyRecordFile(opts.OutDir, &copyRecord{Schema: copySchema, Largest: ranked.Largest}); err != nil {
		t.Fatal(err)
	}
	if rec, err := run(clone, opts); err != nil {
		t.Errorf("the multiply beside a ranking from before the scrub: %v", err)
	} else if len(rec.Largest.Clone) > 0 {
		t.Errorf("the multiply took the ranking %+v from before the scrub, want none", rec.Largest)
	}
}

// TestTheAgeOfASourceIsJudgedOnce reads a source that is more than a day older than its build, which
// the copy refuses, from a database whose census took that same source, and then one of other times. A
// run that names a snapshot takes that one alone, whatever the census took.
func TestTheAgeOfASourceIsJudgedOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	snapshot := time.Now().Add(-5 * 24 * time.Hour).UTC()
	build := snapshot.Add(61 * time.Hour)
	read := func(snapshot, build time.Time, accept *acceptedDump) error {
		_, err := readCopySource(ctx, database, newStoreTestCopyTarget(t, database), snapshot, build, accept)
		return err
	}
	if err := read(snapshot, build, nil); err == nil || !strings.Contains(err.Error(), "24h") {
		t.Errorf("a source 61 hours older than its build answered %v, want a refusal", err)
	}
	progress := copyProgress{pool: database.Pool, copyID: "taken"}
	if err := progress.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := progress.mark(ctx, database.Pool, copyStepCensus, "", 0, &copyRecord{CopyID: "taken", Source: copySource{SnapshotTime: snapshot, BuildStartedAt: build}}); err != nil {
		t.Fatal(err)
	}
	if err := read(snapshot, build, nil); err != nil {
		t.Errorf("the source that the database's copy took answered %v, want it taken again", err)
	}
	if err := read(snapshot.Add(time.Second), build, nil); err == nil {
		t.Error("another source of the same age was taken")
	}
	if err := read(snapshot, build, &acceptedDump{SnapshotTime: snapshot.Add(time.Second), Reason: "a test"}); err == nil || !strings.Contains(err.Error(), "-accept-dump") {
		t.Errorf("a run that names another snapshot answered %v, want a refusal", err)
	}
}

// TestACopyOfTwoBuildsSaysSoOnOneLine: the scrub's digest leaves out what the multiply replaces, so a
// reader of the log learns there that another build made the multiply.
func TestACopyOfTwoBuildsSaysSoOnOneLine(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		builds copyBuilds
		want   string
	}{
		{copyBuilds{Scrub: []string{"a"}}, ""},
		{copyBuilds{Scrub: []string{"a"}, Multiply: []string{"a"}}, ""},
		{copyBuilds{Scrub: []string{"a"}, Multiply: []string{"b", "c"}}, "its scrub by a, its multiply by b, c;"},
		{copyBuilds{Scrub: []string{"a", copyBuildUnknown}}, "its scrub by a, unknown, its multiply by none yet;"},
	} {
		var told bytes.Buffer
		logCopyBuilds(newLogger("copy", &told), &copyRecord{CopyID: "two-builds", Builds: c.builds})
		if lines := strings.Count(told.String(), "\n"); !strings.Contains(told.String(), c.want) || (lines == 1) != (c.want != "") {
			t.Errorf("a copy by the builds %q says %q, want one line with %q, or none where they are one", c.builds, told.String(), c.want)
		}
	}
}

func TestTheScrubAloneTakesNoMultipleAndNoOtherMode(t *testing.T) {
	t.Parallel()
	dsn := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(dsn, []byte("postgres://dispatch@postgres.ns.svc:5432/dispatch"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args string
		want string
	}{
		{"-scrub-only", ""},
		{"-scrub-only -multiple 2", "-scrub-only ends the copy before its multiple is chosen"},
		{"-scrub-only -max-multiple 2", "-scrub-only ends the copy before its multiple is chosen"},
		{"-scrub-only -baseline-asks 1", "-scrub-only ends the copy before its multiple is chosen"},
		{"-scrub-only -check-complete", "-scrub-only goes with the multiply alone"},
		{"", "takes -multiple N"},
	} {
		args := append([]string{"-dsn-file", dsn, "-target", "incluster", "-namespace", "ns", "-private-projects", "none", "-out", t.TempDir()}, strings.Fields(c.args)...)
		_, opts, err := parseCopyCLI(args)
		if c.want == "" {
			if err != nil || !opts.ScrubOnly {
				t.Errorf("%q answered %+v, %v; want it taken", c.args, opts, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q answered %v, want a refusal with %q", c.args, err, c.want)
		}
	}
}

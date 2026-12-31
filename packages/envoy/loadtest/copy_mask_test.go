package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// maskMark is a word of the server's code, so no other rule of the scrub replaces it.
const maskMark = "Predecessor"

const (
	maskFields = `"act": {"token_id": "t-1", "token_name": "` + maskMark + ` laptop"}, "origin": {"host": "` + maskMark + `", "machine": "` + maskMark + `-box",
		"cwd": "/home/` + maskMark + `/harbour-crane-calibration", "tmux": "` + maskMark + `", "pane": "` + maskMark + `", "session_title": "` + maskMark + ` rollout of the harbour cranes"}`
	maskActor   = `{"kind": "session", "id": "ses-mask", ` + maskFields + `}`
	maskTitle   = maskMark + ` and the glacier survey`
	maskRefusal = `session ses-mask (` + maskTitle + `) does not advertise steer`
)

// TestTheMaskingReachesEachColumnThatCanHoldASession plants a session with its title, place and token in
// every JSON column of every table whose rows the copy keeps, a title in each text that holds one, a
// group's name, and a session's JSON in a value tuple of each node table. After the masking no column
// holds a planted word but those JSON columns whose rule says that they hold no session. A row that
// breaks a check which is not valid is masked too, and the check stands again.
func TestTheMaskingReachesEachColumnThatCanHoldASession(t *testing.T) {
	t.Parallel()
	ctx, database := t.Context(), storetest.Open(t)
	meta, err := loadCopyTableMeta(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	var planted, kept []string
	for _, table := range slices.Sorted(maps.Keys(meta)) {
		if !copyKeepsRows(table) {
			continue
		}
		for _, column := range plantSession(t, ctx, database, meta[table]) {
			name := "public." + table + "." + column
			planted = append(planted, name)
			if udt := meta[table].column(column).UDT; (udt == "json" || udt == "jsonb") && !copyOriginColumn(table, column) {
				kept = append(kept, name)
			}
		}
	}
	slices.Sort(planted)
	slices.Sort(kept)
	if before := columnsHolding(t, ctx, database.Pool, maskMark); !slices.Equal(before, planted) || len(planted) < 100 {
		t.Fatalf("premise: %d columns hold the planted word, want the %d planted ones:\n%v\n%v", len(before), len(planted), before, planted)
	}
	t.Logf("planted %d columns, of which %d hold no session by their rule: %v", len(planted), len(kept), kept)
	if _, err := database.Pool.Exec(ctx, `alter table message_deliveries add constraint loadtest_broken check (state = 'none') not valid`); err != nil {
		t.Fatal(err)
	}

	progress := copyProgress{pool: database.Pool, copyID: "mask"}
	if err := progress.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	mp := &copyMultiplier{db: database, progress: progress, rec: &copyRecord{}, meta: meta, writeWorkers: 4}
	if err := mp.maskSessions(ctx, log.New(io.Discard, "", 0), nil); err != nil {
		t.Fatalf("mask the sessions: %v", err)
	}
	if after := columnsHolding(t, ctx, database.Pool, maskMark); !slices.Equal(after, kept) {
		t.Errorf("after the masking these columns hold a planted word:\n%s\nwant only those that hold no session by their rule:\n%s", strings.Join(after, "\n"), strings.Join(kept, "\n"))
	}
	var stands bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from pg_constraint where conname = 'loadtest_broken' and not convalidated)`).Scan(&stands); err != nil || !stands {
		t.Errorf("the check that a row breaks stands after the masking: %t, %v", stands, err)
	}
}

// plantSession writes one row into a table, with a session's words in each column that can hold them, and
// answers those columns. A table that has none stays empty.
func plantSession(t *testing.T, ctx context.Context, database *store.Store, meta *copyTableMeta) []string {
	t.Helper()
	planted := map[string]string{}
	for _, c := range meta.Columns {
		switch name := meta.Name + "." + c.Name; {
		case c.Generated:
		case name == "events.payload":
			planted[c.Name] = `{"by": ` + maskActor + `, "title": "` + maskTitle + `", "error": "` + maskRefusal + `"}`
		case c.UDT == "json" || c.UDT == "jsonb":
			planted[c.Name] = `[` + maskActor + `, {"by": ` + maskActor + `}]`
		case name == "session_titles.title" || name == "delivery_session_groups.name":
			planted[c.Name] = maskTitle
		case name == "message_deliveries.error" || name == "comment_deliveries.error" || name == "comment_deliveries.resolve_error":
			planted[c.Name] = maskRefusal
		case name == "graph_tuples.to_id" || name == "priority_tuples.to_id" || name == "workflow_tuples.to_id":
			planted[c.Name] = maskActor
		}
	}
	if len(planted) == 0 {
		return nil
	}
	var columns, values []string
	for name, value := range planted {
		columns, values = append(columns, quoteIdent(name)), append(values, store.QuoteLiteral(value))
	}
	rows, err := database.Pool.Query(ctx, `select a.attname::text, case
			when c.relname = 'events' and a.attname = 'type' then '''message.delivery'''
			when t.typcategory = 'A' then '''{}'''
			when t.typcategory = 'D' then 'now()'
			when t.typname = 'uuid' then 'gen_random_uuid()'
			when t.typname = 'bool' then 'false'
			when t.typname in ('bytea', 'tsvector') then ''''''
			else '''1''' end
		from pg_attribute a join pg_class c on c.oid = a.attrelid join pg_type t on t.oid = a.atttypid
		where a.attrelid = ('public.' || quote_ident($1))::regclass and a.attnum > 0 and not a.attisdropped and a.attnotnull
			and not a.atthasdef and a.attidentity = '' and not a.attname = any($2::text[])`, meta.Name, slices.Collect(maps.Keys(planted)))
	if err != nil {
		t.Fatal(err)
	}
	var column, value string
	if _, err := pgx.ForEachRow(rows, []any{&column, &value}, func() error {
		columns, values = append(columns, quoteIdent(column)), append(values, value)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		// The row stands for any that a server stored, so it meets neither the table's keys nor its checks.
		if _, err := tx.Exec(ctx, `set local session_replication_role = 'replica'`); err != nil {
			return err
		}
		resume, err := pauseTriggers(ctx, tx, nil, []string{meta.Name})
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select format('alter table %s drop constraint %I', conrelid::regclass, conname) from pg_constraint
			where conrelid = ('public.' || quote_ident($1))::regclass and contype = 'c'`, meta.Name)
		if err != nil {
			return err
		}
		statements, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if err := runStatements(ctx, tx, append(statements, fmt.Sprintf("insert into %s (%s) values (%s)", quoteIdent(meta.Name), strings.Join(columns, ", "), strings.Join(values, ", ")))); err != nil {
			return err
		}
		return resume()
	}); err != nil {
		t.Fatalf("plant a session in %s: %v", meta.Name, err)
	}
	return slices.Collect(maps.Keys(planted))
}

// openMaskCopy opens a database with the public project MASK. It holds six titled sessions, three groups, and a
// session's place and token in the actors of a comment, of the events, and of a mention, whose table has
// no primary key.
func openMaskCopy(t *testing.T) copyCase {
	t.Helper()
	database := storetest.OpenFilled(t, storetest.Filled{Key: "loadtest-mask-source", Fill: func(ctx context.Context, database *store.Store) error {
		writeSmallCopySource(t, database, "MASK", 1)
		if t.Failed() {
			return errors.New("the server wrote no source")
		}
		return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			return runStatements(ctx, tx, []string{
				`set local session_replication_role = 'replica'`,
				`insert into session_titles (session_id, title, titled_at)
					select 'ses-mask-' || n, '` + maskTitle + `' || case when n > 3 then ' ' || n else '' end, now() from generate_series(1, 6) n`,
				`insert into delivery_session_groups (name, created_by, updated_by)
					select '` + maskMark + ` crew ' || n, '` + maskActor + `', '` + maskActor + `' from generate_series(1, 3) n`,
				`update comments set author = author || '{` + maskFields + `}'`,
				`update events set actor = actor || '{` + maskFields + `}'`,
				`insert into item_person_mentions (comment_id, login, writer) select id, 'alice', author from comments`,
			})
		})
	}})
	return copyCase{t, database, copyOptions{CopyID: "mask", PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC().Truncate(time.Second)}}
}

// stopBefore ends the scrub at its first record of a step.
func (c copyCase) stopBefore(step string) {
	c.Helper()
	c.exec(copyProgressDDL)
	c.exec(`alter table public.loadtest_copy_progress add constraint loadtest_stop check (step <> ` + store.QuoteLiteral(step) + `)`)
	if _, err := c.run(0); err == nil || !strings.Contains(err.Error(), "loadtest_stop") {
		c.Fatalf("the scrub to stop before its step %s ended with %v", step, err)
	}
	c.exec(`alter table public.loadtest_copy_progress drop constraint loadtest_stop`)
}

const maskGroups = `select string_agg(id || ' ' || name, e'\n' order by id) from delivery_session_groups`

// maskSteps is each record that the scrub, the masking and the title check left, with its time.
const maskSteps = `select string_agg(concat_ws(' ', step, table_name, done_at), e'\n' order by step, table_name)
	from public.loadtest_copy_progress where step like 'scrub%' or step in ('mask', 'title-check')`

func (c copyCase) requireNoSession(when string) {
	c.Helper()
	if held := columnsHolding(c.T, c.Context(), c.database.Pool, maskMark); len(held) > 0 {
		c.Errorf("%s these columns hold a session's word: %v", when, held)
	}
}

// TestTheMultiplyOfARestoredDumpScrubsNothingAgain ends a copy after its scrub, dumps it, restores the dump and
// multiplies it there. No column of the scrubbed copy holds a session's word. The second run records none of
// the scrub's steps, the masking or the title check anew, and the groups keep the names that the dump gives them.
func TestTheMultiplyOfARestoredDumpScrubsNothingAgain(t *testing.T) {
	t.Parallel()
	c := openMaskCopy(t)
	c.mustRun(0)
	c.requireNoSession("after the scrub alone")
	groups, steps := c.read(maskGroups), c.read(maskSteps)

	restored := copyCase{t, storetest.Restore(t, c.database), c.opts}
	rec := restored.mustRun(2)
	restored.requireNoSession("after the multiply of the restored dump")
	if got := restored.read(maskGroups); got != groups {
		t.Errorf("the restored dump's groups are\n%s\nafter the multiply, want those of the dump:\n%s", got, groups)
	}
	if got := restored.read(maskSteps); got != steps {
		t.Errorf("the multiply of the restored dump leaves the records\n%s\nwant those of the dump:\n%s", got, steps)
	}
	if rec.TitleCheck == nil || rec.TitleCheck.Titles == 0 || len(rec.TitleCheck.Held) > 0 {
		t.Errorf("the restored copy's record holds the title check %+v, want the dump's", rec.TitleCheck)
	}
}

// TestACopyOfARestoredDumpEqualsTheStraightCopy multiplies a restored dump of a scrubbed copy, and takes the
// same source straight through. Every table of the two holds the same rows.
func TestACopyOfARestoredDumpEqualsTheStraightCopy(t *testing.T) {
	t.Parallel()
	c := openMaskCopy(t)
	straight := copyCase{t, storetest.Twin(t, c.database), c.opts}
	rec := c.mustRun(0)
	restored := copyCase{t, storetest.Restore(t, c.database), c.opts}

	// Both copies move their times by the same shifts where their scrubs and their multiplies start at the
	// same seconds: a time after the recovery point moves by what lies between those two starts.
	restored.chooseMultiple(rec, 2)
	straight.exec(copyProgressDDL)
	straight.mark(rec)
	if rec.ScrubStartedAt == nil || !rec.StartedAt.After(*rec.ScrubStartedAt) {
		t.Fatalf("premise: the multiply starts at %s, after the scrub's start %v", rec.StartedAt, rec.ScrubStartedAt)
	}
	if err := inParallel(t.Context(), 2, []copyCase{restored, straight}, func(_ context.Context, c copyCase) error {
		_, err := c.run(2)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	want := rowsBeforeStart(t, straight.database, rec.StartedAt)
	for table, got := range rowsBeforeStart(t, restored.database, rec.StartedAt) {
		if got != want[table] {
			t.Errorf("%s of the copy of the restored dump differs from that of the straight copy:\n%.1500s\nwant\n%.1500s", table, got, want[table])
		}
	}
}

// scrubWithoutMasking leaves the database as a build does whose scrub ends before the masking.
func (c copyCase) scrubWithoutMasking() {
	c.Helper()
	c.stopBefore(copyStepMask)
	c.exec(`drop schema loadtest_copy cascade`)
	if err := (&copyMultiplier{db: c.database, progress: copyProgress{pool: c.database.Pool, copyID: c.opts.CopyID}}).renewStatistics(c.Context(), copyStepScrubStatistics, log.New(io.Discard, "", 0)); err != nil {
		c.Fatal(err)
	}
	if held := columnsHolding(c.T, c.Context(), c.database.Pool, maskMark); !slices.Contains(held, "public.session_titles.title") || !slices.Contains(held, "public.item_person_mentions.writer") {
		c.Fatalf("premise: before the masking these columns hold a session's word: %v", held)
	}
}

const maskStatistics = `select count(*)::text from pg_stats where strpos(concat_ws(' ', most_common_vals::text, histogram_bounds::text), '` + maskMark + `') > 0`

// TestTheScrubAloneMasksACopyThatWasScrubbedWithoutTheMasking runs the scrub alone again on a scrubbed copy
// that has no record of a masking. The run masks it, and empties the statistics that held its titles.
func TestTheScrubAloneMasksACopyThatWasScrubbedWithoutTheMasking(t *testing.T) {
	t.Parallel()
	c := openMaskCopy(t)
	c.scrubWithoutMasking()
	if c.read(maskStatistics) == "0" {
		t.Fatal("premise: the statistics hold no title before the masking")
	}
	c.mustRun(0)
	c.requireNoSession("after the scrub alone, run again,")
	if held := c.read(maskStatistics); held != "0" {
		t.Errorf("the statistics of %s columns hold a session's word after the masking", held)
	}
}

// TestTheMultiplyMasksACopyThatWasScrubbedWithoutTheMasking multiplies such a copy. It is masked before the first
// replica. A finished copy whose shift masked it is complete, and a run of it changes no group's name.
func TestTheMultiplyMasksACopyThatWasScrubbedWithoutTheMasking(t *testing.T) {
	t.Parallel()
	c := openMaskCopy(t)
	c.scrubWithoutMasking()
	c.multiplyMasksFirst()
	groups := c.read(maskGroups)
	c.shiftedWithTheMasking()
	if err := checkCopyComplete(t.Context(), c.database, c.opts.CopyID, nil); err != nil {
		t.Errorf("-check-complete of a finished copy whose shift masked it: %v", err)
	}
	c.mustRun(2)
	if got := c.read(maskGroups); got != groups {
		t.Errorf("a run of the finished copy names its groups\n%s\nwant them as they were:\n%s", got, groups)
	}
}

// TestAMultiplyThatBeganWithoutTheMaskingEndsMasked goes on with a multiply whose snapshots of the source's
// rows hold the sessions' words. No row that it writes holds one.
func TestAMultiplyThatBeganWithoutTheMaskingEndsMasked(t *testing.T) {
	t.Parallel()
	c := openMaskCopy(t)
	c.scrubWithoutMasking()
	c.beginMultiply(2)
	c.multiplyMasksFirst()
}

func (c copyCase) multiplyMasksFirst() {
	c.Helper()
	c.mustRun(2)
	c.requireNoSession("after the multiply")
	if late := c.read(`select count(*)::text from public.loadtest_copy_progress m where step in ('mask', 'title-check')
		and done_at > (select min(done_at) from public.loadtest_copy_progress where step = 'replicate')`); late != "0" {
		c.Errorf("%s records of the masking and the title check are later than the first replica", late)
	}
}

// shiftedWithTheMasking gives a finished copy the records of a build whose shift masked the sessions' words:
// each masked table has one of the shift, also where it holds no time, and none has one of the masking.
func (c copyCase) shiftedWithTheMasking() {
	c.Helper()
	c.exec(`insert into public.loadtest_copy_progress (copy_id, step, table_name, replica, done_at)
		select copy_id, 'shift', table_name, replica, done_at from public.loadtest_copy_progress where step = 'mask' and table_name <> '' on conflict do nothing`)
	c.exec(`delete from public.loadtest_copy_progress where step = 'mask'`)
}

// beginMultiply makes the maps of a multiply, with their snapshots of the source's rows.
func (c copyCase) beginMultiply(multiple int) {
	c.Helper()
	ctx, progress := c.Context(), copyProgress{pool: c.database.Pool, copyID: c.opts.CopyID}
	rec, err := progress.savedRecord(ctx)
	if err != nil {
		c.Fatal(err)
	}
	c.chooseMultiple(rec, multiple)
	meta, err := loadCopyTableMeta(ctx, c.database.Pool)
	if err != nil {
		c.Fatal(err)
	}
	mp := &copyMultiplier{db: c.database, progress: progress, rec: rec, meta: meta, boundaries: copyBoundaryTables(meta)}
	if err := mp.fillSource(ctx, log.New(io.Discard, "", 0), copyOptions{CopyID: mp.progress.copyID}); err != nil {
		c.Fatal(err)
	}
	tables, _ := copyReplicatedTables(meta)
	if err := mp.maps(ctx, tables); err != nil {
		c.Fatal(err)
	}
}

// TestAScrubStoppedAfterItsMaskingCountsTheSameSample stops a scrub when each table is masked and the title
// check has no record. The next run counts the sample that the stopped one took, though no row holds it any
// more, and gives no group another name. The finished scrub holds neither the sample nor the functions.
func TestAScrubStoppedAfterItsMaskingCountsTheSameSample(t *testing.T) {
	t.Parallel()
	c := openMaskCopy(t)
	c.stopBefore(copyStepTitleCheck)
	if held := columnsHolding(t, t.Context(), c.database.Pool, maskMark); !slices.Equal(held, []string{"loadtest_copy.title_sample.directories", "loadtest_copy.title_sample.titles"}) {
		t.Fatalf("premise: the stopped scrub holds sessions' words in %v, want the title check's sample alone", held)
	}
	groups := c.read(maskGroups)
	rec := c.mustRun(0)
	if check := rec.TitleCheck; check == nil || check.Titles != 5 || check.Directories != 1 || check.Columns == 0 || len(check.Held) > 0 {
		t.Errorf("the title check of the run that went on is %+v, want the count of 5 titles and 1 directory", check)
	}
	if got := c.read(maskGroups); got != groups {
		t.Errorf("the run that went on names the groups\n%s\nwant them as the stopped one left them:\n%s", got, groups)
	}
	c.requireNoSession("after the scrub that went on")
	if err := checkCopyScratchGone(t.Context(), c.database.Pool); err != nil {
		t.Error(err)
	}
}

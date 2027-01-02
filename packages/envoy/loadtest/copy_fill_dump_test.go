package main

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// openFillCopy opens a database whose rows of two projects have no stored keys after a scrub, and whose
// server never filled meaning_vectors. Its events and titles are older than its recovery point, as in a real dump,
// and one row of check_results breaks a check that is not validated.
func openFillCopy(t *testing.T) copyCase {
	t.Helper()
	database := storetest.OpenFilled(t, storetest.Filled{Key: "loadtest-fill-source", Fill: func(ctx context.Context, database *store.Store) error {
		writeSessionKeysSource(t, database)
		writeUnfilledSource(t, ctx, database, false)
		if t.Failed() {
			return errors.New("the server wrote no source")
		}
		return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			return runStatements(ctx, tx, []string{
				`set local session_replication_role = replica`,
				`update events set created_at = created_at - interval '4 days'`,
				`update session_titles set titled_at = titled_at - interval '4 days'`,
				`alter table check_results drop constraint check_results_role_check`,
				`insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
					select issue_key, issue_key, id, 'block-1', 1, 'digest', 'Lock Keeper', repeat('a', 40), 'pass', '{"kind":"user","id":"alice"}' from artifacts where issue_key like 'FIL-%' order by id limit 1`,
				`alter table check_results add constraint check_results_role_check check (role = '' or role ~ '^[a-z][a-z0-9-]{0,31}$' and role <> 'controller') not valid`,
			})
		})
	}})
	return newFillCase(t, database, copyOptions{
		CopyID: "filled", PrivateProjects: []string{}, SkipMigrate: true, StoredKeys: copyStoredKeysCarry,
		RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC().Truncate(time.Second),
	})
}

// newFillCase gives a batch of the server's fill the time that it has on a real copy, half of deadlock_timeout,
// where the login may set it.
func newFillCase(t *testing.T, database *store.Store, opts copyOptions) copyCase {
	t.Helper()
	c := copyCase{t, database, opts}
	c.exec(`do $$ begin if has_parameter_privilege('deadlock_timeout', 'set') then
		execute format('alter database %I set deadlock_timeout = %L', current_database(), '10s'); end if; end $$`)
	database.Pool.Reset()
	return c
}

// stopKeyFillAt makes the server's fill of the stored keys fail when it ends a step.
func (c copyCase) stopKeyFillAt(table string) {
	c.Helper()
	c.exec(`alter table key_fills add constraint loadtest_stop check (table_name <> ` + store.QuoteLiteral(table) + ` or done_at is null)`)
	if _, err := c.run(0); err == nil || !strings.Contains(err.Error(), "loadtest_stop") {
		c.Fatalf("the fill to stop at the end of its step %s ended with %v", table, err)
	}
	c.exec(`alter table key_fills drop constraint loadtest_stop`)
}

const (
	// The fill makes the partitions of meaning_vectors, each with a check of its own.
	fillChecks = `select string_agg(concat_ws(' ', c.conrelid::regclass, c.conname, pg_get_constraintdef(c.oid), c.convalidated), e'\n' order by c.conrelid::regclass::text, c.conname)
		from pg_constraint c join pg_class held on held.oid = c.conrelid where c.contype = 'c' and c.connamespace = 'public'::regnamespace and not held.relispartition`
	// The copy's own progress table is not there before its first run.
	fillIndexes = `select string_agg(concat_ws(' ', pg_get_indexdef(x.indexrelid), x.indisvalid and x.indisready and x.indislive), e'\n' order by x.indexrelid::regclass::text)
		from pg_index x join pg_class held on held.oid = x.indrelid where held.relnamespace = 'public'::regnamespace and not held.relispartition and held.relname <> 'loadtest_copy_progress'`
	fillSteps = `select coalesce(string_agg(concat_ws(' ', step, table_name, done_at), e'\n' order by step, table_name), '') from public.loadtest_copy_progress`
	fillModes = `select string_agg(concat_ws(' ', tgrelid::regclass, tgname, tgenabled), e'\n' order by tgrelid::regclass::text, tgname)
		from pg_trigger where not tgisinternal and tgrelid in (select oid from pg_class where relnamespace = 'public'::regnamespace)`
)

// TestAScrubbedSourceIsFilledOnceAndItsDumpCarriesTheFills ends a scrub and stops in each of the source's two
// fills. The next run goes on where they stopped, one more writes nothing, and the statistics are newer than the
// fills, and then in the builds of the indexes that the fill of the keys set aside. A check that is not validated
// is away between the runs, and it and each index stand after them as before. A restore of a dump of the
// database holds each record of the fills and the mode of each trigger.
func TestAScrubbedSourceIsFilledOnceAndItsDumpCarriesTheFills(t *testing.T) {
	t.Parallel()
	c := openFillCopy(t)
	checks := c.read(fillChecks)
	if !strings.Contains(checks, "check_results_role_check") || !strings.Contains(checks, "NOT VALID") {
		t.Fatalf("premise: the source has the checks\n%s\nwant check_results_role_check among them, not valid", checks)
	}
	indexes := c.read(fillIndexes)
	asideIndexes := []string{"embeddings_cosine_issue", "search_text_versions_search", "comments_search"}
	for _, name := range asideIndexes {
		if !strings.Contains(indexes, "INDEX "+name+" ") {
			t.Fatalf("premise: the source lacks the index %s", name)
		}
	}
	c.opts.FillSource, c.opts.StopAfterSteps = true, 1
	if _, err := c.run(0); !errors.Is(err, errCopyStopped) {
		t.Fatalf("the run to stop in the fill of the vectors ended with %v", err)
	}
	c.opts.StopAfterSteps = 0
	if vectors, amiss := readVectorCopies(t, t.Context(), c.database.Pool); vectors == 0 || amiss == 0 {
		t.Fatalf("premise: the stopped fill lacks %d of %d vectors, want some", amiss, vectors)
	}
	c.stopKeyFillAt("comments")
	if vectors, amiss := readVectorCopies(t, t.Context(), c.database.Pool); amiss != 0 {
		t.Errorf("the run that went on lacks %d of the source's %d vectors", amiss, vectors)
	}
	if strings.Contains(c.read(fillChecks), "NOT VALID") {
		t.Error("a stopped fill holds a check that is not validated")
	}
	held := c.read(fillIndexes)
	for _, name := range asideIndexes {
		if strings.Contains(held, "INDEX "+name+" ") {
			t.Errorf("a stopped fill of the keys holds the index %s, into which each row enters its text or its vector again", name)
		}
	}
	for _, name := range []string{"graph_tuples_current", "search_text_versions_item_start", "comment_blocks_node_id"} {
		if !strings.Contains(held, "INDEX "+name+" ") {
			t.Errorf("a stopped fill of the keys lacks the index %s, which it does not set aside", name)
		}
	}
	c.opts.StopAfterSteps = 1
	if _, err := c.run(0); !errors.Is(err, errCopyStopped) {
		t.Fatalf("the run to stop after the first build of an index ended with %v", err)
	}
	c.opts.StopAfterSteps = 0

	rec := c.mustRun(0)
	if after := c.read(fillIndexes); after != indexes {
		t.Errorf("the filled source has the indexes\n%s\nwant them as before the fill:\n%s", after, indexes)
	}
	if left := c.read(`select count(*)::text from public.loadtest_copy_progress where step like 'buildindex%' or step like '%set aside%'`); left != "0" {
		t.Errorf("the filled source holds %s records of builds or of what was set aside, by which the multiply would pass over its own", left)
	}
	if after := c.read(fillChecks); after != checks {
		t.Errorf("the filled source has the checks\n%s\nwant them as before the fill:\n%s", after, checks)
	}
	if keyed := c.read(`select count(*)::text from check_results where role = 'Lock Keeper' and project_key = 'FIL'`); keyed != "1" {
		t.Errorf("%s rows that break a check have their keys, want 1", keyed)
	}
	if left := c.read(`select concat_ws(' ', (select string_agg(table_name, ', ') from key_fills where done_at is null), (select 'vectors' from meaning_vectors_fill where not done))`); left != "" {
		t.Errorf("after the run these fills have not ended: %s", left)
	}
	if !slices.ContainsFunc(rec.KeyFill, func(s copyKeyFillStep) bool { return s.Step == "agent_sessions" }) || !slices.ContainsFunc(rec.KeyFill, func(s copyKeyFillStep) bool { return s.Step == "comments" }) {
		t.Errorf("the record holds the steps %v of the key fill, want those from before the stop and from after it", rec.KeyFill)
	}
	if late := c.read(`select count(*)::text from public.loadtest_copy_progress s where s.step = 'scrub-statistics'
		and s.done_at < (select max(done_at) from public.loadtest_copy_progress where step = 'key fill')`); late != "0" {
		t.Errorf("%s records of the statistics are older than the fills", late)
	}
	if on := c.read(`select count(*)::text from (` + copyKeyTriggersSQL + `) k where enabled <> 'D'`); on != "0" {
		t.Errorf("%s triggers that fill stored keys are on after the fill, want each off until the multiply ends", on)
	}
	if schema := c.read(`select (to_regnamespace('loadtest_copy') is null)::text`); schema != "true" {
		t.Error("the filled source still holds the schema loadtest_copy")
	}
	steps := c.read(fillSteps)
	c.mustRun(0)
	if again := c.read(fillSteps); again != steps {
		t.Errorf("a run after the fills leaves the records\n%s\nwant them as they were:\n%s", again, steps)
	}

	c.exec(`do $$ declare t record; begin
		select tgrelid::regclass as of, tgname into strict t from pg_trigger where tgrelid = 'public.events'::regclass and not tgisinternal and tgenabled = 'O' order by tgname limit 1;
		execute format('alter table %s enable always trigger %I', t.of, t.tgname); end $$`)
	restored := newFillCase(t, storetest.Restore(t, c.database), c.opts)
	for what, sql := range map[string]string{
		"the checks":                   fillChecks,
		"the indexes":                  fillIndexes,
		"the records of the copy":      fillSteps,
		"the modes of the triggers":    fillModes,
		"the steps of the key fill":    `select string_agg(to_jsonb(f)::text, e'\n' order by table_name) from key_fills f`,
		"the pause of the key fill":    `select string_agg(to_jsonb(f)::text, e'\n') from key_fill_control f`,
		"the end of the vector fill":   `select string_agg(to_jsonb(f)::text, e'\n') from meaning_vectors_fill f`,
		"the modes that are not usual": `select string_agg(distinct tgenabled::text, ' ' order by tgenabled::text) from pg_trigger where not tgisinternal`,
	} {
		if got, want := restored.read(sql), c.read(sql); got != want {
			t.Errorf("the restored database holds as %s\n%s\nwant those of the dumped one:\n%s", what, got, want)
		}
	}
	if modes := restored.read(`select string_agg(distinct tgenabled::text, ' ' order by tgenabled::text) from pg_trigger where not tgisinternal`); modes != "A D O" {
		t.Errorf("premise: the restored triggers have the modes %s, want A D O", modes)
	}
}

// TestACopyOfAFilledDumpEqualsOneThatFillsItself multiplies a restored dump whose source has its fills, and
// takes the same source through a scrub and a multiply that fills it. Every table of the two holds the same
// rows. The restored copy fills only a step of the key fill that the dump's build did not have.
func TestACopyOfAFilledDumpEqualsOneThatFillsItself(t *testing.T) {
	t.Parallel()
	c := openFillCopy(t)
	late := newFillCase(t, storetest.Twin(t, c.database), c.opts)
	c.opts.FillSource = true
	rec := c.mustRun(0)
	c.opts.FillSource = false
	restored := newFillCase(t, storetest.Restore(t, c.database), c.opts)
	restored.exec(`delete from key_fills where table_name = 'comments'`)
	restored.chooseMultiple(rec, 2)
	late.exec(copyProgressDDL)
	unfilled := *rec
	unfilled.KeyFill = nil
	late.mark(&unfilled)

	const filled = `select string_agg(concat_ws(' ', step, done_at), e'\n' order by step) from public.loadtest_copy_progress where step in ('key fill', 'vector fill start')`
	before := restored.read(filled)
	if err := inParallel(t.Context(), 2, []copyCase{restored, late}, func(_ context.Context, c copyCase) error {
		_, err := c.run(2)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if after := restored.read(filled); after != before {
		t.Errorf("the restored copy's fills end at\n%s\nwant the ends that the dump holds:\n%s", after, before)
	}
	if whole := restored.read(`select ((select count(*) from key_fills where done_at is null) = 0 and exists (select from key_fills where table_name = 'comments') and not (select paused from key_fill_control))::text`); whole != "true" {
		t.Error("a server does not take the restored copy's keys for whole")
	}
	if vectors, amiss := readVectorCopies(t, t.Context(), restored.database.Pool); vectors == 0 || amiss != 0 {
		t.Errorf("the restored copy lacks %d of its %d vectors", amiss, vectors)
	}
	if got, want := restored.read(fillIndexes), late.read(fillIndexes); got != want {
		t.Errorf("the restored copy has the indexes\n%s\nwant those of the copy that filled itself:\n%s", got, want)
	}
	if got, want := restored.read(fillChecks), late.read(fillChecks); got != want || !strings.Contains(got, "NOT VALID") {
		t.Errorf("the restored copy has the checks\n%s\nwant those of the copy that filled itself:\n%s", got, want)
	}
	got, want := rowsBeforeStart(t, restored.database, rec.StartedAt), rowsBeforeStart(t, late.database, rec.StartedAt)
	for name, c := range map[string]copyCase{"the restored copy": restored, "the copy that filled itself": late} {
		if early := c.read(`select concat_ws(' of ', count(*) filter (where first_at < '` + rec.StartedAt.Format(time.RFC3339Nano) + `'), count(*)) from agent_sessions`); !strings.HasPrefix(early, "0 of ") || early == "0 of 0" {
			t.Errorf("in %s %s sessions were first used before the multiply started, where its newest event stands; want none of some", name, early)
		}
	}
	// The two hold when each step of a fill ran.
	for _, table := range []string{"key_fills", "key_fill_control", "meaning_vectors_fill"} {
		delete(got, table)
	}
	for table, rows := range got {
		if rows != want[table] {
			t.Errorf("%s of the copy whose dump was filled differs from that of the copy that filled itself:\n%.1500s\nwant\n%.1500s", table, rows, want[table])
		}
	}
}

// TestARestoreWithoutItsFillsIsRefused gives a scrubbed copy whose fills are missing to another database, as a
// restore of its dump does. The multiply there is refused before it chooses a multiple and names each fill, also one
// that has stopped halfway. The database of the scrub is not refused, and neither is a restore whose fills have ended.
func TestARestoreWithoutItsFillsIsRefused(t *testing.T) {
	t.Parallel()
	c := openFillCopy(t)
	c.mustRun(0)
	restored := newFillCase(t, storetest.Twin(t, c.database), c.opts)
	refused := func(when string, named, unnamed []string) {
		t.Helper()
		steps := restored.read(fillSteps)
		_, err := restored.run(2)
		if err == nil || !strings.Contains(err.Error(), "-fill-source") {
			t.Fatalf("the multiply of a restore %s ended with %v, want a refusal that names -fill-source", when, err)
		}
		for _, name := range named {
			if !strings.Contains(err.Error(), name) {
				t.Errorf("the refusal of a restore %s does not name %s: %v", when, name, err)
			}
		}
		for _, name := range unnamed {
			if strings.Contains(err.Error(), name) {
				t.Errorf("the refusal of a restore %s names %s: %v", when, name, err)
			}
		}
		if after := restored.read(fillSteps); after != steps {
			t.Errorf("the refused multiply of a restore %s left the records\n%s\nwant them as they were:\n%s", when, after, steps)
		}
		if multiple := restored.read(`select record ->> 'multiple' from public.loadtest_copy_progress where step = 'census'`); multiple != "0" {
			t.Errorf("the refused multiply of a restore %s gave the copy the multiple %s", when, multiple)
		}
	}
	refused("without fills", []string{"meaning_vectors", "stored keys"}, []string{"checks", "indexes"})
	restored.opts.FillSource = true
	restored.stopKeyFillAt("comments")
	restored.opts.FillSource = false
	refused("whose key fill stopped", []string{"stored keys", "comments", "the checks that the fill set aside", "the indexes that the fill set aside"}, []string{"meaning_vectors"})

	judge := func(c copyCase) error {
		c.Helper()
		progress := copyProgress{pool: c.database.Pool, copyID: c.opts.CopyID}
		rec, err := progress.savedRecord(c.Context())
		if err != nil {
			c.Fatal(err)
		}
		return (&copyMultiplier{db: c.database, progress: progress, rec: rec}).refuseUnfilledRestore(c.Context())
	}
	if err := judge(c); err != nil {
		t.Errorf("the database of the scrub is refused: %v", err)
	}
	restored.opts.FillSource = true
	restored.mustRun(0)
	if err := judge(restored); err != nil {
		t.Errorf("a restore whose fills have ended is refused: %v", err)
	}
	restored.opts.FillSource, restored.opts.StoredKeys = false, copyStoredKeysEmpty
	if _, err := restored.run(2); err == nil || !strings.Contains(err.Error(), "-stored-keys") {
		t.Errorf("the multiply without stored keys of a source that holds them ended with %v, want a refusal that names -stored-keys", err)
	}
}

// TestAMultiplyEndsAKeyFillThatStoppedAfterTheScrub multiplies the database of a scrub whose fill of the stored
// keys stopped halfway. The multiply ends that fill before its maps, and the record keeps each step's time.
func TestAMultiplyEndsAKeyFillThatStoppedAfterTheScrub(t *testing.T) {
	t.Parallel()
	c := openFillCopy(t)
	checks := c.read(fillChecks)
	c.opts.FillSource = true
	c.stopKeyFillAt("comments")
	c.opts.FillSource = false
	rec := c.mustRun(2)
	if missing := c.read(`select coalesce(string_agg(name, ' '), '') from unnest(array['embeddings_cosine_issue', 'search_text_versions_search', 'comments_search']) name where to_regclass(name) is null`); missing != "" {
		t.Errorf("the multiplied copy lacks the indexes %s of its source", missing)
	}
	if after := c.read(fillChecks); after != checks {
		t.Errorf("the multiplied copy has the checks\n%s\nwant those of its source:\n%s", after, checks)
	}
	for _, step := range []string{"agent_sessions", "comments"} {
		if !slices.ContainsFunc(rec.KeyFill, func(s copyKeyFillStep) bool { return s.Step == step }) {
			t.Errorf("the record holds the steps %v of the key fill, and lacks %s", rec.KeyFill, step)
		}
	}
	if early := c.read(`select (max(done_at) filter (where step = 'key fill') < min(done_at) filter (where step = 'maps'))::text from public.loadtest_copy_progress`); early != "true" {
		t.Error("the multiply ended the key fill after its maps, which drop the times of the steps from before the stop")
	}
	if amiss, err := keyFillAmiss(t.Context(), c.database.Pool, true); err != nil || amiss != "" {
		t.Errorf("the multiplied copy: %s, %v", amiss, err)
	}
}

// TestTheFillsLeftOfASourceAreNamed reads each state that the two fills can have.
func TestTheFillsLeftOfASourceAreNamed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	c := copyCase{t, database, copyOptions{CopyID: "left"}}
	c.exec(copyProgressDDL)
	mp := &copyMultiplier{db: database, progress: copyProgress{pool: database.Pool, copyID: "left"}, rec: &copyRecord{StoredKeys: copyStoredKeysCarry}}
	want := func(when string, fills ...string) {
		t.Helper()
		if left, err := mp.fillsLeft(t.Context()); err != nil || !slices.Equal(left, fills) {
			t.Errorf("%s these fills are left: %q, %v; want %q", when, left, err, fills)
		}
	}
	c.exec(`update meaning_vectors_fill set done = false`)
	c.exec(`delete from key_fills`)
	want("before any fill", "the fill of meaning_vectors", "the fill of the stored keys")
	c.exec(`insert into key_fills (table_name, done_at) values ('comments', now()), ('asks', null)`)
	c.exec(`update meaning_vectors_fill set done = true`)
	want("with a step begun", "the fill of the stored keys (1 steps have ended; begun and not ended: asks)")
	mp.rec.StoredKeys = copyStoredKeysEmpty
	want("of a copy without stored keys")
	mp.rec.StoredKeys = copyStoredKeysCarry
	if err := mp.progress.markRaw(t.Context(), database.Pool, copyStepFillKeys, "", 0, nil); err != nil {
		t.Fatal(err)
	}
	want("once both have ended")
	checks := c.read(fillChecks)
	if err := mp.setFillChecksAside(t.Context()); err != nil {
		t.Fatal(err)
	}
	want("with the checks away", "the checks that the fill set aside")
	indexes := c.read(fillIndexes)
	if err := mp.setFillIndexesAside(t.Context(), c.opts); err != nil {
		t.Fatal(err)
	}
	want("with the indexes away too", "the checks that the fill set aside", "the indexes that the fill set aside")
	if err := mp.fillScrubbed(t.Context(), log.New(io.Discard, "", 0), c.opts); err != nil {
		t.Errorf("the fills of a source that has them: %v", err)
	}
	want("once both are back")
	if after := c.read(fillIndexes); after != indexes {
		t.Errorf("the indexes are\n%s\nwant them as before the fill:\n%s", after, indexes)
	}
	if after := c.read(fillChecks); after != checks {
		t.Errorf("the checks are\n%s\nwant them as before the fill:\n%s", after, checks)
	}
}

func TestFillSourceGoesWithTheScrubAlone(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(file, []byte("postgres://dispatch@postgres.ns.svc:5432/dispatch"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-dsn-file", file, "-target", "incluster", "-namespace", "ns", "-private-projects", "none", "-out", t.TempDir(), "-fill-source"}
	if _, opts, err := parseCopyCLI(append(slices.Clone(args), "-scrub-only")); err != nil || !opts.FillSource || !opts.ScrubOnly {
		t.Errorf("-scrub-only -fill-source reads as %t, %t, %v", opts.ScrubOnly, opts.FillSource, err)
	}
	if _, _, err := parseCopyCLI(append(slices.Clone(args), "-multiple", "2")); err == nil || !strings.Contains(err.Error(), "-fill-source") {
		t.Errorf("-fill-source with a multiple: %v, want a refusal that names the flag", err)
	}
}

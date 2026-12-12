package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The meaning codes' migrations the tests migrate to: the vector floor, the current set, and the
// version before them.
const (
	meaningCodesFloorVersion      = 20261210033015
	meaningCodesCurrentSetVersion = 20261210033017
	beforeMeaningCodesVersion     = 20261209083726
)

// currentMeaningCodeSet is the current set as 20261210033017 makes and registers it.
var currentMeaningCodeSet = MeaningCodeSet{Suffix: "", Store: MeaningCodeStoreEmbeddings, Dimension: 1536}

// meaningVectorSQL is a vector of 1,536 dimensions drawn from the integer expression n, a
// different one for each n, whose binary key differs from the next n's in about half its bits.
func meaningVectorSQL(n string) string {
	return `(select array_agg(sin((` + n + `) * 0.731 + i * 1.3)::real order by i) from generate_series(1, 1536) i)::vector`
}

// meaningWindows is what seedMeaningWindows stored: a project, an issue, a document of it, and
// comments, each comment and the document with windows of their own.
type meaningWindows struct {
	project, issue, document string
	comments                 []string
	// commentWindows and documentWindows are the embeddings ids of the windows, by key.
	commentWindows, documentWindows []string
}

// seedMeaningWindows stores, in project, an issue, a document of it with documents windows, and
// comments comments on the issue with one window each, every window with a vector drawn from its
// place (meaningVectorSQL), the model seed-embed and covers naming its first block. The triggers
// 20261210033017 puts on embeddings, where the database has them, code each window as it is
// inserted.
func seedMeaningWindows(t *testing.T, database *Store, project string, comments, documents int) meaningWindows {
	t.Helper()
	ctx := context.Background()
	seeded := meaningWindows{project: project, issue: project + "-1"}
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ($1, $1, 'alice@d.example');
	`, project); err != nil {
		t.Fatalf("seed the project %s: %v", project, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, 1, 'An issue of windows', '{"kind":"user","id":"alice"}', 'A')`, seeded.issue, project); err != nil {
		t.Fatalf("seed the issue %s: %v", seeded.issue, err)
	}
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ($1, $2, 'notes', 'notes.md', 'doc', '{"kind":"user","id":"dora"}') returning id::text`,
		seeded.issue, project).Scan(&seeded.document); err != nil {
		t.Fatalf("seed the document of %s: %v", seeded.issue, err)
	}
	rows, err := database.Pool.Query(ctx, `
		insert into comments (issue_key, author, body)
		select $1, '{"kind":"user","id":"carl"}', 'A remark ' || n from generate_series(1, $2::int) n
		returning id::text`, seeded.issue, comments)
	if err != nil {
		t.Fatalf("seed %d comments: %v", comments, err)
	}
	if seeded.comments, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		t.Fatalf("seed %d comments: %v", comments, err)
	}
	if err := database.Pool.QueryRow(ctx, `
		with windows as (
			select 'comment_block' as kind, 'comment/' || c || '#b1' as id, row_number() over (order by c) as n
			  from unnest($1::text[]) c
			union all
			select 'document_block', $2 || '#b-' || lpad(d::text, 6, '0'), 100000 + d
			  from generate_series(1, $3::int) d
		), stored as (
			insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
			select w.kind, w.id, 'the text of ' || w.id, md5(w.id), md5(w.id), 'seed-embed', `+meaningVectorSQL("w.n")+`,
			       now(), array[split_part(w.id, '#', 2)]
			  from windows w
			returning kind, id
		)
		select array(select id from stored where kind = 'comment_block' order by id),
		       array(select id from stored where kind = 'document_block' order by id)`,
		seeded.comments, seeded.document, documents).Scan(&seeded.commentWindows, &seeded.documentWindows); err != nil {
		t.Fatalf("seed the windows: %v", err)
	}
	return seeded
}

// requireMeaningCodesTrue fails the test unless set's tables hold exactly what its source says
// (MeaningCodesDifferences), naming what differs, and unless they hold some row: a comparison of
// two empty tables proves nothing.
func requireMeaningCodesTrue(t *testing.T, database *Store, set MeaningCodeSet, after string) {
	t.Helper()
	differences, err := database.MeaningCodesDifferences(context.Background(), set)
	if err != nil {
		t.Fatalf("%s: %v", after, err)
	}
	if len(differences) > 0 {
		t.Errorf("%s, the meaning codes of set %q differ from their source:\n%s", after, set.Suffix, strings.Join(differences, "\n"))
	}
	if coded := countMeaningRows(t, database, "select count(*) from "+set.HalfvecTable()); coded == 0 {
		t.Errorf("%s, set %q holds no half-precision row, so the comparison is of nothing", after, set.Suffix)
	}
}

func countMeaningRows(t *testing.T, database *Store, statement string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := database.Pool.QueryRow(context.Background(), statement, args...).Scan(&count); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return count
}

func execMeaning(t *testing.T, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, statement string, args ...any) {
	t.Helper()
	if _, err := q.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("%s: %v", strings.TrimSpace(statement), err)
	}
}

// meaningCodeSetCatalog is every catalog fact of the set whose suffix is suffix, one line each,
// sorted: its tables' columns (type, null, storage), options and constraints, its indexes, its
// functions' whole definitions, and its triggers with whether each is enabled.
func meaningCodeSetCatalog(t *testing.T, database *Store, suffix string) []string {
	t.Helper()
	tables := []string{"meaning_codes_comment" + suffix, "meaning_codes_document" + suffix, "meaning_halfvecs" + suffix}
	prefix := "meaning_codes" + suffix
	functions := []string{prefix + "_write", prefix + "_inserted", prefix + "_updated", prefix + "_deleted", prefix + "_truncated"}
	triggers := []string{prefix + "_a_insert", prefix + "_b_update", prefix + "_d_delete", prefix + "_e_truncate"}
	rows, err := database.Pool.Query(context.Background(), `
		select 'column ' || c.relname || ' ' || a.attnum || ' ' || a.attname || ' ' || format_type(a.atttypid, a.atttypmod)
		       || ' not null ' || a.attnotnull || ' storage ' || a.attstorage::text
		  from pg_class c join pg_attribute a on a.attrelid = c.oid
		 where c.relnamespace = 'public'::regnamespace and c.relname = any($1) and a.attnum > 0 and not a.attisdropped
		union all
		select 'options ' || c.relname || ' ' || coalesce(array_to_string(c.reloptions, ','), '')
		  from pg_class c where c.relnamespace = 'public'::regnamespace and c.relname = any($1)
		union all
		select 'constraint ' || c.relname || ' ' || k.conname || ' ' || pg_get_constraintdef(k.oid)
		  from pg_constraint k join pg_class c on c.oid = k.conrelid
		 where c.relnamespace = 'public'::regnamespace and c.relname = any($1)
		union all
		select 'index ' || pg_get_indexdef(i.indexrelid)
		  from pg_index i join pg_class c on c.oid = i.indrelid
		 where c.relnamespace = 'public'::regnamespace and c.relname = any($1)
		union all
		select 'function ' || pg_get_functiondef(p.oid)
		  from pg_proc p where p.pronamespace = 'public'::regnamespace and p.proname = any($2)
		union all
		select 'trigger ' || pg_get_triggerdef(g.oid) || ' enabled ' || g.tgenabled::text from pg_trigger g where g.tgname = any($3)
		order by 1`, tables, functions, triggers)
	if err != nil {
		t.Fatalf("read the catalog of set %q: %v", suffix, err)
	}
	facts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the catalog of set %q: %v", suffix, err)
	}
	return facts
}

func meaningCodesFunctionDef(t *testing.T, database *Store, name string) string {
	t.Helper()
	var def string
	if err := database.Pool.QueryRow(context.Background(),
		`select pg_get_functiondef(p.oid) from pg_proc p where p.pronamespace = 'public'::regnamespace and p.proname = $1`, name).Scan(&def); err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return def
}

// T34. The meaning codes use bit keys, binary_quantize, the Hamming operator and halfvec, which
// pgvector added in 0.7.0, and 20261210033015 refuses a database whose vector extension is older,
// naming its version, before any meaning codes object applies. The version the migration reads is
// pg_extension's, stubbed here on the test's own database: 0.6.2 is refused and 0.10.0 passes,
// which a compare of the two versions as text would refuse ('0.10.0' sorts below '0.7.0').
//
// Negative control: the text compare answers 0.10.0 below 0.7.0, read from the server; and the
// installed version passes too.
func TestTheMigrationRefusesAVectorExtensionOlderThan070(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	floor := shippedMigration(t, meaningCodesFloorVersion)
	for i, row := range []struct {
		version string
		refused bool
	}{{"0.6.2", true}, {"0.10.0", false}, {"", false}} {
		database := openMigratedTestStore(t, beforeMeaningCodesVersion)
		if i == 0 {
			var below bool
			if err := database.Pool.QueryRow(ctx, `select '0.10.0' < '0.7.0'`).Scan(&below); err != nil || !below {
				t.Fatalf("the text compare reads '0.10.0' < '0.7.0' as %v (%v); the control needs it to put 0.10.0 below", below, err)
			}
		}
		if row.version != "" {
			execMeaning(t, database.Pool, `update pg_extension set extversion = $1 where extname = 'vector'`, row.version)
		}
		_, err := database.prepareVersionTable(ctx, shippedMigrations(t))
		if err != nil {
			t.Fatalf("prepare the version table: %v", err)
		}
		err = database.applyMigration(ctx, shippedMigrations(t), floor)
		switch {
		case row.refused && err == nil:
			t.Errorf("vector %s: 20261210033015 applied; want it refused", row.version)
		case row.refused && !strings.Contains(err.Error(), "the meaning codes need the vector extension at 0.7.0 or later") ||
			row.refused && !strings.Contains(err.Error(), row.version):
			t.Errorf("vector %s: refused with %v; want the floor and the version named", row.version, err)
		case !row.refused && err != nil:
			t.Errorf("vector %q: 20261210033015 refused: %v", row.version, err)
		}
	}
}

// shippedMigration is the shipped migration of version.
func shippedMigration(t *testing.T, version int) pgmigrate.Migration {
	t.Helper()
	for _, migration := range shippedMigrations(t) {
		if migration.Version == version {
			return migration
		}
	}
	t.Fatalf("no shipped migration has version %d", version)
	return pgmigrate.Migration{}
}

// T37. A deployment whose embeddings holds comment and document window vectors when
// 20261210033017 registers the current set starts its fill paused, and the registry refuses to
// unpause it until a backup is recorded: the first production fill writes some 20 GB, and an
// operator records a backup taken after the deploy before it runs. With backup_ref written in the
// same statement, it unpauses and the fill codes every window.
//
// Negative control: a database with no window vector - a fresh one, a test template - registers
// the set done and unpaused, needing no backup; and the windows here were stored before the
// triggers (at 20261210033015), so the codes the fill writes are its own.
func TestTheFirstProductionFillStartsPausedUntilABackupIsRecorded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, meaningCodesFloorVersion)
	seedMeaningWindows(t, database, "GATE", 30, 20)
	migrateAbove(t, database, meaningCodesFloorVersion, meaningCodesCurrentSetVersion)
	if coded := countMeaningRows(t, database, `select count(*) from meaning_halfvecs`); coded != 0 {
		t.Fatalf("%d windows are coded before the fill ran; the fixture's windows must predate the triggers", coded)
	}
	var phase string
	var paused, requiresBackup bool
	if err := database.Pool.QueryRow(ctx, `select phase, paused, requires_backup from meaning_codes_sets where suffix = ''`).
		Scan(&phase, &paused, &requiresBackup); err != nil {
		t.Fatalf("read the current set's row: %v", err)
	}
	if phase != MeaningCodesPhaseFill || !paused || !requiresBackup {
		t.Fatalf("the current set's row = (%s, paused %v, requires backup %v); want the fill, paused, requiring a backup", phase, paused, requiresBackup)
	}
	if _, err := database.FillMeaningCodes(ctx, currentMeaningCodeSet); !errors.Is(err, ErrMeaningCodesFillPaused) {
		t.Fatalf("a batch of the paused set answered %v; want it paused", err)
	}
	_, err := database.Pool.Exec(ctx, `update meaning_codes_sets set paused = false where suffix = ''`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
		t.Fatalf("unpausing with no backup recorded answered %v; want the check's refusal (23514)", err)
	}
	execMeaning(t, database.Pool, `update meaning_codes_sets set backup_ref = 'backup 2026-12-10T04:00Z', paused = false where suffix = ''`)
	fillMeaningCodesToDone(t, database, currentMeaningCodeSet)
	requireMeaningCodesTrue(t, database, currentMeaningCodeSet, "after the unpaused fill")

	// The control: a database with no window vector at the migration.
	empty := openTestStore(t)
	if err := empty.Pool.QueryRow(ctx, `select phase, paused, requires_backup from meaning_codes_sets where suffix = ''`).
		Scan(&phase, &paused, &requiresBackup); err != nil {
		t.Fatalf("read the empty database's current set: %v", err)
	}
	if phase != MeaningCodesPhaseDone || paused || requiresBackup {
		t.Errorf("an empty database's current set = (%s, paused %v, requires backup %v); want done, unpaused, no backup", phase, paused, requiresBackup)
	}
}

// fillMeaningCodesToDone runs set's batches until its row reads done, and fails the test after
// more batches than the windows could need.
func fillMeaningCodesToDone(t *testing.T, database *Store, set MeaningCodeSet) []MeaningFillProgress {
	t.Helper()
	var batches []MeaningFillProgress
	for range 1000 {
		progress, err := database.FillMeaningCodes(context.Background(), set)
		if err != nil {
			t.Fatalf("batch %d of set %q: %v", len(batches)+1, set.Suffix, err)
		}
		batches = append(batches, progress)
		if progress.Phase == MeaningCodesPhaseDone {
			return batches
		}
	}
	t.Fatalf("set %q is not done after %d batches", set.Suffix, len(batches))
	return nil
}

// T1b. A window's covers change - its text changed, and the window writer wrote its new covers
// beside it (embeddings_enqueue_window, refs' one writer of window rows) - moves the covers of its
// half-precision row and leaves its key and its vector as they were, since its vector is the one
// it had until the queue embeds the new text.
//
// Negative control: with meaning_codes_b_update disabled, a covers change leaves the old covers,
// which the comparison with the source reports.
func TestACoversChangeMovesOnlyTheCovers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	seeded := seedMeaningWindows(t, database, "COVR", 3, 2)
	requireMeaningCodesTrue(t, database, currentMeaningCodeSet, "after the seed")
	window := seeded.commentWindows[0]
	var bits, embedding string
	if err := database.Pool.QueryRow(ctx, `select c.bits::text, h.embedding::text from meaning_codes_comment c
		join meaning_halfvecs h on h.kind = 'comment_block' and h.id = c.id where c.id = $1`, window).Scan(&bits, &embedding); err != nil {
		t.Fatalf("read %s's code: %v", window, err)
	}
	execMeaning(t, database.Pool, `select embeddings_enqueue_window('comment_block', $1, 'A remark, rewritten', array['b1', 'b2'])`, window)
	var covers []string
	var bitsAfter, embeddingAfter string
	if err := database.Pool.QueryRow(ctx, `select c.bits::text, h.embedding::text, h.covers from meaning_codes_comment c
		join meaning_halfvecs h on h.kind = 'comment_block' and h.id = c.id where c.id = $1`, window).Scan(&bitsAfter, &embeddingAfter, &covers); err != nil {
		t.Fatalf("read %s's code after the change: %v", window, err)
	}
	if !slices.Equal(covers, []string{"b1", "b2"}) {
		t.Errorf("%s's covers = %v after the change; want [b1 b2]", window, covers)
	}
	if bitsAfter != bits || embeddingAfter != embedding {
		t.Errorf("the covers change moved %s's key or vector", window)
	}
	requireMeaningCodesTrue(t, database, currentMeaningCodeSet, "after the covers change")

	// The control.
	execMeaning(t, database.Pool, `alter table embeddings disable trigger meaning_codes_b_update`)
	execMeaning(t, database.Pool, `select embeddings_enqueue_window('comment_block', $1, 'A remark, rewritten again', array['b3'])`, window)
	differences, err := database.MeaningCodesDifferences(ctx, currentMeaningCodeSet)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(differences, []string{"comment_block " + window + ": differs in covers"}) {
		t.Errorf("with b_update disabled the comparison reports %v; want %s's covers alone", differences, window)
	} else {
		t.Logf("control: with b_update disabled the comparison reports %v", differences)
	}
}

// T6b. A half-precision row is about 3.1 KB, its vector inline (storage plain), so Postgres
// tries to move what else of the row it may out of line; the id and the covers are kept in the
// row (storage main) unless the row would not fit a page, so after 3,000 windows the table's
// TOAST holds nothing, and no rescore reads it.
//
// Negative control: the same rows in a copy of the table whose id has the default storage
// (extended) leave the id in TOAST.
func TestTheHalfvecTableHoldsNoTOAST(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedMeaningWindows(t, database, "TOST", 1500, 1500)
	if rows := countMeaningRows(t, database, `select count(*) from meaning_halfvecs`); rows != 3000 {
		t.Fatalf("meaning_halfvecs holds %d rows; want the 3,000 windows", rows)
	}
	toast := func(table string) int64 {
		return countMeaningRows(t, database, `select coalesce(pg_relation_size(reltoastrelid), 0) from pg_class where oid = $1::regclass`, table)
	}
	if bytes := toast("meaning_halfvecs"); bytes != 0 {
		t.Errorf("meaning_halfvecs' TOAST holds %d bytes after 3,000 windows; want none", bytes)
	}
	for _, table := range []string{"meaning_codes_comment", "meaning_codes_document"} {
		if bytes := toast(table); bytes != 0 {
			t.Errorf("%s's TOAST holds %d bytes; want none", table, bytes)
		}
	}

	// The control.
	execMeaning(t, database.Pool, `create table halfvecs_default_id (like meaning_halfvecs including all)`)
	execMeaning(t, database.Pool, `alter table halfvecs_default_id alter column id set storage extended`)
	execMeaning(t, database.Pool, `insert into halfvecs_default_id select * from meaning_halfvecs`)
	if bytes := toast("halfvecs_default_id"); bytes == 0 {
		t.Error("the copy whose id has the default storage holds no TOAST either, so this test's check proves nothing")
	}
}

// T6c. Every covers a window holds is stored, however long: one of 10,000 entries is kept, moved
// out of line since the row would not fit a page otherwise, and read back intact. A rescore reads
// a window's vector and never its covers, so it reads no TOAST for it, where the projection of the
// covers, which the meaning statement reads for its final windows alone, reads that TOAST.
//
// Negative control: the projection of the covers reads TOAST blocks, recorded by the same
// counter; and the rescore's distance is read for the long window.
func TestAnyValidCoversIsStoredAndRescoredWithoutTOAST(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	seeded := seedMeaningWindows(t, database, "LONG", 2, 2)
	window := seeded.documentWindows[0]
	long := make([]string, 10000)
	for i := range long {
		long[i] = fmt.Sprintf("b-%08x", i*2654435761)
	}
	execMeaning(t, database.Pool, `update embeddings set covers = $2 where kind = 'document_block' and id = $1`, window, long)
	if bytes := countMeaningRows(t, database, `select coalesce(pg_relation_size(reltoastrelid), 0) from pg_class where oid = 'meaning_halfvecs'::regclass`); bytes == 0 {
		t.Fatalf("the covers of 10,000 entries stayed in the row; the test needs them out of line to read what reads them")
	}
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	toastReads := func(statement string, args ...any) int64 {
		t.Helper()
		before := toastBlocks(t, conn.Conn())
		if _, err := conn.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
		return toastBlocks(t, conn.Conn()) - before
	}
	query := meaningVectorSQL("7")
	rescore := `select h.id, h.embedding <=> (` + query + `)::halfvec(1536) from meaning_halfvecs h where h.kind = 'document_block' and h.id = any($1)`
	if reads := toastReads(rescore, seeded.documentWindows); reads != 0 {
		t.Errorf("the rescore read %d TOAST blocks of meaning_halfvecs; want none", reads)
	}
	var stored []string
	if err := conn.QueryRow(ctx, `select covers from meaning_halfvecs where kind = 'document_block' and id = $1`, window).Scan(&stored); err != nil {
		t.Fatalf("read the long covers: %v", err)
	}
	if !slices.Equal(stored, long) {
		t.Errorf("the covers read back hold %d entries unlike the 10,000 written", len(stored))
	}

	// The control.
	if reads := toastReads(`select h.covers from meaning_halfvecs h where h.kind = 'document_block' and h.id = any($1)`, seeded.documentWindows); reads == 0 {
		t.Error("the projection of the long covers read no TOAST block either, so the counter proves nothing")
	}
}

// toastBlocks is how many blocks of meaning_halfvecs' TOAST the server has counted read or hit,
// after it flushes conn's own counts.
func toastBlocks(t *testing.T, conn *pgx.Conn) int64 {
	t.Helper()
	ctx := context.Background()
	if _, err := conn.Exec(ctx, `select pg_stat_force_next_flush()`); err != nil {
		t.Fatalf("flush the counters: %v", err)
	}
	if _, err := conn.Exec(ctx, `select pg_stat_clear_snapshot()`); err != nil {
		t.Fatalf("clear the counters' snapshot: %v", err)
	}
	var blocks int64
	if err := conn.QueryRow(ctx, `
		select coalesce(sum(heap_blks_read + heap_blks_hit), 0)::bigint from pg_statio_all_tables
		 where relid = (select reltoastrelid from pg_class where oid = 'meaning_halfvecs'::regclass)`).Scan(&blocks); err != nil {
		t.Fatalf("read the TOAST counters: %v", err)
	}
	return blocks
}

// T9. Each code carries its owner's project, the project embeddings_owner_project_key gives the
// window (20261109120000), whose rule a comment on a document follows to that document's project:
// the projects a search reads are filtered by the code alone.
//
// Negative control: a code changed by hand to another project is reported.
func TestMeaningCodeOwnerProjectIsTheOwnersProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	seeded := seedMeaningWindows(t, database, "OWNR", 4, 4)
	var onDocument string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (artifact_id, author, body) values ($1::uuid, '{"kind":"user","id":"carl"}', 'A note on the document')
		returning id::text`, seeded.document).Scan(&onDocument); err != nil {
		t.Fatalf("seed a comment on the document: %v", err)
	}
	execMeaning(t, database.Pool, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at)
		values ('comment_block', 'comment/' || $1 || '#b1', 'A note', 'h', 'h', 'seed-embed', `+meaningVectorSQL("9")+`, now())`, onDocument)
	misplaced := func() []string {
		rows, err := database.Pool.Query(ctx, `
			select c.id from meaning_codes_comment c where c.project_key is distinct from embeddings_owner_project_key('comment_block', c.id)
			union all
			select c.id from meaning_codes_document c where c.project_key is distinct from embeddings_owner_project_key('document_block', c.id)
			order by 1`)
		if err != nil {
			t.Fatal(err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}
	if coded := countMeaningRows(t, database, `select count(*) from meaning_codes_comment where id = 'comment/' || $1 || '#b1' and project_key = 'OWNR'`, onDocument); coded != 1 {
		t.Fatalf("the comment on the document has %d codes in its document's project; want one", coded)
	}
	if wrong := misplaced(); len(wrong) > 0 {
		t.Errorf("codes carry another project than their window's: %v", wrong)
	}

	// The control.
	execMeaning(t, database.Pool, `update meaning_codes_document set project_key = 'ELSE' where id = $1`, seeded.documentWindows[0])
	if wrong := misplaced(); !slices.Equal(wrong, []string{seeded.documentWindows[0]}) {
		t.Errorf("a code moved by hand reads as %v; want it reported", wrong)
	}
}

// T27a. A window whose covers change before the fill reaches it is coded at once: its
// half-precision row is missing, so the update trigger writes the whole row, code and vector with
// the new covers, equal to its source, and the fill later writes nothing for it.
//
// Negative control: the update function without the missing-row branch, put in place on this
// database alone, leaves no row for another uncoded window after the same change.
func TestACoversChangeOnAnUncodedWindowWritesItsRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	seeded := seedMeaningWindows(t, database, "MISS", 4, 4)
	uncodeMeaningWindows(t, database)
	window := seeded.commentWindows[1]
	execMeaning(t, database.Pool, `select embeddings_enqueue_window('comment_block', $1, 'A remark, rewritten', array['b1', 'b9'])`, window)
	var covers []string
	if err := database.Pool.QueryRow(ctx, `select h.covers from meaning_halfvecs h join meaning_codes_comment c on c.id = h.id
		where h.kind = 'comment_block' and h.id = $1`, window).Scan(&covers); err != nil {
		t.Fatalf("read %s's row after the covers change: %v", window, err)
	}
	if !slices.Equal(covers, []string{"b1", "b9"}) {
		t.Errorf("%s's covers = %v; want the new ones", window, covers)
	}
	var coded int64
	for _, batch := range fillMeaningCodesToDone(t, database, currentMeaningCodeSet) {
		coded += batch.Coded
	}
	if want := int64(len(seeded.commentWindows)+len(seeded.documentWindows)) - 1; coded != want {
		t.Errorf("the fill coded %d windows; want %d, every window but the one its covers change coded", coded, want)
	}
	requireMeaningCodesTrue(t, database, currentMeaningCodeSet, "after the fill")

	// The control.
	uncodeMeaningWindows(t, database)
	updated := meaningCodesFunctionDef(t, database, "meaning_codes_updated")
	const missingRow = "where not exists (select 1 from public.meaning_halfvecs h where h.kind = k.kind and h.id = k.id)"
	if !strings.Contains(updated, missingRow) {
		t.Fatal("meaning_codes_updated holds no missing-row branch for the control to take out")
	}
	execMeaning(t, database.Pool, strings.Replace(updated, missingRow, "where false", 1))
	other := seeded.commentWindows[2]
	execMeaning(t, database.Pool, `select embeddings_enqueue_window('comment_block', $1, 'Another remark, rewritten', array['b4'])`, other)
	if rows := countMeaningRows(t, database, `select count(*) from meaning_halfvecs where kind = 'comment_block' and id = $1`, other); rows != 0 {
		t.Errorf("an update function without the missing-row branch wrote %d rows for %s; the control needs none", rows, other)
	} else {
		t.Logf("control: the update function without the missing-row branch left %s with %d rows", other, rows)
	}
}

// uncodeMeaningWindows empties the current set's tables and puts its row back at the start of the
// fill, unpaused: the windows then stand as windows stored before the triggers.
func uncodeMeaningWindows(t *testing.T, database *Store) {
	t.Helper()
	execMeaning(t, database.Pool, `truncate meaning_codes_comment, meaning_codes_document, meaning_halfvecs`)
	execMeaning(t, database.Pool, `update meaning_codes_sets set phase = 'fill', kind = 'comment_block', id = '', sweeps = 0,
		paused = false, requires_backup = false where suffix = ''`)
}

// runbookCountsStatement is the statement cmd/dispatch/README.md's "Meaning codes" gives an
// operator to read, once a set is done, that every window's code and half-precision row stand and
// nothing else does: the first sql block of that section.
func runbookCountsStatement(t *testing.T) string {
	t.Helper()
	readme, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", "packages/envoy/cmd/dispatch/README.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, found := strings.Cut(string(readme), "\n### Meaning codes\n")
	if !found {
		t.Fatal(`cmd/dispatch/README.md holds no section "### Meaning codes"`)
	}
	_, block, found := strings.Cut(section, "\n```sql\n")
	statement, _, closed := strings.Cut(block, "\n```")
	if !found || !closed {
		t.Fatal(`the README's "Meaning codes" holds no sql block`)
	}
	return statement
}

// The README's completion counts catch every key a set can be missing or have to spare: run as the
// README writes them, they read 0 over a coded corpus, and each of the four moves when its own fault
// is made - a code deleted (its half-precision row then has no code either), a half-precision row
// deleted, a code left under another model than its window's.
//
// Negative control: the half-precision count, the README's first count before the review of
// c49b480eedf7, reads 0 after the code's deletion, as that review showed; the code count moves.
func TestTheRunbookCountsCatchEveryMissingOrExtraKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	seeded := seedMeaningWindows(t, database, "RUNB", 3, 3)
	statement := runbookCountsStatement(t)
	counts := func() [4]int64 {
		t.Helper()
		var got [4]int64
		if err := database.Pool.QueryRow(ctx, statement).Scan(&got[0], &got[1], &got[2], &got[3]); err != nil {
			t.Fatalf("the README's counts: %v", err)
		}
		return got
	}
	if got := counts(); got != [4]int64{} {
		t.Fatalf("over a coded corpus the README's counts (missing codes, missing halves, extra codes, orphan halves) = %v; want all 0", got)
	}
	execMeaning(t, database.Pool, `delete from meaning_codes_document where id = $1`, seeded.documentWindows[0])
	if got := counts(); got != [4]int64{1, 0, 0, 1} {
		t.Errorf("after a code's deletion the counts = %v; want [1 0 0 1], the window with no code and its half-precision row with none", got)
	}
	if halves := countMeaningRows(t, database, `select count(*) from embeddings e
		 where e.kind in ('comment_block', 'document_block') and e.embedding is not null and e.model is not null and e.embedded_at is not null
		   and not exists (select 1 from meaning_halfvecs h where h.kind = e.kind and h.id = e.id)
		   and exists (select 1 from meaning_code_owner(e.kind, e.id))`); halves != 0 {
		t.Errorf("control: the half-precision count reads %d after the code's deletion; the review saw 0", halves)
	} else {
		t.Log("control: after the code's deletion the half-precision count alone reads 0")
	}
	execMeaning(t, database.Pool, `delete from meaning_halfvecs where kind = 'comment_block' and id = $1`, seeded.commentWindows[0])
	if got := counts(); got != [4]int64{1, 1, 0, 1} {
		t.Errorf("after a half-precision row's deletion too the counts = %v; want [1 1 0 1]", got)
	}
	execMeaning(t, database.Pool, `update meaning_codes_comment set model = 'another-model' where id = $1`, seeded.commentWindows[1])
	if got := counts(); got != [4]int64{1, 1, 1, 1} {
		t.Errorf("after a code was left under another model too the counts = %v; want [1 1 1 1]", got)
	}
}

// A code row carries its window's author kind: the Actor kind of the comment's author or of the
// document's created_by, 'user' for a person and 'session' for an agent session (model.Actor). A
// search that keeps a person's words alone reads the rows of kind 'user', through each code
// table's partial covering index of them (_person). Here a person and a session each write a
// comment and a document with a window: the triggers write each window's kind as the window is
// stored, and the fill writes the same kinds once the windows stand as windows stored before the
// triggers.
//
// Negative control: a meaning_code_owner that reads the author's id in place of its kind writes
// the ids, through the triggers and through the fill, and the check reports every window.
func TestACodeCarriesItsAuthorsKind(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	execMeaning(t, database.Pool, `insert into projects (key, name, default_assignee) values ('AUTH', 'AUTH', 'alice@d.example')`)
	execMeaning(t, database.Pool, `insert into issues (key, project_key, number, title, created_by, rank)
		values ('AUTH-1', 'AUTH', 1, 'Who wrote it', '{"kind":"user","id":"alice"}', 'A')`)
	type window struct{ kind, id, author string }
	var windows []window
	for _, author := range []struct{ kind, id string }{{"user", "carl"}, {"session", "ses_author_kind"}} {
		actor := fmt.Sprintf(`{"kind":%q,"id":%q}`, author.kind, author.id)
		var comment, document string
		if err := database.Pool.QueryRow(ctx, `insert into comments (issue_key, author, body)
			values ('AUTH-1', $1::jsonb, 'A remark') returning id::text`, actor).Scan(&comment); err != nil {
			t.Fatalf("store %s's comment: %v", author.kind, err)
		}
		if err := database.Pool.QueryRow(ctx, `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('AUTH-1', 'AUTH', $1::text, $1::text || '.md', 'doc', $2::jsonb) returning id::text`,
			"notes-"+author.kind, actor).Scan(&document); err != nil {
			t.Fatalf("store %s's document: %v", author.kind, err)
		}
		windows = append(windows,
			window{MeaningCodeComment, "comment/" + comment + "#b1", author.kind},
			window{MeaningCodeDocument, document + "#b-000001", author.kind})
	}
	for i, w := range windows {
		execMeaning(t, database.Pool, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
			values ($1::text, $2::text, 'the text of ' || $2::text, md5($2::text), md5($2::text), 'seed-embed', `+meaningVectorSQL("$3::int")+`, now(), array['b1'])`,
			w.kind, w.id, i+1)
	}
	// mismatches is one line for each window whose code row does not carry its author's kind, a
	// window with no row among them.
	mismatches := func() []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select id, coalesce(author_kind, 'null') from meaning_codes_comment
			union all select id, coalesce(author_kind, 'null') from meaning_codes_document`)
		if err != nil {
			t.Fatalf("read the author kinds: %v", err)
		}
		stored := map[string]string{}
		for rows.Next() {
			var id, kind string
			if err := rows.Scan(&id, &kind); err != nil {
				t.Fatalf("read the author kinds: %v", err)
			}
			stored[id] = kind
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the author kinds: %v", err)
		}
		var wrong []string
		for _, w := range windows {
			if stored[w.id] != w.author {
				wrong = append(wrong, fmt.Sprintf("%s %s: author_kind %q, want %q", w.kind, w.id, stored[w.id], w.author))
			}
		}
		return wrong
	}
	if wrong := mismatches(); len(wrong) > 0 {
		t.Errorf("through the triggers: %s", strings.Join(wrong, "; "))
	}
	requireMeaningCodesTrue(t, database, currentMeaningCodeSet, "after the triggers")
	for _, table := range []string{"meaning_codes_comment", "meaning_codes_document"} {
		var def string
		if err := database.Pool.QueryRow(ctx, `select coalesce(pg_get_indexdef(to_regclass('public.' || $1::text || '_person')), '')`, table).Scan(&def); err != nil {
			t.Fatalf("read %s's person index: %v", table, err)
		}
		if want := "CREATE INDEX " + table + "_person ON public." + table +
			" USING btree (model, project_key) INCLUDE (id, owner_id, issue_key, embedded_at, bits) WHERE (author_kind = 'user'::text)"; def != want {
			t.Errorf("%s's person index = %q; want %q", table, def, want)
		}
	}
	uncodeMeaningWindows(t, database)
	fillMeaningCodesToDone(t, database, currentMeaningCodeSet)
	if wrong := mismatches(); len(wrong) > 0 {
		t.Errorf("through the fill: %s", strings.Join(wrong, "; "))
	}
	requireMeaningCodesTrue(t, database, currentMeaningCodeSet, "after the fill")

	// The control: the author's id read in place of its kind, in both arms of the owner's facts.
	owner := meaningCodesFunctionDef(t, database, "meaning_code_owner")
	if reads := strings.Count(owner, "->> 'kind'"); reads != 2 {
		t.Fatalf("meaning_code_owner reads %d author kinds; the control swaps two", reads)
	}
	execMeaning(t, database.Pool, strings.ReplaceAll(owner, "->> 'kind'", "->> 'id'"))
	execMeaning(t, database.Pool, `update embeddings set embedded_at = embedded_at + interval '1 second' where kind in ('comment_block', 'document_block')`)
	byTriggers := mismatches()
	uncodeMeaningWindows(t, database)
	fillMeaningCodesToDone(t, database, currentMeaningCodeSet)
	byFill := mismatches()
	if len(byTriggers) != len(windows) || len(byFill) != len(windows) {
		t.Errorf("with the author's id read as its kind, the check reported %d windows through the triggers and %d through the fill; want all %d each",
			len(byTriggers), len(byFill), len(windows))
	} else {
		t.Logf("control: with the author's id read as its kind, through the triggers %s; through the fill %s",
			strings.Join(byTriggers, "; "), strings.Join(byFill, "; "))
	}
}

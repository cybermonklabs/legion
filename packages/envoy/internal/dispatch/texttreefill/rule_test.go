package texttreefill

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	fixtureDocuments = 32
	fixtureVersions  = 8
	fixtureDays      = 60
	retireMigration  = 20261202100001
)

// These are the sizes the handoff states for the fixture, with about 50% headroom
// over the measured results. The per-item and table bounds count all relation
// bytes (heap, indexes and TOAST). The fill peak counts stored tree bytes only.
const (
	maxBytesPerTree            = 2_700
	maxBytesPerStoredText      = 2_700
	maxBytesPerDocumentVersion = 10 << 10
	maxTableBytes              = 5 << 19
	maxFillPeakBytes           = 7 << 19
)

type fixtureText struct {
	body    string
	created time.Time
}

type ruleFixture struct {
	database  *store.Store
	documents []fixtureText
	heads     []fixtureText
	other     map[pmdoc.DisplayMode][]fixtureText
	pastReads []fixtureText
}

func (f ruleFixture) recentTexts() (count int) {
	horizon := time.Now().Add(-treeRetention)
	for _, texts := range f.other {
		for _, text := range texts {
			if !text.created.Before(horizon) {
				count++
			}
		}
	}
	return count
}

// seedRuleFixture makes one two-thousandth of the production corpus in the previous
// release's schema. Include cached trees at both versions only when a test reads them.
func seedRuleFixture(t *testing.T, ctx context.Context, version int, withCachedTrees bool) ruleFixture {
	t.Helper()
	database := openBeforeRule(t)
	mustExec(t, database, `alter table text_trees set (autovacuum_enabled = false, toast.autovacuum_enabled = false)`)
	seed(t, database, `insert into projects (key, name, default_assignee) values ('TEST', 'Test', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('TEST-1', 'TEST', 1, 'Test issue', '{"kind":"user","id":"alice"}', 'U')`)
	f := ruleFixture{database: database, other: make(map[pmdoc.DisplayMode][]fixtureText)}
	start := time.Now().UTC().Truncate(time.Microsecond)
	random := rand.New(rand.NewPCG(7335, 1))
	for doc := range fixtureDocuments {
		slug := fmt.Sprintf("doc-%d", doc)
		mustExec(t, database, `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('TEST-1', 'TEST', $1, $1, 'doc', '{"kind":"user","id":"alice"}')`, slug)
		bodies, dates := make([]string, 0, fixtureVersions), make([]time.Time, 0, fixtureVersions)
		for n := range fixtureVersions {
			size := 149_000
			if n == fixtureVersions-1 {
				size = 28_000
			}
			text := fixtureText{markdownOfSize(random, size), start.Add(-time.Duration(fixtureDays-8*n)*24*time.Hour + time.Duration(doc)*time.Minute)}
			bodies, dates = append(bodies, text.body), append(dates, text.created)
			f.documents = append(f.documents, text)
			if n == fixtureVersions-1 {
				f.heads = append(f.heads, text)
			}
			if doc < 2 && n == fixtureVersions-2 {
				f.pastReads = append(f.pastReads, text)
			}
		}
		mustExec(t, database, `insert into artifact_versions (artifact_id, number, markdown, created_at)
			select a.id, n, body, written from unnest($2::text[], $3::timestamptz[]) with ordinality as texts(body, written, n)
			cross join artifacts a where a.slug = $1`, slug, bodies, dates)
	}
	// Use the production averages for the kinds represented here, from the 30-day read.
	for day := 1; day <= fixtureDays; day++ {
		at := start.Add(-time.Duration(day)*24*time.Hour - time.Hour)
		texts := func(kind string, count, size int) []string {
			mode := texttrees.ModeOfKind(kind)
			out := make([]string, count)
			for i := range out {
				out[i] = markdownOfSize(random, size)
				f.other[mode] = append(f.other[mode], fixtureText{out[i], at.Add(time.Duration(i) * time.Minute)})
			}
			return out
		}
		mustExec(t, database, `insert into comments (issue_key, author, body, created_at)
			select 'TEST-1', '{"kind":"user","id":"alice"}', body, $1::timestamptz + make_interval(mins => n::int-1)
			from unnest($2::text[]) with ordinality as texts(body, n)`, at, texts(kindComment, 15, 1397))
		mustExec(t, database, `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
			check_version, check_sha256, role, observed, commit_sha, verdict, actor, created_at)
			select 'TEST-1', 'TEST-1', a.id, 'check-' || $3::text || '-' || n, 1, 'sum', 'tester', body,
				repeat('a', 40), 'pass', '{"kind":"user","id":"alice"}', $1::timestamptz + make_interval(mins => n::int-1)
			from unnest($2::text[]) with ordinality as texts(body, n) cross join artifacts a where a.slug = 'doc-0'`, at, texts(kindResult, 11, 1593), strconv.Itoa(day))
		mustExec(t, database, `insert into messages (issue_key, author, body, created_at)
			values ('TEST-1', '{"kind":"user","id":"alice"}', $1, $2)`, texts(kindMessage, 1, 1073)[0], at)
		// The option set averages 335 JSON bytes: about 60 bytes per label or
		// description after allowing for the JSON keys and IDs. The generator
		// finishes a whole sentence, so trim its ASCII output for these short fields.
		question := markdownOfSize(random, 1005)
		var option [4]string
		for i := range option {
			option[i] = markdownOfSize(random, 60)[:60]
		}
		answer := markdownOfSize(random, 450) // The read did not measure answer lengths.
		askMode := texttrees.ModeOfKind(kindAsk)
		f.other[askMode] = append(f.other[askMode], fixtureText{question, at}, fixtureText{answer, at})
		for _, text := range option {
			f.other[askMode] = append(f.other[askMode], fixtureText{text, at})
		}
		mustExec(t, database, `insert into asks (issue_key, author, question, options, state, answer, created_at)
			values ('TEST-1', '{"kind":"user","id":"alice"}', $1::text,
				jsonb_build_array(jsonb_build_object('id','o1','label',$2::text,'description',$3::text),
				jsonb_build_object('id','o2','label',$4::text,'description',$5::text)), 'answered',
				jsonb_build_object('user','alice','selected',jsonb_build_array('o1'),'text',$6::text,'at',$7::timestamptz), $7)`,
			question, option[0], option[1], option[2], option[3], answer, at)
	}
	versions := []int32{int32(version - 1), int32(version)}
	if withCachedTrees {
		seedFixtureTrees(t, ctx, database, versions, pmdoc.DisplayLatest, f.documents)
		for _, mode := range []pmdoc.DisplayMode{pmdoc.DisplayLatest, pmdoc.DisplayBody} {
			seedFixtureTrees(t, ctx, database, versions, mode, f.other[mode])
		}
		seedFixtureTrees(t, ctx, database, versions, pmdoc.DisplayVersion, f.pastReads)
	}
	mustExec(t, database, `insert into text_tree_rebuild (version, through, done)
		select version, now(), true from unnest($1::int[]) version`, versions)
	return f
}

// seedFixtureTrees replays the previous release's tree writes by direct SQL. The
// parser still produces the bytes; Postgres chooses how to compress and TOAST them.
func seedFixtureTrees(t *testing.T, ctx context.Context, database *store.Store, versions []int32, mode pmdoc.DisplayMode, texts []fixtureText) {
	t.Helper()
	for start := 0; start < len(texts); start += corpusSeedBatch {
		chunk := texts[start:min(start+corpusSeedBatch, len(texts))]
		sums, trees, dates := make([][]byte, 0, len(chunk)), make([][]byte, 0, len(chunk)), make([]time.Time, 0, len(chunk))
		for _, text := range chunk {
			sum := pmdoc.TextSum(text.body)
			tree := pmdoc.DisplayTreeToStore(text.body, mode)
			if len(tree) == 0 {
				t.Fatal("fixture markdown produced no display tree")
			}
			sums = append(sums, sum[:])
			trees = append(trees, tree)
			dates = append(dates, text.created)
		}
		if _, err := database.Pool.Exec(ctx, `insert into text_trees (sum, mode, version, tree, created_at)
			select sum, $1, version, tree, written from unnest($2::bytea[], $3::bytea[], $4::timestamptz[]) as texts(sum, tree, written)
			cross join unnest($5::int[]) as version on conflict do nothing`, mode, sums, trees, dates, versions); err != nil {
			t.Fatal(err)
		}
	}
}

func storeFixtureReads(t *testing.T, ctx context.Context, f ruleFixture) {
	t.Helper()
	table := texttrees.For(f.database)
	for _, head := range f.heads {
		if err := table.Store(ctx, pmdoc.DisplayLatest, head.body); err != nil {
			t.Fatal(err)
		}
	}
	for _, past := range f.pastReads {
		if err := table.Store(ctx, pmdoc.DisplayVersion, past.body); err != nil {
			t.Fatal(err)
		}
	}
}

type ruleSize struct {
	rows, texts, versions        int64
	stored, heap, indexes, toast int64
}

func (s ruleSize) total() int64 { return s.heap + s.indexes + s.toast }

func measureRuleSize(t *testing.T, ctx context.Context, database *store.Store, phase string) ruleSize {
	t.Helper()
	var size ruleSize
	if err := database.Pool.QueryRow(ctx, `select count(*), count(distinct sum),
		(select count(*) from artifact_versions), coalesce(sum(pg_column_size(tree)), 0),
		pg_table_size(oid) - pg_total_relation_size(reltoastrelid), pg_indexes_size(oid), pg_total_relation_size(reltoastrelid)
		from text_trees cross join pg_class where oid = 'text_trees'::regclass group by oid, reltoastrelid`).
		Scan(&size.rows, &size.texts, &size.versions, &size.stored, &size.heap, &size.indexes, &size.toast); err != nil {
		t.Fatalf("measure text_trees %s: %v", phase, err)
	}
	if size.rows == 0 || size.texts == 0 || size.versions == 0 {
		t.Fatalf("cannot measure text_trees %s per item: %+v", phase, size)
	}
	t.Logf("text_trees %s: %d bytes total (%d heap, %d indexes, %d TOAST), %d stored tree bytes; %d trees, %d distinct texts, %d document versions; %.1f bytes/tree, %.1f bytes/text, %.1f bytes/document version",
		phase, size.total(), size.heap, size.indexes, size.toast, size.stored, size.rows, size.texts, size.versions,
		float64(size.total())/float64(size.rows), float64(size.total())/float64(size.texts), float64(size.total())/float64(size.versions))
	return size
}

func TestTheRuleBoundsTheTablePerItem(t *testing.T) {
	ctx := testwait.Context(t)
	version := pmdoc.DisplayTreeVersionNow()
	f := seedRuleFixture(t, ctx, version, true)
	measureRuleSize(t, ctx, f.database, "before")
	off := os.Getenv("TEXT_TREES_RULE_OFF") == "1"
	if off {
		runPreviousRule(t, ctx, &f, version+1)
	} else {
		old := preparePreviousRule(t, ctx, f.database)
		stopVacuum := startToastVacuum(t, ctx, f.database)
		if err := f.database.MigrateThrough(ctx, retireMigration); err != nil {
			t.Fatal(err)
		}
		stopVacuum()
		if err := f.database.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		runPreparedPreviousRule(t, ctx, old, version)
	}
	restore := pmdoc.SetDisplayTreeVersionForTest(version + 1)
	t.Cleanup(restore)
	if !off {
		RunOnce(ctx, f.database.Pool)
	}
	storeFixtureReads(t, ctx, f)
	size := measureRuleSize(t, ctx, f.database, "after")
	if !off {
		want := int64(f.recentTexts() + len(f.heads) + len(f.pastReads) + 1) // Includes the prepared write.
		if size.rows != want {
			t.Errorf("text_trees retains %d rows, want %d", size.rows, want)
		}
	}
	for _, sample := range []struct {
		metric string
		count  int64
		bound  int64
	}{
		{"bytes", 1, maxTableBytes}, {"bytes/tree", size.rows, maxBytesPerTree},
		{"bytes/text", size.texts, maxBytesPerStoredText}, {"bytes/document version", size.versions, maxBytesPerDocumentVersion},
	} {
		if size.total() > sample.count*sample.bound {
			t.Errorf("text_trees %s = %.1f; bound %d", sample.metric, float64(size.total())/float64(sample.count), sample.bound)
		}
	}
}

// These are the statements of the release before this change, kept literal so a change
// to this build's SQL cannot hide a loss of compatibility.
const previousRetain = `
	with newest as (
		select distinct version from text_trees order by version desc limit 2
	), oldest as (
		select least(min(version), $1::integer) as version from newest
	), trees as (
		delete from text_trees where version < (select version from oldest) returning 1
	), cursors as (
		delete from text_tree_rebuild where version < (select version from oldest) returning 1
	)
	select (select count(*) from trees), (select count(*) from cursors)
`

func runPreviousRule(t *testing.T, ctx context.Context, f *ruleFixture, version int) {
	t.Helper()
	var trees, cursors int64
	if err := f.database.Pool.QueryRow(ctx, previousRetain, version).Scan(&trees, &cursors); err != nil {
		t.Fatal(err)
	}
	mustExec(t, f.database, previousOpenCursor, version)
	// Replay the previous release's fill, not the version-mode trees stored by reads.
	mustExec(t, f.database, `insert into text_trees (sum, mode, version, tree, created_at)
		select sum, mode, $1::integer, tree, created_at from text_trees
		where version = $1 - 1 and mode in ($2, $3) order by ctid on conflict do nothing`,
		version, pmdoc.DisplayLatest, pmdoc.DisplayBody)
	mustExec(t, f.database, previousFinishCursor, version)
	extra := fixtureText{markdownOfSize(rand.New(rand.NewPCG(7335, 2)), 149_000), time.Now()}
	mustExec(t, f.database, `insert into artifact_versions (artifact_id, number, markdown, created_at)
		select id, $2, $1, $3 from artifacts where slug = 'doc-0'`, extra.body, fixtureVersions+1, extra.created)
	seedFixtureTrees(t, ctx, f.database, []int32{int32(version)}, pmdoc.DisplayLatest, []fixtureText{extra})
	f.heads[0] = extra
}

func ruleConn(t *testing.T, ctx context.Context, database *store.Store) *pgx.Conn {
	t.Helper()
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

func preparePreviousRule(t *testing.T, ctx context.Context, database *store.Store) *pgx.Conn {
	t.Helper()
	conn := ruleConn(t, ctx, database)
	for name, query := range map[string]string{
		"store_trees": `
			insert into text_trees (sum, mode, version, tree)
			select stored.sum, stored.mode, $1, stored.tree
			from unnest($2::bytea[], $3::smallint[], $4::bytea[]) as stored (sum, mode, tree)
			order by stored.sum, stored.mode
			on conflict do nothing
		`,
		"read_trees": `select sum, mode, tree from text_trees where version = $1 and mode = any($2) and sum = any($3)`,
		"retain":     previousRetain, "open_cursor": previousOpenCursor, "read_cursor": previousReadCursor,
		"move_cursor": `update text_tree_rebuild set through = $2 where version = $1`, "finish_cursor": previousFinishCursor,
	} {
		if _, err := conn.Prepare(ctx, name, query); err != nil {
			t.Fatalf("prepare %s before replacing text_trees: %v", name, err)
		}
	}
	return conn
}

func runPreparedPreviousRule(t *testing.T, ctx context.Context, conn *pgx.Conn, version int) {
	t.Helper()
	exec := func(name string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(ctx, name, args...); err != nil {
			t.Fatalf("execute prepared %s after replacing text_trees: %v", name, err)
		}
	}
	const body = "Text stored by the release before after the rename."
	sum := pmdoc.TextSum(body)
	tree := pmdoc.DisplayTreeToStore(body, pmdoc.DisplayLatest)
	sums, modes := [][]byte{sum[:]}, []int16{int16(pmdoc.DisplayLatest)}
	exec("store_trees", version, sums, modes, [][]byte{tree})
	var gotSum, gotTree []byte
	var gotMode int16
	if err := conn.QueryRow(ctx, "read_trees", version, modes, sums).Scan(&gotSum, &gotMode, &gotTree); err != nil {
		t.Fatalf("prepared read did not find the prepared write after replacing text_trees: %v", err)
	}
	if !bytes.Equal(gotSum, sum[:]) || gotMode != modes[0] || !bytes.Equal(gotTree, tree) {
		t.Fatalf("the prepared read returned (%x, %d, %s), not the tree the prepared insert wrote", gotSum, gotMode, gotTree)
	}
	var trees, cursors int64
	// With only version's tree in the replacement, the old statement prunes the older cursor.
	if err := conn.QueryRow(ctx, "retain", version).Scan(&trees, &cursors); err != nil || trees != 0 || cursors != 1 {
		t.Fatalf("prepared retention deleted %d trees and %d cursors after replacing text_trees: %v; want 0 trees and 1 cursor", trees, cursors, err)
	}
	exec("open_cursor", version)
	var through time.Time
	var done bool
	if err := conn.QueryRow(ctx, "read_cursor", version).Scan(&through, &done); err != nil || !done {
		t.Fatalf("prepared cursor read found done=%t after replacing text_trees: %v", done, err)
	}
	exec("move_cursor", version, through)
	exec("finish_cursor", version)
}

// startToastVacuum keeps a manual vacuum on the cache's TOAST relation until the
// returned function cancels it. A plain VACUUM can skip the very pages we need held.
func startToastVacuum(t *testing.T, ctx context.Context, database *store.Store) func() {
	t.Helper()
	var oid uint32
	var relation string
	if err := database.Pool.QueryRow(ctx, `select reltoastrelid, reltoastrelid::regclass::text
		from pg_class where oid = 'text_trees'::regclass`).Scan(&oid, &relation); err != nil {
		t.Fatal(err)
	}
	vacuum := ruleConn(t, ctx, database)
	if _, err := vacuum.Exec(ctx, `set vacuum_cost_delay = 100; set vacuum_cost_limit = 1`); err != nil {
		t.Fatal(err)
	}
	pid := vacuum.PgConn().PID()
	done := make(chan error, 1)
	go func() { _, err := vacuum.Exec(ctx, `vacuum (disable_page_skipping) `+relation); done <- err }()
	stopped := false
	stop := func() {
		t.Helper()
		if stopped {
			return
		}
		stopped = true
		cancel, cancelDone := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelDone()
		var cancelled bool
		if err := database.Pool.QueryRow(cancel, `select pg_cancel_backend($1)`, pid).Scan(&cancelled); err != nil || !cancelled {
			t.Errorf("cancel TOAST vacuum: %t, %v", cancelled, err)
		}
		if err := testwait.Receive(t, "the TOAST vacuum to end", done); !pgErrorCode(err, "57014") {
			t.Errorf("TOAST vacuum did not wait until cancelled: %v", err)
		}
	}
	t.Cleanup(stop)
	testwait.WithinPolling(t, 5*time.Second, 5*time.Millisecond, "VACUUM to lock the TOAST relation", func() bool {
		select {
		case err := <-done:
			stopped = true
			if pgErrorCode(err, "42501") {
				t.Fatalf("this test needs a PostgreSQL login allowed to VACUUM the pg_toast relation (CI uses a superuser): %v", err)
			}
			t.Fatalf("TOAST vacuum ended before taking its lock: %v", err)
		default:
		}
		var held bool
		if err := database.Pool.QueryRow(ctx, `select exists (select from pg_locks where pid = $1
			and relation = $2 and granted and mode = 'ShareUpdateExclusiveLock')`, pid, oid).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	})
	return stop
}

func pgErrorCode(err error, code string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code
}

func TestANewParserVersionsFillPeaksAtTheStatedBound(t *testing.T) {
	ctx := testwait.Context(t)
	version := pmdoc.DisplayTreeVersionNow()
	f := seedRuleFixture(t, ctx, version-1, false)
	if err := f.database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	// Warm the replacement cache at N with the rule's fill and document reads.
	RunOnce(ctx, f.database.Pool)
	storeFixtureReads(t, ctx, f)
	recent := f.recentTexts()
	oldRows := recent + len(f.heads) + len(f.pastReads)
	requireVersions(t, f.database, map[int]int{version: oldRows})

	next := version + 1
	restore := pmdoc.SetDisplayTreeVersionForTest(next)
	t.Cleanup(restore)
	withFillBatch(t, 90)
	fill := fillPool(t, f.database)
	if _, _, err := retainVersions(ctx, fill, next); err != nil {
		t.Fatal(err)
	}
	requireVersions(t, f.database, map[int]int{version: oldRows})
	started := time.Now()
	horizon := started.Add(-treeRetention)
	through, done, err := openCursor(ctx, fill, next, started)
	if err != nil || done {
		t.Fatalf("open new fill: through=%s done=%t: %v", through, done, err)
	}
	var peak int64
	batches := 0
	for {
		batch, err := fillOneBatch(ctx, fill, texttrees.New(fill), next, through, horizon)
		if err != nil {
			t.Fatal(err)
		}
		batches++
		var stored int64
		if err := f.database.Pool.QueryRow(ctx, `select coalesce(sum(pg_column_size(tree)), 0) from text_trees`).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		peak = max(peak, stored)
		if stored > maxFillPeakBytes {
			t.Errorf("text_trees after fill batch %d stored %d bytes, bound %d", batches, stored, maxFillPeakBytes)
		}
		if batch.last {
			break
		}
		through = batch.through
	}
	t.Logf("text_trees fill peak: %d stored bytes in %d batches; bound %d", peak, batches, maxFillPeakBytes)
	if batches < 2 {
		t.Error("the new version did not take more than one fill batch")
	}
	requireVersions(t, f.database, map[int]int{version: oldRows, next: recent})
	RunOnce(ctx, f.database.Pool)
	requireVersions(t, f.database, map[int]int{version: oldRows, next: recent})
	mustExec(t, f.database, `update text_tree_rebuild set done_at = now() - interval '25 hours' where version = $1`, next)
	RunOnce(ctx, f.database.Pool)
	requireVersions(t, f.database, map[int]int{next: recent})
	requireCursors(t, f.database, version, next)
}

func TestTheBatchedDeletesStopNoReadOrInsertForASecond(t *testing.T) {
	ctx, cancel := context.WithCancel(testwait.Context(t))
	vacuumCtx := testwait.Context(t)
	defer cancel()
	version := pmdoc.DisplayTreeVersionNow()
	f := seedRuleFixture(t, ctx, version, false)
	database := f.database
	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	mustExec(t, database, `alter table text_trees set (autovacuum_enabled = false, toast.autovacuum_enabled = false)`)
	// Use the document trees that dominated the old TOAST relation. Give each
	// retention step its own keys and enough stored bytes for several statements.
	old := append([]fixtureText(nil), f.documents...)
	for i := range old {
		old[i].created = time.Now().Add(-31 * 24 * time.Hour)
	}
	old[0].created = old[0].created.Add(-time.Hour)
	seedFixtureTrees(t, ctx, database, []int32{int32(version - 1)}, pmdoc.DisplayLatest, f.documents)
	seedFixtureTrees(t, ctx, database, []int32{int32(version)}, pmdoc.DisplayLatest, old)
	storeFixtureReads(t, ctx, f)
	watchTreeDeletes(t, database)
	hold := ruleConn(t, ctx, database)
	gate, err := hold.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.Background())
	if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(7335)`); err != nil {
		t.Fatal(err)
	}
	sum := pmdoc.TextSum(old[0].body)
	// Pause the age statement that deleted this key after PostgreSQL has
	// locked its rows, so a real insert of the same key must wait for commit.
	seed(t, database, fmt.Sprintf(`
		create function wait_in_tree_delete() returns trigger language plpgsql as $$
		begin
			if exists (select from deleted where sum = decode('%x', 'hex') and version = %d) then
				perform pg_advisory_xact_lock(7335);
			end if;
			return null;
		end;
		$$;
		create trigger wait_in_tree_delete after delete on text_trees
		referencing old table as deleted for each statement execute function wait_in_tree_delete()`, sum, version))

	stopVacuum := startToastVacuum(t, vacuumCtx, database)
	traffic := ruleConn(t, ctx, database)
	pid := traffic.PgConn().PID()
	stopTraffic, trafficDone := make(chan struct{}), make(chan treeTraffic, 1)
	go func() { trafficDone <- runTreeTraffic(ctx, traffic, version, old[0], stopTraffic) }()
	trafficEnded := false
	t.Cleanup(func() {
		if !trafficEnded {
			close(stopTraffic)
			testwait.Receive(t, "tree traffic to end", trafficDone)
		}
	})
	passDone := make(chan struct{})
	go func() {
		defer close(passDone)
		RunOnce(ctx, database.Pool)
	}()
	t.Cleanup(func() { testwait.Receive(t, "the tree retention pass to end", passDone) })
	testwait.WithinPolling(t, 5*time.Second, 5*time.Millisecond, "the insert to wait for its age deletion", func() bool {
		var waiting bool
		if err := database.Pool.QueryRow(ctx, `select exists (
			select from unnest(pg_blocking_pids($1)) as blocker(pid) join pg_locks using (pid)
			where locktype = 'advisory' and not granted and $2::integer = any(pg_blocking_pids(pid)))`,
			pid, hold.PgConn().PID()).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the tree retention pass to end", passDone)
	close(stopTraffic)
	result := testwait.Receive(t, "tree traffic to end", trafficDone)
	trafficEnded = true
	stopVacuum()
	if result.err != nil || result.loops == 0 {
		t.Fatalf("text_trees traffic finished %d loops: %v", result.loops, result.err)
	}
	t.Logf("text_trees traffic: %d loops, longest read %s, fresh insert %s, colliding insert %s",
		result.loops, result.slowest[0], result.slowest[1], result.slowest[2])
	batches := treeDeletes(t, database)
	var deleted int
	versionBatches := 0
	for _, batch := range batches {
		if batch.rows > retainBatch || batch.bytes > int64(retainBatchBytes) && batch.rows > 1 {
			t.Errorf("text_trees delete removed %+v; row bound %d and byte bound %d", batch, retainBatch, retainBatchBytes)
		}
		deleted += batch.rows
		if deleted <= len(f.documents) {
			versionBatches++
		}
	}
	ageBatches := len(batches) - versionBatches
	t.Logf("text_trees: deleted %d rows in %d version and %d age statements", deleted, versionBatches, ageBatches)
	if deleted != 2*len(f.documents) || versionBatches < 2 || ageBatches < 2 {
		t.Errorf("text_trees: want %d rows removed, with more than one statement for each retention step", 2*len(f.documents))
	}
}

type treeTraffic struct {
	loops   int
	slowest [3]time.Duration
	err     error
}

// runTreeTraffic uses one connection for an ordinary read, a fresh insert and
// an insert that must wait when the pass is deleting its existing key.
func runTreeTraffic(ctx context.Context, conn *pgx.Conn, version int, competing fixtureText, stop <-chan struct{}) (result treeTraffic) {
	sharedSum := pmdoc.TextSum(competing.body)
	sharedTree := []byte(pmdoc.DisplayTreeToStore(competing.body, pmdoc.DisplayLatest))
	const insert = `insert into text_trees (sum, mode, version, tree) values ($1, 0, $2, $3) on conflict do nothing`
	for i := 0; ; i++ {
		select {
		case <-stop:
			return result
		default:
		}
		fresh := pmdoc.TextSum(fmt.Sprintf("fresh tree during retention %d", i))
		for j, name := range []string{"read", "fresh insert", "colliding insert"} {
			start := time.Now()
			call, cancel := context.WithTimeout(ctx, time.Second)
			var err error
			switch j {
			case 0:
				_, err = conn.Exec(call, `select tree from text_trees where sum = $1 and mode = 0 and version = $2`, sharedSum[:], version)
			case 1:
				_, err = conn.Exec(call, insert, fresh[:], version, []byte(`{}`))
			case 2:
				_, err = conn.Exec(call, insert, sharedSum[:], version, sharedTree)
			}
			cancel()
			elapsed := time.Since(start)
			result.slowest[j] = max(result.slowest[j], elapsed)
			if err != nil || elapsed >= time.Second {
				result.err = fmt.Errorf("text_trees %s took %s (limit 1s): %v", name, elapsed, err)
				return result
			}
		}
		result.loops++
	}
}

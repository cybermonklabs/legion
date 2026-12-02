package texttreefill

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// openFill is a migrated database of this test's own and the pool the pass works through.
func openFill(t *testing.T) (*store.Store, *store.Pool) {
	t.Helper()
	database := storetest.Open(t)
	return database, fillPool(t, database)
}

func fillPool(t *testing.T, database *store.Store) *store.Pool {
	t.Helper()
	fill, err := database.Pool.TextTrees()
	if err != nil {
		t.Fatalf("open the display tree fill's pool: %v", err)
	}
	return fill
}

const beforeTextTreeRule = 20261201075933

// openBeforeRule gives the test the schema of the release before this rule.
func openBeforeRule(t *testing.T) *store.Store {
	t.Helper()
	return storetest.OpenFrom(t, "before the text tree rule", func(databaseURL string) error {
		ctx := testwait.Context(t)
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return err
		}
		defer database.Pool.Close()
		return database.MigrateThrough(ctx, beforeTextTreeRule)
	})
}

func fillNow(ctx context.Context, fill *store.Pool, version int) (filled, error) {
	started := time.Now()
	return fillVersion(ctx, fill, version, started, started.Add(-treeRetention))
}

func mustExec(t *testing.T, database *store.Store, query string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(testwait.Context(t), query, args...); err != nil {
		t.Fatalf("execute %s: %v", query, err)
	}
}

// seed runs each statement against the database, failing the test on the first that will not run.
// Each is sent on its own with no arguments, which is how a statement holding several of them
// reaches Postgres whole.
func seed(t *testing.T, database *store.Store, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("seed %q: %v", statement, err)
		}
	}
}

// storedTreeOf is the tree the table holds for text in mode, and whether it holds one at all.
func storedTreeOf(t *testing.T, fill *store.Pool, mode pmdoc.DisplayMode, text string) ([]byte, bool) {
	t.Helper()
	key := texttrees.Key{Sum: pmdoc.TextSum(text), Mode: mode}
	stored, err := texttrees.New(fill).ReadKeys(context.Background(), []texttrees.Key{key})
	if err != nil {
		t.Fatalf("read the stored tree of %.40q: %v", text, err)
	}
	tree, held := stored[key]
	return tree, held
}

// withFillBatch stands the pass at a batch size of its own for one test, so a handful of seeded
// texts takes the several batches a corpus takes.
func withFillBatch(t *testing.T, size int) {
	t.Helper()
	was := fillBatch
	fillBatch = size
	t.Cleanup(func() { fillBatch = was })
}

// The stored texts of one of every kind of row that holds one, each distinct so that each has a
// row of its own in the table.
const (
	commentBody       = "The *staging* run is green; see [the log](https://example.test/log)."
	messageBody       = "**Hold** the deploy until the migration lands."
	broadcastBody     = "# Maintenance\n\nThe database is read-only for ten minutes.\n"
	askQuestion       = "Ship the ~~draft~~ release today?"
	askOptionLabel    = "Ship it"
	askOptionDetail   = "Roll the release out to **every** pod."
	askAnswerText     = "Ship it, but hold the `--force` flag."
	withdrawnQuestion = "Should the old index be dropped in the same deploy?"
	resolutionReason  = "Answered in [the thread](https://example.test/thread)."
	versionMarkdown   = "## The plan\n\n1. Migrate the table.\n2. Deploy the readers.\n"
	reviewReason      = "The migration needs a `down` of its own."
	resultObserved    = "Ran `go test ./...`: **ok**, 0 failed."
	componentProse    = "The **front door** terminates TLS and routes by host."
)

const artifactID = "11111111-1111-4111-8111-111111111111"

// seedOneOfEveryKind writes the texts the fill reads, without storing trees. A different
// project gives a second set of independent rows and distinct texts.
func seedOneOfEveryKind(t *testing.T, database *store.Store, project string) []texttrees.ModeText {
	t.Helper()
	fixture := [...]struct{ kind, text string }{
		{kindComment, commentBody}, {kindMessage, messageBody}, {kindBroadcast, broadcastBody},
		{kindAsk, askQuestion}, {kindAsk, askOptionLabel}, {kindAsk, askOptionDetail},
		{kindAsk, askAnswerText}, {kindAsk, withdrawnQuestion}, {kindAsk, resolutionReason},
		{kindReview, reviewReason}, {kindResult, resultObserved}, {kindComponent, componentProse},
	}
	texts := make([]texttrees.ModeText, 0, len(fixture))
	const otherProjectArtifact = "22222222-2222-4222-8222-222222222222"
	replacements := []string{"TEST", project, artifactID, otherProjectArtifact}
	for _, row := range fixture {
		text := row.text
		if project != "TEST" {
			text = project + ": " + text
			replacements = append(replacements, row.text, text)
		}
		texts = append(texts, texttrees.ModeText{Mode: texttrees.ModeOfKind(row.kind), Text: text})
	}
	rewrite := func(sql string) string { return sql }
	if project != "TEST" {
		rewrite = strings.NewReplacer(replacements...).Replace
	}
	seedStoredKinds(t, database, rewrite)
	return texts
}

func seedStoredKinds(t *testing.T, database *store.Store, rewrite func(string) string) {
	t.Helper()
	const author = `'{"kind":"user","id":"alice"}'`
	statements := []string{
		`insert into projects (key, name, default_assignee) values ('TEST', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('TEST-1', 'TEST', 1, 'Test issue', ` + author + `, 'U')`,
		`insert into comments (issue_key, author, body) values ('TEST-1', ` + author + `, '` + commentBody + `')`,
		`insert into messages (issue_key, author, body) values ('TEST-1', ` + author + `, '` + messageBody + `')`,
		`insert into broadcasts (author, body, delivery) values (` + author + `, '` + broadcastBody + `', 'all')`,
		`insert into asks (issue_key, author, question, options, state, answer) values (
			'TEST-1', ` + author + `, '` + askQuestion + `',
			'[{"id":"o1","label":"` + askOptionLabel + `","description":"` + askOptionDetail + `"}]',
			'answered',
			'{"user":"alice","selected":["o1"],"text":"` + askAnswerText + `","at":"2026-11-01T00:00:00Z"}')`,
		`insert into asks (issue_key, author, question, state, resolution) values (
			'TEST-1', ` + author + `, '` + withdrawnQuestion + `', 'resolved',
			'{"kind":"withdrawn","reason":"` + resolutionReason + `","actor":{"kind":"user","id":"alice"},"at":"2026-11-01T00:00:00Z"}')`,
		`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			values ('` + artifactID + `', 'TEST-1', 'TEST', 'plan', 'Plan', 'doc', ` + author + `)`,
		`insert into artifact_reviews (artifact_id, version, state, actor, reason)
			values ('` + artifactID + `', 1, 'changes_requested', ` + author + `, '` + reviewReason + `')`,
		`insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
			check_version, check_sha256, role, observed, commit_sha, verdict, actor)
			values ('TEST-1', 'TEST-1', '` + artifactID + `', 'k1', 1, 'sum', 'tester', '` + resultObserved + `',
			'` + strings.Repeat("a", 40) + `', 'pass', ` + author + `)`,
		`insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
			values ('TEST', 'acme/repo', 'main', 1, ` + author + `)`,
		`insert into architecture_snapshots (project_key, commit, files)
			values ('TEST', 'deadbeef', '{}')`,
		`insert into components (project_key, id, title, prose, snapshot_id, source_id)
			select 'TEST', 'front-door', 'Front door', '` + componentProse + `', snapshot.id, source.id
			  from architecture_snapshots snapshot, architecture_sources source
			 where snapshot.project_key = 'TEST' and source.project_key = 'TEST'`,
	}
	for _, statement := range statements {
		seed(t, database, rewrite(statement))
	}
}

// Every kind of row that holds a stored text is one the pass reaches, the two the API's census
// cannot see among them: a broadcast's body and a direct message's. Each text's stored tree is
// the bytes a reader is served, in the mode the reader is shown it in - a body in the body mode,
// which no latest-mode row of it stands beside, and every other text in the latest mode - so a
// read of it after the pass copies them and parses nothing.
func TestTheFillStoresTheTreeOfEveryKindOfStoredText(t *testing.T) {
	ctx := context.Background()
	database, fill := openFill(t)
	texts := seedOneOfEveryKind(t, database, "TEST")

	done, err := fillNow(ctx, fill, pmdoc.DisplayTreeVersionNow())
	if err != nil {
		t.Fatalf("fill the seeded texts: %v", err)
	}
	if !done.finished {
		t.Errorf("the pass did not finish; it took %d texts in %d batches", done.texts, done.batches)
	}
	if done.texts != len(texts) {
		t.Errorf("the pass took %d texts, want the %d seeded", done.texts, len(texts))
	}
	for _, row := range texts {
		if row.Mode == pmdoc.DisplayBody {
			if _, held := storedTreeOf(t, fill, pmdoc.DisplayLatest, row.Text); held {
				t.Errorf("the body %q has a latest-mode tree, which no reader of a body asks for", row.Text)
			}
		}
		tree, held := storedTreeOf(t, fill, row.Mode, row.Text)
		if !held {
			t.Errorf("no stored tree of %q in mode %d", row.Text, row.Mode)
			continue
		}
		if want := pmdoc.DisplayJSON(row.Text, row.Mode); !bytes.Equal(tree, want) {
			t.Errorf("the stored tree of %q is\n\t%s\nwant\n\t%s", row.Text, tree, want)
		}
	}
}

// seedBroadcasts writes count broadcasts, each a minute older than the one before it, and answers
// them newest first. A broadcast carries no foreign key of its own, so a corpus of them is a
// corpus of stored texts and nothing else.
func seedBroadcasts(t *testing.T, database *store.Store, count int) []string {
	t.Helper()
	bodies := make([]string, count)
	for index := range bodies {
		bodies[index] = fmt.Sprintf("Broadcast **%d** of the seeded corpus.", index)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into broadcasts (author, body, delivery, created_at)
		select '{"kind":"user","id":"alice"}', body, 'all', now() - make_interval(mins => ordinality::int)
		  from unnest($1::text[]) with ordinality as seeded (body, ordinality)
	`, bodies); err != nil {
		t.Fatalf("seed %d broadcasts: %v", count, err)
	}
	return bodies
}

// A pass that stops - a shutdown, a deploy, a pod replaced - starts again at the cursor its last
// batch committed, and takes only the texts below it. Making the cursor's write the thing under
// test is what the negative control turns off: a pass that stores its batch and leaves the cursor
// where it was reads the whole corpus again on the next process.
func TestTheFillResumesFromItsCursorRatherThanStartingAgain(t *testing.T) {
	ctx := context.Background()
	database, fill := openFill(t)
	const seeded = 6
	seedBroadcasts(t, database, seeded)
	withFillBatch(t, 2)
	version := pmdoc.DisplayTreeVersionNow()

	// One batch, as far as a process that is stopped right after its first batch commits gets.
	started := time.Now()
	through, _, err := openCursor(ctx, fill, version, started)
	if err != nil {
		t.Fatalf("open the cursor: %v", err)
	}
	first, err := fillOneBatch(ctx, fill, texttrees.New(fill), version, through, started.Add(-treeRetention))
	if err != nil {
		t.Fatalf("take the first batch: %v", err)
	}
	if first.texts != 2 || first.last {
		t.Fatalf("the first batch took %d texts and said last=%v, want 2 and false", first.texts, first.last)
	}

	// The process that comes back reads the cursor, not the clock.
	done, err := fillNow(ctx, fill, version)
	if err != nil {
		t.Fatalf("fill after the restart: %v", err)
	}
	if !done.finished {
		t.Errorf("the pass after the restart did not finish")
	}
	if want := seeded - first.texts; done.texts != want {
		t.Errorf("the pass after the restart took %d texts, want the %d below the cursor: it started again rather than resuming",
			done.texts, want)
	}
}

// A finished pass is finished: the version's row says done, and a later tick takes no batch at
// all. That is what keeps an hourly loop from reading the whole corpus once an hour for the life
// of a build.
func TestTheFillEndsDoneAndTakesNoFurtherBatch(t *testing.T) {
	ctx := context.Background()
	database, fill := openFill(t)
	seedBroadcasts(t, database, 3)
	version := pmdoc.DisplayTreeVersionNow()

	done, err := fillNow(ctx, fill, version)
	if err != nil {
		t.Fatalf("fill the seeded texts: %v", err)
	}
	if !done.finished || done.texts != 3 {
		t.Fatalf("the pass took %d texts and finished=%v, want 3 and true", done.texts, done.finished)
	}
	var finished bool
	if err := database.Pool.QueryRow(ctx,
		`select done from text_tree_rebuild where version = $1`, version).Scan(&finished); err != nil {
		t.Fatalf("read the cursor row: %v", err)
	}
	if !finished {
		t.Error("the cursor row of the finished version does not say done")
	}

	again, err := fillNow(ctx, fill, version)
	if err != nil {
		t.Fatalf("run the finished pass again: %v", err)
	}
	if again.batches != 0 || again.texts != 0 {
		t.Errorf("the tick after the pass finished took %d texts in %d batches, want none",
			again.texts, again.batches)
	}
}

// A deploy that raises the display parser version is a deploy whose reads miss every stored tree,
// because a tree is served only at the version that read it. The pass keys on the version this
// build runs at, finds no finished row for it, and stores the new version's trees beside the old
// ones.
func TestAVersionBumpStartsAPassThatStoresTheNewVersionsTrees(t *testing.T) {
	ctx := context.Background()
	database, fill := openFill(t)
	bodies := seedBroadcasts(t, database, 3)
	was := pmdoc.DisplayTreeVersionNow()

	if _, err := fillNow(ctx, fill, was); err != nil {
		t.Fatalf("fill at this version: %v", err)
	}
	restore := pmdoc.SetDisplayTreeVersionForTest(was + 1)
	defer restore()
	done, err := fillNow(ctx, fill, pmdoc.DisplayTreeVersionNow())
	if err != nil {
		t.Fatalf("fill at the next version: %v", err)
	}
	if !done.finished || done.texts != len(bodies) {
		t.Fatalf("the pass at the next version took %d texts and finished=%v, want %d and true",
			done.texts, done.finished, len(bodies))
	}
	for _, body := range bodies {
		if _, held := storedTreeOf(t, fill, pmdoc.DisplayBody, body); !held {
			t.Errorf("no tree of %q at the new version", body)
		}
	}
	// The version before this one keeps its rows: the pods still running it read them.
	rows := versionCounts(t, database)
	if rows[was] != len(bodies) || rows[was+1] != len(bodies) {
		t.Errorf("the table holds %v, want %d rows at each of versions %d and %d", rows, len(bodies), was, was+1)
	}
}

// versionCounts is how many rows text_trees holds at each display parser version.
func versionCounts(t *testing.T, database *store.Store) map[int]int {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select version, count(*)::int from text_trees group by version`)
	if err != nil {
		t.Fatalf("count the stored trees by version: %v", err)
	}
	defer rows.Close()
	counts := map[int]int{}
	for rows.Next() {
		var version, count int
		if err := rows.Scan(&version, &count); err != nil {
			t.Fatalf("count the stored trees by version: %v", err)
		}
		counts[version] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("count the stored trees by version: %v", err)
	}
	return counts
}

func TestTheRetentionDropsEveryVersionBelowTheNewestFinishedOne(t *testing.T) {
	database, _ := openFill(t)
	version := pmdoc.DisplayTreeVersionNow()
	seedVersions(t, database, version-3, version+1, true)
	RunOnce(testwait.Context(t), database.Pool)
	requireVersions(t, database, map[int]int{version: 1, version + 1: 1})
	requireCursors(t, database, version-1, version, version+1)
}

func TestTheRetentionNeverDeletesThisBuildsVersionOrANewerOne(t *testing.T) {
	database, _ := openFill(t)
	version := pmdoc.DisplayTreeVersionNow()
	seedVersions(t, database, version-2, version+2, true)
	mustExec(t, database, `update text_tree_rebuild set done_at = now() where version = $1`, version)
	RunOnce(testwait.Context(t), database.Pool)
	requireVersions(t, database, map[int]int{version - 1: 1, version: 1, version + 1: 1, version + 2: 1})
	requireCursors(t, database, version-2, version-1, version, version+1, version+2)
}

func TestTheRetentionDeletesNothingWhileNoFillHasFinished(t *testing.T) {
	database, _ := openFill(t)
	version := pmdoc.DisplayTreeVersionNow()
	seedVersions(t, database, version-2, version, false)
	RunOnce(testwait.Context(t), database.Pool)
	requireVersions(t, database, map[int]int{version - 2: 1, version - 1: 1, version: 1})
	requireCursors(t, database, version-2, version-1, version)
}

func TestTheRetentionWaitsADayAfterTheNewerFillFinished(t *testing.T) {
	database, _ := openFill(t)
	ctx := testwait.Context(t)
	version := pmdoc.DisplayTreeVersionNow()
	seedVersions(t, database, version-1, version, true)
	mustExec(t, database, `update text_tree_rebuild set done_at = now() where version = $1`, version)
	// Allow the fill to proceed independently at the running build's next version.
	restore := pmdoc.SetDisplayTreeVersionForTest(version + 1)
	t.Cleanup(restore)
	body := seedBroadcasts(t, database, 1)[0]
	mustExec(t, database, `insert into text_trees (sum, mode, version, tree, created_at)
		values ('old', 0, $1, '{}', now() - interval '31 days')`, version+1)
	RunOnce(ctx, database.Pool)
	requireVersions(t, database, map[int]int{version - 1: 1, version: 1, version + 1: 1})
	if _, held := storedTreeOf(t, fillPool(t, database), texttrees.ModeOfKind(kindBroadcast), body); !held {
		t.Error("the grace period stopped the fill")
	}
	mustExec(t, database, `update text_tree_rebuild set done_at = now() - interval '25 hours' where version = $1`, version)
	RunOnce(ctx, database.Pool)
	requireVersions(t, database, map[int]int{version: 1, version + 1: 1})
}

func TestARollbackFindsItsVersionFilledAfterTheRetention(t *testing.T) {
	database, _ := openFill(t)
	ctx := testwait.Context(t)
	version := pmdoc.DisplayTreeVersionNow()
	seedVersions(t, database, version-1, version+1, true)
	seedBroadcasts(t, database, 1)
	mustExec(t, database, `update text_tree_rebuild set through = now() - interval '10 seconds' where version = $1`, version-1)
	RunOnce(ctx, database.Pool)
	requireVersions(t, database, map[int]int{version: 1, version + 1: 1})
	// These are the two statements of openCursor in the release before this change.
	// Its fill takes no batch when done.
	mustExec(t, database, previousOpenCursor, version-1)
	var through time.Time
	var done bool
	if err := database.Pool.QueryRow(ctx, previousReadCursor, version-1).Scan(&through, &done); err != nil || !done {
		t.Fatalf("the rollback reads cursor (%s, done=%t): %v; want its finished cursor", through, done, err)
	}
}

const (
	previousOpenCursor   = `insert into text_tree_rebuild (version, through) values ($1, now()) on conflict do nothing`
	previousReadCursor   = `select through, done from text_tree_rebuild where version = $1`
	previousFinishCursor = `update text_tree_rebuild set done = true where version = $1`
)

func TestTheFillRecordsWhenItFinished(t *testing.T) {
	database, _ := openFill(t)
	ctx := testwait.Context(t)
	version := pmdoc.DisplayTreeVersionNow()
	seedVersions(t, database, version-2, version-1, false)
	mustExec(t, database, previousFinishCursor, version-1)
	var before time.Time
	if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	RunOnce(ctx, database.Pool)
	requireVersions(t, database, map[int]int{version - 1: 1})
	var done, recorded bool
	var doneAt *time.Time
	if err := database.Pool.QueryRow(ctx, `select done, done_at from text_tree_rebuild where version = $1`,
		version-1).Scan(&done, &doneAt); err != nil || !done || doneAt != nil {
		t.Fatalf("previous release set done=%t and done_at=%v: %v; want done with no timestamp", done, doneAt, err)
	}
	if err := database.Pool.QueryRow(ctx, `select done, coalesce(done_at between $2 and now(), false)
		from text_tree_rebuild where version = $1`, version, before).Scan(&done, &recorded); err != nil || !done || !recorded {
		t.Fatalf("new fill set done=%t and a timestamp within the pass=%t: %v", done, recorded, err)
	}
}

func TestTheAgeBoundDeletesTheTreesStoredBeforeTheHorizonInBatches(t *testing.T) {
	database, _ := openFill(t)
	version := pmdoc.DisplayTreeVersionNow()
	seedVersions(t, database, version, version, true)
	withRetentionBatches(t, 7, 1024)
	watchTreeDeletes(t, database)
	mustExec(t, database, `
		insert into text_trees (sum, mode, version, tree, created_at)
		select int4send(100+i), 0, $1, case when i = 1 then decode(repeat('ab', 1500), 'hex') else '\x00' end,
			now() - interval '32 days'
		from generate_series(1, 20) i`, version)
	// After the first batch, insert a row behind its cursor that shares the
	// other rows' timestamp. The age step must finish the tie, then find this row.
	seed(t, database, `
		create function insert_tree_behind_cursor() returns trigger language plpgsql as $$
		begin
			insert into text_trees (sum, mode, version, tree, created_at)
			select int4send(100), mode, version, '\x00', created_at
			from deleted where sum = int4send(101);
			return null;
		end;
		$$;
		create trigger insert_tree_behind_cursor after delete on text_trees
		referencing old table as deleted for each statement execute function insert_tree_behind_cursor()`)
	RunOnce(testwait.Context(t), database.Pool)
	requireVersions(t, database, map[int]int{version: 1})
	batches := treeDeletes(t, database)
	var counts []int
	for _, batch := range batches {
		counts = append(counts, batch.rows)
	}
	if !slices.Equal(counts, []int{1, 7, 7, 5, 1}) || batches[0].bytes <= int64(retainBatchBytes) {
		t.Fatalf("age deletion statements = %+v, want the oversized row alone, then 7, 7, 5 and the one behind the cursor", batches)
	}
}

func TestTheFillStoresNoDocumentVersion(t *testing.T) {
	database, fill := openFill(t)
	seedOneOfEveryKind(t, database, "TEST")
	mustExec(t, database, `insert into artifact_versions (artifact_id, number, markdown)
		select id, 1, $1 from artifacts where slug = 'plan'`, versionMarkdown)
	RunOnce(testwait.Context(t), database.Pool)
	sum := pmdoc.TextSum(versionMarkdown)
	var held bool
	err := database.Pool.QueryRow(testwait.Context(t),
		`select exists (select from text_trees where sum = $1)`, sum[:]).Scan(&held)
	if err != nil {
		t.Fatalf("look for the document version's tree: %v", err)
	}
	if held {
		t.Error("the fill stored a document version's tree")
	}
	if _, held := storedTreeOf(t, fill, texttrees.ModeOfKind(kindComment), commentBody); !held {
		t.Error("the fill did not store the comment's tree")
	}
}

func TestTheFillStopsAtTheHorizonAndEndsDone(t *testing.T) {
	database, fill := openFill(t)
	bodies := seedBroadcasts(t, database, 3)
	ctx := testwait.Context(t)
	started := time.Now().Truncate(time.Microsecond)
	horizon := started.Add(-treeRetention)
	mustExec(t, database, `update broadcasts set created_at = $2 where body = $1`, bodies[1], horizon)
	mustExec(t, database, `update broadcasts set created_at = $2 where body = $1`, bodies[2], horizon.Add(-time.Microsecond))
	withFillBatch(t, 1)
	version := pmdoc.DisplayTreeVersionNow()
	done, err := fillVersion(ctx, fill, version, started, horizon)
	if err != nil || !done.finished || done.texts != 2 {
		t.Fatalf("fill at the horizon = %+v: %v; want the two recent texts and done", done, err)
	}
	for i, body := range bodies {
		if _, held := storedTreeOf(t, fill, texttrees.ModeOfKind(kindBroadcast), body); held != (i < 2) {
			t.Errorf("tree of %q held=%t, want %t", body, held, i < 2)
		}
	}
	requireDone(t, database, version)
}

func TestAFillDoneBeforeTheDeployIsNotRunAgain(t *testing.T) {
	database := openBeforeRule(t)
	ctx := testwait.Context(t)
	version := pmdoc.DisplayTreeVersionNow()
	seedBroadcasts(t, database, 2)
	seedVersions(t, database, version-1, version, true)
	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	RunOnce(ctx, database.Pool)
	requireVersions(t, database, map[int]int{})
	// Neither this release nor a rollback should refill a parser version already marked done.
	requireDone(t, database, version-1)
	requireDone(t, database, version)
}

func TestAFillPartWayAtTheDeployStartsAgain(t *testing.T) {
	database := openBeforeRule(t)
	ctx := testwait.Context(t)
	version := pmdoc.DisplayTreeVersionNow()
	older := seedOneOfEveryKind(t, database, "TEST")
	placeStoredKinds(t, database, 2)
	newer := seedOneOfEveryKind(t, database, "NEXT")
	stale := seedBroadcasts(t, database, 1)[0]
	mustExec(t, database, `update broadcasts set created_at = now() - interval '31 days' where body = $1`, stale)
	seedVersions(t, database, version-1, version, false)
	mustExec(t, database, previousFinishCursor, version-1)
	mustExec(t, database, `update text_tree_rebuild set through = now() - interval '1 day' where version = $1`, version)
	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	RunOnce(ctx, database.Pool)
	fill := fillPool(t, database)
	for _, row := range append(older, newer...) {
		if _, held := storedTreeOf(t, fill, row.Mode, row.Text); !held {
			t.Errorf("no tree for %q after restarting the interrupted fill", row.Text)
		}
	}
	if _, held := storedTreeOf(t, fill, texttrees.ModeOfKind(kindBroadcast), stale); held {
		t.Error("the restarted fill stored a text older than the horizon")
	}
	requireDone(t, database, version-1)
	requireDone(t, database, version)
}

func placeStoredKinds(t *testing.T, database *store.Store, days int) {
	t.Helper()
	for _, table := range []string{"comments", "messages", "broadcasts", "asks", "artifact_reviews", "check_results"} {
		mustExec(t, database, "update "+table+" set created_at = now() - make_interval(days => $1)", days)
	}
	mustExec(t, database, "update architecture_snapshots set imported_at = now() - make_interval(days => $1)", days)
}

func seedVersions(t *testing.T, database *store.Store, first, last int, done bool) {
	t.Helper()
	mustExec(t, database, `insert into text_tree_rebuild (version, through, done)
		select n, now(), $3 from generate_series($1::int, $2::int) n`, first, last, done)
	mustExec(t, database, `insert into text_trees (sum, mode, version, tree)
		select int4send(n), 0, n, '{}' from generate_series($1::int, $2::int) n`, first, last)
}

func requireVersions(t *testing.T, database *store.Store, want map[int]int) {
	t.Helper()
	if got := versionCounts(t, database); !maps.Equal(got, want) {
		t.Errorf("text_trees rows by version = %v, want %v", got, want)
	}
}

func requireCursors(t *testing.T, database *store.Store, want ...int) {
	t.Helper()
	rows, err := database.Pool.Query(testwait.Context(t), `select version from text_tree_rebuild order by version`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("cursors = %v: %v; want %v", got, err, want)
	}
}

func requireDone(t *testing.T, database *store.Store, version int) {
	t.Helper()
	var done bool
	if err := database.Pool.QueryRow(testwait.Context(t), previousReadCursor, version).Scan(new(time.Time), &done); err != nil || !done {
		t.Errorf("cursor %d done=%t: %v; want done", version, done, err)
	}
}

func withRetentionBatches(t *testing.T, rows, bytes int) {
	t.Helper()
	wasRows, wasBytes := retainBatch, retainBatchBytes
	retainBatch, retainBatchBytes = rows, bytes
	t.Cleanup(func() { retainBatch, retainBatchBytes = wasRows, wasBytes })
}

// watchTreeDeletes records each nonempty DELETE statement, including tree sizes before removal.
func watchTreeDeletes(t *testing.T, database *store.Store) {
	t.Helper()
	seed(t, database, `
		create table tree_deletes (id serial, rows integer, bytes bigint);
		create function record_tree_delete() returns trigger language plpgsql as $$
		begin
			insert into tree_deletes (rows, bytes)
			select count(*), sum(pg_column_size(tree)) from deleted having count(*) > 0;
			return null;
		end;
		$$;
		create trigger record_tree_delete after delete on text_trees
		referencing old table as deleted for each statement execute function record_tree_delete()`)
}

type treeDelete struct {
	rows  int
	bytes int64
}

func treeDeletes(t *testing.T, database *store.Store) []treeDelete {
	t.Helper()
	rows, err := database.Pool.Query(testwait.Context(t), `select rows, bytes from tree_deletes order by id`)
	if err != nil {
		t.Fatal(err)
	}
	batches, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (treeDelete, error) {
		var d treeDelete
		return d, row.Scan(&d.rows, &d.bytes)
	})
	if err != nil {
		t.Fatal(err)
	}
	return batches
}

// The shape of the corpus this change shipped against: 140,622 stored texts holding 5.8 GB of
// markdown, an average of 41.2 KB a text, most of them short and a few very long - an issue
// comment is a paragraph, a document version is the whole document and every version of it is a
// text of its own. The buckets below are a mix of that average and that skew: per thousand texts,
// 600 of a few hundred bytes, 250 of a few kilobytes, 100 of tens of kilobytes, 42 of hundreds
// and 8 of megabytes, which the generator writes as 42 KB a text, since it fills each bucket's
// size with whole sentences and stops just past it.
var corpusMix = []struct {
	texts int
	size  int
}{
	{texts: 600, size: 300},
	{texts: 250, size: 3 << 10},
	{texts: 100, size: 30 << 10},
	{texts: 42, size: 300 << 10},
	{texts: 8, size: 3 << 20},
}

// The real corpus the pass has to get through, from the census this change was specified against
// (sjawhar/legion#2712, INFRA-635).
const (
	corpusTexts = 140622
	corpusBytes = 5.8e9
	corpusBound = 24 * time.Hour
)

// The pass gets through the whole corpus well inside a day at two workers. What is measured is a
// pass over a seeded corpus of corpusMix's shape - every batch, every reading, every insert the
// real pass makes - and what is extrapolated from it is the time the same pass takes over
// 140,622 texts and 5.8 GB, by text and by byte, plus the candidate scans, which are the one cost
// that grows with the corpus rather than with the batch: each batch reads every kind's head and
// then the rows of its range, so the whole pass makes 2 * 140,622 / fillBatch such passes over
// the rows that hold stored texts.
//
// Seeding a corpus of 5.8 GB to measure the same rate would take an hour of a CI run and a disk
// to put it on; the rate per byte and per text is what the bound needs, and that is measured
// here.
func TestTheFillGetsThroughTheCorpusWellWithinADayAtTwoWorkers(t *testing.T) {
	ctx := context.Background()
	was := fillWorkers
	fillWorkers = 2
	t.Cleanup(func() { fillWorkers = was })
	database, fill := openFill(t)
	texts, bytes := seedCorpus(t, database)

	started := time.Now()
	done, err := fillNow(ctx, fill, pmdoc.DisplayTreeVersionNow())
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("fill the seeded corpus: %v", err)
	}
	if !done.finished || done.texts != texts {
		t.Fatalf("the pass took %d texts in %d batches and finished=%v, want %d and true",
			done.texts, done.batches, done.finished, texts)
	}

	// One round of every kind's head over the seeded corpus, which is the cost a batch pays
	// twice - once to choose its cut and once to take its range - however few texts it takes.
	scanned := time.Now()
	if _, err := headMoments(ctx, fill, scanned, scanned.Add(-treeRetention)); err != nil {
		t.Fatalf("time a candidate scan: %v", err)
	}
	scan := time.Since(scanned)

	byText := time.Duration(float64(elapsed) * corpusTexts / float64(texts))
	byByte := time.Duration(float64(elapsed) * corpusBytes / float64(bytes))
	scans := time.Duration(float64(scan)*corpusTexts/float64(texts)) * 2 * (corpusTexts/time.Duration(fillBatch) + 1)
	projected := max(byText, byByte) + scans

	rows, trees, total, relation := tableSize(t, database)
	if rows != texts {
		t.Errorf("the table holds %d trees, want one for each of the %d texts", rows, texts)
	}
	t.Logf("seeded %d texts, %d bytes of markdown; the pass stored them in %s with %d workers in %d batches",
		texts, bytes, elapsed.Round(time.Millisecond), fillWorkers, done.batches)
	t.Logf("measured rate: %.1f texts a second, %.2f MB of markdown a second",
		float64(texts)/elapsed.Seconds(), float64(bytes)/elapsed.Seconds()/(1<<20))
	t.Logf("text_trees after the pass: %d rows holding %d bytes of tree, %d bytes on disk in all, %d bytes of table",
		rows, trees, total, relation)
	t.Logf("extrapolated to %d texts and %.1f GB: %s by text, %s by byte, %s of candidate scans, %s in all",
		corpusTexts, corpusBytes/1e9, byText.Round(time.Second), byByte.Round(time.Second),
		scans.Round(time.Second), projected.Round(time.Second))
	if projected >= corpusBound {
		t.Errorf("the pass projects to %s over the whole corpus, want under %s", projected, corpusBound)
	}
}

// seedCorpus writes broadcasts of corpusMix's shape, newest first, and answers how many texts and
// how many bytes of markdown it wrote. They are written by direct SQL, which is what every text
// written before this table existed is: no row of text_trees comes with them.
//
// One round of the mix is a thousand texts and about 41 MB, which is what CI seeds. An operator
// measuring the whole corpus rather than its rate sets LEGION_FILL_CORPUS_ROUNDS: 140 rounds is
// 140,000 texts and about 5.8 GB, the corpus this change was specified against, and takes a disk
// and an hour that no CI run has (INFRA-635).
func seedCorpus(t *testing.T, database *store.Store) (texts, written int) {
	t.Helper()
	ctx := context.Background()
	// A fixed seed, so two runs of this test measure the same corpus.
	random := rand.New(rand.NewPCG(1, 2))
	second := 0
	rounds := corpusRounds(t)
	for round := 0; round < rounds; round++ {
		for _, bucket := range corpusMix {
			for taken := 0; taken < bucket.texts; taken += corpusSeedBatch {
				bodies := make([]string, 0, corpusSeedBatch)
				ages := make([]int32, 0, corpusSeedBatch)
				for range min(corpusSeedBatch, bucket.texts-taken) {
					bodies = append(bodies, markdownOfSize(random, bucket.size))
					second++
					ages = append(ages, int32(second))
				}
				if _, err := database.Pool.Exec(ctx, `
				insert into broadcasts (author, body, delivery, created_at)
				select '{"kind":"user","id":"alice"}', body, 'all', now() - make_interval(secs => age)
				  from unnest($1::text[], $2::int[]) as seeded (body, age)
			`, bodies, ages); err != nil {
					t.Fatalf("seed %d texts of %d bytes: %v", len(bodies), bucket.size, err)
				}
				for _, body := range bodies {
					written += len(body)
				}
				texts += len(bodies)
			}
		}
	}
	return texts, written
}

// corpusRounds is how many rounds of corpusMix seedCorpus writes: one, which is what CI measures
// the rate from, or what LEGION_FILL_CORPUS_ROUNDS names for an operator measuring a corpus of
// the real one's size. A value that is not a positive number fails the test rather than being
// read as one, so a mistyped run is never reported as the thousand-text run.
func corpusRounds(t *testing.T) int {
	t.Helper()
	written := os.Getenv("LEGION_FILL_CORPUS_ROUNDS")
	if written == "" {
		return 1
	}
	rounds, err := strconv.Atoi(written)
	if err != nil || rounds < 1 {
		t.Fatalf("LEGION_FILL_CORPUS_ROUNDS=%q, want a positive number of rounds of corpusMix", written)
	}
	return rounds
}

// corpusSeedBatch is how many texts one seeding statement carries: enough that the small buckets
// go in one statement each, few enough that the megabyte bucket does not build a statement of
// hundreds of megabytes.
const corpusSeedBatch = 8

// markdownOfSize is about size bytes of the markdown a stored text holds: paragraphs with the
// marks a comment carries, a heading every few of them, and a list. It is built from a word list
// and numbers that vary rather than one repeated phrase, so the parse it costs is the parse a
// real text costs and the trees it makes compress about as a real text's do.
func markdownOfSize(random *rand.Rand, size int) string {
	words := []string{
		"deploy", "migration", "index", "rolled", "pod", "answer", "release", "commit", "handed",
		"reviewer", "database", "connection", "cursor", "branch", "version", "document", "lease",
		"backfill", "compaction", "excerpt", "snapshot", "artifact", "broadcast", "question",
		"paragraph", "sentence", "statement", "transaction", "checkpoint", "listener", "queue",
		"schedule", "approval", "retention", "parser", "renderer", "attribute", "heading",
		"timestamp", "identifier", "fallback", "threshold", "allocation", "measurement",
	}
	word := func() string { return words[random.IntN(len(words))] }
	var text strings.Builder
	text.Grow(size + 64)
	for paragraph := 0; text.Len() < size; paragraph++ {
		switch paragraph % 7 {
		case 0:
			fmt.Fprintf(&text, "## %s %s %d\n\n", word(), word(), random.IntN(100000))
		case 3:
			for item := range 4 {
				fmt.Fprintf(&text, "%d. The %s of %d is **%s**.\n", item+1, word(), random.IntN(100000), word())
			}
			text.WriteString("\n")
		default:
			for sentence := 0; sentence < 6 && text.Len() < size; sentence++ {
				fmt.Fprintf(&text, "The %s of the %s is `%s-%d`, and [%s](https://example.test/%s/%d) is *%s*. ",
					word(), word(), word(), random.IntN(100000), word(), word(), random.IntN(100000), word())
			}
			text.WriteString("\n\n")
		}
	}
	return text.String()
}

// tableSize is what text_trees holds and what it costs: its rows, the bytes of tree in them
// before Postgres compresses any of it, everything the table owns on disk with its TOAST and its
// index, and the table's own heap.
func tableSize(t *testing.T, database *store.Store) (rows int, trees, total, relation int64) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*)::int, coalesce(sum(octet_length(tree)), 0),
		       pg_total_relation_size('text_trees'), pg_table_size('text_trees')
		  from text_trees
	`).Scan(&rows, &trees, &total, &relation); err != nil {
		t.Fatalf("read the table's size: %v", err)
	}
	return rows, trees, total, relation
}

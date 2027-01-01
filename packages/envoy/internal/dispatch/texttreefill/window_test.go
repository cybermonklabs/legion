package texttreefill

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

func ageEveryText(t *testing.T, database *store.Store, days int) {
	t.Helper()
	const aged = "%s = now() - make_interval(days => %d)"
	for _, table := range []string{"comments", "asks"} {
		facts.ExecItems(t, database.Pool, fmt.Sprintf("update %s set "+aged, table, "created_at", days))
	}
	for table, column := range map[string]string{
		"messages": "created_at", "broadcasts": "created_at",
		"artifact_versions": "created_at", "artifact_reviews": "created_at", "check_results": "created_at",
		"architecture_snapshots": "imported_at", "graph_nodes": "made_at",
	} {
		where := ""
		if table == "graph_nodes" {
			where = " where kind not in ('comment', 'ask')"
		}
		seed(t, database, fmt.Sprintf("update %s set "+aged+where, table, column, days))
	}
}

func TestTheFillStoresTheTextsOfTheLastThirtyDaysAndNoDocumentVersion(t *testing.T) {
	ctx := context.Background()
	database, fill := openFill(t)
	texts := seedOneOfEveryKind(t, database)
	for _, text := range seedNodeModelTexts(t, database) {
		texts = append(texts, text.text)
	}
	withFillBatch(t, 1)
	version := pmdoc.DisplayTreeVersionNow()
	countLeft := func() int64 {
		t.Helper()
		at, err := openCursor(ctx, fill, version)
		if err != nil {
			t.Fatalf("open the cursor: %v", err)
		}
		left, err := rowsLeft(ctx, fill, at)
		if err != nil {
			t.Fatalf("count the rows left: %v", err)
		}
		return left
	}

	ageEveryText(t, database, 31)
	if left := countLeft(); left != 0 {
		t.Errorf("before the pass over texts of 31 days %d rows are left, want none", left)
	}
	old, err := fillVersion(ctx, fill, version, unpaced())
	if err != nil || !old.finished {
		t.Fatalf("fill the texts of 31 days: finished=%v, %v", old.finished, err)
	}
	if stored := versionCounts(t, database)[version]; old.rows != 0 || old.texts != 0 || stored != 0 {
		t.Errorf("the pass over texts of 31 days took %d texts of %d rows and left %d trees, want none", old.texts, old.rows, stored)
	}

	ageEveryText(t, database, 29)
	seed(t, database, `delete from text_tree_rebuild`)
	left := countLeft()
	recent, err := fillVersion(ctx, fill, version, unpaced())
	if err != nil || !recent.finished {
		t.Fatalf("fill the texts of 29 days: finished=%v, %v", recent.finished, err)
	}
	if recent.rows == 0 || left != int64(recent.rows) {
		t.Errorf("before the pass over texts of 29 days %d rows were left, want the %d it then took", left, recent.rows)
	}
	for _, text := range texts {
		mode := pmdoc.DisplayLatest
		if slices.Contains(seededBodies, text) {
			mode = pmdoc.DisplayBody
		}
		if _, held := storedTreeOf(t, fill, mode, text); !held {
			t.Errorf("after the pass over texts of 29 days, %q has no stored tree", text)
		}
	}
	for _, mode := range []pmdoc.DisplayMode{pmdoc.DisplayLatest, pmdoc.DisplayVersion} {
		if _, held := storedTreeOf(t, fill, mode, versionMarkdown); held {
			t.Errorf("the pass over texts of 29 days stored a tree of the document version in mode %d", mode)
		}
	}
	if recent.texts != len(texts) {
		t.Errorf("the pass over texts of 29 days took %d texts, want the %d that are no document version", recent.texts, len(texts))
	}
}

func TestAPassGoesOnFromTheVersionsAnOlderBuildWasReading(t *testing.T) {
	ctx := context.Background()
	database, fill := openFill(t)
	seedOneOfEveryKind(t, database)
	version := pmdoc.DisplayTreeVersionNow()
	if _, err := database.Pool.Exec(ctx, `
		insert into text_tree_rebuild (version, through, kind, after_owner, after_id)
		values ($1, now(), 'version', '', 'ffffffff-ffff-4fff-bfff-ffffffffffff')
	`, version); err != nil {
		t.Fatalf("write the older build's cursor: %v", err)
	}

	at, err := openCursor(ctx, fill, version)
	if err != nil {
		t.Fatalf("open the cursor: %v", err)
	}
	left, err := rowsLeft(ctx, fill, at)
	if err != nil {
		t.Fatalf("count the rows left: %v", err)
	}
	done, err := fillVersion(ctx, fill, version, unpaced())
	if err != nil {
		t.Fatalf("go on from the older build's cursor: %v", err)
	}
	if !done.finished || done.rows != 3 || left != 3 {
		t.Errorf("the pass counted %d rows left, took %d and finished=%v, want the review, the result and the component, and true",
			left, done.rows, done.finished)
	}
	for text, want := range map[string]bool{
		reviewReason: true, resultObserved: true, componentProse: true, versionMarkdown: false, askQuestion: false,
	} {
		if _, held := storedTreeOf(t, fill, pmdoc.DisplayLatest, text); held != want {
			t.Errorf("after the pass %q has a stored tree: %v, want %v", text, held, want)
		}
	}
}

func TestTheWindowCountsFromTheStartOfThePass(t *testing.T) {
	ctx := context.Background()
	database, fill := openFill(t)
	texts := len(seedOneOfEveryKind(t, database)) + len(seedNodeModelTexts(t, database))
	ageEveryText(t, database, 31)
	version := pmdoc.DisplayTreeVersionNow()
	seed(t, database, fmt.Sprintf(`insert into text_tree_rebuild (version, through) values (%d, now() - interval '2 days')`, version))

	at, err := openCursor(ctx, fill, version)
	if err != nil {
		t.Fatalf("open the cursor: %v", err)
	}
	left, err := rowsLeft(ctx, fill, at)
	if err != nil {
		t.Fatalf("count the rows left: %v", err)
	}
	done, err := fillVersion(ctx, fill, version, unpaced())
	if err != nil || !done.finished {
		t.Fatalf("go on with the pass that started two days ago: finished=%v, %v", done.finished, err)
	}
	if done.texts != texts || left != int64(done.rows) {
		t.Errorf("a pass that started two days ago counted %d rows left and took %d texts of %d rows, want all %d texts, which were 29 days old when it started",
			left, done.texts, done.rows, texts)
	}
}

func TestABatchCountsTheOldRowsItReadsOverAllKindsTogether(t *testing.T) {
	database, fill := openFill(t)
	seedOneOfEveryKind(t, database)
	ageEveryText(t, database, 31)
	const seeded, limit = 8, 2
	withFillBatch(t, limit)

	done, err := fillVersion(context.Background(), fill, pmdoc.DisplayTreeVersionNow(), unpaced())
	if err != nil || !done.finished {
		t.Fatalf("fill the old texts: finished=%v, %v", done.finished, err)
	}
	if done.rows != 0 || done.batches != seeded/limit+1 {
		t.Errorf("the pass took %d rows in %d batches, want none of the %d old rows of seven kinds in %d batches of %d rows read",
			done.rows, done.batches, seeded, seeded/limit+1, limit)
	}
}

func TestEveryKindsReadCountsItsOldRowsAgainstItsLimit(t *testing.T) {
	database, fill := openFill(t)
	seedOneOfEveryKind(t, database)
	seedNodeModelTexts(t, database)
	ageEveryText(t, database, 31)
	for _, source := range treeSources {
		read, err := readSource(context.Background(), fill, source, cursor{through: time.Now(), kind: source.kind}, 1)
		if err != nil {
			t.Fatalf("read one old %s: %v", source.kind, err)
		}
		if read.walked != 1 || read.taken != 0 {
			t.Errorf("a read of one %s where every one is old walked %d rows and took %d, want 1 and 0: its age filter stands before its limit",
				source.kind, read.walked, read.taken)
		}
	}
}

func TestAPassGoesPastBatchesOfOldTextsToTheRecentOneBehindThem(t *testing.T) {
	ctx := context.Background()
	database, fill := openFill(t)
	const seeded = 6
	seedBroadcasts(t, database, seeded)
	seed(t, database, fmt.Sprintf(`
		update broadcasts set created_at = now() - interval '31 days'
		 where id in (select id from broadcasts order by id limit %d)`, seeded-1))
	var recent string
	if err := database.Pool.QueryRow(ctx, `select body from broadcasts order by id desc limit 1`).Scan(&recent); err != nil {
		t.Fatalf("read the recent broadcast: %v", err)
	}
	withFillBatch(t, 2)

	done, err := fillVersion(ctx, fill, pmdoc.DisplayTreeVersionNow(), unpaced())
	if err != nil || !done.finished {
		t.Fatalf("fill the seeded broadcasts: finished=%v, %v", done.finished, err)
	}
	if done.rows != 1 || done.batches != seeded/2+1 {
		t.Errorf("the pass took %d rows in %d batches, want the 1 recent in %d batches of 2 rows read", done.rows, done.batches, seeded/2+1)
	}
	if _, held := storedTreeOf(t, fill, pmdoc.DisplayBody, recent); !held {
		t.Errorf("the pass stored no tree of %q, the last in key order behind %d old broadcasts", recent, seeded-1)
	}
}

func TestABatchReadsNoMoreRowsThanItsLimitWhereMostAreOld(t *testing.T) {
	ctx := context.Background()
	database, fill := openFill(t)
	const old, limit = 20000, 100
	seed(t, database, fmt.Sprintf(`
		insert into broadcasts (author, body, delivery, created_at)
		select '{"kind":"user","id":"alice"}', 'Broadcast '||n, 'all',
		       now() - case when n <= %d then interval '31 days' else interval '1 day' end
		  from generate_series(1, %d) n`, old, old+20), `analyze broadcasts`)
	at, err := treeSourceAt(kindBroadcast)
	if err != nil {
		t.Fatal(err)
	}
	source := treeSources[at]
	requireShort := func(tb testing.TB, plan json.RawMessage) {
		tb.Helper()
		if handled := explaintest.RowsHandled(explaintest.Nodes(tb, plan)); handled > 3*limit {
			tb.Errorf("a batch of %d rows handles %v rows of the %d, want at most %d:\n%s",
				limit, handled, old+20, 3*limit, explaintest.Outline(tb, plan))
		}
	}
	plan := func(statement string, arguments ...any) json.RawMessage {
		return explaintest.AnalyzedPlanUnder(t, ctx, fill, statement, nil, arguments...)
	}
	filtered := plan(`select stored.id, stored.body from broadcasts stored
		where stored.created_at < $1 and stored.created_at >= $1 - interval '30 days' order by stored.id limit $2`, time.Now(), limit)
	explaintest.RequireControlFails(t, "a batch that takes its limit of recent rows", "the control",
		"a batch that reads its limit of rows from one that reads on until it has enough recent ones", filtered,
		func(tb testing.TB) { requireShort(tb, filtered) })
	requireShort(t, plan(source.firstQuery, time.Now(), limit))
	requireShort(t, plan(source.afterQuery, append(source.afterArgs(cursor{through: time.Now(), id: "00000000-0000-4000-8000-000000000000"}), limit)...))
}

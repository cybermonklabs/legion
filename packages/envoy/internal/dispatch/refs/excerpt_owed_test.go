package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const previousRecordStatement = `
	with e(kind, id, block_id, text) as (select * from unnest($3::text[], $4::text[], $5::text[], $6::text[])),
	document as (
		select true as recorded,
		       not exists (select 1 from reference_excerpt_freshness f where f.artifact_id = $1::text::uuid and f.version >= $2) as unchecked
	),
	cut as (
		select r.to_kind, r.to_id, e.block_id, e.text,
		       case when r.excerpt_version is not null then r.excerpt_text end as served_text,
		       case when r.excerpt_version is not null and r.excerpt_text is not null then coalesce(r.excerpt_block_id, '') end as served_block
		from refs r left join e on e.kind = r.to_kind and e.id = r.to_id
		where r.from_kind = 'artifact' and r.from_id = $1::text and (select recorded from document)
	),
	written as (
		update refs r
		set excerpt_version = $2, excerpt_block_id = c.block_id, excerpt_text = c.text
		from cut c
		where r.from_kind = 'artifact' and r.from_id = $1::text and r.to_kind = c.to_kind and r.to_id = c.to_id
		  and (r.excerpt_version is null
		       or (r.excerpt_version < $2 and (select unchecked from document)
		           and (r.excerpt_block_id, r.excerpt_text) is distinct from (c.block_id, c.text)))
		returning r.to_kind, r.to_id, c.served_block, c.served_text, r.excerpt_text as text_after,
		          case when r.excerpt_text is not null then coalesce(r.excerpt_block_id, '') end as block_after
	),
	checked as (
		insert into reference_excerpt_freshness as f (artifact_id, version)
		select $1::text::uuid, $2 from document where recorded and unchecked
		on conflict (artifact_id) do update set version = excluded.version where f.version < excluded.version
	)
	select w.to_kind, w.to_id from written w
	where (w.served_block, w.served_text) is distinct from (w.block_after, w.text_after)
	order by w.to_kind, w.to_id`

func previousQueueRecordExcerpts(b *store.WriteBatch, fromID string, version int, excerpts map[Target]model.GraphExcerpt) {
	kinds, ids, blockIDs, texts := mainExcerptColumns(excerpts)
	b.Queue("record reference excerpts of "+fromID+" as the release before does", previousRecordStatement, fromID, version, kinds, ids, blockIDs, texts)
}

const previousMarkStaleDocumentStatement = `
	with document as (
		select (select coalesce(max(v.number), 0) from artifact_versions v where v.artifact_id = $1::text::uuid) as latest,
		       (select f.version from reference_excerpt_freshness f where f.artifact_id = $1::text::uuid) as freshness
	),
	stale as (select latest from document where latest > coalesce(freshness, 0)),
	owed as (
		update refs r set excerpt_version = null
		where r.from_kind = 'artifact' and r.from_id = $1::text and r.excerpt_version < (select latest from stale)
		returning 1
	),
	checked as (
		insert into reference_excerpt_freshness as f (artifact_id, version)
		select $1::text::uuid, latest from stale
		on conflict (artifact_id) do update set version = excluded.version where f.version < excluded.version
	)
	select count(*) from owed`

func oweVersion(t *testing.T, tx pgx.Tx, document string, number int, cut cutText, byRow bool) int64 {
	t.Helper()
	return writeVersion(t, tx, document, number, cut, func(b *store.WriteBatch) {
		OweExcerpts(b, document, number)
		if byRow {
			ClearExcerpts(b, document)
		}
	})
}

func owedVersionOf(t *testing.T, q store.Queryer, document string) int {
	t.Helper()
	var version int
	if err := q.QueryRow(context.Background(), `
		select coalesce(max(version), 0) from reference_excerpt_owed where artifact_id = $1::uuid
	`, document).Scan(&version); err != nil {
		t.Fatalf("read the owed row of %s: %v", document, err)
	}
	return version
}

func writeOwedRow(t *testing.T, q Execer, document string, version int) {
	t.Helper()
	if _, err := q.Exec(context.Background(), `
		insert into reference_excerpt_owed (artifact_id, version) values ($1::uuid, $2)
	`, document, version); err != nil {
		t.Fatalf("write the owed row of %s at version %d: %v", document, version, err)
	}
}

func servedBy(t *testing.T, q store.Queryer, mains bool, document string, targets []string) map[string]string {
	t.Helper()
	served := make(map[string]string, len(targets))
	for _, target := range targets {
		served[target] = ""
		if excerpt, ok := storedExcerptsOf(t, q, mains, target)[document]; ok {
			served[target] = excerpt.BlockID + ": " + excerpt.Text
		}
	}
	return served
}

func cutAnswers(cut cutText, targets []string) map[string]string {
	answers := make(map[string]string, len(targets))
	for _, target := range targets {
		answers[target] = ""
		if excerpt, ok := cut.excerpts[Target{Kind: "issue", ID: target}]; ok {
			answers[target] = excerpt.BlockID + ": " + excerpt.Text
		}
	}
	return answers
}

func driftOf(t *testing.T, q store.Queryer, limit int, at *time.Time) []ExcerptDrift {
	t.Helper()
	drifted, err := DriftedExcerptsAt(context.Background(), q, limit, at)
	if err != nil {
		t.Fatalf("list the drift at %v: %v", at, err)
	}
	return drifted
}

func TestALargeVersionOwesItsDocumentInOneRowAndItsPassWritesOnlyTheChangedRows(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const mentions = 50
	var measured, rolled string
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		createReferenceProject(t, tx, "CORE")
		measured, _ = createReferenceArtifact(t, tx, "", "CORE", "measured")
		rolled, _ = createReferenceArtifact(t, tx, "", "CORE", "rolled")
	})
	targets := make([]string, mentions)
	for i := range targets {
		targets[i] = fmt.Sprintf("CORE-%d", i+1)
	}
	first := cutOf(largeParts(citingParts(mentions, nil, "A paragraph that cites nothing."), 2001), "")
	if first.blocks != 2001 || len(first.excerpts) != mentions {
		t.Fatalf("version 1 holds %d blocks and cuts %d excerpts, want 2001 and %d", first.blocks, len(first.excerpts), mentions)
	}
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		for _, document := range []string{measured, rolled} {
			writeVersion(t, tx, document, 1, first, func(b *store.WriteBatch) { QueueRecordExcerpts(b, document, 1, first.excerpts) })
		}
	})
	answersAlike := func(step string) map[string]string {
		t.Helper()
		ours, roll := servedBy(t, database.Pool, false, measured, targets), servedBy(t, database.Pool, false, rolled, targets)
		if !maps.Equal(ours, roll) {
			t.Errorf("after %s the two documents are answered apart: measured %v, rolled %v", step, ours, roll)
		}
		return ours
	}
	if got, want := answersAlike("version 1"), cutAnswers(first, targets); !maps.Equal(got, want) {
		t.Fatalf("after version 1 the route answers %v, want version 1's cut %v", got, want)
	}

	unchanged := cutOf(largeParts(citingParts(mentions, nil, "A paragraph that cites nothing, edited."), 2001), "")
	rewritten := cutOf(largeParts(citingParts(mentions, map[int]string{7: "Paragraph 7, rewritten, cites dispatch://CORE-7."},
		"A paragraph that cites nothing, edited."), 2001), "")
	reconciliation := func(tx pgx.Tx, document string, number int, cut cutText) int64 {
		return refsUpdatesOf(t, tx, func() {
			if _, err := RecordExcerpts(ctx, tx, document, number, cut.excerpts); err != nil {
				t.Fatalf("record version %d of %s: %v", number, document, err)
			}
		})
	}
	blockIndexPass := func(tx pgx.Tx, document string, number int, cut cutText) int64 {
		return writePhase(t, tx, fmt.Sprintf("record version %d of %s as the block-index pass does", number, document), func(b *store.WriteBatch) {
			QueueRecordExcerpts(b, document, number, cut.excerpts)
		})
	}
	for _, step := range []struct {
		name           string
		number         int
		cut            cutText
		changed        []string
		blockPassFirst bool
	}{
		{"version 2, which changes no excerpt", 2, unchanged, nil, false},
		{"version 3, which rewrites the block of CORE-7", 3, rewritten, []string{"CORE-7"}, true},
	} {
		before := documentRows(t, database.Pool, measured)
		woken := owedWakes(t, database)
		var updates, rolledUpdates int64
		writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) { updates = oweVersion(t, tx, measured, step.number, step.cut, false) })
		if !woken() {
			t.Errorf("%s committed and dispatch_excerpts_owed was not notified: the reconciliation sleeps while the document is owed", step.name)
		}
		writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) { rolledUpdates = oweVersion(t, tx, rolled, step.number, step.cut, true) })
		if updates != 0 {
			t.Errorf("%s updated %d rows of refs; want none: it owes the document in one row", step.name, updates)
		}
		requireUntouched(t, step.name, before, documentRows(t, database.Pool, measured))
		if owed := owedVersionOf(t, database.Pool, measured); owed != step.number {
			t.Errorf("after %s the owed row of measured holds %d, want %d", step.name, owed, step.number)
		}
		requireFreshness(t, database.Pool, step.name, measured, step.number-1)
		if rolledUpdates != mentions {
			t.Errorf("%s beside a process of the release before updated %d rows of refs; want each of its %d mentions set null, as that release does", step.name, rolledUpdates, mentions)
		}
		for target, row := range documentRows(t, database.Pool, rolled) {
			if row.excerpt.version != 0 {
				t.Errorf("after %s beside a process of the release before the mention of %s holds %+v; want it owed", step.name, target, row.excerpt)
			}
		}
		for target, answer := range answersAlike(step.name + ", before its pass") {
			if answer != "" {
				t.Errorf("after %s, before its pass, %s is answered with %q; want the document's name", step.name, target, answer)
			}
		}
		drifted := driftOf(t, database.Pool, 20, nil)
		want := []ExcerptDrift{{FromID: measured, Version: step.number}, {FromID: rolled, Version: step.number}}
		slices.SortFunc(want, func(a, b ExcerptDrift) int { return strings.Compare(a.FromID, b.FromID) })
		if !slices.Equal(drifted, want) {
			t.Errorf("after %s the drift lists %+v, want both documents at version %d", step.name, drifted, step.number)
		}

		passes := []struct {
			name string
			step func(tx pgx.Tx, document string, number int, cut cutText) int64
		}{{"the reconciliation's record", reconciliation}, {"the block-index pass", blockIndexPass}}
		if step.blockPassFirst {
			slices.Reverse(passes)
		}
		before = documentRows(t, database.Pool, measured)
		var passUpdates, rolledPassUpdates int64
		for _, pass := range passes {
			writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) { passUpdates += pass.step(tx, measured, step.number, step.cut) })
			writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) { rolledPassUpdates += pass.step(tx, rolled, step.number, step.cut) })
		}
		if passUpdates != int64(len(step.changed)) {
			t.Errorf("the pass of %s updated %d rows of refs; want %d, each row whose excerpt changed once", step.name, passUpdates, len(step.changed))
		}
		after := documentRows(t, database.Pool, measured)
		requireUntouched(t, "the pass of "+step.name, before, after, step.changed...)
		for _, target := range step.changed {
			if got, want := after[target], stamped(step.number, step.cut.excerpts[Target{Kind: "issue", ID: target}]); got.xmin == before[target].xmin || got.excerpt != want {
				t.Errorf("after the pass of %s the mention of %s is %s holding %+v; want it written, holding %+v", step.name, target, got, got.excerpt, want)
			}
		}
		if rolledPassUpdates != mentions {
			t.Errorf("the pass of %s beside a process of the release before updated %d rows of refs; want each of its %d owed mentions once", step.name, rolledPassUpdates, mentions)
		}
		requireFreshness(t, database.Pool, "the pass of "+step.name, measured, step.number)
		for _, document := range []string{measured, rolled} {
			if owed := owedVersionOf(t, database.Pool, document); owed != 0 {
				t.Errorf("after the pass of %s the owed row of %s holds %d; want none", step.name, document, owed)
			}
		}
		if got, want := answersAlike("the pass of "+step.name), cutAnswers(step.cut, targets); !maps.Equal(got, want) {
			t.Errorf("after the pass of %s the route answers %v, want the version's cut %v", step.name, got, want)
		}
		if drifted := driftOf(t, database.Pool, 20, nil); len(drifted) != 0 {
			t.Errorf("after the pass of %s the drift lists %+v, want none", step.name, drifted)
		}
	}
}

func TestAnOwedDocumentIsReadAsOwedUntilARecordOfEitherBuildEndsIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	owedRow := func(target string) excerptRow { return excerptRow{target, stampedExcerpt{}} }
	var (
		nullRow    = markedDocument{id: markedID(1), state: excerptState{latest: 2, freshness: 2, rows: []excerptRow{owedRow("CORE-1")}}}
		ours       = markedDocument{id: markedID(2), state: excerptState{latest: 2, freshness: 1, rows: []excerptRow{cutRow(1, "CORE-1")}}}
		both       = markedDocument{id: markedID(3), state: excerptState{latest: 2, freshness: 1, rows: []excerptRow{owedRow("CORE-1"), cutRow(1, "CORE-2")}}}
		previous   = markedDocument{id: markedID(4), issue: "CORE-50", state: excerptState{latest: 2, freshness: 1, rows: []excerptRow{cutRow(1, "CORE-1")}}}
		noMention  = markedDocument{id: markedID(5), state: excerptState{latest: 2, freshness: 1}}
		gone       = markedDocument{id: markedID(6)}
		settledRow = markedDocument{id: markedID(7), state: excerptState{latest: 2, freshness: 2, rows: []excerptRow{cutRow(1, "CORE-1")}}}
		rollback   = markedDocument{id: markedID(8), state: excerptState{latest: 2, freshness: 1, rows: []excerptRow{cutRow(1, "CORE-3")}}}
	)
	createMarkingProject(t, database)
	writeMarkedDocuments(t, database, nullRow, ours, both, previous, noMention, gone, settledRow, rollback)
	for _, document := range []markedDocument{ours, both, previous, noMention, gone, settledRow, rollback} {
		writeOwedRow(t, database.Pool, document.id, 2)
	}
<<<<<<< 05a4f6ee
	if _, err := database.Pool.Exec(ctx, `delete from artifacts where id = $1::uuid`, gone.id); err != nil {
		t.Fatalf("delete the owed document %s: %v", gone.id, err)
	}
||||||| d853902591c6066fe414bd7f2036c97f2a665487
=======
	if _, err := database.Pool.Exec(ctx, `delete from artifacts where id = $1::uuid`, gone.id); err != nil {
		t.Fatalf("delete the document %s: %v", gone.id, err)
	}
	if owed := owedVersionOf(t, database.Pool, gone.id); owed != 2 {
		t.Fatalf("after deleting %s its owed row holds %d, want 2", gone.id, owed)
	}
>>>>>>> origin/legion/i19-e812

	served := func(mains bool, target string) []string {
		t.Helper()
		return slices.Sorted(maps.Keys(storedExcerptsOf(t, database.Pool, mains, target)))
	}
	if got := served(false, "CORE-1"); !slices.Equal(got, []string{settledRow.id}) {
		t.Errorf("StoredExcerpts serves CORE-1 for %v, want only the document whose owed row is at its freshness (%s)", got, settledRow.id)
	}
	if got := served(false, "CORE-2"); len(got) != 0 {
		t.Errorf("StoredExcerpts serves CORE-2 for %v, a stamped row of a document owed whole; want none", got)
	}
	if got := served(true, "CORE-1"); !slices.Equal(got, []string{ours.id, previous.id, settledRow.id}) {
		t.Errorf("the release before's read serves CORE-1 for %v, want each stamped row (%s, %s, %s): it reads no owed row, which is why a version owes the rows too while it lives",
			got, ours.id, previous.id, settledRow.id)
	}

	listed := []ExcerptDrift{{FromID: nullRow.id, Version: 2}, {FromID: ours.id, Version: 2}, {FromID: both.id, Version: 2}, {FromID: previous.id, Version: 2}, {FromID: rollback.id, Version: 2}}
	if got := driftOf(t, database.Pool, 20, nil); !slices.Equal(got, listed) {
		t.Errorf("the drift lists %+v, want %+v: the documents that hold a null row or are owed whole and hold a mention, each once, in id order", got, listed)
	}
	for _, limit := range []int{2, 3} {
		if got := driftOf(t, database.Pool, limit, nil); !slices.Equal(got, listed[:limit]) {
			t.Errorf("the drift at a limit of %d lists %+v, want %+v", limit, got, listed[:limit])
		}
	}

	at := time.Date(2026, time.December, 5, 12, 0, 0, 0, time.UTC)
	const base, ceiling = time.Minute, time.Hour
	for _, document := range []struct {
		id      string
		version int
	}{{ours.id, 2}, {noMention.id, 2}, {gone.id, 0}} {
		if err := DeferExcerptsAt(ctx, database.Pool, document.id, document.version, base, ceiling, &at); err != nil {
			t.Fatalf("defer %s: %v", document.id, err)
		}
	}
	var due time.Time
	if err := database.Pool.QueryRow(ctx, `select next_attempt_at from reference_excerpt_backoff where artifact_id = $1::uuid`, ours.id).Scan(&due); err != nil {
		t.Fatalf("read the backoff of %s: %v", ours.id, err)
	}
	notDue := []ExcerptDrift{listed[0], listed[2], listed[3], listed[4]}
	if got := driftOf(t, database.Pool, 20, &at); !slices.Equal(got, notDue) {
		t.Errorf("the drift while %s waits out its backoff lists %+v, want %+v", ours.id, got, notDue)
	}
	if wait, owed, err := NextExcerptRetryAt(ctx, database.Pool, &at); err != nil || !owed || wait != due.Sub(at) {
		t.Errorf("the next retry from %v = %v (owed %t), %v; want owed, %v, the wait to the owed document's retry", at, wait, owed, err, due.Sub(at))
	}
	backoffs := func() []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select artifact_id::text from reference_excerpt_backoff order by 1`)
		if err != nil {
			t.Fatalf("read the backoff rows: %v", err)
		}
		left, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the backoff rows: %v", err)
		}
		return left
	}
	if left := backoffs(); !slices.Equal(left, []string{ours.id}) {
		t.Errorf("after the retry read the backoff rows are of %v, want the owed document's alone (%s): those of documents that hold no mention owe nothing", left, ours.id)
	}

	recorded := map[Target]model.GraphExcerpt{{Kind: "issue", ID: "CORE-1"}: {BlockID: "b-CORE-1", Text: "the cut of CORE-1, recorded"}}
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		if _, err := RecordExcerpts(ctx, tx, ours.id, 2, recorded); err != nil {
			t.Fatalf("record version 2 of %s: %v", ours.id, err)
		}
		writePhase(t, tx, "record version 2 of "+previous.id+" as the release before does", func(b *store.WriteBatch) {
			previousQueueRecordExcerpts(b, previous.id, 2, recorded)
		})
	})
	if owed := owedVersionOf(t, database.Pool, ours.id); owed != 0 {
		t.Errorf("after this build's record the owed row of %s holds %d, want none", ours.id, owed)
	}
	if owed := owedVersionOf(t, database.Pool, previous.id); owed != 2 {
		t.Errorf("after the release before's record the owed row of %s holds %d, want 2: that release deletes no owed row", previous.id, owed)
	}
	requireFreshness(t, database.Pool, "the release before's record", previous.id, 2)
	if got := served(false, "CORE-1"); !slices.Equal(got, []string{ours.id, previous.id, settledRow.id}) {
		t.Errorf("after the records StoredExcerpts serves CORE-1 for %v, want %s and %s as well as %s", got, ours.id, previous.id, settledRow.id)
	}
	afterDue := due.Add(time.Second)
	recordedListed := []ExcerptDrift{listed[0], listed[2], listed[4]}
	if got := driftOf(t, database.Pool, 20, &afterDue); !slices.Equal(got, recordedListed) {
		t.Errorf("after the records the drift lists %+v, want %+v", got, recordedListed)
	}
	if wait, owed, err := NextExcerptRetryAt(ctx, database.Pool, &at); err != nil || owed || wait != 0 {
		t.Errorf("after the records the next retry = %v (owed %t), %v; want none", wait, owed, err)
	}
	if left := backoffs(); len(left) != 0 {
		t.Errorf("after the records the backoff rows are of %v, want none: the recorded document owes nothing", left)
	}

	if got := servedBy(t, database.Pool, true, rollback.id, []string{"CORE-3"}); got["CORE-3"] == "" {
		t.Errorf("before its marking the release before serves %s nothing of CORE-3; want the stamped excerpt it serves until its first pass", rollback.id)
	}
	var marked int64
	if err := database.Pool.QueryRow(ctx, previousMarkStaleDocumentStatement, rollback.id).Scan(&marked); err != nil || marked != 1 {
		t.Fatalf("the release before's marking of %s owed %d rows, %v; want its one stamped row", rollback.id, marked, err)
	}
	for name, mains := range map[string]bool{"this build": false, "the release before": true} {
		if got := servedBy(t, database.Pool, mains, rollback.id, []string{"CORE-3"}); got["CORE-3"] != "" {
			t.Errorf("after the release before's marking %s serves %s's CORE-3 as %q; want the document's name", name, rollback.id, got["CORE-3"])
		}
	}
	if got := driftOf(t, database.Pool, 20, &afterDue); !slices.ContainsFunc(got, func(d ExcerptDrift) bool { return d.FromID == rollback.id && d.Version == 2 }) {
		t.Errorf("after the release before's marking the drift lists %+v, want %s at version 2", got, rollback.id)
	}

	if _, err := sweepOrphans(ctx, database.Pool); err != nil {
		t.Fatalf("sweep the orphans: %v", err)
	}
	if owed := owedVersionOf(t, database.Pool, gone.id); owed != 0 {
		t.Errorf("after the orphan sweep the owed row of the gone document %s holds %d, want none", gone.id, owed)
	}
	if owed := owedVersionOf(t, database.Pool, noMention.id); owed != 2 {
		t.Errorf("after the orphan sweep the owed row of %s, whose document stands, holds %d, want 2", noMention.id, owed)
	}
}

func TestMarkStaleExcerptsLeavesADocumentOwedWholeAsItIs(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	var (
		owedWhole = markedDocument{id: markedID(1), state: excerptState{latest: 2, freshness: 1, rows: []excerptRow{cutRow(1, "CORE-1"), cutRow(1, "CORE-2")}}}
		owedBelow = markedDocument{id: markedID(2), state: excerptState{latest: 3, freshness: 1, rows: []excerptRow{cutRow(1, "CORE-1")}}}
		behind    = markedDocument{id: markedID(3), state: excerptState{latest: 2, freshness: 1, rows: []excerptRow{cutRow(1, "CORE-1")}}}
	)
	createMarkingProject(t, database)
	writeMarkedDocuments(t, database, owedWhole, owedBelow, behind)
	writeOwedRow(t, database.Pool, owedWhole.id, 2)
	writeOwedRow(t, database.Pool, owedBelow.id, 2)

	refsBefore, freshBefore := documentRows(t, database.Pool, owedWhole.id), freshnessRows(t, database.Pool)
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		var marked int64
		if err := tx.QueryRow(ctx, markStaleDocumentStatement, owedWhole.id).Scan(&marked); err != nil || marked != 0 {
			t.Fatalf("the marking's statement of the document owed whole owed %d rows, %v; want none", marked, err)
		}
	})
	requireUntouched(t, "the marking's statement of the document owed whole", refsBefore, documentRows(t, database.Pool, owedWhole.id))

	count, err := MarkStaleExcerpts(ctx, database.Pool)
	if err != nil {
		t.Fatalf("mark stale excerpts: %v", err)
	}
	if count != 2 {
		t.Errorf("the marking owed %d mentions, want 2: one of the document whose owed row is below its latest version and one of the document with none", count)
	}
	requireUntouched(t, "the marking", refsBefore, documentRows(t, database.Pool, owedWhole.id))
	if fresh := freshnessRows(t, database.Pool); fresh[owedWhole.id] != freshBefore[owedWhole.id] {
		t.Errorf("the marking wrote the freshness of the document owed whole: it held %s and holds %s", freshBefore[owedWhole.id], fresh[owedWhole.id])
	}
	if owed := owedVersionOf(t, database.Pool, owedWhole.id); owed != 2 {
		t.Errorf("after the marking the owed row of the document owed whole holds %d, want 2", owed)
	}
	for _, document := range []markedDocument{owedBelow, behind} {
		requireFreshness(t, database.Pool, "the marking", document.id, document.state.freshness)
		for target, row := range documentRows(t, database.Pool, document.id) {
			if row.excerpt.version != 0 {
				t.Errorf("after the marking the mention of %s in %s holds %+v; want it owed", target, document.id, row.excerpt)
			}
		}
	}
	if got := servedBy(t, database.Pool, false, owedWhole.id, []string{"CORE-1", "CORE-2"}); got["CORE-1"] != "" || got["CORE-2"] != "" {
		t.Errorf("after the marking the document owed whole is answered with %v; want the document's name", got)
	}
	want := []ExcerptDrift{{FromID: owedWhole.id, Version: 2}, {FromID: owedBelow.id, Version: 3}, {FromID: behind.id, Version: 2}}
	if got := driftOf(t, database.Pool, 20, nil); !slices.Equal(got, want) {
		t.Errorf("after the marking the drift lists %+v, want %+v", got, want)
	}
	if again, err := MarkStaleExcerpts(ctx, database.Pool); err != nil || again != 0 {
		t.Errorf("a second marking owed %d mentions, %v; want none", again, err)
	}
}

func requireDriftReadThroughKeys(t testing.TB, subject string, plan json.RawMessage) {
	t.Helper()
	readOwed, readDrift := false, false
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Type == "Bitmap Heap Scan" {
			continue
		}
		_, refsIndex := refsIndexes[node.Index]
		switch {
		case node.Relation == "reference_excerpt_owed" || node.Index == "reference_excerpt_owed_pkey":
			readOwed = true
		case node.Relation == "reference_excerpt_freshness" || node.Index == "reference_excerpt_freshness_pkey":
			if node.IndexCond == "" {
				t.Errorf("%s reads reference_excerpt_freshness by %s, which no index condition keys:\n%s", subject, node, explaintest.Outline(t, plan))
			}
		case node.Relation != "refs" && !refsIndex:
		case node.Index == "refs_excerpt_drift":
			readDrift = true
		case node.Index != "refs_pkey" || !strings.Contains(node.IndexCond, "from_id"):
			t.Errorf("%s reads refs by %s (index condition %q), neither the walk of refs_excerpt_drift nor a probe of refs_pkey's key on from_kind and from_id:\n%s",
				subject, node, node.IndexCond, explaintest.Outline(t, plan))
		}
	}
	if !readOwed || !readDrift {
		t.Errorf("%s reads the owed rows %t and refs_excerpt_drift %t, so the check proves nothing:\n%s", subject, readOwed, readDrift, explaintest.Outline(t, plan))
	}
	requireRetirementsReadThroughKey(t, subject, plan)
}

func requireRetirementsReadThroughKey(t testing.TB, subject string, plan json.RawMessage) {
	t.Helper()
	read := false
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Type == "Bitmap Heap Scan" || node.Relation != "artifact_retirements" && node.Index != "artifact_retirements_pkey" {
			continue
		}
		read = true
		if node.Index != "artifact_retirements_pkey" || !strings.Contains(node.IndexCond, "artifact_id") {
			t.Errorf("%s reads artifact_retirements by %s (index condition %q), not a probe of artifact_retirements_pkey's key on artifact_id:\n%s",
				subject, node, node.IndexCond, explaintest.Outline(t, plan))
		}
	}
	if !read {
		t.Errorf("%s reads no artifact_retirements, so the check proves nothing:\n%s", subject, explaintest.Outline(t, plan))
	}
}

func TestTheDriftQueryReadsTheOwedRowsAndRefsThroughAnIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	createMarkingProject(t, database)
	nullRow := markedDocument{id: markedID(1), state: excerptState{latest: 1, rows: []excerptRow{{"CORE-1", stampedExcerpt{}}}}}
	owedWhole := markedDocument{id: markedID(2), state: excerptState{latest: 2, freshness: 1, rows: []excerptRow{{"CORE-1", stampedExcerpt{version: 1, block: "b1", text: "cut one"}}}}}
	retired := markedDocument{id: markedID(3), state: excerptState{latest: 2, freshness: 1, rows: []excerptRow{
		{"CORE-1", stampedExcerpt{}}, {"CORE-2", stampedExcerpt{version: 1, block: "b2", text: "cut two"}},
	}}}
	writeMarkedDocuments(t, database, nullRow, owedWhole, retired)
	writeOwedRow(t, database.Pool, owedWhole.id, 2)
	writeOwedRow(t, database.Pool, retired.id, 2)
	if _, err := database.Pool.Exec(ctx, `insert into artifact_retirements (artifact_id) values ($1::uuid)`, retired.id); err != nil {
		t.Fatalf("retire the document %s: %v", retired.id, err)
	}
	at := time.Date(2026, time.December, 5, 12, 0, 0, 0, time.UTC)
	failed := at.Add(-time.Hour)
	for _, document := range []markedDocument{nullRow, owedWhole, retired} {
		if err := DeferExcerptsAt(ctx, database.Pool, document.id, document.state.latest, time.Minute, time.Hour, &failed); err != nil {
			t.Fatalf("defer %s: %v", document.id, err)
		}
	}
	listed := []ExcerptDrift{{FromID: nullRow.id, Version: 1, BackedOff: true}, {FromID: owedWhole.id, Version: 2, BackedOff: true}}
	if got := driftOf(t, database.Pool, 20, &at); !slices.Equal(got, listed) {
		t.Fatalf("the fixture's drift lists %+v, want %+v: both documents that owe, and not the retired one", got, listed)
	}
	const seqScansOff = "set local enable_seqscan = off"
	requireDriftReadThroughKeys(t, "the drift query under bound values", explaintest.AnalyzedPlanUnder(t, ctx, database.Pool,
		driftedExcerptsAtQuery, []string{seqScansOff}, 20, nil))
	requireRetirementsReadThroughKey(t, "the retry read under no value", explaintest.AnalyzedPlanUnder(t, ctx, database.Pool,
		nextExcerptRetryQuery, []string{seqScansOff}))
	requireRetirementsReadThroughKey(t, "the retry read of a wait under bound values", explaintest.AnalyzedPlanUnder(t, ctx, database.Pool,
		nextExcerptRetryAtQuery, []string{seqScansOff}, at))
	walkStart, walkBatch := "'"+staleExcerptsWalkStart+"'", fmt.Sprint(staleExcerptsBatch)
	requireRetirementsReadThroughKey(t, "the walk of stale documents under bound values", explaintest.AnalyzedPlanUnder(t, ctx, database.Pool,
		staleExcerptDocumentsQuery, []string{seqScansOff}, staleExcerptsWalkStart, staleExcerptsBatch))
	requireRetirementsReadThroughKey(t, "a document's marking under bound values", explaintest.AnalyzedPlanUnder(t, ctx, database.Pool,
		markStaleDocumentStatement, []string{seqScansOff}, retired.id))
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer connection.Release()
	requireDriftReadThroughKeys(t, "the drift query, its generic plan", explaintest.GenericPlan(t, ctx, connection,
		"drifted_excerpts_at", driftedExcerptsAtQuery, []string{"bigint", "timestamptz"}, []string{"20", "null"}, seqScansOff))
	requireRetirementsReadThroughKey(t, "the retry read of a wait, its generic plan", explaintest.GenericPlan(t, ctx, connection,
		"next_excerpt_retry_at", nextExcerptRetryAtQuery, []string{"timestamptz"}, []string{"null"}, seqScansOff))
	requireRetirementsReadThroughKey(t, "the walk of stale documents, its generic plan", explaintest.GenericPlan(t, ctx, connection,
		"stale_excerpt_documents", staleExcerptDocumentsQuery, []string{"uuid", "bigint"}, []string{walkStart, walkBatch}, seqScansOff))
	requireRetirementsReadThroughKey(t, "a document's marking, its generic plan", explaintest.GenericPlan(t, ctx, connection,
		"mark_stale_document", markStaleDocumentStatement, []string{"text"}, []string{"'" + retired.id + "'"}, seqScansOff))

	probe := documentHoldsMention("o.artifact_id")
	if !strings.Contains(driftedExcerptsAtQuery, probe) {
		t.Fatalf("the drift query holds no probe of a mention as %q, so the control cannot replace it:\n%s", probe, driftedExcerptsAtQuery)
	}
	unkeyed := `(select 1 from refs m where m.from_kind || '/' || m.from_id = 'artifact/' || o.artifact_id::text limit 1) is not null`
	control := explaintest.GenericPlan(t, ctx, connection, "drifted_excerpts_at_unkeyed", strings.Replace(driftedExcerptsAtQuery, probe, unkeyed, 1),
		[]string{"bigint", "timestamptz"}, []string{"20", "null"}, seqScansOff)
	explaintest.RequireControlFails(t, "the drift query whose owed arm probes a mention by no key", "a control",
		"a probe of refs_pkey for each owed document's mention from a read of refs with no index condition", control,
		func(tb testing.TB) { requireDriftReadThroughKeys(tb, "the control", control) })

	unkeyedRetired := func(id string) string {
		return `(select 1 from artifact_retirements x where x.artifact_id::text = ` + id + `::text limit 1) is not null`
	}
	for _, statement := range []struct {
		subject, name, sql, id string
		probes                 int
		parameters, literals   []string
		check                  func(testing.TB, string, json.RawMessage)
	}{
		{"the drift query", "drifted_excerpts_at_retired_unkeyed", driftedExcerptsAtQuery, "owing.from_id::uuid", 1,
			[]string{"bigint", "timestamptz"}, []string{"20", "null"}, requireDriftReadThroughKeys},
		{"the retry read of a wait", "next_excerpt_retry_at_retired_unkeyed", nextExcerptRetryAtQuery, "b.artifact_id", 2,
			[]string{"timestamptz"}, []string{"null"}, requireRetirementsReadThroughKey},
		{"the walk of stale documents", "stale_excerpt_documents_retired_unkeyed", staleExcerptDocumentsQuery, "a.id", 1,
			[]string{"uuid", "bigint"}, []string{walkStart, walkBatch}, requireRetirementsReadThroughKey},
		{"a document's marking", "mark_stale_document_retired_unkeyed", markStaleDocumentStatement, "$1::text::uuid", 1,
			[]string{"text"}, []string{"'" + retired.id + "'"}, requireRetirementsReadThroughKey},
	} {
		retiredProbe := DocumentRetired(statement.id)
		if held := strings.Count(statement.sql, retiredProbe); held != statement.probes {
			t.Fatalf("%s holds %d probes of a retirement as %q, want %d, so the control cannot replace them:\n%s",
				statement.subject, held, retiredProbe, statement.probes, statement.sql)
		}
		retiredControl := explaintest.GenericPlan(t, ctx, connection, statement.name,
			strings.ReplaceAll(statement.sql, retiredProbe, unkeyedRetired(statement.id)), statement.parameters, statement.literals, seqScansOff)
		explaintest.RequireControlFails(t, statement.subject+" whose probes of a retirement read by no key", "a control",
			"a probe of artifact_retirements_pkey for each document from a read of artifact_retirements with no index condition", retiredControl,
			func(tb testing.TB) { statement.check(tb, "the control", retiredControl) })
	}
}

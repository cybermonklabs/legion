//go:build testhooks

package refs

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

func TestTheMarkingOwesWhatMainOwesAndReadsNoRefsScan(t *testing.T) {
	t.Parallel()
	ours, twin := storetest.Open(t), storetest.Open(t)
	ctx := context.Background()
	owedRow := func(target string) excerptRow {
		return excerptRow{target, stampedExcerpt{block: "b-" + target, text: "the payload an owe kept"}}
	}
	const cited = "CORE-9"
	var (
		citingOne   = markedDocument{id: markedID(1), state: excerptState{latest: 2, rows: []excerptRow{cutRow(1, cited)}}}
		citingTwo   = markedDocument{id: markedID(2), issue: "CORE-50", state: excerptState{latest: 2, rows: []excerptRow{cutRow(1, cited)}}}
		behind      = markedDocument{id: markedID(3), state: excerptState{latest: 2, rows: []excerptRow{cutRow(1, "CORE-1"), cutRow(1, "CORE-2")}}}
		partly      = markedDocument{id: markedID(4), issue: "CORE-50", state: excerptState{latest: 3, rows: []excerptRow{cutRow(3, "CORE-1"), cutRow(2, "CORE-2")}}}
		owedAmong   = markedDocument{id: markedID(5), state: excerptState{latest: 2, rows: []excerptRow{cutRow(2, "CORE-1"), owedRow("CORE-2"), cutRow(2, "CORE-3")}}}
		mainWrote   = markedDocument{id: markedID(6), state: excerptState{latest: 3, freshness: 2, rows: []excerptRow{cutRow(3, "CORE-1"), cutRow(3, "CORE-2")}}}
		unrecorded  = markedDocument{id: markedID(7), state: excerptState{latest: 2, freshness: 1, rows: []excerptRow{cutRow(1, "CORE-1"), cutRow(1, "CORE-2")}}}
		citingThree = markedDocument{id: markedID(8), state: excerptState{latest: 2, rows: []excerptRow{cutRow(1, cited)}}}
		pastFirst   = markedDocument{id: markedID(9), state: excerptState{latest: 2, rows: []excerptRow{cutRow(1, "CORE-1")}}}
		gone        = markedDocument{id: markedID(10), gone: true, state: excerptState{rows: []excerptRow{cutRow(1, "CORE-1")}}}
	)
	documents := []markedDocument{citingOne, citingTwo, behind, partly, owedAmong, mainWrote, unrecorded, citingThree, pastFirst, gone}
	citing := []string{citingOne.id, citingTwo.id, citingThree.id}
	for _, database := range []*store.Store{ours, twin} {
		createMarkingProject(t, database)
		writeMarkedDocuments(t, database, documents...)
	}

	tx, err := ours.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the plans' transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	const seqScansOff = "set local enable_seqscan = off"
	requireRefsReadThroughItsKey(t, "the walk of stale documents, its generic plan", explaintest.GenericPlan(t, ctx, tx,
		"stale_excerpt_documents", staleExcerptDocumentsQuery, []string{"uuid", "bigint", "uuid"},
		[]string{"'" + staleExcerptsWalkStart + "'", strconv.Itoa(staleExcerptsBatch), "'" + lastDocument + "'"}, seqScansOff))
	requireRefsReadThroughItsKey(t, "a document's marking, its generic plan", explaintest.GenericPlan(t, ctx, tx,
		"mark_stale_document", markStaleDocumentStatement, []string{"text"}, []string{"'" + behind.id + "'"}, seqScansOff))
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("end the plans' transaction: %v", err)
	}
	requireRefsReadThroughItsKey(t, "the walk of stale documents, under bound values", explaintest.AnalyzedPlanUnder(t, ctx, ours.Pool,
		staleExcerptDocumentsQuery, []string{seqScansOff}, staleExcerptsWalkStart, 2, lastDocument))
	requireRefsReadThroughItsKey(t, "a document's marking, under bound values", explaintest.AnalyzedPlanUnder(t, ctx, ours.Pool,
		markStaleDocumentStatement, []string{seqScansOff}, behind.id))

	mainsBefore := storedExcerptsOf(t, twin.Pool, true, cited)
	mainsCount, err := mainMarkStaleExcerpts(ctx, twin.Pool)
	if err != nil {
		t.Fatalf("main's marking: %v", err)
	}
	mainsAfter := storedExcerptsOf(t, twin.Pool, true, cited)
	if len(mainsBefore) != len(citing) || len(mainsAfter) != 0 {
		t.Fatalf("main serves %v of %s before its marking and %v after it; want each of the three documents before and none after", mainsBefore, cited, mainsAfter)
	}

	owners := make(map[string]store.Owner, len(documents))
	for _, document := range documents {
		owners[document.id] = document.owner()
	}
	committedSoFar := make(map[string]bool)
	batches, mixed := 0, false
	seams := staleExcerptsSeams{
		batch: 2,
		locked: func(tx pgx.Tx, batch []string) {
			batches++
			keys := make([]string, 0, len(batch))
			for _, document := range batch {
				keys = append(keys, owners[document].LockKey())
			}
			var held, want []int64
			if err := tx.QueryRow(ctx, `
				select coalesce(array_agg(l.objid::bigint order by l.objid::bigint), '{}') from pg_locks l
				where l.pid = pg_backend_pid() and l.granted and l.locktype = 'advisory' and l.objsubid = 2
				  and l.database = (select oid from pg_database where datname = current_database())
				  and l.classid = ($1::bigint & 4294967295)::oid
			`, int64(store.OwnerLockNamespace)).Scan(&held); err != nil {
				t.Fatalf("read the owner locks batch %d holds: %v", batches, err)
			}
			if err := tx.QueryRow(ctx, `
				select coalesce(array_agg(distinct (hashtext(k)::bigint & 4294967295) order by (hashtext(k)::bigint & 4294967295)), '{}')
				from unnest($1::text[]) k
			`, keys).Scan(&want); err != nil {
				t.Fatalf("hash the owner keys of batch %d: %v", batches, err)
			}
			if !slices.Equal(held, want) {
				t.Errorf("batch %d of %v holds the owner locks %v; want those of its documents' owners %v alone, %v", batches, batch, held, keys, want)
			}
		},
		between: func(batch []string) {
			for _, document := range batch {
				committedSoFar[document] = true
			}
			read := storedExcerptsOf(t, ours.Pool, false, cited)
			owed, served := 0, 0
			for _, document := range citing {
				want, wantServed := mainsBefore[document]
				if committedSoFar[document] {
					want, wantServed = mainsAfter[document]
					owed++
				} else {
					served++
				}
				if got, gotServed := read[document]; got != want || gotServed != wantServed {
					t.Errorf("after the batch of %v, %s is answered for %s with %+v (served %t); want main's answer %s its update, %+v (served %t)",
						batch, document, cited, got, gotServed, map[bool]string{true: "after", false: "before"}[committedSoFar[document]], want, wantServed)
				}
			}
			mixed = mixed || (owed > 0 && served > 0)
		},
	}
	count, err := MarkStaleExcerpts(withStaleExcerptsSeams(ctx, seams), ours.Pool)
	if err != nil {
		t.Fatalf("mark stale excerpts: %v", err)
	}
	if count != mainsCount {
		t.Errorf("the marking owed %d mentions; main's statement owed %d on the twin", count, mainsCount)
	}
	if got, want := owedMentions(t, ours.Pool), owedMentions(t, twin.Pool); !slices.Equal(got, want) {
		t.Errorf("after the marking the owed mentions are %v; main's statement leaves %v owed on the twin", got, want)
	}
	if batches != 5 || !mixed {
		t.Errorf("the marking ran %d batches, and a read between two of them found some of %s's citing documents owed and others served: %t; want 5 batches and such a read", batches, cited, mixed)
	}
	if got := storedExcerptsOf(t, ours.Pool, false, cited); !maps.Equal(got, mainsAfter) {
		t.Errorf("after the marking %s is answered with %v; main's answer after its update is %v", cited, got, mainsAfter)
	}
	var leftOwed []string
	for _, document := range documents {
		want := document.state.latest
		for _, row := range document.state.rows {
			if row.version < document.state.latest {
				want = document.state.freshness
			}
		}
		if document.gone {
			want = 0
		}
		if want < document.state.latest {
			leftOwed = append(leftOwed, document.id)
		}
		requireFreshness(t, ours.Pool, "the marking", document.id, want)
	}

	recorded := markedDocument{id: markedID(11), state: excerptState{latest: 3, freshness: 3, rows: []excerptRow{cutRow(1, "CORE-1"), cutRow(3, "CORE-2")}}}
	for _, database := range []*store.Store{ours, twin} {
		writeMarkedDocuments(t, database, recorded)
	}
	refsBefore, freshBefore := refsRows(t, ours.Pool), freshnessRows(t, ours.Pool)
	if count, err := MarkStaleExcerpts(ctx, ours.Pool); err != nil || count != 0 {
		t.Errorf("a second marking owed %d mentions, %v; want none", count, err)
	}
	requireUntouched(t, "a second marking", refsBefore, refsRows(t, ours.Pool))
	if freshAfter := freshnessRows(t, ours.Pool); !maps.Equal(freshAfter, freshBefore) {
		t.Errorf("a second marking wrote the excerpt freshness: it held %v and holds %v", freshBefore, freshAfter)
	}
	if _, served := storedExcerptsOf(t, ours.Pool, false, "CORE-1")[recorded.id]; !served {
		t.Errorf("after the marking %s's mention of CORE-1, recorded at version 3 and left at stamp 1, is not served", recorded.id)
	}
	if mains, err := mainMarkStaleExcerpts(ctx, twin.Pool); err != nil || mains != 1 {
		t.Errorf("main's statement over the recorded document owed %d mentions, %v; want its row stamped below its latest version, the cost after a rollback", mains, err)
	}

	a := markedDocument{id: markedID(12), state: excerptState{latest: 2}}
	b := markedDocument{id: markedID(13), state: excerptState{latest: 2}}
	aText := cutOf(citingParts(1, nil, "A paragraph that cites nothing."), "")
	bText := cutOf(citingParts(2, nil, "A paragraph that cites nothing."), "")
	for target, excerpt := range aText.excerpts {
		a.state.rows = append(a.state.rows, excerptRow{target.ID, stamped(1, excerpt)})
	}
	for target, excerpt := range bText.excerpts {
		b.state.rows = append(b.state.rows, excerptRow{target.ID, stamped(1, excerpt)})
	}
	for _, database := range []*store.Store{ours, twin} {
		writeMarkedDocuments(t, database, a, b)
	}
	versionOf := func(database *store.Store, document markedDocument, text cutText, record func(*store.WriteBatch, string, int, map[Target]model.GraphExcerpt)) {
		writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
			writeVersion(t, tx, document.id, 3, text, func(batch *store.WriteBatch) { record(batch, document.id, 3, text.excerpts) })
		})
	}
	var before []string
	versioned := false
	count, err = MarkStaleExcerpts(withStaleExcerptsSeams(ctx, staleExcerptsSeams{
		batch: 1,
		between: func(batch []string) {
			if versioned {
				return
			}
			if !slices.Contains(batch, a.id) {
				before = append(before, batch...)
				return
			}
			versioned = true
			if !slices.Equal(batch, []string{a.id}) || !slices.Equal(before, leftOwed) {
				t.Fatalf("the marking took %v and then %v; want each document the first call left holding an owed row, %v, and then A, %s, alone", before, batch, leftOwed, a.id)
			}
			versionOf(ours, a, aText, QueueRecordExcerpts)
			versionOf(ours, b, bText, QueueRecordExcerpts)
		},
	}), ours.Pool)
	if err != nil || count != 1 {
		t.Errorf("the marking with versions of A and B committed after A's batch owed %d mentions, %v; want A's one", count, err)
	}
	versionOf(twin, b, bText, mainQueueRecordExcerpts)
	mainsCount, err = mainMarkStaleExcerpts(ctx, twin.Pool)
	if err != nil {
		t.Fatalf("main's marking: %v", err)
	}
	versionOf(twin, a, aText, mainQueueRecordExcerpts)
	if count != mainsCount {
		t.Errorf("the marking owed %d mentions; main's, with B's version before its update and A's after it, owed %d", count, mainsCount)
	}
	for _, database := range []*store.Store{ours, twin} {
		for _, document := range []markedDocument{a, b} {
			for target, row := range documentRows(t, database.Pool, document.id) {
				if row.excerpt.version == 0 {
					t.Errorf("after the versions of A and B, %s's mention of %s is owed (%s); want it recorded", document.id, target, row)
				}
			}
		}
	}
}

func (d markedDocument) owner() store.Owner {
	if d.issue != "" {
		return store.IssueOwner(d.issue)
	}
	return store.ArtifactOwner(d.id)
}

func owedMentions(t *testing.T, q store.Queryer) []string {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select from_id || ' -> ' || to_kind || '/' || to_id from refs
		where from_kind = 'artifact' and excerpt_version is null order by 1`)
	if err != nil {
		t.Fatalf("read the owed mentions: %v", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the owed mentions: %v", err)
	}
	return owed
}

func requireRefsReadThroughItsKey(t *testing.T, subject string, plan json.RawMessage) {
	t.Helper()
	for _, unkeyed := range explaintest.ScansWithoutIndexCond(t, plan) {
		t.Errorf("%s reads %s, which no index condition keys:\n%s", subject, unkeyed, explaintest.Outline(t, plan))
	}
	read := false
	for _, scan := range explaintest.IndexScans(t, plan) {
		if _, refsIndex := refsIndexes[scan.Index]; !refsIndex && scan.Relation != "refs" {
			continue
		}
		read = true
		if scan.Index != "refs_pkey" || !strings.Contains(scan.Cond, "from_id") {
			t.Errorf("%s reads refs by %s (index condition %q), not through refs_pkey's key on from_kind and from_id:\n%s", subject, scan, scan.Cond, explaintest.Outline(t, plan))
		}
	}
	if !read {
		t.Errorf("%s reads refs through no index, so the check proves nothing:\n%s", subject, explaintest.Outline(t, plan))
	}
}

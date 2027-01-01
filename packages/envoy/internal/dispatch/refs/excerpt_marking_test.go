package refs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type markedDocument struct {
	id, issue string
	gone      bool
	state     excerptState
}

func markedID(n int) string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012x", n)
}

func cutRow(version int, target string) excerptRow {
	return excerptRow{target, stampedExcerpt{version: version, block: "b-" + target, text: "the cut of " + target}}
}

func createMarkingProject(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		createReferenceProject(t, tx, "CORE")
		if _, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('CORE-50', 'CORE', 50, 'The issue of the documents', '{"kind":"user","id":"alice"}', 'U')
		`); err != nil {
			t.Fatalf("create issue CORE-50: %v", err)
		}
	})
}

func writeMarkedDocuments(t *testing.T, database *store.Store, documents ...markedDocument) {
	t.Helper()
	ctx := context.Background()
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		for _, document := range documents {
			if !document.gone {
				if _, err := tx.Exec(ctx, `
					insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
					values ($1::uuid, nullif($2, ''), 'CORE', $3, $3, 'doc', '{"kind":"user","id":"alice"}')
				`, document.id, document.issue, "marked-"+document.id[len(document.id)-4:]); err != nil {
					t.Fatalf("create the document %s: %v", document.id, err)
				}
			}
			writeExcerptState(t, tx, document.id, document.state)
		}
	})
}

func freshnessRows(t *testing.T, q store.Queryer) map[string]string {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select artifact_id::text, version || ' (xmin ' || xmin::text || ')' from reference_excerpt_freshness`)
	if err != nil {
		t.Fatalf("read the excerpt freshness: %v", err)
	}
	defer rows.Close()
	read := make(map[string]string)
	for rows.Next() {
		var document, row string
		if err := rows.Scan(&document, &row); err != nil {
			t.Fatalf("scan the excerpt freshness: %v", err)
		}
		read[document] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the excerpt freshness: %v", err)
	}
	return read
}

func citingDocuments(ctx context.Context, q store.Queryer, toKind, toID string) ([]string, error) {
	rows, err := q.Query(ctx, `
		select distinct from_id from refs where to_kind = $1 and to_id = $2 and from_kind = 'artifact'
	`, toKind, toID)
	if err != nil {
		return nil, fmt.Errorf("read the documents citing %s/%s: %w", toKind, toID, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func storedExcerptsOfEveryCitingDocument(ctx context.Context, q store.Queryer, who model.Actor, toKind, toID string) (map[string]model.GraphExcerpt, error) {
	documents, err := citingDocuments(ctx, q, toKind, toID)
	if err != nil {
		return nil, err
	}
	return StoredExcerptsOf(ctx, q, who, toKind, toID, documents)
}

func storedExcerptsOf(t *testing.T, q store.Queryer, mains bool, target string) map[string]model.GraphExcerpt {
	t.Helper()
	read := storedExcerptsOfEveryCitingDocument
	if mains {
		read = mainStoredExcerpts
	}
	stored, err := read(context.Background(), q, model.Actor{}, "issue", target)
	if err != nil {
		t.Fatalf("read the stored excerpts of %s: %v", target, err)
	}
	return stored
}

func TestASecondOweWritesNoOwedRowAndStillWakes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	var document string
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		createReferenceProject(t, tx, "CORE")
		document, _ = createReferenceArtifact(t, tx, "", "CORE", "large")
	})
	const mentions = 3
	first := cutOf(citingParts(mentions, nil, "A paragraph that cites nothing."), "")
	large := cutOf(largeParts(citingParts(mentions, nil, "A paragraph that cites nothing, edited."), 2001), "")
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		writeVersion(t, tx, document, 1, first, func(b *store.WriteBatch) { QueueRecordExcerpts(b, document, 1, first.excerpts) })
	})
	owe := func(number int) int64 {
		t.Helper()
		var updates int64
		writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
			updates = writeVersion(t, tx, document, number, large, func(b *store.WriteBatch) { ClearExcerpts(b, document) })
		})
		return updates
	}

	woken := owedWakes(t, database)
	if updates := owe(2); updates != mentions {
		t.Fatalf("the first version too large to cut updated %d rows of refs; want each of its %d mentions", updates, mentions)
	}
	if !woken() {
		t.Errorf("the first version too large to cut committed and dispatch_excerpts_owed was not notified")
	}
	before := documentRows(t, database.Pool, document)
	woken = owedWakes(t, database)
	if updates := owe(3); updates != 0 {
		t.Errorf("the second version too large to cut, before any drain, updated %d rows of refs; want none, each owed already", updates)
	}
	requireUntouched(t, "the second version too large to cut", before, documentRows(t, database.Pool, document))
	if !woken() {
		t.Errorf("the second version too large to cut committed and dispatch_excerpts_owed was not notified: the reconciliation sleeps while the document's mentions are owed")
	}
	for target, row := range documentRows(t, database.Pool, document) {
		if row.excerpt.version != 0 {
			t.Errorf("after two versions too large to cut, the mention of %s holds %+v; want it owed", target, row.excerpt)
		}
	}
	requireFreshness(t, database.Pool, "two versions too large to cut", document, 1)
}

func TestClearExcerptsWaitsForARecordInFlight(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) { createReferenceProject(t, tx, "CORE") })
	core1 := Target{Kind: "issue", ID: "CORE-1"}
	read := map[Target]model.GraphExcerpt{core1: {BlockID: "b1", Text: "the cut main's reconciliation read"}}
	owes := []struct {
		name string
		owe  func(*store.WriteBatch, string)
	}{{"this build's ClearExcerpts", ClearExcerpts}, {"main's ClearExcerpts", mainClearExcerpts}}
	documents := 0
	document := func(state excerptState) string {
		documents++
		return writeState(t, database, fmt.Sprintf("in-flight-%d", documents), state)
	}

	t.Run("the owe waits for main's record in flight", func(t *testing.T) {
		ends := make([]stampedExcerpt, len(owes))
		for index, owe := range owes {
			ends[index] = func() stampedExcerpt {
				id := document(excerptState{latest: 2, rows: []excerptRow{{"CORE-1", stampedExcerpt{block: "b0", text: "the payload an owe kept"}}}})
				record, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin main's record: %v", err)
				}
				defer func() { _ = record.Rollback(ctx) }()
				if moved, err := mainRecordExcerpts(ctx, record, id, 2, read); err != nil || !slices.Equal(moved, []Target{core1}) {
					t.Fatalf("main's record of the owed row moved %v, %v; want CORE-1", moved, err)
				}
				clear, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin %s: %v", owe.name, err)
				}
				defer func() { _ = clear.Rollback(ctx) }()
				var clearPID uint32
				if err := clear.QueryRow(ctx, `select pg_backend_pid()`).Scan(&clearPID); err != nil {
					t.Fatalf("read %s's backend: %v", owe.name, err)
				}
				ended := make(chan error, 1)
				go func() {
					ended <- store.RunWrite(ctx, clear, func(b *store.WriteBatch) error {
						owe.owe(b, id)
						return nil
					})
				}()
				if answer, early := storetest.WaitForQueuedBehind(t, record, clearPID, ended); early {
					t.Fatalf("%s ended (%v) while main's record of the row was still open: it did not wait for that record", owe.name, answer)
				}
				if err := record.Commit(ctx); err != nil {
					t.Fatalf("commit main's record: %v", err)
				}
				if err := testwait.Receive(t, owe.name+" to end once main's record committed", ended); err != nil {
					t.Fatalf("%s: %v", owe.name, err)
				}
				if err := clear.Commit(ctx); err != nil {
					t.Fatalf("commit %s: %v", owe.name, err)
				}
				return documentRows(t, database.Pool, id)["CORE-1"].excerpt
			}()
			if ends[index].version != 0 {
				t.Errorf("after main's record and then %s, the row holds %+v; want it owed", owe.name, ends[index])
			}
		}
		if ends[0] != ends[1] {
			t.Errorf("this build's owe leaves the row holding %+v, and main's %+v; want main's", ends[0], ends[1])
		}
	})

	t.Run("main's record after the owe committed", func(t *testing.T) {
		ends := make([]stampedExcerpt, len(owes))
		for index, owe := range owes {
			id := document(excerptState{latest: 2, rows: []excerptRow{{"CORE-1", stampedExcerpt{version: 1, block: "b1", text: "the cut of version 1"}}}})
			writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
				writePhase(t, tx, owe.name, func(b *store.WriteBatch) { owe.owe(b, id) })
			})
			if row := documentRows(t, database.Pool, id)["CORE-1"]; row.excerpt.version != 0 {
				t.Fatalf("after %s the row holds %+v; want it owed", owe.name, row.excerpt)
			}
			if moved, err := mainRecordExcerpts(ctx, database.Pool, id, 2, read); err != nil || !slices.Equal(moved, []Target{core1}) {
				t.Fatalf("main's record of the owed row moved %v, %v; want CORE-1", moved, err)
			}
			ends[index] = documentRows(t, database.Pool, id)["CORE-1"].excerpt
			if want := stamped(2, read[core1]); ends[index] != want {
				t.Errorf("after %s and then main's record, the row holds %+v; want main's record's %+v", owe.name, ends[index], want)
			}
		}
		if ends[0] != ends[1] {
			t.Errorf("this build's owe leaves the row holding %+v, and main's %+v; want main's", ends[0], ends[1])
		}
	})

	t.Run("the owe waits for main's reconciliation at the first row both take", func(t *testing.T) {
		core2 := Target{Kind: "issue", ID: "CORE-2"}
		reconciled := map[Target]model.GraphExcerpt{
			core1: read[core1],
			core2: {BlockID: "b2", Text: "the cut of CORE-2 main's reconciliation read"},
		}
		ends := make([]map[string]stampedExcerpt, len(owes))
		for index, owe := range owes {
			ends[index] = func() map[string]stampedExcerpt {
				id := document(excerptState{latest: 2, rows: []excerptRow{
					{"CORE-1", stampedExcerpt{version: 1, block: "b1", text: "the cut of version 1"}},
					{"CORE-2", stampedExcerpt{block: "b0", text: "the payload an owe kept"}},
				}})
				reconciliation, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin main's reconciliation: %v", err)
				}
				defer func() { _ = reconciliation.Rollback(ctx) }()
				reconcile := func(target Target) error {
					_, err := reconciliation.Exec(ctx, `
						update refs set excerpt_version = 2, excerpt_block_id = $4, excerpt_text = $5
						where from_kind = 'artifact' and from_id = $1 and to_kind = $2 and to_id = $3
						  and (excerpt_version is null or excerpt_version < 2)
					`, id, target.Kind, target.ID, reconciled[target].BlockID, reconciled[target].Text)
					return err
				}
				if err := reconcile(core1); err != nil {
					t.Fatalf("main's reconciliation of CORE-1: %v", err)
				}
				clear, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin %s: %v", owe.name, err)
				}
				defer func() { _ = clear.Rollback(ctx) }()
				var clearPID uint32
				if err := clear.QueryRow(ctx, `select pg_backend_pid()`).Scan(&clearPID); err != nil {
					t.Fatalf("read %s's backend: %v", owe.name, err)
				}
				ended := make(chan error, 1)
				go func() {
					ended <- store.RunWrite(ctx, clear, func(b *store.WriteBatch) error {
						owe.owe(b, id)
						return nil
					})
				}()
				if answer, early := storetest.WaitForQueuedBehind(t, reconciliation, clearPID, ended); early {
					t.Fatalf("%s ended (%v) while main's reconciliation held CORE-1: it did not wait for that reconciliation", owe.name, answer)
				}
				if err := reconcile(core2); err != nil {
					t.Fatalf("main's reconciliation of CORE-2, with %s queued behind its lock of CORE-1: %v", owe.name, err)
				}
				if err := reconciliation.Commit(ctx); err != nil {
					t.Fatalf("commit main's reconciliation: %v", err)
				}
				if err := testwait.Receive(t, owe.name+" to end once main's reconciliation committed", ended); err != nil {
					t.Fatalf("%s, after main's reconciliation of CORE-2 committed: %v", owe.name, err)
				}
				if err := clear.Commit(ctx); err != nil {
					t.Fatalf("commit %s: %v", owe.name, err)
				}
				rows := documentRows(t, database.Pool, id)
				return map[string]stampedExcerpt{"CORE-1": rows["CORE-1"].excerpt, "CORE-2": rows["CORE-2"].excerpt}
			}()
			for _, target := range slices.Sorted(maps.Keys(ends[index])) {
				if row := ends[index][target]; row.version != 0 {
					t.Errorf("after main's reconciliation and %s, the row of %s holds %+v; want it owed", owe.name, target, row)
				}
			}
		}
		if !maps.Equal(ends[0], ends[1]) {
			t.Errorf("this build's owe leaves the rows holding %+v, and main's %+v; want main's", ends[0], ends[1])
		}
	})
}

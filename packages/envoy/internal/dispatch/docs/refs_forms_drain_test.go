//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func formsOwedRows(t *testing.T, database *store.Store) map[string]time.Time {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select kind || ' ' || id::text, enqueued_at from refs_forms_owed where kind <> 'scope'`)
	if err != nil {
		t.Fatalf("read refs_forms_owed: %v", err)
	}
	defer rows.Close()
	owed := map[string]time.Time{}
	for rows.Next() {
		var row string
		var at time.Time
		if err := rows.Scan(&row, &at); err != nil {
			t.Fatalf("scan refs_forms_owed: %v", err)
		}
		owed[row] = at
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate refs_forms_owed: %v", err)
	}
	return owed
}

func citesIssue(t *testing.T, database *store.Store, fromKind, fromID, key string) bool {
	t.Helper()
	return slices.ContainsFunc(refsFrom(t, database, fromKind, fromID), func(ref refRow) bool {
		return ref.ToKind == "issue" && ref.ToID == key
	})
}

func createIndexedNotes(t *testing.T, database *store.Store, service *Service, markdown string) string {
	t.Helper()
	return createIndexedDocument(t, database, service, "notes", markdown)
}

func createIndexedDocument(t *testing.T, database *store.Store, service *Service, slug, markdown string) string {
	t.Helper()
	ctx := context.Background()
	var document string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('CORE-1', 'CORE', $1, $1 || '.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`, slug).Scan(&document); err != nil {
		t.Fatalf("create %s: %v", slug, err)
	}
	seedServiceText(t, service, document, markdown)
	live, _, err := service.TextWithBlocks(ctx, document)
	if err != nil {
		t.Fatalf("read %s: %v", slug, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, created_at, authors)
		values ($1, 1, $2, $3, '[{"kind":"user","id":"alice"}]')
	`, document, live, refsGrammarWritten); err != nil {
		t.Fatalf("write version 1 of %s: %v", slug, err)
	}
	settle(t, database, document)
	if _, err := database.Pool.Exec(ctx, `update document_block_versions set version = 1 where artifact_id = $1`, document); err != nil {
		t.Fatalf("index the version as the earlier release does: %v", err)
	}
	return document
}

func TestTheFormsDrainIndexesTextAnOlderBuildStored(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	comment := createRawComment(t, database, "The plan: dispatch://CORE-2/plan.")
	message := createRawMessage(t, database, "The verification tab: https://dispatch.example/issues/CORE-2/verification.")
	var ask string
	if err := database.Pool.QueryRow(ctx, `
		insert into asks (issue_key, author, question, created_at)
		values ('CORE-1', '{"kind":"session","id":"s1"}', 'Ship after dispatch://CORE-2/children?', $1)
		returning id::text
	`, refsGrammarWritten).Scan(&ask); err != nil {
		t.Fatalf("write the ask: %v", err)
	}
	notes := createIndexedNotes(t, database, service, "The plan: dispatch://CORE-2/plan.\n")
	if owed := formsOwedRows(t, database); len(owed) != 5 {
		t.Fatalf("the forms queue holds %v after writes an older build makes, want the four sources and the message's comment", owed)
	}

	tick := reconcileRefsForms(t, service)

	if tick.Texts != 3 || tick.Documents != 1 || tick.OwedTexts != 0 || tick.LiveAhead != 0 || tick.Unindexed != 0 {
		t.Fatalf("pass = %#v, want three texts and the document indexed and nothing left owed", tick)
	}
	owed := formsOwedRows(t, database)
	if _, left := owed["message "+message]; !left || len(owed) != 1 {
		t.Fatalf("the forms queue holds %v after the pass, want the message's own row alone, which the older build drains", owed)
	}
	assertRef(t, database, "comment", comment, "issue", "CORE-2", refsGrammarWritten)
	assertRef(t, database, "comment", message, "issue", "CORE-2", refsGrammarWritten)
	assertRef(t, database, "ask", ask, "issue", "CORE-2", refsGrammarWritten)
	assertRef(t, database, "artifact", notes, "issue", "CORE-2", refsGrammarWritten)
	holder := holderOf(t, service, notes, "dispatch://CORE-2/plan")
	if !slices.ContainsFunc(blockPairsOf(t, database, notes), func(pair blockPair) bool {
		return pair.BlockID == holder && pair.ToKind == "issue" && pair.ToID == "CORE-2"
	}) {
		t.Fatalf("the notes' blocks hold %#v, want block %s citing CORE-2", blockPairsOf(t, database, notes), holder)
	}
	if at := blockIndexAt(t, database, notes); at == nil || *at != 1 {
		t.Fatalf("the notes' block index is at %v after the drain indexed them, want version 1", at)
	}
}

func TestTheFormsDrainIndexesEachFormOfALink(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	spec := createRawSpec(t, database, ":::ask{#q1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n")
	ask := settleQuestion(t, database, spec, "q1", "Ship it after CORE-2?")
	var standing string
	if err := database.Pool.QueryRow(ctx, `
		insert into asks (issue_key, author, question, created_at)
		values ('CORE-1', '{"kind":"session","id":"s1"}', 'Ship it after CORE-2?', $1)
		returning id::text
	`, refsGrammarWritten).Scan(&standing); err != nil {
		t.Fatalf("write an ask no block holds: %v", err)
	}
	comment := createRawComment(t, database, "Blocked on CORE-2, see dispatch://CORE-1/ask/"+ask[:8]+".")
	message := createRawMessage(t, database, "See #q1.")

	var notes string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('CORE-1', 'CORE', 'notes', 'notes.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&notes); err != nil {
		t.Fatalf("create the notes: %v", err)
	}
	seedServiceText(t, service, notes, "Ship it after CORE-2.\n")
	live, _, err := service.TextWithBlocks(ctx, notes)
	if err != nil {
		t.Fatalf("read the notes: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, created_at, authors)
		values ($1, 1, $2, $3, '[{"kind":"user","id":"alice"}]')
	`, notes, live, refsGrammarWritten); err != nil {
		t.Fatalf("write version 1 of the notes: %v", err)
	}
	settle(t, database, notes)
	settle(t, database, spec)

	tick := reconcileRefsForms(t, service)

	if tick.Documents != 2 || tick.Scopes != 2 || tick.OwedTexts != 0 {
		t.Fatalf("pass = %#v, want both documents and their scopes read and nothing owed", tick)
	}
	assertRef(t, database, "comment", comment, "issue", "CORE-2", refsGrammarWritten)
	assertRef(t, database, "comment", comment, "ask", ask, refsGrammarWritten)
	assertRef(t, database, "comment", message, "ask", ask, refsGrammarWritten)
	assertRef(t, database, "ask", standing, "issue", "CORE-2", refsGrammarWritten)
	assertRef(t, database, "ask", ask, "issue", "CORE-2", refsGrammarWritten)
	for _, ref := range refsFrom(t, database, "artifact", spec) {
		if ref.ToKind == "issue" && ref.ToID == "CORE-2" {
			t.Fatalf("the spec has an edge to CORE-2, which its text does not write")
		}
	}
	assertRef(t, database, "artifact", notes, "issue", "CORE-2", refsGrammarWritten)
	holder := holderOf(t, service, notes, "CORE-2")
	var excerptVersion *int
	var excerptBlock *string
	if err := database.Pool.QueryRow(ctx, `
		select excerpt_version, excerpt_block_id from refs
		where from_kind = 'artifact' and from_id = $1 and to_kind = 'issue' and to_id = 'CORE-2'
	`, notes).Scan(&excerptVersion, &excerptBlock); err != nil {
		t.Fatalf("read the document mention's excerpt: %v", err)
	}
	if excerptVersion == nil || *excerptVersion != 1 || excerptBlock == nil || *excerptBlock != holder {
		t.Fatalf("the document mention's excerpt is block %v at version %v, want block %s at version 1",
			excerptBlock, excerptVersion, holder)
	}
}

func TestTheFormsDrainResolvesAnIDWrittenBeforeItsQuestionSettles(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	spec := createRawSpec(t, database, ":::ask{#q1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n\nAnd see #q1.\n")
	comment := createRawComment(t, database, "Answered by #q1.")
	settle(t, database, spec)

	if tick := reconcileRefsForms(t, service); tick.OwedTexts != 0 {
		t.Fatalf("pass = %#v, want nothing owed before the settlement", tick)
	}
	for _, ref := range refsFrom(t, database, "comment", comment) {
		if ref.ToKind == "ask" {
			t.Fatalf("the comment names ask %s before the question settled, want no edge", ref.ToID)
		}
	}

	ask := settleQuestion(t, database, spec, "q1", "Ship it?")
	if tick := reconcileRefsForms(t, service); tick.Scopes != 1 || tick.OwedTexts != 0 {
		t.Fatalf("pass = %#v, want the settlement's scope read", tick)
	}
	assertRef(t, database, "comment", comment, "ask", ask, refsGrammarWritten)
	if next := reconcileBlockIndex(t, service, ""); next.Documents != 1 {
		t.Fatalf("the block index after the scope = %#v, want the document it owed an index indexed", next)
	}
	assertRef(t, database, "artifact", spec, "ask", ask, refsGrammarWritten)
}

func TestTheFormsDrainLeavesADocumentAnotherProcessIndexedFirstOwed(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	notes := createIndexedNotes(t, database, service, "The plan: dispatch://CORE-2/plan.\n")
	listed := formsOwedRows(t, database)
	if len(listed) != 1 {
		t.Fatalf("the forms queue holds %v, want the notes alone", listed)
	}

	tick := raceAnotherBlockIndex(t, database, service, notes,
		refs.RevisionFenceStatement, notes, 1, refs.BlockIndexMarkingRule)

	if tick.Documents != 0 || tick.Unindexed != 1 || tick.OwedTexts != 1 {
		t.Fatalf("pass = %#v, want the notes left owed, unindexed by this drain", tick)
	}
	owed := formsOwedRows(t, database)
	if len(owed) != 1 || !owed["artifact "+notes].Equal(listed["artifact "+notes]) {
		t.Fatalf("the forms queue holds %v after another process indexed the notes first, want their row as listed (%v)", owed, listed)
	}
	if citesIssue(t, database, "artifact", notes, "CORE-2") {
		t.Fatalf("the notes cite CORE-2 though no index of this build ran: %#v", refsFrom(t, database, "artifact", notes))
	}

	next := reconcileRefsForms(t, service)

	if next.Documents != 1 || next.OwedTexts != 0 {
		t.Fatalf("the next pass = %#v, want the notes indexed and settled", next)
	}
	assertRef(t, database, "artifact", notes, "issue", "CORE-2", refsGrammarWritten)
}

func TestTheFormsDrainIndexesADocumentAnOlderBuildIndexedFirst(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	notes := createIndexedNotes(t, database, service, "The plan: dispatch://CORE-2/plan.\n")
	if listed := formsOwedRows(t, database); len(listed) != 1 {
		t.Fatalf("the forms queue holds %v, want the notes alone", listed)
	}

	tick := raceAnotherBlockIndex(t, database, service, notes,
		`update document_block_versions set version = 1 where artifact_id = $1`, notes)

	if tick.Documents != 1 || tick.Unindexed != 0 || tick.OwedTexts != 0 {
		t.Fatalf("pass = %#v, want the notes indexed and settled by this drain", tick)
	}
	if owed := formsOwedRows(t, database); len(owed) != 0 {
		t.Fatalf("the forms queue holds %v after this drain indexed the notes, want none", owed)
	}
	assertRef(t, database, "artifact", notes, "issue", "CORE-2", refsGrammarWritten)
}

func TestADocumentIndexedWhileTheFormsPassRunsStaysIndexed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T, database *store.Store, service *Service, formsPass func() error)
	}{
		{name: "before the forms pass comes to it", run: func(t *testing.T, _ *store.Store, service *Service, formsPass func() error) {
			if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 {
				t.Fatalf("the block index pass = %#v, want the notes indexed", tick)
			}
			if err := formsPass(); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "in a transaction that the forms pass waits on", run: indexWhileTheFormsPassWaits},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database, service := blockIndexService(t)
			ctx := context.Background()
			notes := createIndexedNotes(t, database, service, "The plan: dispatch://CORE-2/plan.\n")
			if err := oweDocumentIndex(ctx, database.Pool, notes, service.markingRule); err != nil {
				t.Fatal(err)
			}
			source, document := listedFormsDocument(t, database, service, notes)

			row.run(t, database, service, func() error {
				_, err := service.drainFormsDocument(ctx, source, document, false, newFormsLiveAhead())
				return err
			})

			if at := blockIndexAt(t, database, notes); at == nil || *at != 1 {
				t.Errorf("the notes owe their block index again after the forms pass, though another pass indexed them")
			}
			if owed := formsOwedRows(t, database); len(owed) != 0 {
				t.Errorf("the forms queue holds %v after both passes, want it empty", owed)
			}
		})
	}
}

func indexWhileTheFormsPassWaits(t *testing.T, database *store.Store, service *Service, formsPass func() error) {
	t.Helper()
	ctx := context.Background()
	written, commit := make(chan struct{}), make(chan struct{})
	letCommit := sync.OnceFunc(func() { close(commit) })
	defer letCommit()
	reached := sync.OnceFunc(func() { close(written) })
	service.afterBlockIndexWrite = func(string, int) error {
		reached()
		<-commit
		return nil
	}
	indexed, passed := make(chan error, 1), make(chan error, 1)
	go func() {
		tick, err := service.ReconcileBlockIndex(ctx, BlockIndexCursors{}, liveAheadDocuments{})
		if err == nil && tick.Documents != 1 {
			err = fmt.Errorf("the block index pass = %#v, want the notes indexed", tick)
		}
		indexed <- err
	}()
	testwait.Receive(t, "the block index pass to write the notes' index", written)
	go func() { passed <- formsPass() }()
	waitForLockWait(t, ctx, database, "%insert into document_block_versions (artifact_id, store_owed_at%", passed)
	letCommit()
	if err := testwait.Receive(t, "the block index pass to end", indexed); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the forms pass to end", passed); err != nil {
		t.Fatal(err)
	}
}

func TestAFormsPassThatEndsMidwayLosesNoOwedDocument(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		marked bool
		hold   func(ctx context.Context, tx pgx.Tx, document string) error
	}{
		{name: "at the mark", hold: func(ctx context.Context, tx pgx.Tx, document string) error {
			_, err := tx.Exec(ctx, `select from document_block_versions where artifact_id = $1::uuid for update`, document)
			return err
		}},
		{name: "between the mark and the check of its queue row", hold: func(ctx context.Context, tx pgx.Tx, _ string) error {
			_, err := tx.Exec(ctx, `lock table refs_forms_owed in access exclusive mode`)
			return err
		}},
		{name: "between the mark and the index", marked: true, hold: func(ctx context.Context, tx pgx.Tx, _ string) error {
			return store.LockOwner(ctx, tx, store.IssueOwner("CORE-1"))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database, service := blockIndexService(t)
			ctx := context.Background()
			notes := createIndexedNotes(t, database, service, "The plan: dispatch://CORE-2/plan.\n")
			source, document := listedFormsDocument(t, database, service, notes)
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			if err := row.hold(ctx, holder, notes); err != nil {
				t.Fatalf("hold the forms pass %s: %v", row.name, err)
			}
			passCtx, end := context.WithCancel(ctx)
			defer end()
			passed := make(chan error, 1)
			go func() {
				_, err := service.drainFormsDocument(passCtx, source, document, false, newFormsLiveAhead())
				passed <- err
			}()
			waiters := func() int {
				waiting, err := storetest.LockWaiters(ctx, holder)
				if err != nil {
					t.Fatal(err)
				}
				return waiting
			}
			testwait.UntilBeforeAnswer(t, "the forms pass to wait behind the held lock", "the forms pass", passed, func() (int, bool) {
				waiting := waiters()
				return waiting, waiting == 1
			})
			end()
			if err := testwait.Receive(t, "the ended forms pass to return", passed); !errors.Is(err, context.Canceled) {
				t.Fatalf("the ended forms pass returned %v, want its context's end", err)
			}
			testwait.Until(t, "the ended pass's statement to leave the lock queue", func() (int, bool) {
				waiting := waiters()
				return waiting, waiting == 0
			})
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if marked := blockIndexAt(t, database, notes) == nil; marked != row.marked {
				t.Fatalf("the notes are marked to be indexed: %t after a pass that ended %s, want %t", marked, row.name, row.marked)
			}
			if citesIssue(t, database, "artifact", notes, "CORE-2") {
				t.Fatal("the notes cite CORE-2 though the pass that would index them ended first")
			}

			next := reconcileRefsForms(t, service)

			if at := blockIndexAt(t, database, notes); next.Documents != 1 || next.OwedTexts != 0 || at == nil || *at != 1 {
				t.Fatalf("the next forms pass = %#v and the notes' block index is at %v, want the notes indexed at version 1", next, at)
			}
			assertRef(t, database, "artifact", notes, "issue", "CORE-2", refsGrammarWritten)
		})
	}
}

func listedFormsDocument(t *testing.T, database *store.Store, service *Service, artifactID string) (refs.Owed, owedDocument) {
	t.Helper()
	listed, err := refs.ListOwedAfter(context.Background(), database.Pool, refs.Owed{}, blockIndexItemBatch)
	listed = slices.DeleteFunc(listed, func(owed refs.Owed) bool { return owed.Kind == "scope" && owed.ID == artifactID })
	if err != nil || len(listed) != 1 || listed[0].Kind != "artifact" || listed[0].ID != artifactID {
		t.Fatalf("the forms queue lists %v beside the document's scope, %v, want document %s alone", listed, err, artifactID)
	}
	document, retired, err := service.latestDocumentVersion(context.Background(), artifactID)
	if err != nil || retired {
		t.Fatalf("read the latest version of %s: retired %t, %v", artifactID, retired, err)
	}
	return listed[0], document
}

func raceAnotherBlockIndex(t *testing.T, database *store.Store, service *Service, document, record string, arguments ...any) RefsFormsTick {
	t.Helper()
	ctx := context.Background()
	other, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the other process's index: %v", err)
	}
	defer other.Rollback(ctx)
	if err := store.LockOwner(ctx, other, store.IssueOwner("CORE-1")); err != nil {
		t.Fatalf("take the document's owner lock as the other process's block index does: %v", err)
	}
	var blocker int32
	if err := other.QueryRow(ctx, `select pg_backend_pid()`).Scan(&blocker); err != nil {
		t.Fatalf("read the other index's backend: %v", err)
	}
	type passResult struct {
		tick RefsFormsTick
		err  error
	}
	passed := make(chan passResult, 1)
	go func() {
		tick, err := service.reconcileRefsForms(ctx, refs.Owed{}, newFormsLiveAhead())
		passed <- passResult{tick: tick, err: err}
	}()
	type progress struct {
		owedIndex bool
		waiting   int
	}
	testwait.Until(t, "the drain to owe the document a block index and wait on its owner's lock", func() (progress, bool) {
		var read progress
		if err := database.Pool.QueryRow(ctx, `
			select (select version is null from document_block_versions where artifact_id = $1),
			       (select count(*) from pg_stat_activity where datname = current_database()
			          and $2 = any(pg_blocking_pids(pid)))
		`, document, blocker).Scan(&read.owedIndex, &read.waiting); err != nil {
			t.Fatalf("read the drain's progress: %v", err)
		}
		return read, read.owedIndex && read.waiting > 0
	})
	written, err := other.Exec(ctx, record, arguments...)
	if err != nil {
		t.Fatalf("record the document indexed as the other process does: %v", err)
	}
	if written.RowsAffected() != 1 {
		t.Fatalf("the other index recorded %d revisions, want one", written.RowsAffected())
	}
	if err := other.Commit(ctx); err != nil {
		t.Fatalf("commit the other process's index: %v", err)
	}
	result := testwait.Receive(t, "the forms drain pass to finish once the owner's lock is free", passed)
	if result.err != nil {
		t.Fatalf("forms drain pass: %v", result.err)
	}
	return result.tick
}

func TestTheFormsDrainLeavesALiveAheadDocumentOwed(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	notes := createOwedDocument(t, database, service, "CORE-1", "", "notes", "The plan: dispatch://CORE-2/plan.\n", "Old text.\n")
	if owed := formsOwedRows(t, database); len(owed) != 1 {
		t.Fatalf("the forms queue holds %v, want the notes alone", owed)
	}

	tick := reconcileRefsForms(t, service)

	if tick.LiveAhead != 1 || tick.Documents != 0 || tick.OwedTexts != 1 {
		t.Fatalf("pass = %#v, want the notes left owed as live ahead", tick)
	}
	if owed := formsOwedRows(t, database); len(owed) != 1 {
		t.Fatalf("the forms queue holds %v, want the notes still owed", owed)
	}
	if citesIssue(t, database, "artifact", notes, "CORE-2") {
		t.Fatalf("the notes cite what only their unsettled live text writes: %#v", refsFrom(t, database, "artifact", notes))
	}
}

func TestTheFormsDrainSettlesAGoneDocument(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	var gone string
	if err := database.Pool.QueryRow(ctx, `select gen_random_uuid()::text`).Scan(&gone); err != nil {
		t.Fatalf("draw a uuid: %v", err)
	}
	for _, statement := range []string{
		`insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'issue', 'CORE-2')`,
		`delete from refs where from_kind = 'artifact' and from_id = $1`,
	} {
		if _, err := database.Pool.Exec(ctx, statement, gone); err != nil {
			t.Fatalf("delete a removed document's edges as an older build does: %v", err)
		}
	}
	if owed := formsOwedRows(t, database); len(owed) != 1 {
		t.Fatalf("the forms queue holds %v, want the gone document", owed)
	}

	tick := reconcileRefsForms(t, service)

	if tick.Gone != 1 || tick.OwedTexts != 0 {
		t.Fatalf("pass = %#v, want the gone document's row settled", tick)
	}
}

func TestTheFormsDrainsIndexSettlesAfterItsOwnDelete(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	notes := createIndexedNotes(t, database, service, "The plan: dispatch://CORE-2/plan.\n")
	if _, err := database.Pool.Exec(context.Background(), `
		insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'issue', 'CORE-1')
	`, notes); err != nil {
		t.Fatalf("write an edge the text does not hold: %v", err)
	}

	tick := reconcileRefsForms(t, service)

	if tick.Documents != 1 || tick.OwedTexts != 0 {
		t.Fatalf("pass = %#v, want the notes indexed and nothing owed", tick)
	}
	if citesIssue(t, database, "artifact", notes, "CORE-1") {
		t.Fatalf("the notes keep an edge their text does not hold: %#v", refsFrom(t, database, "artifact", notes))
	}
	if owed := formsOwedRows(t, database); len(owed) != 0 {
		t.Fatalf("the forms queue holds %v after the drain's index deleted an edge, want it empty", owed)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheFormsDrainPassesOverMoreStuckDocumentsThanOnePassTakes(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	stuck := make([]string, blockIndexDocumentBatch+1)
	if !t.Run("stuck documents", func(t *testing.T) {
		for index := range stuck {
			slug := fmt.Sprintf("stuck-%d", index)
			t.Run(slug, func(t *testing.T) {
				stuck[index] = createIndexedDocument(t, database, service, slug, "The plan: dispatch://CORE-2/plan.\n")
				if err := service.InjectUnknownElementForTest(ctx, stuck[index]); err != nil {
					t.Fatalf("write an element this build does not know into %s: %v", stuck[index], err)
				}
				if err := service.Evict(ctx, stuck[index]); err != nil {
					t.Fatalf("evict %s: %v", stuck[index], err)
				}
				if _, _, err := service.TextWithBlocks(ctx, stuck[index]); !errors.Is(err, ErrDocNewerContent) {
					t.Fatalf("read %s: %v, want ErrDocNewerContent", stuck[index], err)
				}
			})
		}
	}) {
		return
	}
	readable := createIndexedDocument(t, database, service, "readable", "The plan: dispatch://CORE-2/plan.\n")
	owedFrom := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for index, document := range append(slices.Clone(stuck), readable) {
		if _, err := database.Pool.Exec(ctx, `update refs_forms_owed set enqueued_at = $2 where kind = 'artifact' and id = $1::uuid`,
			document, owedFrom.Add(time.Duration(index)*time.Second)); err != nil {
			t.Fatalf("order the owed documents: %v", err)
		}
	}
	liveAhead := newFormsLiveAhead()
	pass := func(after refs.Owed) RefsFormsTick {
		t.Helper()
		tick, err := service.reconcileRefsForms(ctx, after, liveAhead)
		if err != nil {
			t.Fatalf("forms drain pass: %v", err)
		}
		return tick
	}

	first := pass(refs.Owed{})
	if !first.Full || first.Documents != 0 || first.Cursor.ID != stuck[blockIndexDocumentBatch-1] {
		t.Fatalf("first pass = %#v, want it to stop after the %d documents it may take, at %s", first, blockIndexDocumentBatch, stuck[blockIndexDocumentBatch-1])
	}
	if citesIssue(t, database, "artifact", readable, "CORE-2") {
		t.Fatalf("the readable document was indexed by a pass that stopped before it")
	}
	second := pass(first.Cursor)
	if second.Documents != 1 || second.Full || second.Cursor != (refs.Owed{}) {
		t.Fatalf("second pass = %#v, want it to start past the first one's last row, index the readable document and reach the end of the queue", second)
	}
	assertRef(t, database, "artifact", readable, "issue", "CORE-2", refsGrammarWritten)
	owed := formsOwedRows(t, database)
	if _, held := owed["artifact "+readable]; held || len(owed) != len(stuck) {
		t.Fatalf("the forms queue holds %v, want the %d stuck documents alone", owed, len(stuck))
	}
	if again := pass(second.Cursor); !again.Full || again.Documents != 0 || again.Cursor.ID != stuck[blockIndexDocumentBatch-1] {
		t.Fatalf("the next walk's first pass = %#v, want it to start over at the stuck documents", again)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheFormsDrainDoesNotRereadALiveAheadDocumentUntilItMoves(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	notes := createOwedDocument(t, database, service, "CORE-1", "", "notes", "The plan: dispatch://CORE-2/plan.\n", "Old text.\n")
	closeDocumentRoom(t, service, notes)
	liveAhead := newFormsLiveAhead()
	pass := func() RefsFormsTick {
		t.Helper()
		tick, err := service.reconcileRefsForms(ctx, refs.Owed{}, liveAhead)
		if err != nil {
			t.Fatalf("forms drain pass: %v", err)
		}
		return tick
	}
	live, _, err := service.TextWithBlocks(ctx, notes)
	if err != nil {
		t.Fatalf("read the notes: %v", err)
	}

	if first := pass(); first.LiveAhead != 1 || first.Documents != 0 || len(liveAhead.documents) != 1 {
		t.Fatalf("first pass = %#v remembering %v, want the notes live ahead and remembered", first, liveAhead.documents)
	}
	if _, err := database.Pool.Exec(ctx, `update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1`, notes, live); err != nil {
		t.Fatalf("store the live text as version 1: %v", err)
	}
	if second := pass(); second.LiveAhead != 1 || second.Documents != 0 || second.OwedTexts != 1 {
		t.Fatalf("second pass = %#v, want the notes counted live ahead unread and still owed", second)
	}
	if citesIssue(t, database, "artifact", notes, "CORE-2") {
		t.Fatalf("the notes were indexed by a pass that remembered them live ahead")
	}

	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 2, $2, '[{"kind":"user","id":"alice"}]')
	`, notes, live); err != nil {
		t.Fatalf("write version 2: %v", err)
	}
	if third := pass(); third.Documents != 1 || third.LiveAhead != 0 || third.OwedTexts != 0 {
		t.Fatalf("third pass = %#v, want the notes read again, indexed and settled", third)
	}
	if !citesIssue(t, database, "artifact", notes, "CORE-2") {
		t.Fatalf("the notes hold %#v after the pass that indexed them, want an edge to CORE-2", refsFrom(t, database, "artifact", notes))
	}
	if len(liveAhead.documents) != 0 || len(liveAhead.rows) != 0 {
		t.Fatalf("the drain still remembers %v, want nothing", liveAhead.documents)
	}
}

func TestTheFormsDrainSettlesTheRowOfADocumentRetiredAfterItWasRememberedLiveAhead(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	notes := createOwedDocument(t, database, service, "CORE-1", "", "notes", "The plan: dispatch://CORE-2/plan.\n", "Old text.\n")
	closeDocumentRoom(t, service, notes)
	liveAhead := newFormsLiveAhead()
	pass := func() RefsFormsTick {
		t.Helper()
		tick, err := service.reconcileRefsForms(ctx, refs.Owed{}, liveAhead)
		if err != nil {
			t.Fatalf("forms drain pass: %v", err)
		}
		return tick
	}
	row := "artifact " + notes

	if first := pass(); first.LiveAhead != 1 || first.Documents != 0 || len(liveAhead.documents) != 1 {
		t.Fatalf("first pass = %#v remembering %v, want the notes live ahead and remembered", first, liveAhead.documents)
	}
	retireAsItStands(t, database, notes, "the notes")
	listed, retired, err := service.latestDocumentVersion(ctx, notes)
	if err != nil || !retired || !service.stillLiveAhead(liveAhead.documents, listed) {
		t.Fatalf("after the retirement the notes read as %+v, retired %t (%v), against the memo %v; want them retired and as the memo found them: this test proves nothing of the memo",
			listed, retired, err, liveAhead.documents)
	}
	stand := blockStandRow(t, database, notes)
	held := indexHeldOf(t, database, notes)
	assertNothingElseChanged := func(what string) {
		t.Helper()
		if after := blockStandRow(t, database, notes); after != stand {
			t.Errorf("%s moved the notes' document_block_versions row from %s to %s, want it as the retirement left it", what, stand, after)
		}
		assertIndexHeldAsBefore(t, database, notes, held, what, "the notes'")
	}

	second := pass()
	if second.Gone != 1 || second.LiveAhead != 0 || second.Documents != 0 || second.Unindexed != 0 || second.OwedTexts != 0 {
		t.Errorf("the pass after the retirement = %#v, want the notes counted gone, not live ahead, and their row settled", second)
	}
	if _, owed := formsOwedRows(t, database)[row]; owed {
		t.Errorf("after the pass that followed the retirement the forms queue still owes the notes")
	}
	if len(liveAhead.documents) != 0 || len(liveAhead.rows) != 0 {
		t.Errorf("after the pass that followed the retirement the drain still remembers %v, want nothing", liveAhead.documents)
	}
	assertNothingElseChanged("the pass after the retirement")

	if later := pass(); later.Gone != 0 || later.LiveAhead != 0 || later.Documents != 0 || later.Unindexed != 0 || later.OwedTexts != 0 {
		t.Errorf("the later pass = %#v, want nothing owed and nothing drained", later)
	}
	if _, owed := formsOwedRows(t, database)[row]; owed {
		t.Errorf("after the later pass the forms queue owes the notes again, want their row still settled")
	}
	assertNothingElseChanged("the later pass")
}

func TestABlockPassThatLosesTheFenceLeavesTheFormsRowOwed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := blockIndexService(t)
	const markdown = "# Fenced\n\nThe plan is dispatch://CORE-1/plan.\n"
	document := createOwedDocument(t, database, service, "CORE-1", "", "fenced", markdown, "")
	settle(t, database, document)
	if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 {
		t.Fatalf("the first tick indexed %d documents, want the fixture's one", tick.Documents)
	}
	if stands := blockIndexAt(t, database, document); stands == nil || *stands != 1 {
		t.Fatalf("the document's blocks stand at %s, want version 1", standsText(stands))
	}
	row := "artifact " + document
	oweForms := func() {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `
			insert into refs_forms_owed (kind, id) values ('artifact', $1::uuid)
			on conflict on constraint refs_forms_owed_pkey do update set enqueued_at = now()
		`, document); err != nil {
			t.Fatalf("owe the document to the forms queue: %v", err)
		}
	}
	index := func(version int) {
		t.Helper()
		live, blocks, err := service.TextWithBlocks(ctx, document)
		if err != nil {
			t.Fatalf("read the document: %v", err)
		}
		offsets := blockOffsetsOf(blocks)
		var versionAt time.Time
		if err := database.Pool.QueryRow(ctx, `
			select created_at from artifact_versions where artifact_id = $1 and number = $2
		`, document, version).Scan(&versionAt); err != nil {
			t.Fatalf("read version %d: %v", version, err)
		}
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the index of version %d: %v", version, err)
		}
		defer tx.Rollback(ctx)
		_, err = service.indexRenderedVersion(ctx, tx, renderedVersion{
			artifactID: document, number: version, at: versionAt, markdown: live, blocks: offsets,
			tree: versionTree(service.logger, document, live, offsets, nil),
		})
		if err != nil {
			t.Fatalf("index version %d: %v", version, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the index of version %d: %v", version, err)
		}
	}

	oweForms()
	index(1)
	if _, owed := formsOwedRows(t, database)[row]; !owed {
		t.Errorf("a block pass that lost the revision fence settled the document's forms row: it wrote no block of the version, so its index is not current")
	}
	if stands := blockIndexAt(t, database, document); stands == nil || *stands != 1 {
		t.Errorf("the losing pass moved the document's blocks to %s, want them at version 1", standsText(stands))
	}

	second := nextVersionRow(t, database, document, markdown)
	oweForms()
	index(second)
	if stands := blockIndexAt(t, database, document); stands == nil || *stands != second {
		t.Fatalf("the control pass at version %d, above the stored version 1, moved the blocks to %s, not to %d", second, standsText(stands), second)
	}
	if _, owed := formsOwedRows(t, database)[row]; owed {
		t.Errorf("the control pass at version %d won the fence and left the forms row owed, so the losing pass proves nothing", second)
	}
}

func TestTheFormsDrainAndASaveOfOneDocumentBothFinish(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	spec := createRawSpec(t, database, "Ship it.\n")

	save, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = save.Rollback(context.Background()) })
	if err := store.LockOwner(ctx, save, store.IssueOwner("CORE-1")); err != nil {
		t.Fatalf("take the document's owner: %v", err)
	}
	if _, err := save.Exec(ctx, `update document_block_versions set version = null where artifact_id = $1::uuid`, spec); err != nil {
		t.Fatalf("take the document's block-index row: %v", err)
	}
	drained := make(chan error, 1)
	go func() {
		_, err := service.reconcileRefsForms(ctx, refs.Owed{}, newFormsLiveAhead())
		drained <- err
	}()
	storetest.WaitForLockWaiters(t, save, 1)
	if _, err := save.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1::uuid, 2, 'Ship it now.', '[{"kind":"user","id":"alice"}]')`, spec); err != nil {
		t.Errorf("save the next version while the drain waits: %v", err)
	}
	if err := save.Commit(ctx); err != nil {
		t.Errorf("commit the save: %v", err)
	}
	if err := testwait.Receive(t, "the drain to end after the save", drained); err != nil {
		t.Errorf("drain the document's row: %v", err)
	}
}

func TestTheFormsDutyReadsAScopeWhileTheReleaseBeforeHoldsItsLease(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	holder, mine := storetest.Leases(t, database.Pool), storetest.Leases(t, database.Pool)
	spec := createRawSpec(t, database, ":::ask{#q1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n")
	comment := createRawComment(t, database, "Answered by #q1.")
	settle(t, database, spec)
	reconcileRefsForms(t, service)
	ask := settleQuestion(t, database, spec, "q1", "Ship it?")
	held, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		duty.Exclusive(context.Background(), nil, holder, "refs-forms-one-source", time.Now(), BlockIndexReconcileInterval, func(context.Context) {
			close(held)
			<-release
		})
	}()
	testcleanup.Add(t, func() {
		close(release)
		<-done
	})
	testwait.Receive[struct{}](t, "the stand-in for the pass of the release before to take its lease", held)

	runExcerpts(t, func(ctx context.Context) { service.RunRefsFormsReconciliation(ctx, mine, 0) })

	testwait.Eventually(t, "the duty to link the comment to the question while the release before holds its lease", func() bool {
		return slices.ContainsFunc(refsFrom(t, database, "comment", comment), func(ref refRow) bool {
			return ref.ToKind == "ask" && ref.ToID == ask
		})
	})
}

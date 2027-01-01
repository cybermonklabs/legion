//go:build testhooks

package documents_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestRemovingADocumentTakesEveryLensOnItGone(t *testing.T) {
	t.Parallel()
	settle := testserver.NewSettleRig(t)
	document := apitest.EmptyDocument(t, settle.Handler, settle.Issue.Key, "Notes nobody wrote.md")
	address := "dispatch://" + settle.Issue.Key + "/artifact/" + document.Slug
	ld := settle.Invoke(t, "alice's trade-off analysis LD on the document", settle.AsAlice, map[string]any{
		"on": address, "kind": "trade-off", "findings": []string{"FD, the one finding of LD."},
	})
	fd := ld.Findings[0]
	lh := settle.Invoke(t, "the second agent's lens LH on FD", settle.AsSecond, map[string]any{
		"on": fd.Address, "kind": "trade-off", "visibility": graphstore.VisibilityAuthor,
	})

	apitest.RemovedDocument(t, settle.Handler, document.ID)
	for _, node := range []string{ld.Address, fd.Address, lh.Address} {
		stored := testserver.StoredNodeOf(t, settle.Database, node)
		if stored.State != graphstore.StateGone {
			t.Errorf("after DELETE /api/v1/artifacts/%s, %s reads %s, want gone with the document it stood on", document.ID, node, stored.State)
		}
		states, err := graphstore.History(t.Context(), settle.Database.Pool, stored.Kind, stored.ID, graphstore.AttributeState)
		if err != nil || len(states) == 0 || states[len(states)-1].ToID != graphstore.StateGone || states[len(states)-1].Who.ID != "alice" {
			t.Errorf("after DELETE /api/v1/artifacts/%s, %s states %+v (%v), want gone last, by alice who removed the document", document.ID, node, states, err)
		}
	}
	testserver.RequireReadsAsALensNobodyWrote(t, func(read, status, login string) string {
		return fmt.Sprintf("after DELETE /api/v1/artifacts/%s, %s answers %s to %s, want 404 NOT_FOUND as for a lens nobody wrote",
			document.ID, read, status, login)
	}, testserver.LensReader{Login: "alice", As: settle.AsAlice, Lens: ld}, testserver.LensReader{Login: "the second agent", As: settle.AsSecond, Lens: lh})
}

func TestARemovalLeavesNoMeaningVectorCopyOfTheDocumentsWindows(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		disable         bool
		windows, copies int
	}{
		{name: "the removal", windows: 0, copies: 0},
		{name: "the removal with meaning_vectors_delete and the artifact's hiding trigger disabled", disable: true, windows: 0, copies: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
			issue := apitest.CreateInteractionIssue(t, handler, "MEAN", "Windows of a removed document", "# Spec\n")
			document := apitest.EmptyDocument(t, handler, issue.Key, "Windowed notes")
			apitest.SeedExec(t, database, "two embedded windows of the document", `
				insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
				select 'document_block', $1 || '#b' || g, 'text ' || g, 'h' || g, 'h' || g,
				       ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now()
				  from generate_series(1, 2) g
			`, document.ID)
			held := func() (windows, copies int) {
				t.Helper()
				if err := database.Pool.QueryRow(ctx, `
					select (select count(*)::int from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1),
					       (select count(*)::int from meaning_vectors where kind = 'document_block' and owner_id = $1)
				`, document.ID).Scan(&windows, &copies); err != nil {
					t.Fatalf("count the windows and copies of %s: %v", document.ID, err)
				}
				return windows, copies
			}
			if windows, copies := held(); windows != 2 || copies != 2 {
				t.Fatalf("before the removal %s holds %d windows and %d meaning_vectors copies, want 2 and 2", document.ID, windows, copies)
			}
			if row.disable {
				apitest.SeedExec(t, database, "meaning_vectors_delete disabled", `alter table embeddings disable trigger meaning_vectors_delete`)
				apitest.SeedExec(t, database, "the artifact's hiding trigger disabled", `alter table artifacts disable trigger meaning_vectors_artifact_hidden_delete`)
			}

			apitest.RemovedDocument(t, handler, document.ID)

			if windows, copies := held(); windows != row.windows || copies != row.copies {
				t.Fatalf("after %s %s holds %d windows and %d meaning_vectors copies, want %d and %d",
					row.name, document.ID, windows, copies, row.windows, row.copies)
			}
		})
	}
}

// A person removes a document while the marking before its project's first graph build is at the
// document's first repeat. The removal waits and succeeds, and leaves no copy of the document, and
// the marking goes on and marks the repeats of the other document.
//
// PostgreSQL chooses the order in which each of the two locks the document's copies. The test gives
// the removal the worst one: it takes every copy that the marking has not reached before the one
// that the marking holds. So a marking that shares no lock with the removal but the copies' own ends
// in a deadlock, and since the marking's session never breaks one, PostgreSQL ends the removal.
func TestARemovalThatMeetsTheFirstMarkingOfRepeatsSucceeds(t *testing.T) {
	t.Parallel()
	const windows = 10
	ctx := testwait.Context(t)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	issue := apitest.CreateInteractionIssue(t, handler, "MEAN", "Windows of a removed document", "# Spec\n")
	removed, kept := apitest.EmptyDocument(t, handler, issue.Key, "Removed notes"), apitest.EmptyDocument(t, handler, issue.Key, "Kept notes")
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, database, "windows of one text in each document", `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		select 'document_block', d.id || '#b' || g, 'text', 'text', 'text',
		       ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now()
		  from unnest($1::text[]) d(id) cross join generate_series(1, $2::int) g`, []string{removed.ID, kept.ID}, windows)
	apitest.SeedExec(t, database, "hold the marking at the removed document's first repeat", `
		create function hold_the_marking() returns trigger language plpgsql as $$
		begin
		  if new.owner_id = tg_argv[0] then
		    perform set_config('deadlock_timeout', '1h', true), set_config('lock_timeout', '0', true);
		    perform pg_advisory_xact_lock_shared(hashtext('hold the marking'));
		  end if;
		  return new;
		end $$;
		create trigger hold_the_marking before update of text_repeat on meaning_vectors
		for each row execute function hold_the_marking('`+removed.ID+`')`)
	apitest.SeedExec(t, database, "let the removal take first each copy that the marking has not reached", `
		create function take_the_free_copies() returns trigger language plpgsql as $$
		begin
		  perform from meaning_vectors where kind = 'document_block' and owner_id = tg_argv[0] for update skip locked;
		  return null;
		end $$;
		create trigger take_the_free_copies before delete on meaning_vectors
		for each statement execute function take_the_free_copies('`+removed.ID+`')`)
	gate, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Rollback(context.Background()) }()
	if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(hashtext('hold the marking'))`); err != nil {
		t.Fatal(err)
	}
	built := make(chan error, 1)
	go func() {
		_, err := database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{})
		built <- err
	}()
	storetest.WaitForLockWaiters(t, gate, 1)
	removal := make(chan *httptest.ResponseRecorder, 1)
	go func() { removal <- apitest.RemoveDocument(t, handler, removed.ID) }()
	storetest.WaitForLockWaiters(t, gate, 2)
	if err := gate.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if response := testwait.Receive(t, "the removal", removal); response.Code != http.StatusNoContent {
		t.Errorf("the removal that met the marking answered %d %s, want 204", response.Code, response.Body)
	}
	if err := testwait.Receive(t, "the marking and the graph builds", built); err != nil {
		t.Errorf("the marking that met the removal: %v", err)
	}
	var left, marked, unmarked int
	if err := database.Pool.QueryRow(ctx, `select count(*) filter (where owner_id = $1),
			count(*) filter (where owner_id = $2 and text_repeat), count(*) filter (where owner_id = $2 and not text_repeat)
		from meaning_vectors where kind = 'document_block'`, removed.ID, kept.ID).Scan(&left, &marked, &unmarked); err != nil {
		t.Fatal(err)
	}
	if left != 0 || marked != windows-1 || unmarked != 1 {
		t.Errorf("the removed document keeps %d copies, and the other has %d marked and %d unmarked, want 0, %d and 1", left, marked, unmarked, windows-1)
	}
}

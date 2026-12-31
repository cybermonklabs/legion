//go:build testhooks

package documents_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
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
		if state := testserver.StoredNodeOf(t, settle.Database, node).State; state != graphstore.StateGone {
			t.Errorf("after DELETE /api/v1/artifacts/%s, %s reads %s, want gone with the document it stood on", document.ID, node, state)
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
		{name: "the removal with meaning_vectors_delete disabled", disable: true, windows: 0, copies: 2},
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
			}

			apitest.RemovedDocument(t, handler, document.ID)

			if windows, copies := held(); windows != row.windows || copies != row.copies {
				t.Fatalf("after %s %s holds %d windows and %d meaning_vectors copies, want %d and %d",
					row.name, document.ID, windows, copies, row.windows, row.copies)
			}
		})
	}
}

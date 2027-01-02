package refs

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

const resultFormsResult = "6f1d2c3b-4a5e-4f60-8172-93a4b5c6d7e8"

func settleResultFormsAsTheReleaseBeforeDoes(t *testing.T, tx pgx.Tx, kind, id string) {
	t.Helper()
	execAll(t, tx, []any{kind, id}, `
		with grammar as (delete from refs_grammar_owed where kind = $1 and id = $2::uuid)
		delete from refs_forms_owed where kind = $1 and id = $2::uuid`, `
		with seed as (delete from refs_decisions_forms_seed_owed where kind = $1 and id = $2::uuid),
		     decisions as (delete from refs_decisions_forms_owed where kind = $1 and id = $2::uuid)
		delete from refs_store_forms_owed where kind = $1 and id = $2::uuid`)
	for _, queue := range []OwedQueue{RefsFormsOwed, RefsDecisionsFormsOwed, RefsDecisionsFormsSeedOwed, RefsStoreFormsOwed} {
		if owed := queuedRows(t, tx, queue); len(owed) != 0 {
			t.Fatalf("%s holds %v after the previous release's settle, want it empty", queue.Table(), owed)
		}
	}
	if owed := resultFormsOwed(t, tx); !slices.Equal(owed, []string{kind + " " + id}) {
		t.Fatalf("the result forms queue holds %v after the previous release's settle, want the %s owed", owed, kind)
	}
}

func TestAnOlderBuildsSettleLeavesTheTextOwedInTheResultFormsQueue(t *testing.T) {
	t.Parallel()
	tx := formsOwedFixture(t)
	body := "The result: dispatch://result/" + resultFormsResult + "."
	comment := insertIndexedItem(t, tx, ItemComment, "CORE-1", body)
	cited := []string{"result " + resultFormsResult}
	if edges := edgesFrom(t, tx, "comment", comment); !slices.Equal(edges, cited) {
		t.Fatalf("this build's index of the comment wrote the edges %v, want %v", edges, cited)
	}
	blocks := blockLinksOf(t, tx, "comment", comment)
	if len(blocks) != 1 {
		t.Fatalf("this build's index of the comment wrote the block edges %v, want one", blocks)
	}
	if owed := formsOwed(t, tx); len(owed) != 0 {
		t.Fatalf("the forms queue holds %v after this build's write, want it empty", owed)
	}
	requireNoRelayedFormsOwed(t, tx, "after this build's write")

	indexAsTheReleaseBeforeDoes := func() {
		t.Helper()
		editCommentAsABuildThatReadsNoLinkDoes(t, tx, comment)
		settleResultFormsAsTheReleaseBeforeDoes(t, tx, "comment", comment)
		if edges := edgesFrom(t, tx, "comment", comment); len(edges) != 0 {
			t.Fatalf("the comment holds the edges %v after the previous release indexed it, want none", edges)
		}
		if edges := blockLinksOf(t, tx, "comment", comment); len(edges) != 0 {
			t.Fatalf("the comment holds the block edges %v after the previous release indexed it, want none", edges)
		}
	}
	restored := func(by string) {
		t.Helper()
		if edges := edgesFrom(t, tx, "comment", comment); !slices.Equal(edges, cited) {
			t.Fatalf("%s wrote the edges %v, want %v", by, edges, cited)
		}
		if after := blockLinksOf(t, tx, "comment", comment); !slices.Equal(after, blocks) {
			t.Fatalf("%s wrote the block edges %v, want %v", by, after, blocks)
		}
		if owed := formsOwed(t, tx); len(owed) != 0 {
			t.Fatalf("the forms queue holds %v after %s, want it empty", owed, by)
		}
		requireNoRelayedFormsOwed(t, tx, "after "+by)
	}

	indexAsTheReleaseBeforeDoes()
	writeCommentAsThisBuildDoes(t, tx, comment, body)
	restored("a write of this build")

	indexAsTheReleaseBeforeDoes()
	drainOwedFrom(t, tx, RefsResultFormsOwed, "comment", comment)
	restored("the drain of the result forms queue")
}

func TestThisBuildsDocumentWriteRestoresTheResultBlockEdge(t *testing.T) {
	t.Parallel()
	tx := formsOwedFixture(t)
	document, _ := createReferenceArtifact(t, tx, "CORE-1", "CORE", "notes")
	parts := []part{{"b1", "paragraph", "The result: dispatch://result/" + resultFormsResult + "."}}
	indexDocumentVersion(t, tx, document, 1, parts)
	cited := []string{"result " + resultFormsResult}
	if edges := edgesFrom(t, tx, "artifact", document); !slices.Equal(edges, cited) {
		t.Fatalf("this build's document write stored the edges %v, want %v", edges, cited)
	}
	blocks := blockLinksOf(t, tx, "artifact", document)
	if !slices.Equal(blocks, []string{"b1 result " + resultFormsResult}) {
		t.Fatalf("this build's document write stored the block edges %v, want the result edge", blocks)
	}
	requireNoRelayedFormsOwed(t, tx, "after this build's document write")

	execAll(t, tx, []any{document, parts[0].text}, `
		insert into artifact_versions (artifact_id, number, markdown, created_at)
		values ($1::uuid, 2, $2, '2026-01-02 03:04:02+00')`)
	execAll(t, tx, []any{document}, `delete from text_links where from_kind = 'artifact' and from_id = $1::uuid`)
	if owed := formsOwed(t, tx); !slices.Equal(owed, []string{"artifact " + document}) {
		t.Fatalf("the previous release's version owes the forms queue %v, want the document", owed)
	}
	settleResultFormsAsTheReleaseBeforeDoes(t, tx, "artifact", document)
	if edges := blockLinksOf(t, tx, "artifact", document); len(edges) != 0 {
		t.Fatalf("the document holds the block edges %v after the previous release's index, want none", edges)
	}
	if edges := edgesFrom(t, tx, "artifact", document); len(edges) != 0 {
		t.Fatalf("the document holds the edges %v after the previous release's index, want none", edges)
	}

	indexDocumentVersion(t, tx, document, 3, parts)

	if edges := edgesFrom(t, tx, "artifact", document); !slices.Equal(edges, cited) {
		t.Fatalf("the new document version holds the edges %v, want %v", edges, cited)
	}
	if after := blockLinksOf(t, tx, "artifact", document); !slices.Equal(after, blocks) {
		t.Fatalf("the new document version holds the block edges %v, want %v", after, blocks)
	}
	if owed := formsOwed(t, tx); len(owed) != 0 {
		t.Fatalf("the forms queue holds %v after this build's document write, want it empty", owed)
	}
	requireNoRelayedFormsOwed(t, tx, "after this build restored the document's result block edge")
}

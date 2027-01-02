package refs

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func linkFromBlock(t testing.TB, tx pgx.Tx, document, block string, position int, excerpt, toKind, toID string) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, position)
		select a.id, $2, a.ref_key || '#' || $2, 'paragraph', 'sha', $4, 1, now(), $3 from artifacts a where a.id = $1`,
		document, block, position, excerpt); err != nil {
		t.Fatalf("write block %s of %s: %v", block, document, err)
	}
	if _, err := tx.Exec(context.Background(), `
		insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at, created_version)
		values ('artifact', $1, $2, 'mentions', $3, $4, now(), 1)`, document, block, toKind, toID); err != nil {
		t.Fatalf("link %s/%s from block %s of %s: %v", toKind, toID, block, document, err)
	}
}

func TestThePassageBesideADocumentsLinkIsThatOfItsFirstBlockWithTheLink(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	createReferenceProject(t, tx, "CORE")
	excerpts := map[string]model.GraphExcerpt{}
	var documents []string
	for _, slug := range []string{"first", "second"} {
		document, _ := createReferenceArtifact(t, tx, "", "CORE", slug)
		linkFromBlock(t, tx, document, "a9", 7, "The "+slug+" cites dispatch://CORE-1 again.", "issue", "CORE-1")
		linkFromBlock(t, tx, document, "b1", 3, "The "+slug+" cites dispatch://CORE-1.", "issue", "CORE-1")
		linkFromBlock(t, tx, document, "a0", 1, "The "+slug+" cites dispatch://CORE-2.", "issue", "CORE-2")
		excerpts[document] = model.GraphExcerpt{BlockID: "b1", Text: "The " + slug + " cites dispatch://CORE-1."}
		documents = append(documents, document)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	first, second := documents[0], documents[1]

	if stored, err := StoredExcerptsOf(ctx, database.Pool, model.Actor{}, "issue", "CORE-1", documents); err != nil || len(stored) != 2 || stored[first] != excerpts[first] || stored[second] != excerpts[second] {
		t.Fatalf("StoredExcerptsOf both = %#v, %v; want %#v", stored, err, excerpts)
	}
	if stored, err := StoredExcerptsOf(ctx, database.Pool, model.Actor{}, "issue", "CORE-1", []string{first}); err != nil || len(stored) != 1 || stored[first] != excerpts[first] {
		t.Fatalf("StoredExcerptsOf the first = %#v, %v; want its excerpt alone", stored, err)
	}
	if stored, err := StoredExcerptsOf(ctx, database.Pool, model.Actor{}, "issue", "CORE-1", []string{referencedByMissingUUID}); err != nil || len(stored) != 0 {
		t.Fatalf("StoredExcerptsOf a document that cites nothing = %#v, %v; want none", stored, err)
	}
	recorder := &recordingQueryer{inner: database.Pool}
	if stored, err := StoredExcerptsOf(ctx, recorder, model.Actor{}, "issue", "CORE-1", nil); err != nil || len(stored) != 0 || len(recorder.statements) != 0 {
		t.Fatalf("StoredExcerptsOf no documents = %#v, %v after %d statements; want none, and no statement", stored, err, len(recorder.statements))
	}

	named := model.GraphExcerpt{Text: "second"}
	edges := []Edge{
		{GraphEdge: model.GraphEdge{Kind: "mentions", Node: model.GraphNode{Kind: "artifact", ID: second}}},
		{GraphEdge: model.GraphEdge{Kind: "attached_to", Node: model.GraphNode{Kind: "artifact", ID: first}, Excerpt: &named}},
	}
	edges[0].ReplaceExcerpt(&named, ExcerptSource{Head: "second"})
	recorder = &recordingQueryer{inner: database.Pool}
	if err := SetDocumentMentionExcerpts(ctx, recorder, model.Actor{}, Query{Direction: "in", Kind: "issue", ID: "CORE-1"}, edges); err != nil {
		t.Fatalf("set the document mention excerpts: %v", err)
	}
	if edges[0].Excerpt == nil || *edges[0].Excerpt != excerpts[second] || edges[0].Source() != (ExcerptSource{}) {
		t.Errorf("the second document's mention carries %#v from %#v; want its passage %#v from no source", edges[0].Excerpt, edges[0].Source(), excerpts[second])
	}
	if edges[1].Excerpt != &named {
		t.Errorf("the first document's attachment carries %#v; want its own excerpt", edges[1].Excerpt)
	}
	if len(recorder.statements) != 1 {
		t.Errorf("SetDocumentMentionExcerpts sent %d statements; want the one read of the second document's passage", len(recorder.statements))
	}
	recorder = &recordingQueryer{inner: database.Pool}
	if err := SetDocumentMentionExcerpts(ctx, recorder, model.Actor{}, Query{Direction: "in", Kind: "issue", ID: "CORE-1"}, edges[1:]); err != nil || len(recorder.statements) != 0 {
		t.Errorf("SetDocumentMentionExcerpts of no document's mention: %v after %d statements; want no statement", err, len(recorder.statements))
	}
}

func TestANewVersionOwesTheReleaseBeforeThePassagesOfADocumentItHoldsLinksOf(t *testing.T) {
	t.Parallel()
	tx := prefixFixture(t)
	ctx := context.Background()
	owed := func(document string) (version int) {
		t.Helper()
		if err := tx.QueryRow(ctx, `select coalesce(max(version), 0) from reference_excerpt_owed where artifact_id = $1`, document).Scan(&version); err != nil {
			t.Fatalf("read what %s owes: %v", document, err)
		}
		return version
	}
	linked, _ := createReferenceArtifact(t, tx, "", "CORE", "linked-md")
	plain, _ := createReferenceArtifact(t, tx, "", "CORE", "plain-md")
	if _, err := tx.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id, excerpt_block_id, excerpt_text, excerpt_version)
		values ('artifact', $1, 'issue', 'CORE-1', 'b1', 'The old words cite CORE-1.', 1)`, linked); err != nil {
		t.Fatalf("store a passage as the release before does: %v", err)
	}
	for _, document := range []string{linked, plain} {
		if _, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 2, 'The new words cite CORE-1.', '[]')`, document); err != nil {
			t.Fatalf("write version 2 of %s: %v", document, err)
		}
	}
	if got := owed(linked); got != 2 {
		t.Errorf("version 2 of the document with a link owes the passages of version %d, want 2: the release before shows the old words", got)
	}
	if got := owed(plain); got != 0 {
		t.Errorf("version 2 of the document without a link owes the passages of version %d, want none", got)
	}
}

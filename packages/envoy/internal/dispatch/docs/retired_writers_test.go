package docs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var documentLinkRows = documentRows{"text_links", `from_kind = 'artifact' and from_id = $1::uuid`}

func TestARebuildThatWaitedOnARetirementWritesNoReferenceOfTheRetiredDocument(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	document := documentCitingWhatItsTextDoesNot(t, database, service, "retiring-references")
	var documents int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from artifacts`).Scan(&documents); err != nil {
		t.Fatalf("count the documents: %v", err)
	}
	if documents != 1 {
		t.Fatalf("the database holds %d documents, want %s alone: the rebuild could wait on another document's owner lock first", documents, document)
	}
	before := documentRowsFingerprint(t, database, documentLinkRows, document)

	report, err := runAcrossARetirement(t, database, document, "the rebuild", "the rebuild's read of it",
		func(ctx context.Context, call *store.Store) (refs.Rebuild, error) {
			return refs.RebuildAll(ctx, call.Pool, testOrigins)
		})
	if err != nil {
		t.Fatalf("rebuild every reference across the retirement of %s: %v", document, err)
	}

	if after := documentRowsFingerprint(t, database, documentLinkRows, document); after != before {
		t.Errorf("the rebuild wrote the retired document's links: it held %s rows and left %s, or rewrote one, want every row as it stood, [%s]",
			rowsOfFingerprint(before), rowsOfFingerprint(after), documentRefs(t, database, document))
	}
	if report.Documents != 0 {
		t.Errorf("the rebuild counted %d documents rebuilt, want none: its one document was retired while the rebuild waited on its owner lock",
			report.Documents)
	}
}

func TestARebuildAfterARetirementLeavesTheRetiredDocumentsRowsAsTheyStood(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := blockIndexService(t)
	document := documentCitingWhatItsTextDoesNot(t, database, service, "retired-references")
	const block = "inner"
	readBlock := func() refs.BlockVersion {
		t.Helper()
		read, err := refs.BlockTextAt(ctx, database.Pool, document, block, 1)
		if err != nil {
			t.Fatal(err)
		}
		return read
	}
	written := readBlock()
	if !written.Exists || !written.Indexed || written.Text == nil {
		t.Fatalf("block %s of version 1 reads %+v, want version 1 indexed and holding the block's text: this test would prove nothing", block, written)
	}
	retireCommitted(t, database, document)
	before := retiredDocumentFingerprints(t, database, document)
	for index, rows := range retiredDocumentRows {
		if rowsOfFingerprint(before[index]) == "0" {
			t.Fatalf("the retired document holds no row of %s, so the rebuild has none of it to leave and this test proves nothing", rows.table)
		}
	}

	report, err := refs.RebuildAll(ctx, database.Pool, testOrigins)
	if err != nil {
		t.Fatalf("rebuild every reference: %v", err)
	}

	requireRetiredDocumentRowsStood(t, database, document, "the rebuild", before)
	if report.Documents != 0 {
		t.Errorf("the rebuild counted %d documents rebuilt, want none: the database's one document is retired", report.Documents)
	}
	if read := readBlock(); !read.Exists || !read.Indexed || read.Text == nil || *read.Text != *written.Text {
		t.Errorf("after the rebuild block %s of version 1 reads %+v, want it to read %q, its text at version 1", block, read, *written.Text)
	}
}

func TestARetiredDocumentsSettlementOpensNoAskForANewAskBlock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := blockIndexService(t)
	alice := model.Actor{Kind: "user", ID: "alice"}
	typeAskBlock := func(slug string) (string, string) {
		t.Helper()
		document := writeDocumentThroughTheRequestPath(t, service, database, slug, "# Ties\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n")
		settleCurrentGeneration(t, service, document)
		block := "q-" + slug
		shaped := refs.BlockRef(refs.ArtifactRef(&coreIssue, "CORE", nil, slug, "doc", false), "r1")
		connection := service.nextConnection.Add(1)
		service.addConnection(document, connection, alice)
		editLiveTree(t, service, document, appendBlocks(t, ":::ask{#"+block+` urgency="med" multiple="false" shaped="`+shaped+`"}`+
			"\nWhich store holds the corpus of "+slug+"?\n:::\n"))
		service.removeConnection(document, connection)
		waitForLandedAppends(t, service, document)
		return document, block
	}
	shapedRows := func(document, block string) int {
		t.Helper()
		var rows int
		if err := database.Pool.QueryRow(ctx, `select count(*) from text_links where from_kind = 'artifact' and from_id = $1 and block_id = $2 and kind = $3`,
			document, block, graphstore.TupleShaped).Scan(&rows); err != nil {
			t.Fatalf("count the shaped rows of block %s of %s: %v", block, document, err)
		}
		return rows
	}
	live, liveBlock := typeAskBlock("asked-live")
	retired, retiredBlock := typeAskBlock("asked-retired")
	retireCommitted(t, database, retired)
	before := documentRowsFingerprint(t, database, documentLinkRows, retired)

	settleCurrentGeneration(t, service, live)
	settleCurrentGeneration(t, service, retired)

	if rows := askRowCount(t, service, live, liveBlock); rows != 1 || shapedRows(live, liveBlock) == 0 {
		t.Fatalf("the live twin's settlement left %d ask rows and %d shaped rows of block %s, want its ask opened and its shaped row written: this test would prove nothing",
			rows, shapedRows(live, liveBlock), liveBlock)
	}
	if rows := askRowCount(t, service, retired, retiredBlock); rows != 0 {
		t.Errorf("the retired document's settlement left %d ask rows of block %s, want none", rows, retiredBlock)
	}
	if after := documentRowsFingerprint(t, database, documentLinkRows, retired); after != before {
		t.Errorf("the retired document's settlement wrote its links: they were %s rows and it left %s, or rewrote one, %d of them shaped rows of block %s, want every row as it stood",
			rowsOfFingerprint(before), rowsOfFingerprint(after), shapedRows(retired, retiredBlock), retiredBlock)
	}
	recorded, err := readRecordedAskAuthors(ctx, database.Pool, retired)
	if err != nil {
		t.Fatalf("read the retired document's recorded ask block authors: %v", err)
	}
	if author, ok := recorded[retiredBlock]; !ok || !author.SameAs(alice) {
		t.Errorf("block %s of the retired document has the recorded author %+v (recorded %t), want alice, as a closed issue's settlement records it",
			retiredBlock, author, ok)
	}
}

func documentCitingWhatItsTextDoesNot(t *testing.T, database *store.Store, service *Service, slug string) string {
	t.Helper()
	document := writeDocumentThroughTheRequestPath(t, service, database, slug, nestedSpec(slug))
	settle(t, database, document)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
		values ('artifact', $1, '', 'mentions', 'issue', 'CORE-1', now())
	`, document); err != nil {
		t.Fatalf("write a link the text of %s does not hold: %v", slug, err)
	}
	if held := documentRefs(t, database, document); held != "issue:CORE-1, issue:CORE-2" {
		t.Fatalf("the links of %s are [%s], want the one to CORE-2 its text cites and the one to CORE-1 it does not", slug, held)
	}
	return document
}

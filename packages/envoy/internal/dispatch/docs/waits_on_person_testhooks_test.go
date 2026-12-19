//go:build testhooks

package docs

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestATypeWaitsOnAPersonByTheStoresManifest(t *testing.T) {
	// Not parallel: installs pmdoc's process-wide block schema through schemanodes.InstallFromStore.
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	database := storetest.Open(t)
	useInquiryAsTheWaitingType(t, database)
	const markdown = inquiryBlock + "\n" + nonwaitingAskBlock
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse the document against the store's schema: %v", err)
	}
	var visited []string
	pmdoc.WalkAskBlocks(tree, func(id string) { visited = append(visited, id) })
	if !slices.Equal(visited, []string{"q1"}) {
		t.Errorf("WalkAskBlocks visited %q, want only %q", visited, "q1")
	}
	askOnly, err := pmdoc.Parse(nonwaitingAskBlock)
	if err != nil {
		t.Fatal(err)
	}
	if pmdoc.HoldsAskBlock(askOnly) {
		t.Error("HoldsAskBlock returned true for a1 alone, want false")
	}

	artifactID := createDocument(t, database, "# First")
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	if _, err := joinedReplaceText(service, artifactID, markdown, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("upload the document with q1 and a1: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	if rows := askRowsOn(t, service, artifactID); len(rows) != 1 || blockOf(rows[0]) != "q1" || rows[0].State != "open" {
		t.Errorf("upload's asks: %s; want one open ask on q1 and none on a1", askRowSummaries(rows))
	}
}

// The decisions step's read of an issue's ask blocks (issueRestore.readState) takes the blocks of
// every type the store's manifest says waits on a person, and no block of a type it does not: with
// `inquiry` waiting and `ask` cleared, the read holds the document's inquiry block q1 as an ask
// block and not its ask block a1, both in the block index's rows it selects and in the type it
// reads off each. A read that names the type `ask` holds a1 and not q1.
func TestTheRestoreReadsTheBlocksOfATypeThatWaitsOnAPersonByTheStoresManifest(t *testing.T) {
	// Not parallel: installs pmdoc's process-wide block schema through schemanodes.InstallFromStore.
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	database := storetest.Open(t)
	useInquiryAsTheWaitingType(t, database)
	ctx := t.Context()

	artifactID := createDocument(t, database, "# First")
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	if _, err := joinedReplaceText(service, artifactID, inquiryBlock+"\n"+nonwaitingAskBlock, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("upload the document with q1 and a1: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	var indexed []string
	rows, err := database.Pool.Query(ctx, `select block_id || ':' || type from document_blocks where artifact_id = $1 and block_id in ('q1', 'a1') order by block_id`, artifactID)
	if err != nil {
		t.Fatalf("read the block index of the document: %v", err)
	}
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("read a row of the block index: %v", err)
		}
		indexed = append(indexed, row)
	}
	rows.Close()
	if !slices.Equal(indexed, []string{"a1:ask", "q1:inquiry"}) {
		t.Fatalf("the block index holds %q, want a1 as an ask block and q1 as an inquiry block", indexed)
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read's transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(ctx) })
	// The spec is a document the issue does not hold, so the read selects the document's blocks by
	// their type alone.
	r := &issueRestore{tx: tx, issue: "DOC-1", spec: issueDocument{id: uuid.NewString()}}
	if err := r.readState(ctx, false); err != nil {
		t.Fatalf("read the issue's state: %v", err)
	}
	if held := r.askBlocks[artifactID]; !held["q1"] || held["a1"] || len(held) != 1 {
		t.Errorf("the read holds the ask blocks %v of the document, want q1, the inquiry block, alone", held)
	}
}

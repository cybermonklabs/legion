//go:build !race

package docs

import (
	"context"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestFiftyRewritesByWordsKeepTheHistorySmall(t *testing.T) {
	t.Parallel()
	checkRewrittenHistoryStaysSmall(t, (*docstest.RewrittenText).RewriteWords)
}

func TestFiftyRewritesByParagraphsKeepTheHistorySmall(t *testing.T) {
	t.Parallel()
	checkRewrittenHistoryStaysSmall(t, (*docstest.RewrittenText).RewriteParagraphs)
}

func checkRewrittenHistoryStaysSmall(t *testing.T, rewrite func(*docstest.RewrittenText) []model.EditOp) {
	t.Helper()
	database := storetest.Open(t)
	versioned := NewPgVersioned(database)
	artifactID := createDocument(t, database, "history")
	started := time.Now()
	rows := make(chan madeRow)
	go sendRewrites(t.Context(), rows, rewrite)
	var last *pmdoc.Node
	appended := 0
	for row := range rows {
		if row.err != nil {
			t.Fatalf("write rewrite %d: %v", appended, row.err)
		}
		if _, err := versioned.AppendUpdate(context.Background(), artifactID, row.update); err != nil {
			t.Fatalf("append rewrite %d: %v", appended, err)
		}
		if appended > 0 {
			compactStored(t, versioned, database, artifactID)
		}
		last = row.tree
		appended++
	}
	stored := storedUpdateBytes(t, database, artifactID)
	t.Logf("%d rewrites left %d bytes and took %v", docstest.TextRewrites, stored, time.Since(started))

	held, err := treeOf(loadDocument(t, versioned, artifactID).Doc)
	if err != nil {
		t.Fatalf("read the stored document: %v", err)
	}
	if !held.EqualWithBlockIDs(last) {
		t.Fatal("the stored document reads otherwise than the last rewrite")
	}
	if stored > docstest.RewrittenHistoryMaxBytes {
		t.Fatalf("%d rewrites left %d bytes, want at most %d", docstest.TextRewrites, stored, docstest.RewrittenHistoryMaxBytes)
	}
}

type madeRow struct {
	update []byte
	tree   *pmdoc.Node
	err    error
}

func sendRewrites(ctx context.Context, rows chan<- madeRow, rewrite func(*docstest.RewrittenText) []model.EditOp) {
	defer close(rows)
	made := docstest.NewRewrittenText(docstest.RewrittenParagraphs, docstest.RewrittenWords)
	doc := newDocumentCopy(crdt.WithClientID(rewriteClient(0)))
	for number := range docstest.TextRewrites + 1 {
		if number > 0 {
			rewrite(made)
			doc = doc.Clone(documentCopyOptions(maxUpdateItems, crdt.WithClientID(rewriteClient(number)))...)
			crdt.RunGC(doc)
		}
		var row madeRow
		if row.tree, row.err = pmdoc.Parse(made.Markdown()); row.err == nil {
			row.update, row.err = writtenRow(doc, func(*pmdoc.Node) *pmdoc.Node { return row.tree })
		}
		select {
		case rows <- row:
		case <-ctx.Done():
			return
		}
		if row.err != nil {
			return
		}
	}
}

func rewriteStored(t *testing.T, versioned *PgVersioned, artifactID string, number int, next func(held *pmdoc.Node) *pmdoc.Node) {
	t.Helper()
	ctx := context.Background()
	loaded, err := versioned.Load(ctx, artifactID)
	if err != nil {
		t.Fatalf("load the document for rewrite %d: %v", number, err)
	}
	doc := newDocumentCopy(crdt.WithClientID(rewriteClient(number)))
	if err := decodeStoredState(doc, loaded.Update); err != nil {
		t.Fatalf("open the document for rewrite %d: %v", number, err)
	}
	row, err := writtenRow(doc, next)
	if err != nil {
		t.Fatalf("write rewrite %d: %v", number, err)
	}
	if _, err := versioned.AppendUpdate(ctx, artifactID, row); err != nil {
		t.Fatalf("append rewrite %d: %v", number, err)
	}
}

func rewriteClient(number int) crdt.ClientID { return crdt.ClientID(1<<31 + number) }

func writtenRow(doc *crdt.Doc, next func(held *pmdoc.Node) *pmdoc.Node) ([]byte, error) {
	before := doc.StateVector()
	fragment := doc.GetXmlFragment(fragmentName)
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		var held *pmdoc.Node
		if len(before) > 0 {
			var err error
			if held, err = treeOfTransaction(txn, fragment); err != nil {
				return err
			}
		}
		valid, err := pmdoc.ValidateDocument(next(held), "a rewrite")
		if err != nil {
			return err
		}
		return pmdoc.UpdateDocument(txn, fragment, valid, held)
	}); err != nil {
		return nil, err
	}
	return crdt.EncodeStateAsUpdateV1(doc, before), nil
}

func compactStored(t *testing.T, versioned *PgVersioned, database *store.Store, artifactID string) {
	t.Helper()
	if _, err := versioned.Compact(context.Background(), artifactID, 1); err != nil {
		t.Fatalf("compact the document: %v", err)
	}
	if rows := storedUpdateCount(t, database, artifactID); rows != 1 {
		t.Fatalf("the compaction left %d rows, want 1", rows)
	}
}

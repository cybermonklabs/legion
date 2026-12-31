//go:build !race

package docs

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

const (
	pastCapFirst  = "Commented words stand here.\n"
	pastCapNewest = "Commented words stand here.\n\nTyped after the last saved version.\n"
)

func storeHistoryPastTheCap(t *testing.T, service *Service, artifactID string, last func(*crdt.Transaction, *crdt.YXmlFragment) error) {
	t.Helper()
	persist := NewPgVersioned(service.store)
	stored, err := persist.Load(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("load the document before its history grows: %v", err)
	}
	page := newProofHistory(t, 7, stored.Update).doc
	fragment, array := page.GetXmlFragment(fragmentName), page.GetArray(oversizedArray)
	const items = maxUpdateItems/2 + 1
	for _, write := range []func(*crdt.Transaction, *crdt.YXmlFragment) error{
		func(*crdt.Transaction, *crdt.YXmlFragment) error { return nil },
		last,
	} {
		before := page.StateVector()
		if err := page.TransactE(func(txn *crdt.Transaction) error {
			for range items {
				array.Insert(txn, 0, []any{1})
			}
			return write(txn, fragment)
		}); err != nil {
			t.Fatalf("write an update of %d items: %v", items, err)
		}
		appendUpdates(t, persist, artifactID, crdt.EncodeStateAsUpdateV1(page, before))
	}
	if _, err := persist.LoadDocument(context.Background(), artifactID); !errors.Is(err, ErrDocumentUnloadable) {
		t.Fatalf("load the history past the cap: %v, want ErrDocumentUnloadable", err)
	}
}

func typeTheNewestText(t *testing.T) func(*crdt.Transaction, *crdt.YXmlFragment) error {
	t.Helper()
	newest, err := pmdoc.Parse(pastCapNewest)
	if err != nil {
		t.Fatalf("parse the newest text: %v", err)
	}
	return func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			return err
		}
		tree.Children = append(tree.Children, newest.Children[1])
		return pmdoc.Update(txn, fragment, tree)
	}
}

//nolint:paralleltest // it holds a history of over a million items.
func TestARebuildPastTheCapOfItemsKeepsTheNewestTextAndItsComment(t *testing.T) {
	const commentID, quote, body = "00000000-0000-4000-8000-000000000071", "Commented words", "Is this so?"
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	letTheColdFoldFinish(t)
	seedServiceText(t, service, artifactID, pastCapFirst)
	commentOnQuote(t, service, artifactID, commentID, quote, body)
	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("close the document's room: %v", err)
	}
	storeHistoryPastTheCap(t, service, artifactID, typeTheNewestText(t))
	saved := savedVersionsOf(t, service, artifactID)

	if _, _, err := rebuildDocument(t, service, artifactID, nil); err != nil {
		t.Fatalf("rebuild the document: %v", err)
	}
	if text, err := service.Text(context.Background(), artifactID); err != nil || text != pastCapNewest {
		t.Fatalf("the rebuilt document reads %q (%v), want its newest text once: %q", text, err, pastCapNewest)
	}
	requireCommentKept(t, service, artifactID, commentID, quote, body)
	settleCurrentGeneration(t, service, artifactID)
	after := savedVersionsOf(t, service, artifactID)
	if number := len(saved) + 1; len(after) != number || after[number] != pastCapNewest {
		t.Fatalf("the versions after the settlement are %v, want one more than %v, holding the newest text", after, saved)
	}
	requireCommentKept(t, service, artifactID, commentID, quote, body)
}

//nolint:paralleltest // it holds a history of over a million items.
func TestARebuildPastTheCapOfItemsKeepsTheNewestTextBesideAWaitingDelete(t *testing.T) {
	logs, logger := testLogger(slog.LevelInfo)
	service, artifactID := newTestServiceTo(t, logger)
	service.settle = time.Hour
	letTheColdFoldFinish(t)
	seedServiceText(t, service, artifactID, pastCapFirst)
	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("close the document's room: %v", err)
	}
	storeHistoryPastTheCap(t, service, artifactID, typeTheNewestText(t))
	persist := service.persistence.(*PgVersioned)
	appendUpdates(t, persist, artifactID, storedOrderHex(t, "000114010101"))
	saved := savedVersionsOf(t, service, artifactID)

	if _, err := persist.LoadDocument(context.Background(), artifactID); !errors.Is(err, ErrDocumentUnloadable) {
		t.Errorf("load the history past the cap beside a waiting delete: %v, want ErrDocumentUnloadable", err)
	}
	ageUpdatesThrough(t, service.store, artifactID, everyVersion, time.Hour)
	if result, err := persist.compactRoom(context.Background(), artifactID, tailRule, true); err != nil || result.outcome != compactUnfoldable {
		t.Errorf("compact the history past the cap beside a waiting delete: %+v (%v), want its rows left as unfoldable", result, err)
	}
	if line := linesHolding(logs.String(), "compaction leaves them as stored"); !strings.Contains(line, artifactID) {
		t.Errorf("the compaction logged %q, want the line that names the document", line)
	}

	report, _, err := rebuildDocument(t, service, artifactID, nil)
	if err != nil {
		t.Fatalf("rebuild the document: %v", err)
	}
	requireSource(t, report, FromStoredUpdates, len(saved))
	if text, err := service.Text(context.Background(), artifactID); err != nil || text != pastCapNewest {
		t.Fatalf("the rebuilt document reads %q (%v), want its newest text once: %q", text, err, pastCapNewest)
	}
	requireWaitingLog(t, linesHolding(logs.String(), "rebuilt a document's history"), 1, 0, 0, 1)
}

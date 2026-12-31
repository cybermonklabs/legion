//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

type lastRow func(txn *crdt.Transaction, fragment *crdt.YXmlFragment, marks *crdt.YMap, content string)

func markFirstWord(txn *crdt.Transaction, fragment *crdt.YXmlFragment, _ *crdt.YMap, mark string) {
	firstText(fragment).Format(txn, 0, 4, crdt.Attributes{mark: crdt.Attributes{}})
}

func insertWords(txn *crdt.Transaction, fragment *crdt.YXmlFragment, _ *crdt.YMap, words string) {
	firstText(fragment).Insert(txn, 0, words, nil)
}

func insertWordAndDeleteTheRest(txn *crdt.Transaction, fragment *crdt.YXmlFragment, _ *crdt.YMap, words string) {
	text := firstText(fragment)
	text.Insert(txn, 0, words, nil)
	text.Delete(txn, 3, len(words)-3)
}

func recordComment(txn *crdt.Transaction, _ *crdt.YXmlFragment, marks *crdt.YMap, id string) {
	marks.Set(txn, id, map[string]any{"kind": "comment", "text": "Does it wait?"})
}

func insertElement(txn *crdt.Transaction, fragment *crdt.YXmlFragment, _ *crdt.YMap, name string) {
	fragment.InsertElement(txn, 0, crdt.NewYXmlElement(name))
}

func firstText(fragment *crdt.YXmlFragment) *crdt.YXmlText {
	return fragment.Children()[0].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
}

func rewrittenRowsWith(t *testing.T, history [][]byte, write lastRow, content string) [][]byte {
	t.Helper()
	doc := documentOfRows(t, history, crdt.WithClientID(200))
	before := doc.StateVector()
	fragment, marks := doc.GetXmlFragment(fragmentName), doc.GetMap(marksMapName)
	doc.Transact(func(txn *crdt.Transaction) { write(txn, fragment, marks, content) })
	return append(slices.Clone(history), crdt.EncodeStateAsUpdateV1(doc, before))
}

func documentOfRows(t *testing.T, rows [][]byte, options ...crdt.DocOption) *crdt.Doc {
	t.Helper()
	doc := newDocumentCopy(options...)
	for index, row := range rows {
		if err := decodeStoredState(doc, row); err != nil {
			t.Fatalf("apply row %d: %v", index+1, err)
		}
	}
	return doc
}

func TestACompactionKeepsTheOldStateWhenTheMergeReadsOtherwise(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for number, test := range []struct {
		name         string
		write        lastRow
		held, merged string
		differs      string
	}{
		{"a mark missing", markFirstWord, "strong", "emphasis", "tree"},
		{"a word moved", insertWords, "one two ", "two one ", "tree"},
		{"a comment's record missing", recordComment, "c2", "c3", "margin records"},
		{"other clocks", insertWordAndDeleteTheRest, "one two", "one two three", "clocks"},
		{"a tree outside the schema", insertElement, "callout", "", ""},
		{"an element of a newer build", insertElement, UnknownElementForTest, "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			logs, logger := testLogger(slog.LevelWarn)
			versioned := NewPgVersioned(database)
			versioned.logger = logger
			artifactID := createIssueDocument(t, database, number+1, "history")
			prefix := rewrittenRows(t)
			history := rewrittenRowsWith(t, prefix, test.write, test.held)
			if test.merged != "" {
				other := documentOfRows(t, rewrittenRowsWith(t, prefix, test.write, test.merged))
				before, err := contentOf(documentOfRows(t, history))
				if err != nil {
					t.Fatalf("read the held fixture: %v", err)
				}
				after, err := contentOf(other)
				if err != nil {
					t.Fatalf("read the merged fixture: %v", err)
				}
				for what, equal := range map[string]bool{
					"clocks":         crdt.EqualSnapshots(before.snapshot, after.snapshot),
					"tree":           before.tree.EqualWithBlockIDs(after.tree),
					"margin records": bytes.Equal(before.margin, after.margin),
				} {
					if equal != (what != test.differs) {
						t.Fatalf("the fixtures' %s compare equal=%t, want only %s to differ", what, equal, test.differs)
					}
				}
				versioned.duringHistoryMerge = func(*crdt.Doc) *crdt.Doc { return other }
			}
			appendUpdates(t, versioned, artifactID, history...)
			want, _, misread, err := fold(ctx, memoryUpdates(history), maxUpdateItems)
			if err != nil || misread != nil {
				t.Fatalf("fold the history: %v, misread %v", err, misread)
			}

			if result := compactAged(t, versioned, database, artifactID); result.outcome != compactCompacted || result.deleted != len(history)-1 {
				t.Fatalf("the compaction ended as %+v, want %d rows folded", result, len(history))
			}
			requireOneStoredRow(t, database, artifactID, want)
			warned := slices.Collect(strings.Lines(logs.String()))
			if test.differs == "" {
				if len(warned) != 0 {
					t.Fatalf("the compaction warned %q, want no warning", warned)
				}
				return
			}
			if len(warned) != 1 || !strings.Contains(warned[0], keptWithoutMerge) || !strings.Contains(warned[0], test.differs) {
				t.Fatalf("the compaction warned %q, want one line that says %q and names the %s", warned, keptWithoutMerge, test.differs)
			}
		})
	}
}

func TestACompactionWhoseReadEndsBeforeTheMergeLeavesTheMergeToTheNext(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	versioned := NewPgVersioned(database)
	readCtx, endRead := context.WithCancel(ctx)
	defer endRead()
	versioned.duringHistoryMerge = func(readBack *crdt.Doc) *crdt.Doc {
		endRead()
		return readBack
	}
	artifactID := createDocument(t, database, "history")
	history := rewrittenRows(t)
	appendUpdates(t, versioned, artifactID, history...)
	ageUpdatesThrough(t, database, artifactID, everyVersion, time.Hour)
	stored := storedRows(t, database, artifactID)
	pool, err := database.Pool.Compaction()
	if err != nil {
		t.Fatal(err)
	}
	if folded, _, err := versioned.readCompactionWithin(readCtx, pool, artifactID, tailRule); !errors.Is(err, context.Canceled) || folded.rows != nil {
		t.Fatalf("the compaction's read that ended before the merge gave %d rows to store, and %v, want none and %v", len(folded.rows), err, context.Canceled)
	}
	compactCtx, endCompaction := context.WithCancel(ctx)
	defer endCompaction()
	endRead = endCompaction
	if result, err := versioned.compactRoom(compactCtx, artifactID, tailRule, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("the compaction whose read ended before the merge answered %+v and %v, want %v", result, err, context.Canceled)
	}
	requireRowsAsStored(t, database, artifactID, stored)
	requireOwed(t, database, "the document whose compaction ended before its merge", artifactID)

	if result := compactAged(t, versioned, database, artifactID); result.outcome != compactCompacted {
		t.Fatalf("the next compaction ended as %+v, want the document compacted", result)
	}
	state, readBack, misread, err := fold(ctx, memoryUpdates(history), maxUpdateItems)
	if err := errors.Join(misread, err); err != nil {
		t.Fatalf("fold the history: %v", err)
	}
	merged, err := NewPgVersioned(nil).mergeDeleted(ctx, state, readBack)
	if err != nil {
		t.Fatalf("merge the deleted items: %v", err)
	}
	requireOneStoredRow(t, database, artifactID, merged)
}

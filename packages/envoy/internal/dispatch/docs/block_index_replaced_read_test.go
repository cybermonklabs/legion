//go:build testhooks

package docs

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type replacedAfterFirstLoad struct {
	VersionedStore
	replace func()
}

func (s replacedAfterFirstLoad) LoadDocument(ctx context.Context, room string) (LoadedDocument, error) {
	loaded, err := s.VersionedStore.LoadDocument(ctx, room)
	s.replace()
	return loaded, err
}

// A document that no build can read can be replaced by one that reads while a pass that found it
// unreadable waits for its owner. The pass leaves the document owed, so the next one reads the
// replacement: stored with no blocks, the document would have none until its next version.
func TestAPassThatReadAnUnreadableDocumentLeavesItsReplacementOwed(t *testing.T) {
	t.Parallel()
	const cites = " cites " + olderReadMention + ".\n"
	outsideSchema := OutsideSchemaCorruptionsForTest[0].Corrupt
	undecodable := func(ctx context.Context, database *store.Store, document string) error {
		_, err := database.Pool.Exec(ctx, `update doc_updates set update = '\xff'::bytea where artifact_id = $1`, document)
		return err
	}
	upload := func(t *testing.T, service *Service, document string) {
		uploadDocumentVersion(t, service.store, service, document, "The replacement"+cites)
	}
	rebuild := func(t *testing.T, service *Service, document string) {
		if _, _, err := rebuildDocument(t, service, document, nil); err != nil {
			t.Errorf("rebuild the document: %v", err)
		}
	}
	index := func(ctx context.Context, service *Service, document string) (bool, error) {
		indexed, _, err := service.indexOwedDocument(ctx, owedDocument{id: document, version: 1}, nil)
		return indexed, err
	}
	for _, row := range []struct {
		name    string
		corrupt func(context.Context, *store.Store, string) error
		reads   error
		replace func(*testing.T, *Service, string)
		pass    func(context.Context, *Service, string) (bool, error)
		windows bool
	}{
		{"the windows of an uploaded version", outsideSchema, ErrDocOutsideSchema, upload, func(ctx context.Context, s *Service, d string) (bool, error) { return s.windowDocument(ctx, d) }, true},
		{"the windows of a rebuild, which writes no version", undecodable, ErrDocumentUnloadable, rebuild, func(ctx context.Context, s *Service, d string) (bool, error) { return s.windowDocument(ctx, d) }, true},
		{"the blocks of a rebuild, which writes no version", undecodable, ErrDocumentUnloadable, rebuild, index, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database, service := blockIndexService(t)
			document := writeIndexedDocument(t, database, service, "unreadable-then-replaced", "The first paragraph"+cites)
			settle(t, database, document)
			if err := service.Evict(ctx, document); err != nil {
				t.Fatal(err)
			}
			if err := row.corrupt(ctx, database, document); err != nil {
				t.Fatal(err)
			}
			if _, _, _, err := service.indexedRead(ctx, document); !errors.Is(err, row.reads) {
				t.Fatalf("setup: the document reads %v before its replacement, want %v", err, row.reads)
			}
			owe := func() { oweWindows(t, database, document, "the document") }
			if !row.windows {
				owe = func() {
					if err := oweDocumentIndex(ctx, database.Pool, document, service.markingRule); err != nil {
						t.Error(err)
					}
				}
			}
			owe()
			deps := testServiceDeps(database)
			deps.Persistence, deps.Settle = replacedAfterFirstLoad{NewPgVersioned(database), sync.OnceFunc(func() {
				row.replace(t, service, document)
				owe()
			})}, time.Hour
			reader := newSeamService(t, deps)

			if wrote, err := row.pass(ctx, reader, document); err != nil || wrote {
				t.Fatalf("the pass that read the unreadable document answered wrote=%t, %v; want nothing written", wrote, err)
			}
			for range 3 {
				reconcileBlockIndex(t, service, "")
			}
			if blocks, windows := documentBlockRows(t, database, document), windowTextsOf(t, database, refs.DocumentWindowKind, document); len(blocks) == 0 || len(windows) == 0 {
				t.Fatalf("after three later passes the replacement has %d blocks and %d windows, want some of each", len(blocks), len(windows))
			}
		})
	}
}

func TestAPassThatReadADocumentBeforeItsBlockIDWasStoredLeavesItOwed(t *testing.T) {
	t.Parallel()
	database, writer := blockIndexService(t)
	holdRoomsResident(t, writer)
	document := writeIndexedDocument(t, database, writer, "named-before-the-lock", "First paragraph.\n\nLast paragraph.\n")
	settle(t, database, document)
	retypeLastParagraph(t, writer, document, func(*pmdoc.Node) string { return "" })
	oweWindows(t, database, document, "the edited document")
	deps := testServiceDeps(database)
	deps.Persistence = replacedAfterFirstLoad{NewPgVersioned(database), sync.OnceFunc(func() { settleCurrentGeneration(t, writer, document) })}
	reader := newSeamService(t, deps)

	windowed, err := reader.windowDocument(t.Context(), document)
	if pending, pendingErr := settlementPending(t.Context(), database.Pool, document); pending || pendingErr != nil {
		t.Fatalf("after the pass's read the document's settlement is pending %t (%v): this case proves nothing", pending, pendingErr)
	}
	if err != nil || windowed || !owesWindows(t, database, document) {
		t.Fatalf("the pass that read the document without the ID answered %t, %v and left it owed %t, want nothing written and the document owed", windowed, err, owesWindows(t, database, document))
	}
	passWindows(t, reader, document, "after the ID was stored")
	requireEveryBlockCovered(t, reader, document, 2)
}

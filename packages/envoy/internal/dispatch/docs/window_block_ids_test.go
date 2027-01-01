//go:build testhooks

package docs

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TestTheWindowsCoverABlockOnceItsIDIsStored(t *testing.T) {
	t.Parallel()
	settleNamed := func(t *testing.T, service *Service, document string) {
		t.Helper()
		if unnamed := pmdoc.BlockIDRepairCount(liveTree(t, service, document)); unnamed != 0 {
			t.Fatalf("the edit left %d blocks without an ID for the settlement to give, so this case proves nothing", unnamed)
		}
		settleCurrentGeneration(t, service, document)
	}
	rebuildFrom := func(markdown *string) func(*testing.T, *Service, string) {
		return func(t *testing.T, service *Service, document string) {
			t.Helper()
			if err := service.Evict(t.Context(), document); err != nil {
				t.Fatal(err)
			}
			passWindows(t, service, document, "before the rebuild")
			membershipExec(t, service.store, `update doc_updates set update = '\xff'::bytea where artifact_id = $1`, document)
			if _, _, err := rebuildDocument(t, service, document, markdown); err != nil {
				t.Fatal(err)
			}
		}
	}
	markdown := "First paragraph.\n\nLast paragraph.\n"
	for _, test := range []struct {
		name  string
		store func(*testing.T, *Service, string)
	}{
		{"by the document's settlement", settleCurrentGeneration},
		{"by the settlement of a retired document whose index holds no version", func(t *testing.T, service *Service, document string) {
			t.Helper()
			membershipExec(t, service.store, `update document_block_versions set version = null where artifact_id = $1`, document)
			retireCommitted(t, service.store, document)
			settleCurrentGeneration(t, service, document)
		}},
		{"by the close of its issue", func(t *testing.T, service *Service, _ string) {
			t.Helper()
			if err := joinedWrite(service, func(ctx context.Context) error { return service.PrepareIssueClose(ctx, "CORE-1", nil) }); err != nil {
				t.Fatal(err)
			}
		}},
		{"by the backfill of block IDs", func(t *testing.T, service *Service, document string) {
			t.Helper()
			if report := service.backfillBlockIDs(t.Context(), document); report.Err != nil || report.Stamped != 1 {
				t.Fatalf("the backfill reports %+v, want one block ID stored", report)
			}
		}},
		{"by an edit through the API", func(t *testing.T, service *Service, document string) {
			t.Helper()
			if _, err := joinedApplyOps(service, document, []model.EditOp{
				{Op: "replace", Find: "First", With: "Second"}, {Op: "replace", Find: "Second", With: "First"},
			}, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
				t.Fatal(err)
			}
			settleNamed(t, service, document)
		}},
		{"by a browser", func(t *testing.T, service *Service, document string) {
			t.Helper()
			retypeLastParagraph(t, service, document, func(*pmdoc.Node) string { return "named-by-the-browser" })
			settleNamed(t, service, document)
		}},
		{"by a rebuild from the saved version", rebuildFrom(nil)},
		{"by a rebuild from the same markdown", rebuildFrom(&markdown)},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database, service := blockIndexService(t)
			holdRoomsResident(t, service)
			document := writeIndexedDocument(t, database, service, "retyped", markdown)
			settle(t, database, document)
			passWindows(t, service, document, "before the edit")

			retypeLastParagraph(t, service, document, func(*pmdoc.Node) string { return "" })
			oweWindows(t, database, document, "the edited document")
			passWindows(t, service, document, "with a block that has no ID")
			if covered := coveredBlocks(t, database, document); len(covered) != 1 {
				t.Fatalf("with a block that has no ID the windows cover %q, want the first paragraph alone", covered)
			}

			test.store(t, service, document)
			if version := latestVersionNumber(t, service, document); version != 1 {
				t.Fatalf("the ID was stored with version %d, want no new version, or this case proves nothing", version)
			}
			if !owesWindows(t, database, document) {
				t.Error("the document owes no windows once the block ID is stored")
			}
			passWindows(t, service, document, "after the ID was stored")
			requireEveryBlockCovered(t, service, document, 2)
		})
	}
}

func TestABlockIDOfAFullDocumentReachesItsWindows(t *testing.T) {
	t.Parallel()
	const typed = "Typed one.\n"
	for _, test := range []struct {
		name string
		id   func(*pmdoc.Node)
	}{
		{"stored by the settlement without its repair", nil},
		{"in the store before its settlement", func(block *pmdoc.Node) { block.SetID("stored-before-the-settlement") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			full := newLimitedDocument(t, testItemLimit, limitedText+limitedAsk, typed, 1)
			membershipExec(t, full.database, `update artifact_versions set markdown = $2 where artifact_id = $1`, full.id,
				docMarkdown(loadDocument(t, NewPgVersioned(full.database), full.id).Doc))
			membershipExec(t, full.database, `update document_block_versions set version = 1, windows_owed_at = now() where artifact_id = $1`, full.id)
			requireTyped := func(want bool, when string) {
				t.Helper()
				texts := strings.Join(slices.Collect(maps.Values(windowTextsOf(t, full.database, refs.DocumentWindowKind, full.id))), "\n")
				if !strings.Contains(texts, strings.TrimSpace(limitedText)) || strings.Contains(texts, strings.TrimSpace(typed)) != want {
					t.Errorf("%s the windows read %q, want the kept paragraph, and the typed one %t", when, texts, want)
				}
			}
			passWindows(t, full.service, full.id, "before the block has an ID")
			requireTyped(false, "before the block has an ID")
			if test.id != nil {
				full.updateStored(func(tree *pmdoc.Node) *pmdoc.Node {
					test.id(tree.Children[len(tree.Children)-1])
					return tree
				})
				if err := full.service.Evict(t.Context(), full.id); err != nil {
					t.Fatal(err)
				}
			}

			for _, when := range []string{"after its repair was refused", "after its repair was refused again"} {
				settleNow(full.service, full.id)
				full.requireOwed(true, when)
				if !owesWindows(t, full.database, full.id) {
					t.Fatalf("%s the document owes no windows", when)
				}
				passWindows(t, full.service, full.id, when)
				requireTyped(true, when)
			}
			if version := latestVersionNumber(t, full.service, full.id); version != 1 {
				t.Fatalf("the settlements wrote version %d, want no new version, or this case proves nothing", version)
			}
		})
	}
}

func TestAPassThatReadADocumentBeforeABlockIDWasStoredLeavesItOwed(t *testing.T) {
	t.Parallel()
	missing := func(*pmdoc.Node) string { return "" }
	for _, test := range []struct {
		name          string
		before, after func(*testing.T, *Service, string)
	}{
		{"the read lacks an ID", func(t *testing.T, writer *Service, document string) {
			t.Helper()
			retypeLastParagraph(t, writer, document, missing)
		}, settleCurrentGeneration},
		{"the read holds an ID that goes", func(*testing.T, *Service, string) {}, func(t *testing.T, writer *Service, document string) {
			t.Helper()
			retypeLastParagraph(t, writer, document, missing)
			settleCurrentGeneration(t, writer, document)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database, writer := blockIndexService(t)
			holdRoomsResident(t, writer)
			document := writeIndexedDocument(t, database, writer, "named-before-the-lock", "First paragraph.\n\nLast paragraph.\n")
			settle(t, database, document)
			test.before(t, writer, document)
			oweWindows(t, database, document, "the document")
			deps := testServiceDeps(database)
			deps.Persistence = replacedAfterFirstLoad{NewPgVersioned(database), sync.OnceFunc(func() { test.after(t, writer, document) })}
			reader := newSeamService(t, deps)

			windowed, err := reader.windowDocument(t.Context(), document)
			if pending, pendingErr := settlementPending(t.Context(), database.Pool, document); pending || pendingErr != nil {
				t.Fatalf("after the pass's read the document's settlement is pending %t (%v): this case proves nothing", pending, pendingErr)
			}
			if owed := owesWindows(t, database, document); err != nil || windowed || !owed {
				t.Fatalf("the pass of the earlier read answered %t, %v and left the document owed %t, want nothing written and the document owed", windowed, err, owed)
			}
			passWindows(t, reader, document, "after the ID was stored")
			requireEveryBlockCovered(t, reader, document, 2)
		})
	}
}

func TestTypingDuringAPassDoesNotHoldBackTheWindowsOfTheLatestVersion(t *testing.T) {
	t.Parallel()
	database, writer := blockIndexService(t)
	document := writeIndexedDocument(t, database, writer, "typed-in-during-the-pass", "First paragraph.\n\nLast paragraph.\n")
	settle(t, database, document)
	typeParagraph := func(connection uint64, text string) {
		t.Helper()
		editAsBrowserPeer(t, writer, document, connection, model.Actor{Kind: "user", ID: "alice"}, appendBlocks(t, text))
	}
	typeParagraph(1, "Typed before the pass.\n")
	oweWindows(t, database, document, "the document")
	deps := testServiceDeps(database)
	deps.Persistence = replacedAfterFirstLoad{NewPgVersioned(database), sync.OnceFunc(func() { typeParagraph(2, "Typed during the pass.\n") })}
	reader := newSeamService(t, deps)

	passWindows(t, reader, document, "with a settlement pending and an edit after its read")
	if pending, err := settlementPending(t.Context(), database.Pool, document); err != nil || !pending {
		t.Fatalf("after the pass the document's settlement is pending %t (%v): this case proves nothing", pending, err)
	}
	if text := docMarkdown(loadDocument(t, NewPgVersioned(database), document).Doc); !strings.Contains(text, "Typed during the pass.") {
		t.Fatalf("the stored document reads %q, without the edit during the pass: this case proves nothing", text)
	}
	if covered := coveredBlocks(t, database, document); len(covered) != 2 {
		t.Errorf("the windows cover %q, want the two paragraphs of the latest version", covered)
	}
}

func owesWindows(t *testing.T, database *store.Store, document string) bool {
	t.Helper()
	owed, err := refs.DocumentsOwedWindows(t.Context(), database.Pool, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	return slices.Contains(owed, document)
}

func passWindows(t *testing.T, service *Service, document, when string) {
	t.Helper()
	if windowed, err := service.windowDocument(t.Context(), document); err != nil || !windowed {
		t.Fatalf("%s the pass answered %t, %v, want the windows written", when, windowed, err)
	}
	if owesWindows(t, service.store, document) {
		t.Errorf("%s the pass left the document owed", when)
	}
}

func coveredBlocks(t *testing.T, database *store.Store, document string) []string {
	t.Helper()
	return slices.Concat(slices.Collect(maps.Values(windowsOf(t, database, refs.DocumentWindowKind, document)))...)
}

func requireEveryBlockCovered(t *testing.T, service *Service, document string, want int) {
	t.Helper()
	_, blocks, err := service.TextWithBlocks(t.Context(), document)
	if err != nil || len(blocks) != want {
		t.Fatalf("the live document has the blocks %v (%v), want %d", blocks, err, want)
	}
	covered := coveredBlocks(t, service.store, document)
	end := 0
	for _, block := range blocks {
		if block.From < end {
			continue
		}
		end = block.To
		if !slices.Contains(covered, block.ID) {
			t.Errorf("the windows cover %q, and not the live block %q", covered, block.ID)
		}
	}
}

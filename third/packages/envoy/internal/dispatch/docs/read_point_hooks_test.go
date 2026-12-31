//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// TestAnOperationOverABlockWithNoIDThatABrowserTypedInIsReleased: a write's first operation edits a
// paragraph that has no block id yet, a browser then types in that paragraph, and the write's
// second operation edits the same paragraph. Each operation changes text inside that paragraph and
// no top-level block list.
func TestAnOperationOverABlockWithNoIDThatABrowserTypedInIsReleased(t *testing.T) {
	t.Parallel()
	service, artifactID := readPointGuardService(t)
	closeDocumentRoom(t, service, artifactID)
	if err := AppendStoredChangeForTest(context.Background(), service.store, artifactID,
		func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
			paragraph := crdt.NewYXmlElement("paragraph")
			fragment.InsertElement(txn, fragment.Len(), paragraph)
			run := crdt.NewYXmlText()
			paragraph.InsertText(txn, 0, run)
			run.Insert(txn, 0, readPointGuardEcho, nil)
			return nil
		}); err != nil {
		t.Fatalf("append the paragraph with no block id: %v", err)
	}
	readPointGuardLoadRoom(t, service, artifactID)
	versions := latestVersionNumber(t, service, artifactID)

	err := joinedWrite(service, func(ctx context.Context) error {
		if err := readPointGuardReplace(ctx, service, artifactID, "Echo paragraph holds", "Echo paragraph now holds"); err != nil {
			return fmt.Errorf("the first operation: %w", err)
		}
		readPointGuardBrowserTypes(t, service, artifactID, "Echo paragraph holds", readPointGuardTyped)
		if err := readPointGuardReplace(ctx, service, artifactID, "Echo paragraph now holds", "Echo paragraph now holds two edits and"); err != nil {
			return err
		}
		return errTookTheOperation
	})
	readPointGuardRequireReleased(t, "the second operation over the paragraph with no block id", err)
	readPointGuardReleasedWriteLeftNothing(t, service, artifactID, versions,
		readPointGuardTyped+"Echo paragraph holds", "Echo paragraph now holds")
}

func TestABatchPreservesConcurrentTypingBesideAnIDRepair(t *testing.T) {
	t.Parallel()
	for _, repair := range []struct {
		name             string
		repeated, nested bool
	}{
		{name: "missing"},
		{name: "repeated", repeated: true},
		{name: "nested-missing", nested: true},
		{name: "nested-repeated", repeated: true, nested: true},
	} {
		t.Run(repair.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := readPointGuardWarmService(t)
			original, err := service.docTree(context.Background(), artifactID)
			if err != nil {
				t.Fatalf("read the original block ids: %v", err)
			}
			ids := topBlockIDs(original)
			closeDocumentRoom(t, service, artifactID)
			if err := AppendStoredChangeForTest(context.Background(), service.store, artifactID,
				func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
					holder := fragment
					if repair.nested {
						quote := crdt.NewYXmlElement("blockquote")
						fragment.InsertElement(txn, fragment.Len(), quote)
						quote.SetAttribute(txn, pmdoc.BlockIDAttr, "repair-holder")
						holder = &quote.YXmlFragment
					}
					paragraph := crdt.NewYXmlElement("paragraph")
					holder.InsertElement(txn, holder.Len(), paragraph)
					if repair.repeated {
						paragraph.SetAttribute(txn, pmdoc.BlockIDAttr, ids[0])
					}
					run := crdt.NewYXmlText()
					paragraph.InsertText(txn, 0, run)
					run.Insert(txn, 0, readPointGuardEcho, nil)
					return nil
				}); err != nil {
				t.Fatalf("append the block needing an id repair: %v", err)
			}
			readPointGuardLoadRoom(t, service, artifactID)
			state := crdt.EncodeStateAsUpdateV1(service.srv.GetDoc(artifactID), nil)
			var updates [][]byte
			var version int
			if err := joinedWrite(service, func(ctx context.Context) error {
				if err := readPointGuardReplace(ctx, service, artifactID, "Bravo paragraph holds", "Bravo paragraph now holds"); err != nil {
					return fmt.Errorf("the first operation: %w", err)
				}
				readPointGuardBrowserTypes(t, service, artifactID, "Alpha paragraph holds", readPointGuardTyped)
				if err := readPointGuardReplace(ctx, service, artifactID, "Charlie paragraph holds", "Charlie paragraph now holds"); err != nil {
					return fmt.Errorf("the second operation: %w", err)
				}
				updates = slices.Clone(joinedLiveWrite(ctx, artifactID).updates)
				result, err := service.SnapshotVersion(ctx, artifactID, readPointGuardAgent)
				version = result.Version.Number
				return err
			}); err != nil {
				t.Fatalf("the write beside an id repair: %v", err)
			}
			live, err := service.docTree(context.Background(), artifactID)
			if err != nil {
				t.Fatalf("read the published document: %v", err)
			}
			if len(live.Children) != 5 {
				t.Fatalf("the published document holds %d blocks, want five", len(live.Children))
			}
			if id := live.Children[0].ID(); id != ids[0] {
				t.Errorf("the first holder has id %q, want %q", id, ids[0])
			}
			if text := pmdoc.TextContent(live.Children[0]); text != readPointGuardTyped+pmdoc.TextContent(original.Children[0]) {
				t.Errorf("the first holder has text %q, want its original text with the browser's typing", text)
			}
			repaired := live.Children[4]
			if repair.nested {
				if repaired.ID() != "repair-holder" || len(repaired.Children) != 1 {
					t.Fatalf("the nested repair changed its holder: %+v", repaired)
				}
				repaired = repaired.Children[0]
			}
			if id := repaired.ID(); id == "" || slices.Contains(ids, id) {
				t.Errorf("the appended block has id %q, want its own new id", id)
			}
			if text := pmdoc.TextContent(repaired); text != readPointGuardEcho {
				t.Errorf("the repaired block holds %q, want %q", text, readPointGuardEcho)
			}
			replay := readPointGuardReplay(t, state, updates)
			if got, want := versionMarkdown(t, service.store, artifactID, version), readPointGuardReplayMarkdown(t, state, updates); got != want {
				t.Errorf("version %d renders\n%s\nwant the read point plus own updates\n%s", version, got, want)
			}
			wantToken, err := nodeToken(replay)
			if err != nil {
				t.Fatalf("token of the read point plus own updates: %v", err)
			}
			if got := readPointVersionToken(t, service, artifactID, version); got != wantToken {
				t.Errorf("stored token %q, want read-point token %q", got, wantToken)
			}
		})
	}
}

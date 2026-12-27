package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	readPointGuardEcho         = "Echo paragraph holds enough words to edit without touching its neighbours."
	readPointGuardTyped        = "Typed by the browser, "
	readPointGuardNewParagraph = "Foxtrot paragraph a browser typed with no block id yet."
)

func readPointGuardBrowserTypes(t *testing.T, service *Service, artifactID, phrase, typed string) {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document's room is not resident, so no browser can type into it")
	}
	peer := crdt.New()
	if err := crdt.ApplyUpdateV1(peer, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
		t.Fatalf("sync the browser from the room: %v", err)
	}
	synced := peer.StateVector()
	var run *crdt.YXmlText
	peer.GetXmlFragment(fragmentName).EachChild(func(_ int, child crdt.XMLNode) bool {
		element, isElement := child.(*crdt.YXmlElement)
		if !isElement {
			return true
		}
		element.EachChild(func(_ int, inner crdt.XMLNode) bool {
			if text, isText := inner.(*crdt.YXmlText); isText && strings.Contains(text.ToString(), phrase) {
				run = text
			}
			return run == nil
		})
		return run == nil
	})
	if run == nil {
		t.Fatalf("no text run of the room holds %q", phrase)
	}
	peer.Transact(func(txn *crdt.Transaction) {
		run.Insert(txn, 0, typed, nil)
	})
	if err := crdt.ApplyUpdateV1(room, crdt.EncodeStateAsUpdateV1(peer, synced), "peer"); err != nil {
		t.Fatalf("apply the browser's typing to the room: %v", err)
	}
}

func readPointGuardBrowserAddsParagraph(t *testing.T, service *Service, artifactID, text string) {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document's room is not resident, so no browser can type into it")
	}
	peer := crdt.New()
	if err := crdt.ApplyUpdateV1(peer, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
		t.Fatalf("sync the browser from the room: %v", err)
	}
	synced := peer.StateVector()
	fragment := peer.GetXmlFragment(fragmentName)
	end := fragment.Len()
	peer.Transact(func(txn *crdt.Transaction) {
		paragraph := crdt.NewYXmlElement("paragraph")
		fragment.InsertElement(txn, end, paragraph)
		run := crdt.NewYXmlText()
		paragraph.InsertText(txn, 0, run)
		run.Insert(txn, 0, text, nil)
	})
	if err := crdt.ApplyUpdateV1(room, crdt.EncodeStateAsUpdateV1(peer, synced), "peer"); err != nil {
		t.Fatalf("apply the browser's new paragraph to the room: %v", err)
	}
}

func readPointGuardReleasedWriteLeftNothing(t *testing.T, service *Service, artifactID string, versions int, browser string, agent ...string) {
	t.Helper()
	if now := latestVersionNumber(t, service, artifactID); now != versions {
		t.Errorf("the released write left version %d, want the document still at %d", now, versions)
	}
	readPointNotCredited(t, service, artifactID)
	live := documentText(t, service, artifactID)
	if !strings.Contains(live, browser) {
		t.Errorf("the room renders\n%s\nwant the browser's edit %q in it", live, browser)
	}
	stored := storedMarkdown(t, service.store, artifactID)
	for _, text := range agent {
		if strings.Contains(live, text) {
			t.Errorf("the room renders\n%s\nwant nothing of the released write, which wrote %q", live, text)
		}
		if strings.Contains(stored, text) {
			t.Errorf("the stored document renders\n%s\nwant nothing of the released write, which wrote %q", stored, text)
		}
	}
}

// TestAnOperationOverABlockWithNoIDThatABrowserTypedInIsReleased: a write's first operation edits
// a paragraph that carries no block id, a browser then types into that paragraph, and the write's
// second operation edits the same paragraph. The second operation is released with
// errForkReleased and the write commits no version, so no version renders the paragraph without
// the browser's words. Each operation changes text inside the one paragraph and no top-level block
// list.
func TestAnOperationOverABlockWithNoIDThatABrowserTypedInIsReleased(t *testing.T) {
	t.Parallel()
	service, artifactID := readPointService(t, readPointProse)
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
	readPointLoadRoom(t, service, artifactID)
	versions := latestVersionNumber(t, service, artifactID)

	err := joinedWrite(service, func(ctx context.Context) error {
		if err := readPointApply(ctx, service, artifactID,
			readPointReplaceOp("Echo paragraph holds", "Echo paragraph now holds")...); err != nil {
			return fmt.Errorf("the first operation: %w", err)
		}
		readPointGuardBrowserTypes(t, service, artifactID, "Echo paragraph holds", readPointGuardTyped)
		if err := readPointApply(ctx, service, artifactID,
			readPointReplaceOp("Echo paragraph now holds", "Echo paragraph now holds two edits and")...); err != nil {
			return err
		}
		return errTookTheOperation
	})
	readPointRequireReleased(t, "the release of an operation over a block with no id", "a browser typed in the paragraph", err)
	readPointGuardReleasedWriteLeftNothing(t, service, artifactID, versions,
		readPointGuardTyped+"Echo paragraph holds", "Echo paragraph now holds")
}

// TestAConditionalReplacementOverABrowserEditSinceItsReadIsReleased: a conditional ReplaceText
// whose replacement changes the Bravo paragraph meets a browser's edit of that paragraph made
// between the write's read and its operation, once on a warm room, where the browser's commit
// sends the write to its stored state, and once on a cold document whose room a browser opens
// after the write's read. The operation is the write's first, and it is released with
// errForkReleased: the write commits no version.
func TestAConditionalReplacementOverABrowserEditSinceItsReadIsReleased(t *testing.T) {
	t.Parallel()
	const (
		find     = "Bravo paragraph holds enough words to edit without touching its neighbours"
		browser  = "Bravo paragraph holds enough words to edit without touching the others"
		replaced = "Bravo paragraph as the agent wrote it holds enough words"
	)
	for _, cold := range []bool{false, true} {
		name := "a warm room"
		if cold {
			name = "a cold document"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := readPointWarmService(t, readPointProse)
			precondition := liveDocumentToken(t, service, artifactID)
			if cold {
				closeDocumentRoom(t, service, artifactID)
				precondition = &model.EditPrecondition{Document: readPointStoredToken(t, service, artifactID)}
			}
			markdown := strings.Replace(readPointMarkdown(t, service, artifactID), "Bravo paragraph holds enough words", replaced, 1)
			versions := latestVersionNumber(t, service, artifactID)
			service.afterForkRead = onFirst(artifactID, func() {
				if cold {
					readPointLoadRoom(t, service, artifactID)
				}
				editAsPeer(t, service, artifactID,
					readPointCommitOfOneParagraph(t, service, artifactID, "Bravo paragraph", find, browser))
			})

			err := joinedWrite(service, func(ctx context.Context) error {
				if _, err := service.ReplaceText(ctx, artifactID, markdown, readPointAgent, precondition); err != nil {
					return err
				}
				return errTookTheOperation
			})
			service.afterForkRead = nil
			readPointRequireReleased(t, "the release of a conditional replacement", "TestAConditionalReplacementOverABrowserEditSinceItsReadIsReleased/"+name, err)
			readPointGuardReleasedWriteLeftNothing(t, service, artifactID, versions, browser, replaced)
		})
	}
}

// TestABrowsersNewParagraphReleasesNoOperationThatKeepsTheBlockList: a write's first operation
// edits Alpha, a browser then types a new paragraph that carries no block id and that no operation
// of the write touches, and the write's second operation edits Bravo. Neither operation changes
// the top-level block list, so both land: the write commits, its version is the state it read with
// its own two updates, and the room holds both its edits and the browser's paragraph.
func TestABrowsersNewParagraphReleasesNoOperationThatKeepsTheBlockList(t *testing.T) {
	t.Parallel()
	service, artifactID := readPointWarmService(t, readPointProse)
	state := readPointRoomState(t, service, artifactID)

	var version int
	var updates [][]byte
	if err := joinedWrite(service, func(ctx context.Context) error {
		if err := readPointApply(ctx, service, artifactID,
			readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds")...); err != nil {
			return fmt.Errorf("the first operation: %w", err)
		}
		readPointGuardBrowserAddsParagraph(t, service, artifactID, readPointGuardNewParagraph)
		if err := readPointApply(ctx, service, artifactID,
			readPointReplaceOp("Bravo paragraph holds", "Bravo paragraph now holds")...); err != nil {
			return fmt.Errorf("the second operation: %w", err)
		}
		updates = readPointWriteUpdates(t, ctx, artifactID)
		result, err := service.SnapshotVersion(ctx, artifactID, readPointAgent)
		if err != nil {
			return fmt.Errorf("the version: %w", err)
		}
		version = result.Version.Number
		return nil
	}); err != nil {
		t.Fatalf("the write of two operations beside the browser's new paragraph: %v", err)
	}
	if len(updates) != 2 {
		t.Fatalf("the write recorded %d updates, want one for each of its two operations", len(updates))
	}

	markdown, token := readPointRendering(t, readPointReplayOf(t, state, updates))
	readPointHoldsVersion(t, service, artifactID, version, markdown, token)
	live := documentText(t, service, artifactID)
	for _, want := range []string{"Alpha paragraph now holds", "Bravo paragraph now holds", readPointGuardNewParagraph} {
		if !strings.Contains(live, want) {
			t.Errorf("the room renders\n%s\nwant %q in it", live, want)
		}
	}
}

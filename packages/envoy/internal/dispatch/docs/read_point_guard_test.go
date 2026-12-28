package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	readPointGuardEcho         = "Echo paragraph holds enough words to edit without touching its neighbours."
	readPointGuardTyped        = "Typed by the browser, "
	readPointGuardNewParagraph = "Foxtrot paragraph a browser typed with no block id yet."
	readPointGuardRenamed      = "bravo-renamed-by-the-browser"
)

func readPointGuardBrowserTypes(t *testing.T, service *Service, artifactID, phrase, typed string) {
	t.Helper()
	readPointGuardBrowserCommits(t, service, artifactID, phrase, typed, "")
}

func readPointGuardBrowserCommits(t *testing.T, service *Service, artifactID, phrase, typed, renamed string) {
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
	var block *crdt.YXmlElement
	var run *crdt.YXmlText
	peer.GetXmlFragment(fragmentName).EachChild(func(_ int, child crdt.XMLNode) bool {
		element, isElement := child.(*crdt.YXmlElement)
		if !isElement {
			return true
		}
		element.EachChild(func(_ int, inner crdt.XMLNode) bool {
			if text, isText := inner.(*crdt.YXmlText); isText && strings.Contains(text.ToString(), phrase) {
				block, run = element, text
			}
			return run == nil
		})
		return run == nil
	})
	if run == nil {
		t.Fatalf("no text run of the room holds %q", phrase)
	}
	peer.Transact(func(txn *crdt.Transaction) {
		if renamed != "" {
			block.SetAttribute(txn, pmdoc.BlockIDAttr, renamed)
		}
		if typed != "" {
			run.Insert(txn, 0, typed, nil)
		}
	})
	if err := crdt.ApplyUpdateV1(room, crdt.EncodeStateAsUpdateV1(peer, synced), "peer"); err != nil {
		t.Fatalf("apply the browser's commit to the room: %v", err)
	}
}

func readPointGuardRoomHolds(t *testing.T, service *Service, artifactID, want string, lacks ...string) {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document's room is not resident")
	}
	copied := crdt.New()
	if err := crdt.ApplyUpdateV1(copied, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
		t.Fatalf("copy the room's state: %v", err)
	}
	held := copied.GetXmlFragment(fragmentName).ToXML()
	if !strings.Contains(held, want) {
		t.Errorf("the room holds\n%s\nwant the browser's edit %q in it", held, want)
	}
	for _, text := range lacks {
		if strings.Contains(held, text) {
			t.Errorf("the room holds\n%s\nwant nothing of the released write, which wrote %q", held, text)
		}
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

// TestABrowsersRenameAndEditOfABlockReleasesALaterOperationOnIt: a write's first operation edits
// Alpha, a browser then gives the Bravo paragraph's element another block id and types into it -
// in one commit, or after an earlier commit that gave the element a first new id - and the
// write's second operation edits Bravo, which the write's state still names by the id it had at
// the read point. The second operation is released with errForkReleased and the write commits no
// version, so no version renders Bravo without the browser's words.
func TestABrowsersRenameAndEditOfABlockReleasesALaterOperationOnIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		renames []string
	}{
		{name: "renamed once", renames: []string{readPointGuardRenamed}},
		{name: "renamed twice", renames: []string{readPointGuardRenamed, readPointGuardRenamed + "-again"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := readPointWarmService(t, readPointProse)
			versions := latestVersionNumber(t, service, artifactID)
			last := len(row.renames) - 1

			err := joinedWrite(service, func(ctx context.Context) error {
				if err := readPointApply(ctx, service, artifactID,
					readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds")...); err != nil {
					return fmt.Errorf("the first operation: %w", err)
				}
				for at, renamed := range row.renames {
					typed := ""
					if at == last {
						typed = readPointGuardTyped
					}
					readPointGuardBrowserCommits(t, service, artifactID, "Bravo paragraph holds", typed, renamed)
				}
				if err := readPointApply(ctx, service, artifactID,
					readPointReplaceOp("Bravo paragraph holds", "Bravo paragraph now holds")...); err != nil {
					return err
				}
				return errTookTheOperation
			})
			if id := readPointBlockHolding(t, service, artifactID, readPointGuardTyped); id != row.renames[last] {
				t.Fatalf("the block the browser typed into carries the id %q, want the browser's %q", id, row.renames[last])
			}
			readPointRequireReleased(t, "the release of an operation over a block a browser renamed", "a browser renamed and edited Bravo", err)
			readPointGuardReleasedWriteLeftNothing(t, service, artifactID, versions,
				readPointGuardTyped+"Bravo paragraph holds", "Alpha paragraph now holds", "Bravo paragraph now holds")
		})
	}
}

// TestARetypeOfABlockABrowserTypedInIsReleased: a write's first operation edits Alpha, a browser
// then types into the Delta paragraph, and the write's second operation replaces Delta's whole text
// with a heading, which takes a block id of its own and so a new element. The second operation is
// released with errForkReleased and the write commits no version, so the browser's words stay in
// the room: the write, taken, would delete Delta's element with them.
func TestARetypeOfABlockABrowserTypedInIsReleased(t *testing.T) {
	t.Parallel()
	const (
		delta = "Delta paragraph holds enough words to edit without touching its neighbours."
		title = "Delta as the agent's title"
	)
	service, artifactID := readPointWarmService(t, readPointProse)
	versions := latestVersionNumber(t, service, artifactID)

	err := joinedWrite(service, func(ctx context.Context) error {
		if err := readPointApply(ctx, service, artifactID,
			readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds")...); err != nil {
			return fmt.Errorf("the first operation: %w", err)
		}
		readPointGuardBrowserTypes(t, service, artifactID, "Delta paragraph holds", readPointGuardTyped)
		if err := readPointApply(ctx, service, artifactID, readPointReplaceOp(delta, "# "+title)...); err != nil {
			return err
		}
		return errTookTheOperation
	})
	readPointRequireReleased(t, "the release of a retype over a block a browser typed in", "a browser typed in Delta", err)
	readPointGuardReleasedWriteLeftNothing(t, service, artifactID, versions,
		readPointGuardTyped+"Delta paragraph holds", "Alpha paragraph now holds", title)
}

// TestAConditionalUploadOfOneParagraphLandsBesideABrowsersNewParagraph: a conditional ReplaceText
// whose replacement edits the Bravo paragraph in place meets a browser's new paragraph, appended
// between the write's read and its operation, so the operation runs on the write's stored state.
// The upload changes no child of the fragment, so both land: the write commits, its version is the
// state it read with its own update, and the room holds both the agent's edit and the browser's
// paragraph.
func TestAConditionalUploadOfOneParagraphLandsBesideABrowsersNewParagraph(t *testing.T) {
	t.Parallel()
	const replaced = "Bravo paragraph as the agent wrote it holds enough words"
	service, artifactID := readPointWarmService(t, readPointProse)
	precondition := liveDocumentToken(t, service, artifactID)
	state := readPointRoomState(t, service, artifactID)
	markdown := strings.Replace(readPointMarkdown(t, service, artifactID), "Bravo paragraph holds enough words", replaced, 1)
	service.afterForkRead = onFirst(artifactID, func() {
		readPointGuardBrowserAddsParagraph(t, service, artifactID, readPointGuardNewParagraph)
	})

	var version int
	var updates [][]byte
	err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.ReplaceText(ctx, artifactID, markdown, readPointAgent, precondition); err != nil {
			return fmt.Errorf("the conditional upload: %w", err)
		}
		updates = readPointWriteUpdates(t, ctx, artifactID)
		result, err := service.SnapshotVersion(ctx, artifactID, readPointAgent)
		if err != nil {
			return fmt.Errorf("the version: %w", err)
		}
		version = result.Version.Number
		return nil
	})
	service.afterForkRead = nil
	if err != nil {
		t.Fatalf("the conditional upload of one paragraph beside the browser's new paragraph: %v", err)
	}

	markdown, token := readPointRendering(t, readPointReplayOf(t, state, updates))
	readPointHoldsVersion(t, service, artifactID, version, markdown, token)
	live := documentText(t, service, artifactID)
	for _, want := range []string{replaced, readPointGuardNewParagraph} {
		if !strings.Contains(live, want) {
			t.Errorf("the room renders\n%s\nwant %q in it", live, want)
		}
	}
}

// TestARepairingUploadOverABrowserEditSinceItsReadIsReleased: the document holds a callout the
// reader refuses, and an upload that names only the count of deletes it was made at, which may
// repair such a document, replaces it whole. A browser types into the Bravo paragraph between the
// write's read and its operation. The upload deletes every element of the fragment, Bravo's among
// them, so it is released with errForkReleased: the write commits no version, and the room keeps
// the browser's words.
func TestARepairingUploadOverABrowserEditSinceItsReadIsReleased(t *testing.T) {
	t.Parallel()
	const agent = "Alpha paragraph as the agent wrote it holds"
	service, artifactID := readPointService(t, readPointProse)
	if err := appendSchemaInvalidUpdate(context.Background(), service.store, artifactID); err != nil {
		t.Fatalf("store a callout the reader refuses: %v", err)
	}
	readPointLoadRoom(t, service, artifactID)
	versions := latestVersionNumber(t, service, artifactID)
	precondition := madeAtCurrent(t, service.store, artifactID)
	markdown := strings.Replace(readPointProse, "Alpha paragraph holds", agent, 1)
	service.afterForkRead = onFirst(artifactID, func() {
		readPointGuardBrowserTypes(t, service, artifactID, "Bravo paragraph holds", readPointGuardTyped)
	})

	err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.ReplaceText(ctx, artifactID, markdown, readPointAgent, precondition); err != nil {
			return err
		}
		return errTookTheOperation
	})
	service.afterForkRead = nil
	readPointRequireReleased(t, "the release of a repairing upload", "a browser typed in Bravo", err)
	if now := latestVersionNumber(t, service, artifactID); now != versions {
		t.Errorf("the released write left version %d, want the document still at %d", now, versions)
	}
	readPointGuardRoomHolds(t, service, artifactID, readPointGuardTyped+"Bravo paragraph holds", agent)
}

package docs

// The read-point tests of a write of several operations: what
// a later operation of one write sees, what it is released for, and what the version it commits
// holds. Every row's expectation is the test's own replay of the state the room stood at when the
// write read it with the write's own updates applied (readPointReplayOf), never a value the path
// under test produced, so a row that keeps a behaviour passes in both trees.
//
// Each test here says on its first line which of the three kinds section 3 names it is: a parity
// test (a pass in both trees), a new-behaviour test (a named failure at the base, printed through
// failAsExpectedAtBase, edit_cost_helpers_test.go) or a head-only test (one the base has no seam
// for, whose file still compiles at the base because it reaches what only the head has by
// reflection).
//
// The head-only hooks these tests reach, each an exported method of *Service whose name ends in
// ForTest (reflect.Value.MethodByName finds exported methods alone), and the contract the head
// implements for them:
//
//   - SetAfterFirstSpeculationForTest(func()): runs the function once, after the write's first
//     Speculate has returned and released ygo's write lock, and before the write's next operation
//     and its commit; a nil function takes the hook off. It is where a test lands a browser commit
//     between the read point's capture and everything the write does after it
//     (TestTheReadPointClockIsTheReadPointsWhenACommitFollows).
//   - ReadPointClockForTest(room string) []byte: the clock the open write of room judges by, JSON
//     `{"client": <the write's author>, "clock": <that author's next clock>, "sum": <the sum of
//     the clocks of the state the write stands on>}`: the read point's state vector with the
//     write's own updates, which is what its decode check and its version are made on
//     (TestTheReadPointClockIsTheReadPointsWhenACommitFollows reads it after a commit the hook
//     landed, and holds it to the test's own replay rather than to the live document).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestALaterOperationSeesTheEarlierOnes is a parity test, a pass in both trees: a write's second
// operation is made on what its first left, whether it edits the text the first wrote or another
// paragraph, and the version the write names holds both. The version is held to the test's own
// replay of the read point's state with the write's two updates, so neither the markdown nor the
// document token comes from the path that wrote them.
func TestALaterOperationSeesTheEarlierOnes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		cold          bool
		first, second []model.EditOp
		holds, lacks  []string
	}{
		{
			name:   "the second operation replaces what the first wrote",
			first:  readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph holds a first sentence and"),
			second: readPointReplaceOp("a first sentence and", "a second sentence and"),
			holds:  []string{"a second sentence and"},
			lacks:  []string{"a first sentence and"},
		},
		{
			name:   "the two operations edit two paragraphs",
			first:  readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds"),
			second: readPointReplaceOp("Bravo paragraph holds", "Bravo paragraph now holds"),
			holds:  []string{"Alpha paragraph now holds", "Bravo paragraph now holds"},
		},
		{
			name:   "a later cold operation splices into the earlier operation's rendering",
			cold:   true,
			first:  readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds a longer opening and"),
			second: readPointReplaceOp("Bravo paragraph holds", "Bravo paragraph now holds"),
			holds:  []string{"Alpha paragraph now holds a longer opening and", "Bravo paragraph now holds"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := readPointWarmService(t, readPointProse)
			state := readPointRoomState(t, service, artifactID)
			if row.cold {
				closeDocumentRoom(t, service, artifactID)
				state = readPointStoredState(t, service, artifactID)
			}

			var version int
			var updates [][]byte
			if err := joinedWrite(service, func(ctx context.Context) error {
				if err := readPointApply(ctx, service, artifactID, row.first...); err != nil {
					return fmt.Errorf("the first operation: %w", err)
				}
				if err := readPointApply(ctx, service, artifactID, row.second...); err != nil {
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
				t.Fatalf("the write of two operations: %v", err)
			}
			if len(updates) != 2 {
				t.Fatalf("the write recorded %d updates, want one for each of its two operations", len(updates))
			}

			markdown, token := readPointRendering(t, readPointReplayOf(t, state, updates))
			readPointHoldsVersion(t, service, artifactID, version, markdown, token)
			stored := storedMarkdown(t, service.store, artifactID)
			for _, want := range row.holds {
				if !strings.Contains(markdown, want) {
					t.Errorf("the read point replayed with the write's updates renders\n%s\nwant %q in it", markdown, want)
				}
				if !strings.Contains(stored, want) {
					t.Errorf("the stored document renders\n%s\nwant %q in it", stored, want)
				}
			}
			for _, gone := range row.lacks {
				if strings.Contains(markdown, gone) {
					t.Errorf("the replay still renders %q, which the second operation replaced", gone)
				}
				if strings.Contains(stored, gone) {
					t.Errorf("the stored document still renders %q, which the second operation replaced", gone)
				}
			}
		})
	}
}

// TestALaterOperationOverABlockChangedSinceTheReadIsReleased is a new-behaviour test: a browser's
// commit of a block one of a write's two operations touched lands between them, and the second
// operation, a replace inside paragraph B, is released with errForkReleased, which errors.Is
// ErrServiceUnavailable - the 503 a route serves - with nothing of the write committed. Its rows
// are a commit of paragraph B, the second operation's own block, and a commit of paragraph A, the
// first operation's: the guard weighs every block the write touched, not the second operation's
// alone. No commit changed the fragment's own children here, so only the block guard can trip it.
//
// At the base the write reads the document once and its second operation is written on that fork,
// which the room's commit never reached, so the base takes the operation: each row fails through
// the marker.
func TestALaterOperationOverABlockChangedSinceTheReadIsReleased(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// paragraph names the block the browser commits to, and find and with are what that
		// commit replaces there: a phrase that paragraph alone holds, so the commit cannot
		// land in a block this row does not name (readPointCommitOfOneParagraph).
		paragraph, find, with string
	}{
		{
			name:      "a browser edit of the block the second operation targets",
			paragraph: "Bravo paragraph",
			find:      "Bravo paragraph holds enough words to edit without touching its neighbours",
			with:      "Bravo paragraph holds enough words to edit without touching the others",
		},
		{
			name:      "a browser edit of the block the write's first operation touched",
			paragraph: "Alpha paragraph",
			find:      "Alpha paragraph holds enough words to edit without touching its neighbours",
			with:      "Alpha paragraph holds enough words to edit without touching the others",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := readPointWarmService(t, readPointProse)
			versions := latestVersionNumber(t, service, artifactID)

			err := joinedWrite(service, func(ctx context.Context) error {
				if err := readPointApply(ctx, service, artifactID,
					readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds")...); err != nil {
					return fmt.Errorf("the first operation: %w", err)
				}
				// The browser's commit of the row's paragraph. It changes that paragraph's
				// tail, so the phrase each operation finds is in the write's own state either
				// way and the release is the block's, not a quote an operation could not find.
				editAsPeer(t, service, artifactID,
					readPointCommitOfOneParagraph(t, service, artifactID, row.paragraph, row.find, row.with))
				if err := readPointApply(ctx, service, artifactID,
					readPointReplaceOp("Bravo paragraph holds", "Bravo paragraph now holds")...); err != nil {
					return err
				}
				return errTookTheOperation
			})
			readPointRequireReleased(t, "the release of a later operation", row.name, err)

			if now := latestVersionNumber(t, service, artifactID); now != versions {
				t.Errorf("the released write left version %d, want the document still at %d", now, versions)
			}
			readPointNotCredited(t, service, artifactID)
			live := documentText(t, service, artifactID)
			if !strings.Contains(live, row.with) {
				t.Errorf("the room renders\n%s\nwant the browser's edit %q in it", live, row.with)
			}
			if strings.Contains(live, "Alpha paragraph now holds") {
				t.Errorf("the room renders\n%s\nwant nothing of the released write's first operation", live)
			}
			stored := storedMarkdown(t, service.store, artifactID)
			if strings.Contains(stored, "Alpha paragraph now holds") {
				t.Errorf("the stored document renders\n%s\nwant no row of the released write in it", stored)
			}
		})
	}
}

// TestALaterStructuralOperationAfterAStructuralCommitIsReleased is a new-behaviour test: a
// browser inserts a paragraph between a write's two operations, and the second operation, which
// inserts a block of its own and so changes the fragment's own children too, is released with
// errForkReleased and nothing committed. It touches no block the browser changed, so only the
// structural guard can trip it.
//
// At the base the second operation is written on the one fork the write read, which the browser's
// insert never reached, so the base takes it: the test fails on this, its first row, through the
// marker.
func TestALaterStructuralOperationAfterAStructuralCommitIsReleased(t *testing.T) {
	t.Parallel()
	service, artifactID := readPointWarmService(t, readPointProse)
	versions := latestVersionNumber(t, service, artifactID)

	err := joinedWrite(service, func(ctx context.Context) error {
		if err := readPointApply(ctx, service, artifactID,
			readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds")...); err != nil {
			return fmt.Errorf("the first operation: %w", err)
		}
		editAsPeer(t, service, artifactID, appendBlocks(t, "Echo paragraph the browser typed between the operations.\n"))
		if err := readPointApply(ctx, service, artifactID, model.EditOp{
			Op: "insert", After: "end", Markdown: "Foxtrot paragraph the agent inserted.\n",
		}); err != nil {
			return err
		}
		return errTookTheOperation
	})
	readPointRequireReleased(t, "the release of a later operation", "a structural commit between two structural operations", err)

	if now := latestVersionNumber(t, service, artifactID); now != versions {
		t.Errorf("the released write left version %d, want the document still at %d", now, versions)
	}
	readPointNotCredited(t, service, artifactID)
	live := documentText(t, service, artifactID)
	if !strings.Contains(live, "Echo paragraph the browser typed") {
		t.Errorf("the room renders\n%s\nwant the browser's inserted paragraph in it", live)
	}
	if strings.Contains(live, "Foxtrot paragraph the agent inserted") || strings.Contains(live, "Alpha paragraph now holds") {
		t.Errorf("the room renders\n%s\nwant nothing of the released write", live)
	}
}

// TestABrowserEditOfAnotherBlockBetweenTwoOperationsLandsBesideThem is a parity test, a pass in
// both trees: a browser's commit of a block neither operation touches lands between them, the
// write commits, and the version it names is the read point's state with the write's own updates
// alone - the test's own replay of both - while the live room holds both writers' edits.
func TestABrowserEditOfAnotherBlockBetweenTwoOperationsLandsBesideThem(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// browse is the browser's commit, made between the two operations.
		browse func(t *testing.T) func(*pmdoc.Node) *pmdoc.Node
		// inRoom is what the room must render once both writers have landed, and outOfVersion
		// what the write's version must not hold.
		inRoom, outOfVersion string
	}{
		{
			name: "a browser text edit of another paragraph",
			browse: func(*testing.T) func(*pmdoc.Node) *pmdoc.Node {
				return replaceRun("Charlie paragraph holds", "Charlie paragraph as the browser holds")
			},
			inRoom:       "Charlie paragraph as the browser holds",
			outOfVersion: "Charlie paragraph as the browser holds",
		},
		{
			name: "a browser change of another block that no markdown shows",
			browse: func(*testing.T) func(*pmdoc.Node) *pmdoc.Node {
				return readPointAnchorMark("00000000-0000-4000-8000-000000000011", "Charlie paragraph holds")
			},
			inRoom: "Charlie paragraph holds",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := readPointWarmService(t, readPointProse)
			state := readPointRoomState(t, service, artifactID)
			browse := row.browse(t)

			var version int
			var updates [][]byte
			if err := joinedWrite(service, func(ctx context.Context) error {
				if err := readPointApply(ctx, service, artifactID,
					readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds")...); err != nil {
					return fmt.Errorf("the first operation: %w", err)
				}
				editAsPeer(t, service, artifactID, browse)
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
				t.Fatalf("the write beside the browser's commit: %v", err)
			}

			markdown, token := readPointRendering(t, readPointReplayOf(t, state, updates))
			readPointHoldsVersion(t, service, artifactID, version, markdown, token)
			if row.outOfVersion != "" && strings.Contains(markdown, row.outOfVersion) {
				t.Errorf("the write's version renders\n%s\nwant nothing of the browser's commit in it", markdown)
			}
			live := documentText(t, service, artifactID)
			for _, want := range []string{"Alpha paragraph now holds", "Bravo paragraph now holds", row.inRoom} {
				if !strings.Contains(live, want) {
					t.Errorf("the room renders\n%s\nwant %q in it: both writers' edits land", live, want)
				}
			}
		})
	}
}

// TestABrowserEditOfAFootnoteDefinitionBetweenTwoOperationsLandsBesideThem is the footnote row of
// the test above, kept apart because its fixture is another document: a browser's edit of the body
// of a footnote definition the edited paragraph references, between two operations of that
// paragraph. Both operations land and the stored version excludes the browser's later text, as at
// the base: a parity test, a pass in both trees.
func TestABrowserEditOfAFootnoteDefinitionBetweenTwoOperationsLandsBesideThem(t *testing.T) {
	t.Parallel()
	const fixture = "Alpha paragraph holds a call [^n] the edit rewrites.\n\n" +
		"Bravo paragraph stands untouched.\n\n" +
		"[^n]: the note the browser rewrites while the write runs.\n"
	service, artifactID := readPointWarmService(t, fixture)
	state := readPointRoomState(t, service, artifactID)

	var version int
	var updates [][]byte
	if err := joinedWrite(service, func(ctx context.Context) error {
		if err := readPointApply(ctx, service, artifactID,
			readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds")...); err != nil {
			return fmt.Errorf("the first operation: %w", err)
		}
		editAsPeer(t, service, artifactID, replaceRun("the note the browser rewrites", "the note the browser has rewritten"))
		if err := readPointApply(ctx, service, artifactID,
			readPointReplaceOp("the edit rewrites", "the edit has rewritten")...); err != nil {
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
		t.Fatalf("the write beside the browser's edit of the definition: %v", err)
	}

	markdown, token := readPointRendering(t, readPointReplayOf(t, state, updates))
	readPointHoldsVersion(t, service, artifactID, version, markdown, token)
	if !strings.Contains(markdown, "Alpha paragraph now holds") || !strings.Contains(markdown, "a call [^n] the edit has rewritten") {
		t.Errorf("the write's version renders\n%s\nwant both operations in it", markdown)
	}
	if strings.Contains(markdown, "the note the browser has rewritten") {
		t.Errorf("the write's version renders\n%s\nwant none of the browser's later text in it", markdown)
	}
	live := documentText(t, service, artifactID)
	if !strings.Contains(live, "the note the browser has rewritten") || !strings.Contains(live, "a call [^n] the edit has rewritten") {
		t.Errorf("the room renders\n%s\nwant both writers' edits in it", live)
	}
}

// TestABrowserEditParkedBeforeTheWriteStaysOutOfItsVersion is a parity test, a pass in both
// trees: a browser's edit parked in the room before a warm write's first operation - waiting on
// an item that operation's update carries - is in neither the write's later operation, nor a
// joined token read between the two, nor the version the write commits, and it lands in the room
// once the write's publish releases it.
//
// Each row runs twice: with nothing landing between the two operations, and with a browser's
// commit of another block between them, which at the head sends the later operation to the
// write's stored state. The plan's section 9 names both paths for this test; neither is asserted
// here, since a parity test holds no assertion on the path a tree took.
func TestABrowserEditParkedBeforeTheWriteStaysOutOfItsVersion(t *testing.T) {
	t.Parallel()
	const parkedText = "[the browser's parked words] "
	for _, row := range []struct {
		name string
		park func(txn *crdt.Transaction, run *crdt.YXmlText)
		// landed fails the test unless the room holds the parked change once the write's publish
		// released it. version is the markdown the write's version holds.
		landed func(t *testing.T, live, version string)
	}{
		{
			name: "a parked insert waiting on the write's first update",
			park: func(txn *crdt.Transaction, run *crdt.YXmlText) { run.Insert(txn, 1, parkedText, nil) },
			landed: func(t *testing.T, live, _ string) {
				t.Helper()
				if !strings.Contains(live, parkedText) {
					t.Errorf("the room renders\n%s\nwant the browser's parked insert in it once the publish released it", live)
				}
			},
		},
		{
			name: "a parked delete of the text the first operation inserts",
			park: func(txn *crdt.Transaction, run *crdt.YXmlText) { run.Delete(txn, 0, len(readPointPredictedInsert)) },
			landed: func(t *testing.T, live, version string) {
				t.Helper()
				if live == version {
					t.Errorf("the room renders what the version holds\n%s\nwant the browser's parked delete to have landed in it", live)
				}
			},
		},
	} {
		for _, stored := range []bool{false, true} {
			name := row.name + ", with no commit between the two operations"
			if stored {
				name = row.name + ", with a commit of another block between the two operations"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				service, artifactID := readPointWarmService(t, readPointProse)

				var state []byte
				var version int
				var updates [][]byte
				if err := joinedWrite(service, func(ctx context.Context) error {
					if err := service.JoinWrite(ctx, artifactID); err != nil {
						return fmt.Errorf("open the transaction's write: %w", err)
					}
					write := joinedLiveWrite(ctx, artifactID)
					if write == nil {
						t.Fatal("the transaction holds no write to the document")
					}
					// The read point, taken before the park: a room's encoded state carries what
					// it parked, and this replay applies the write's updates as remote updates,
					// which retry that parked work, where the write's own operations are local
					// and never do. Taken before, the replay is the state the write stands on
					// with the parked work left parked, which is what the version holds.
					state = readPointRoomState(t, service, artifactID)
					readPointParkedOnTheWrite(t, service, artifactID, "Alpha paragraph holds", write, row.park)

					if err := readPointApply(ctx, service, artifactID,
						readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph "+readPointPredictedInsert+"holds")...); err != nil {
						return fmt.Errorf("the first operation: %w", err)
					}
					if stored {
						editAsPeer(t, service, artifactID, replaceRun("Charlie paragraph holds", "Charlie paragraph as the browser holds"))
					}
					// The joined read between the two operations: it answers the write's state,
					// the read point's with the write's updates, which holds nothing parked.
					token, err := service.currentToken(ctx, artifactID)
					if err != nil {
						return fmt.Errorf("the joined token read: %w", err)
					}
					_, wantToken := readPointRendering(t, readPointReplayOf(t, state, readPointWriteUpdates(t, ctx, artifactID)))
					if token != wantToken {
						t.Errorf("the joined read between the operations answered the token %q, want the read point's with the write's update, %q", token, wantToken)
					}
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
					t.Fatalf("the write beside the parked browser edit: %v", err)
				}

				markdown, token := readPointRendering(t, readPointReplayOf(t, state, updates))
				readPointHoldsVersion(t, service, artifactID, version, markdown, token)
				if strings.Contains(markdown, parkedText) {
					t.Errorf("the write's version renders\n%s\nwant nothing of the browser's parked edit in it", markdown)
				}
				if !strings.Contains(markdown, "Bravo paragraph now holds") {
					t.Errorf("the write's version renders\n%s\nwant its second operation in it", markdown)
				}
				if pending := service.srv.GetDoc(artifactID).PendingStats(); pending.Items != 0 || pending.DeleteRanges != 0 {
					t.Fatalf("the room still parks %+v once the write published, so its publish released nothing", pending)
				}
				row.landed(t, documentText(t, service, artifactID), markdown)
			})
		}
	}
}

// TestALaterOperationOnTheWritesStoredStateSeesItsOwnText is a parity test, a pass in both trees:
// a write's first operation inserts a sentence into paragraph A, a browser commits an edit of
// paragraph B, and the write's second operation, which at the head runs on the write's stored
// state, finds the sentence the first inserted and edits it. The version is the read point's
// state with both of the write's updates, the test's own replay of them, and holds nothing of the
// browser's commit.
//
// Each row runs twice: with the room's own updates still unstored at the read point (the room's
// appends held, HoldRoomPersistence), so the queued flush is a part of that state, and with none.
func TestALaterOperationOnTheWritesStoredStateSeesItsOwnText(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		name := "the room's own updates stored at the read point"
		if held {
			name = "the room's own updates unstored at the read point"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := readPointWarmService(t, readPointProse)
			// The hold is a test hook, which this service keeps the state for.
			service.hooks = newTestHooks()
			if held {
				// The hold outlives the write that follows it by seconds, and no longer: an
				// append already waiting it out waits the whole of it, and the service's
				// shutdown waits for that append.
				if err := service.HoldRoomPersistence(artifactID, readPointAppendHold); err != nil {
					t.Fatalf("hold the room's appends: %v", err)
				}
				editAsPeer(t, service, artifactID, replaceRun("Delta paragraph holds", "Delta paragraph as the browser holds"))
				if queued := readPointQueuedUpdates(t, service, artifactID); queued == 0 {
					t.Fatal("the room stored its browser's edit although its appends are held, so the read point holds no unstored update")
				}
			}
			state := readPointRoomState(t, service, artifactID)

			var version int
			var updates [][]byte
			if err := joinedWrite(service, func(ctx context.Context) error {
				if err := readPointApply(ctx, service, artifactID, readPointReplaceOp(
					"Alpha paragraph holds enough words",
					"Alpha paragraph holds enough words. The agent's first sentence stands here",
				)...); err != nil {
					return fmt.Errorf("the first operation: %w", err)
				}
				editAsPeer(t, service, artifactID, replaceRun("Bravo paragraph holds", "Bravo paragraph as the browser holds"))
				if err := readPointApply(ctx, service, artifactID, readPointReplaceOp(
					"The agent's first sentence", "The agent's second sentence",
				)...); err != nil {
					return fmt.Errorf("the second operation, over the text the first inserted: %w", err)
				}
				updates = readPointWriteUpdates(t, ctx, artifactID)
				result, err := service.SnapshotVersion(ctx, artifactID, readPointAgent)
				if err != nil {
					return fmt.Errorf("the version: %w", err)
				}
				version = result.Version.Number
				return nil
			}); err != nil {
				t.Fatalf("the write whose second operation edits the first's text: %v", err)
			}

			markdown, token := readPointRendering(t, readPointReplayOf(t, state, updates))
			readPointHoldsVersion(t, service, artifactID, version, markdown, token)
			if !strings.Contains(markdown, "The agent's second sentence") {
				t.Errorf("the write's version renders\n%s\nwant the second operation's text in it", markdown)
			}
			if strings.Contains(markdown, "Bravo paragraph as the browser holds") {
				t.Errorf("the write's version renders\n%s\nwant nothing of the browser's commit in it", markdown)
			}
			if held && !strings.Contains(markdown, "Delta paragraph as the browser holds") {
				t.Errorf("the write's version renders\n%s\nwant the room's unstored update, which its read point holds, in it", markdown)
			}
		})
	}
}

// TestAFirstOperationThatChangesNothingKeepsTheRoomsUnstoredText is the row of the test above
// whose first operation changes nothing: a replace with the same text, while paragraph A holds
// browser text the store does not hold yet; then a browser edit of paragraph B; then an operation
// over A's unstored text. It lands, and the stored version and its token exclude B's later edit,
// as at the base: a parity test, a pass in both trees.
func TestAFirstOperationThatChangesNothingKeepsTheRoomsUnstoredText(t *testing.T) {
	t.Parallel()
	service, artifactID := readPointWarmService(t, readPointProse)
	// The hold is a test hook, which this service keeps the state for.
	service.hooks = newTestHooks()
	if err := service.HoldRoomPersistence(artifactID, readPointAppendHold); err != nil {
		t.Fatalf("hold the room's appends: %v", err)
	}
	editAsPeer(t, service, artifactID, replaceRun("Alpha paragraph holds", "Alpha paragraph as the browser holds"))
	if queued := readPointQueuedUpdates(t, service, artifactID); queued == 0 {
		t.Fatal("the room stored its browser's edit although its appends are held, so the read point holds no unstored update")
	}
	state := readPointRoomState(t, service, artifactID)

	var version int
	var updates [][]byte
	if err := joinedWrite(service, func(ctx context.Context) error {
		// A replace with the same text: the operation changes nothing and returns before any
		// flush of the room's updates.
		if err := readPointApply(ctx, service, artifactID,
			readPointReplaceOp("Charlie paragraph holds", "Charlie paragraph holds")...); err != nil {
			return fmt.Errorf("the first operation, which changes nothing: %w", err)
		}
		editAsPeer(t, service, artifactID, replaceRun("Bravo paragraph holds", "Bravo paragraph as the browser holds"))
		if err := readPointApply(ctx, service, artifactID,
			readPointReplaceOp("Alpha paragraph as the browser holds", "Alpha paragraph as both have held")...); err != nil {
			return fmt.Errorf("the operation over the room's unstored text: %w", err)
		}
		updates = readPointWriteUpdates(t, ctx, artifactID)
		result, err := service.SnapshotVersion(ctx, artifactID, readPointAgent)
		if err != nil {
			return fmt.Errorf("the version: %w", err)
		}
		version = result.Version.Number
		return nil
	}); err != nil {
		t.Fatalf("the write over the room's unstored text: %v", err)
	}

	markdown, token := readPointRendering(t, readPointReplayOf(t, state, updates))
	readPointHoldsVersion(t, service, artifactID, version, markdown, token)
	if !strings.Contains(markdown, "Alpha paragraph as both have held") {
		t.Errorf("the write's version renders\n%s\nwant its edit of the room's unstored text in it", markdown)
	}
	if strings.Contains(markdown, "Bravo paragraph as the browser holds") {
		t.Errorf("the write's version renders\n%s\nwant nothing of the browser's later edit in it", markdown)
	}
}

// TestAColdWritesLaterOperationMeetsTheGuardsOfARoomThatOpened is a new-behaviour test: a browser
// opens the document's room between a cold write's two operations and edits it. Where it edited
// the block the second operation targets, where it edited the block the write's first operation
// touched, which the guard weighs too, and where both it and the operation change the fragment's
// own children, the operation is released with errForkReleased and nothing of the write commits;
// where it edited another paragraph the write commits, its version is the stored state the write
// read with its own updates, and the room holds both edits, as the "after the store read" case of
// TestABrowserOpeningADocumentMidColdWriteKeepsBothEdits asserts.
//
// It fails at the base on each released row, through the marker: the base's cold write holds the
// fork it read from the store, which the room that opened never reached, so it takes the
// operation. The causes each release is logged and counted under are the head's own figures,
// which the head-only tests read; this test holds the answers a caller gets.
func TestAColdWritesLaterOperationMeetsTheGuardsOfARoomThatOpened(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// browse is what the browser that opened the room commits, built against the room it
		// opened: a commit of a phrase one paragraph alone holds
		// (readPointCommitOfOneParagraph), or a paragraph appended, which replaces no phrase.
		browse func(t *testing.T, service *Service, artifactID string) func(*pmdoc.Node) *pmdoc.Node
		// second is the write's second operation.
		second []model.EditOp
		// released says the second operation meets a guard.
		released bool
		// holds is what the room must render once the row has run.
		holds []string
	}{
		{
			name: "the browser edited the block the second operation targets",
			browse: func(t *testing.T, service *Service, artifactID string) func(*pmdoc.Node) *pmdoc.Node {
				return readPointCommitOfOneParagraph(t, service, artifactID, "Bravo paragraph",
					"Bravo paragraph holds enough words to edit without touching its neighbours",
					"Bravo paragraph holds enough words to edit without touching the others")
			},
			second:   readPointReplaceOp("Bravo paragraph holds", "Bravo paragraph now holds"),
			released: true,
			holds:    []string{"Bravo paragraph holds enough words to edit without touching the others"},
		},
		{
			name: "the browser edited the block the write's first operation touched",
			browse: func(t *testing.T, service *Service, artifactID string) func(*pmdoc.Node) *pmdoc.Node {
				return readPointCommitOfOneParagraph(t, service, artifactID, "Alpha paragraph",
					"Alpha paragraph holds enough words to edit without touching its neighbours",
					"Alpha paragraph holds enough words to edit without touching the others")
			},
			second:   readPointReplaceOp("Bravo paragraph holds", "Bravo paragraph now holds"),
			released: true,
			holds:    []string{"Alpha paragraph holds enough words to edit without touching the others"},
		},
		{
			name: "the browser inserted a paragraph and the second operation inserts a block",
			browse: func(t *testing.T, _ *Service, _ string) func(*pmdoc.Node) *pmdoc.Node {
				return appendBlocks(t, "Echo paragraph the browser typed into the room it opened.\n")
			},
			second:   []model.EditOp{{Op: "insert", After: "end", Markdown: "Foxtrot paragraph the agent inserted.\n"}},
			released: true,
			holds:    []string{"Echo paragraph the browser typed"},
		},
		{
			name: "the browser edited another paragraph",
			browse: func(t *testing.T, service *Service, artifactID string) func(*pmdoc.Node) *pmdoc.Node {
				return readPointCommitOfOneParagraph(t, service, artifactID, "Charlie paragraph",
					"Charlie paragraph holds", "Charlie paragraph as the browser holds")
			},
			second: readPointReplaceOp("Bravo paragraph holds", "Bravo paragraph now holds"),
			holds: []string{
				"Charlie paragraph as the browser holds",
				"Alpha paragraph now holds",
				"Bravo paragraph now holds",
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := readPointService(t, readPointProse)
			closeDocumentRoom(t, service, artifactID)
			state := readPointStoredState(t, service, artifactID)
			versions := latestVersionNumber(t, service, artifactID)

			var version int
			var updates [][]byte
			err := joinedWrite(service, func(ctx context.Context) error {
				if err := readPointApply(ctx, service, artifactID,
					readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds")...); err != nil {
					return fmt.Errorf("the first operation: %w", err)
				}
				if write := joinedLiveWrite(ctx, artifactID); write == nil || !write.cold {
					t.Fatal("the write did not fork the store, so nothing here is a cold write's read point")
				}
				// The browser opens the document's room, which takes no lock the cold write
				// holds, and edits it.
				readPointLoadRoom(t, service, artifactID)
				editAsPeer(t, service, artifactID, row.browse(t, service, artifactID))
				if err := readPointApply(ctx, service, artifactID, row.second...); err != nil {
					return err
				}
				if row.released {
					return errTookTheOperation
				}
				updates = readPointWriteUpdates(t, ctx, artifactID)
				result, err := service.SnapshotVersion(ctx, artifactID, readPointAgent)
				if err != nil {
					return fmt.Errorf("the version: %w", err)
				}
				version = result.Version.Number
				return nil
			})

			if row.released {
				readPointRequireReleased(t, "the release of a cold write's later operation", row.name, err)
				if now := latestVersionNumber(t, service, artifactID); now != versions {
					t.Errorf("the released write left version %d, want the document still at %d", now, versions)
				}
				readPointNotCredited(t, service, artifactID)
			} else {
				if err != nil {
					t.Fatalf("the cold write beside the room that opened: %v", err)
				}
				markdown, token := readPointRendering(t, readPointReplayOf(t, state, updates))
				readPointHoldsVersion(t, service, artifactID, version, markdown, token)
				if strings.Contains(markdown, "Charlie paragraph as the browser holds") {
					t.Errorf("the write's version renders\n%s\nwant nothing of the browser's commit in it", markdown)
				}
			}
			live := documentText(t, service, artifactID)
			for _, want := range row.holds {
				if !strings.Contains(live, want) {
					t.Errorf("the room renders\n%s\nwant %q in it", live, want)
				}
			}
			if row.released && strings.Contains(live, "Alpha paragraph now holds") {
				t.Errorf("the room renders\n%s\nwant nothing of the released write", live)
			}
		})
	}
	t.Run("a resident room behind the stored head is caught up before the read point", func(t *testing.T) {
		t.Parallel()
		pair := newSeededProcessPair(t, readPointProse)
		pair.leaveTaskABehindWith(t, 1, readPointAlice,
			replaceRun("Delta paragraph holds", "Delta paragraph as the other process holds"))

		var version int
		if err := joinedWrite(pair.taskA, func(ctx context.Context) error {
			if err := readPointApply(ctx, pair.taskA, pair.artifactID,
				readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds")...); err != nil {
				return fmt.Errorf("the first operation: %w", err)
			}
			if err := readPointApply(ctx, pair.taskA, pair.artifactID,
				readPointReplaceOp("Bravo paragraph holds", "Bravo paragraph now holds")...); err != nil {
				return fmt.Errorf("the second operation: %w", err)
			}
			result, err := pair.taskA.SnapshotVersion(ctx, pair.artifactID, readPointAgent)
			if err != nil {
				return fmt.Errorf("the version: %w", err)
			}
			version = result.Version.Number
			return nil
		}); err != nil {
			t.Fatalf("the write on a room behind the stored head: %v", err)
		}
		markdown, _ := readPointVersion(t, pair.taskA, pair.artifactID, version)
		for _, want := range []string{
			"Alpha paragraph now holds",
			"Bravo paragraph now holds",
			"Delta paragraph as the other process holds",
		} {
			if !strings.Contains(markdown, want) {
				t.Errorf("the write's version renders\n%s\nwant %q in it: what the other process appended is in what the write read", markdown, want)
			}
		}
	})
	// The two cases that stay cold and count a catch-up (read_point_more_test.go): a catch-up
	// commit of the room between the two operations, of the second operation's target and of
	// another block, on a room the other process's row left behind the stored head and on a room
	// that loads during the cold write holding less than the head.
	t.Run("a counted catch-up of the second operation's target, on a room behind the stored head", func(t *testing.T) {
		readPointColdCatchUpRow(t, false, true)
	})
	t.Run("a counted catch-up of another block, on a room behind the stored head", func(t *testing.T) {
		readPointColdCatchUpRow(t, false, false)
	})
	t.Run("a counted catch-up of the second operation's target, on a room that loaded behind the head", func(t *testing.T) {
		readPointColdCatchUpRow(t, true, true)
	})
	t.Run("a counted catch-up of another block, on a room that loaded behind the head", func(t *testing.T) {
		readPointColdCatchUpRow(t, true, false)
	})
}

// TestTheReadPointTakesItsStateVectorWithItsPosition is a parity test, a pass in both trees: a
// commit that lands just before a write's first operation is in the write's read point, the
// write authors under a client the state it read does not hold - the commit is that very client's,
// so the read must rotate it (warmFork, buildFork; docs/fork_client_id_test.go's shape, warm and
// cold) - and the write's version is the test's own replay of that read point with the write's
// updates, which is a state the write's items are made on. Its control is the head-only
// TestTheReadPointClockIsTheReadPointsWhenACommitFollows below.
func TestTheReadPointTakesItsStateVectorWithItsPosition(t *testing.T) {
	t.Parallel()
	for _, cold := range []bool{false, true} {
		name := "warm"
		if cold {
			name = "cold"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := readPointWarmService(t, readPointProse)
			if cold {
				closeDocumentRoom(t, service, artifactID)
			}

			var state []byte
			var opened, authored crdt.ClientID
			var version int
			var updates [][]byte
			if err := joinedWrite(service, func(ctx context.Context) error {
				if err := service.JoinWrite(ctx, artifactID); err != nil {
					return fmt.Errorf("open the transaction's write: %w", err)
				}
				write := joinedLiveWrite(ctx, artifactID)
				if write == nil {
					t.Fatal("the transaction holds no write to the document")
				}
				opened = write.clientID
				readPointCollidingCommit(t, service, artifactID, opened, cold)
				if cold {
					state = readPointStoredState(t, service, artifactID)
				} else {
					state = readPointRoomState(t, service, artifactID)
				}
				if err := readPointApply(ctx, service, artifactID,
					readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds")...); err != nil {
					return fmt.Errorf("the write's operation: %w", err)
				}
				authored = write.clientID
				updates = readPointWriteUpdates(t, ctx, artifactID)
				result, err := service.SnapshotVersion(ctx, artifactID, readPointAgent)
				if err != nil {
					return fmt.Errorf("the version: %w", err)
				}
				version = result.Version.Number
				return nil
			}); err != nil {
				t.Fatalf("the write after the commit that landed just before it: %v", err)
			}

			if authored == opened {
				t.Errorf("the write authors as %d, the client whose structs the state it read already holds: a read point taken with its state vector rotates it", opened)
			}
			replay := readPointReplayDocument(t, state, updates)
			tree, err := treeOf(replay)
			if err != nil {
				t.Fatalf("read the replayed document: %v", err)
			}
			markdown, token := readPointRendering(t, tree)
			readPointHoldsVersion(t, service, artifactID, version, markdown, token)
			if !strings.Contains(markdown, readPointCollidingText) {
				t.Errorf("the write's version renders\n%s\nwant the commit that landed just before its first operation in it: the read point holds it", markdown)
			}
			tracked, err := pmdoc.AuthoredTextRuns(replay.GetXmlFragment(fragmentName), authored, 0, nil)
			if err != nil {
				t.Fatalf("read the authored runs of the replayed document: %v", err)
			}
			if len(tracked) == 0 {
				t.Errorf("the write's client %d tracks none of the text it inserted in the read point replayed with its updates", authored)
			}
		})
	}
}

// TestTheReadPointClockIsTheReadPointsWhenACommitFollows is head only: the base has no place for
// a hook between the read point's capture and the write's next operation, and no seam that
// answers the clock a write judges by, so this test runs at the head alone. Its file compiles at
// the base all the same: it reaches both by reflection and fails there naming the method it
// needs.
//
// A browser commit lands at that hook, after the first speculation returned and released ygo's
// write lock, and before the write's next operation and its commit. The clock the write judges by
// is then the read point's with the write's own updates - the test's own replay of them - and not
// the live document's, which the commit advanced.
func TestTheReadPointClockIsTheReadPointsWhenACommitFollows(t *testing.T) {
	t.Parallel()
	service, artifactID := readPointWarmService(t, readPointProse)
	landed := make(chan struct{}, 1)
	if _, held := callServiceHookForTest(t, service, "SetAfterFirstSpeculationForTest", func() {
		select {
		case landed <- struct{}{}:
			editAsPeer(t, service, artifactID, replaceRun("Charlie paragraph holds", "Charlie paragraph as the browser holds"))
		default:
		}
	}); !held {
		t.Fatalf("this tree's *Service holds no SetAfterFirstSpeculationForTest, the hook that lands a commit between the read point's " +
			"capture and the write's next operation: the test is the head's (section 9; head only)")
	}
	testcleanup.Add(t, func() { callServiceHookForTest(t, service, "SetAfterFirstSpeculationForTest", (func())(nil)) })

	state := readPointRoomState(t, service, artifactID)
	var version int
	var updates [][]byte
	var clock []byte
	if err := joinedWrite(service, func(ctx context.Context) error {
		if err := readPointApply(ctx, service, artifactID,
			readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds")...); err != nil {
			return fmt.Errorf("the first operation: %w", err)
		}
		if err := readPointApply(ctx, service, artifactID,
			readPointReplaceOp("Bravo paragraph holds", "Bravo paragraph now holds")...); err != nil {
			return fmt.Errorf("the second operation: %w", err)
		}
		updates = readPointWriteUpdates(t, ctx, artifactID)
		values, held := callServiceHookForTest(t, service, "ReadPointClockForTest", artifactID)
		if !held {
			t.Fatalf("this tree's *Service holds no ReadPointClockForTest, which answers the clock the open write judges by: " +
				"the test is the head's (section 9; head only)")
		}
		clock, _ = values[0].Interface().([]byte)
		result, err := service.SnapshotVersion(ctx, artifactID, readPointAgent)
		if err != nil {
			return fmt.Errorf("the version: %w", err)
		}
		version = result.Version.Number
		return nil
	}); err != nil {
		t.Fatalf("the write the hook landed a commit inside: %v", err)
	}
	if len(landed) == 0 {
		t.Fatal("the hook never ran, so no commit followed the read point")
	}

	var judged struct {
		Client uint64 `json:"client"`
		Clock  uint64 `json:"clock"`
		Sum    uint64 `json:"sum"`
	}
	if err := json.Unmarshal(clock, &judged); err != nil {
		t.Fatalf("decode the clock the write judges by, %s: %v", clock, err)
	}
	replay := readPointReplayDocument(t, state, updates)
	wantSum := readPointClockSum(replay.StateVector())
	if judged.Sum != wantSum {
		t.Errorf("the write judges by the clock sum %d, want the read point's with its own updates, %d", judged.Sum, wantSum)
	}
	if wantClock := replay.StateVector()[crdt.ClientID(judged.Client)]; judged.Clock != wantClock {
		t.Errorf("the write judges by its client's clock %d, want the replay's %d", judged.Clock, wantClock)
	}
	if live := readPointClockSum(service.srv.GetDoc(artifactID).StateVector()); live <= wantSum {
		t.Fatalf("the live document's clock sum is %d and the replay's %d: the commit the hook landed never reached the room, so nothing here is tested", live, wantSum)
	}
	markdown, token := readPointRendering(t, readPointReplayOf(t, state, updates))
	readPointHoldsVersion(t, service, artifactID, version, markdown, token)
}

// readPointClockSum is the sum of the clocks of a state vector, which is what a decode check
// weighs a state by (refuseUndecodable).
func readPointClockSum(vector crdt.StateVector) uint64 {
	var sum uint64
	for _, clock := range vector {
		sum += clock
	}
	return sum
}

// TestAParkedBrowserEditBetweenTwoOperationsStaysOutOfTheVersion is a parity test, a pass in both
// trees: a browser update of another block arrives between a write's two operations in a commit
// that only parks - its own dependency held back - and in one that changes the margin and parks
// at once. The write's second operation, a joined token read between the two, and the version the
// write commits hold none of the parked change, each against the test's replay of the read point
// with the write's updates; once the held-back dependency arrives after the commit, the room
// holds both writers' edits.
//
// Every assertion on the recorder, on a counted or logged cause and on the log line that this
// test's text names is a row of the head-only TestAgentEditsTouchOnlyTheirBlocks on the same
// fixture, and not an assertion here.
func TestAParkedBrowserEditBetweenTwoOperationsStaysOutOfTheVersion(t *testing.T) {
	t.Parallel()
	for _, margin := range []bool{false, true} {
		name := "a commit that only parks"
		if margin {
			name = "a commit that changes the margin and parks"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := readPointWarmService(t, readPointProse)
			if err := joinedWrite(service, func(ctx context.Context) error {
				_, err := service.MarkQuote(ctx, artifactID, MarkSpec{
					Kind: MarkComment, ID: "00000000-0000-4000-8000-000000000021", By: readPointAlice,
				}, "Delta paragraph holds", nil)
				return err
			}); err != nil {
				t.Fatalf("anchor the comment the margin commit records: %v", err)
			}

			room := service.srv.GetDoc(artifactID)
			// The browser's two updates: the dependency the test holds back, an edit of
			// paragraph C, and the one that waits on it, an edit of paragraph D.
			browser := newDocumentCopy()
			if err := crdt.ApplyUpdateV1(browser, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
				t.Fatalf("sync the browser from the room: %v", err)
			}
			synced := browser.StateVector()
			readPointTypeInto(t, browser, service, artifactID, "Charlie paragraph holds", "[the browser's first words] ")
			dependency := crdt.EncodeStateAsUpdateV1(browser, synced)
			held := browser.StateVector()
			readPointTypeInto(t, browser, service, artifactID, "Delta paragraph holds", "[the browser's parked words] ")
			waits := crdt.EncodeStateAsUpdateV1(browser, held)
			if margin {
				// A margin record the room takes in the same commit: one client's structs
				// integrate while another's wait (docs/interleaved_peers_test.go).
				marginPeer := newDocumentCopy()
				if err := crdt.ApplyUpdateV1(marginPeer, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
					t.Fatalf("sync the margin writer from the room: %v", err)
				}
				at := marginPeer.StateVector()
				transactEdit(t, marginPeer, "the browser's margin record", setMarginRecord(
					"00000000-0000-4000-8000-000000000021", map[string]any{"kind": "comment", "by": "user:alice", "text": "the browser's note"}))
				merged, err := crdt.MergeUpdatesV1(crdt.EncodeStateAsUpdateV1(marginPeer, at), waits)
				if err != nil {
					t.Fatalf("merge the margin record with the parked edit: %v", err)
				}
				waits = merged
			}

			state := readPointRoomState(t, service, artifactID)
			var version int
			var updates [][]byte
			if err := joinedWrite(service, func(ctx context.Context) error {
				if err := readPointApply(ctx, service, artifactID,
					readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds")...); err != nil {
					return fmt.Errorf("the first operation: %w", err)
				}
				// The commit that parks arrives between the two operations.
				if err := crdt.ApplyUpdateV1(room, waits, "peer"); err != nil {
					return fmt.Errorf("send the room the browser's update: %w", err)
				}
				if pending := room.PendingStats(); pending.Items == 0 {
					t.Fatal("the room parked nothing of the browser's update, so no parked edit stands between the operations")
				}
				// The joined read between the two operations.
				token, err := service.currentToken(ctx, artifactID)
				if err != nil {
					return fmt.Errorf("the joined token read: %w", err)
				}
				_, wantToken := readPointRendering(t, readPointReplayOf(t, state, readPointWriteUpdates(t, ctx, artifactID)))
				if token != wantToken {
					t.Errorf("the joined read between the operations answered the token %q, want the read point's with the write's update, %q", token, wantToken)
				}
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
				t.Fatalf("the write beside the parked commit: %v", err)
			}

			markdown, token := readPointRendering(t, readPointReplayOf(t, state, updates))
			readPointHoldsVersion(t, service, artifactID, version, markdown, token)
			if strings.Contains(markdown, "[the browser's parked words]") {
				t.Errorf("the write's version renders\n%s\nwant nothing of the parked edit in it", markdown)
			}
			// The held-back dependency arrives after the commit, and the room holds both writers.
			if err := crdt.ApplyUpdateV1(room, dependency, "peer"); err != nil {
				t.Fatalf("send the room the dependency it waited on: %v", err)
			}
			if pending := room.PendingStats(); pending.Items != 0 {
				t.Fatalf("the room still parks %+v once its dependency arrived", pending)
			}
			live := documentText(t, service, artifactID)
			for _, want := range []string{
				"[the browser's first words]", "[the browser's parked words]",
				"Alpha paragraph now holds", "Bravo paragraph now holds",
			} {
				if !strings.Contains(live, want) {
					t.Errorf("the room renders\n%s\nwant %q in it: both writers' edits land", live, want)
				}
			}
		})
	}
}

// readPointTypeInto types text at the head of the text run of the block of service's document
// holding phrase, in document, a browser's own copy of that room.
func readPointTypeInto(t *testing.T, document *crdt.Doc, service *Service, artifactID, phrase, text string) {
	t.Helper()
	run, err := textOfBlock(document.GetXmlFragment(fragmentName), readPointBlockHolding(t, service, artifactID, phrase))
	if err != nil {
		t.Fatalf("the text of the block holding %q: %v", phrase, err)
	}
	document.Transact(func(txn *crdt.Transaction) { run.Insert(txn, 0, text, nil) })
}

// TestSuccessiveFormattedOperationsStoreTheBasesText is a parity test, a pass in both trees: one
// warm write of two formatting operations, the second over the text the first formatted, on the
// shape docs/render_formatting_test.go names - a plain run between two marked ones - with a
// joined token read after the first. The stored markdown, the version's token and the read's
// token are what this tree's own operations leave, which is the base's text: a replay that ran
// ygo's format cleanup would hold formatting no operation of them wrote.
func TestSuccessiveFormattedOperationsStoreTheBasesText(t *testing.T) {
	t.Parallel()
	const fixture = "Alpha **marked** plain **marked again** tail of the paragraph.\n\n" +
		"Bravo paragraph holds enough words to edit without touching its neighbours.\n"
	first := model.EditOp{Op: "replace", Find: "plain", With: "**plain**"}
	second := model.EditOp{Op: "replace", Find: "**plain**", With: "**plain and marked**"}

	service, artifactID := readPointWarmService(t, fixture)
	afterFirst, err := readPointAnswer(t, fixture, first)
	if err != nil {
		t.Fatalf("this tree's own operations refused the first formatting operation: %v", err)
	}
	afterSecond, err := readPointAnswer(t, fixture, first, second)
	if err != nil {
		t.Fatalf("this tree's own operations refused the second formatting operation: %v", err)
	}

	var version int
	if err := joinedWrite(service, func(ctx context.Context) error {
		if err := readPointApply(ctx, service, artifactID, first); err != nil {
			return fmt.Errorf("the first operation: %w", err)
		}
		token, err := service.currentToken(ctx, artifactID)
		if err != nil {
			return fmt.Errorf("the joined token read: %w", err)
		}
		if want := readPointAnswerToken(t, afterFirst); token != want {
			t.Errorf("the joined read after the first operation answered the token %q, want this tree's own operations' %q", token, want)
		}
		if err := readPointApply(ctx, service, artifactID, second); err != nil {
			return fmt.Errorf("the second operation, over the text the first formatted: %w", err)
		}
		result, err := service.SnapshotVersion(ctx, artifactID, readPointAgent)
		if err != nil {
			return fmt.Errorf("the version: %w", err)
		}
		version = result.Version.Number
		return nil
	}); err != nil {
		t.Fatalf("the write of two formatting operations: %v", err)
	}

	if stored := storedMarkdown(t, service.store, artifactID); stored != afterSecond {
		t.Errorf("the stored document renders\n%s\nwant this tree's own operations' text\n%s", stored, afterSecond)
	}
	_, token := readPointVersion(t, service, artifactID, version)
	if want := readPointAnswerToken(t, afterSecond); token != want {
		t.Errorf("version %d holds the document token %q, want this tree's own operations' %q", version, token, want)
	}
}

// TestAConditionalTableEditReadsOnlyItsTable is a parity test, a pass in both trees: a
// conditional delete_row and a conditional delete_column of a table beside an untouched
// paragraph answer, warm and cold, what this tree's own operations make of the document they met,
// a deleted row holding an open comment's anchor is refused as at the base, and a browser that
// opens the room after the prevalidation's load and edits another paragraph leaves the edit's
// document-token precondition failing with no version.
//
// Every assertion on the recorder, on a counted or logged cause and on the log line that this
// test's text names - the table alone read across the prevalidation and the edit, the cold edit's
// one load - is a row of the head-only TestAgentEditsTouchOnlyTheirBlocks on the same fixture,
// and not an assertion here.
func TestAConditionalTableEditReadsOnlyItsTable(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		op   func(tableID string) model.EditOp
	}{
		{
			name: "a conditional delete_row",
			op:   func(id string) model.EditOp { return model.EditOp{Op: "delete_row", Block: id, Index: []byte("1")} },
		},
		{
			name: "a conditional delete_column",
			op:   func(id string) model.EditOp { return model.EditOp{Op: "delete_column", Block: id, Index: []byte("1")} },
		},
	} {
		for _, cold := range []bool{false, true} {
			name := row.name + ", warm"
			if cold {
				name = row.name + ", cold"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				service, artifactID := readPointService(t, readPointTableDoc)
				if cold {
					closeDocumentRoom(t, service, artifactID)
				} else {
					readPointLoadRoom(t, service, artifactID)
				}
				op := row.op(readPointBlockOfType(t, service, artifactID, "table"))
				want, wantErr := readPointAnswerOf(t, service, artifactID, op)
				if wantErr != nil {
					t.Fatalf("this tree's own operations refused %s: %v", row.name, wantErr)
				}
				precondition := &model.EditPrecondition{Document: readPointStoredToken(t, service, artifactID)}

				var outcome EditOutcome
				if err := joinedWrite(service, func(ctx context.Context) error {
					var err error
					outcome, err = service.ApplyOps(ctx, artifactID, []model.EditOp{op}, readPointAgent, precondition)
					return err
				}); err != nil {
					t.Fatalf("%s: %v", row.name, err)
				}
				if got := readPointMarkdown(t, service, artifactID); got != want {
					t.Errorf("after %s the document renders\n%s\nwant this tree's own operations' text\n%s", row.name, got, want)
				}
				if token := readPointAnswerToken(t, want); outcome.Token != token {
					t.Errorf("%s answered the token %q, want this tree's own operations' %q", row.name, outcome.Token, token)
				}
			})
		}
	}

	t.Run("a deleted row holding an open comment's anchor is refused", func(t *testing.T) {
		t.Parallel()
		service, artifactID := readPointService(t, readPointTableDoc)
		readPointLoadRoom(t, service, artifactID)
		readPointAnchoredComment(t, service, artifactID, "00000000-0000-4000-8000-000000000031", "first", false)
		tableID := readPointBlockOfType(t, service, artifactID, "table")
		before := readPointMarkdown(t, service, artifactID)
		versions := latestVersionNumber(t, service, artifactID)

		err := joinedWrite(service, func(ctx context.Context) error {
			_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "delete_row", Block: tableID, Index: []byte("1")}},
				readPointAgent, &model.EditPrecondition{Document: readPointStoredToken(t, service, artifactID)})
			return err
		})
		readPointRequireActiveAnchorRefusal(t, "the conditional delete of the anchored row", err)
		if now := readPointMarkdown(t, service, artifactID); now != before {
			t.Errorf("the refused delete left the document\n%s\nwant it as it stood\n%s", now, before)
		}
		if now := latestVersionNumber(t, service, artifactID); now != versions {
			t.Errorf("the refused delete left version %d, want the document still at %d", now, versions)
		}
	})

	t.Run("a browser opens the room after the prevalidation's load and edits another paragraph", func(t *testing.T) {
		t.Parallel()
		wrapper := &afterFirstLoadStore{}
		service, artifactID := readPointServiceOnStore(t, readPointTableDoc, func(base VersionedStore) VersionedStore {
			wrapper.VersionedStore = base
			return wrapper
		})
		wrapper.room = artifactID
		closeDocumentRoom(t, service, artifactID)
		tableID := readPointBlockOfType(t, service, artifactID, "table")
		precondition := &model.EditPrecondition{Document: readPointStoredToken(t, service, artifactID)}
		versions := latestVersionNumber(t, service, artifactID)
		wrapper.during = func() {
			readPointLoadRoom(t, service, artifactID)
			editAsPeer(t, service, artifactID, replaceRun("Charlie paragraph holds", "Charlie paragraph as the browser holds"))
		}
		wrapper.armed.Store(true)

		err := joinedWrite(service, func(ctx context.Context) error {
			_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "delete_row", Block: tableID, Index: []byte("1")}},
				readPointAgent, precondition)
			return err
		})
		if wrapper.armed.Load() {
			t.Fatal("the conditional edit never read the stored document, so no browser opened the room inside that read")
		}
		var stale *ErrPreconditionFailed
		if !errors.As(err, &stale) {
			t.Fatalf("the edit answered %v, want the precondition's refusal once the room that opened held another document", err)
		}
		if now := latestVersionNumber(t, service, artifactID); now != versions {
			t.Errorf("the refused edit left version %d, want the document still at %d", now, versions)
		}
		if live := documentText(t, service, artifactID); !strings.Contains(live, "| first |") {
			t.Errorf("the room renders\n%s\nwant the row the refused delete named still in it", live)
		}
	})

	t.Run("a document with one block missing its id", func(t *testing.T) {
		t.Parallel()
		service, artifactID := readPointService(t, readPointTableDoc)
		closeDocumentRoom(t, service, artifactID)
		if err := AppendStoredChangeForTest(context.Background(), service.store, artifactID,
			func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
				paragraph := crdt.NewYXmlElement("paragraph")
				fragment.InsertElement(txn, 0, paragraph)
				run := crdt.NewYXmlText()
				paragraph.InsertText(txn, 0, run)
				run.Insert(txn, 0, "A paragraph a browser left with no block id of its own.", nil)
				return nil
			}); err != nil {
			t.Fatalf("append the block with no id: %v", err)
		}
		readPointLoadRoom(t, service, artifactID)
		op := model.EditOp{Op: "delete_row", Block: readPointBlockOfType(t, service, artifactID, "table"), Index: []byte("1")}
		want, wantErr := readPointAnswerOf(t, service, artifactID, op)
		if wantErr != nil {
			t.Fatalf("this tree's own operations refused the delete: %v", wantErr)
		}
		if err := joinedWrite(service, func(ctx context.Context) error {
			_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{op}, readPointAgent,
				&model.EditPrecondition{Document: readPointStoredToken(t, service, artifactID)})
			return err
		}); err != nil {
			t.Fatalf("the conditional delete beside a block with no id: %v", err)
		}
		if got := readPointMarkdown(t, service, artifactID); got != want {
			t.Errorf("the document renders\n%s\nwant this tree's own operations' text\n%s", got, want)
		}
	})
}

// TestAWarmTableEditsPublishTakesTheRenderingItsReadPointVouchesFor is a parity test, a pass in
// both trees: the base's write reads the room afresh at its fork (forkPoint) and takes the room's
// pending state from the fork it copies there, after the table edit's prevalidation, whose own
// read of the room records nothing of the write's.
//
// A conditional table edit's anchor prevalidation (prevalidateLiveOperations) speculates on a warm
// room before the write has read it. The read point's pending state - whether the room held a
// pending delete range, and the work it held parked - is for the first speculation after that
// read to record, never for the prevalidation's. Recorded at the prevalidation, it was the state
// of a room the write had not read yet: the read then set the write's mark afresh, with no
// pending-delete check on it, and no later speculation took the check again, so the room's commit
// note took the write's own rendering for no warm table edit; and work a browser parked between
// the two was in none of the write's stored state.
//
// Two rows: a conditional delete_row, whose prevalidation runs just before the write reads the
// room; and a conditional table edit the prevalidation refuses, then a browser's commit of another
// block, then a conditional delete_row, so a browser commit lands between the write's first
// prevalidation and its read point. In each, the room's commit note takes the write's own
// rendering for its one publish (NoteReusedForTest rises by one), and the room's rendering is then
// a fresh render of the room's state, which is this tree's own operations' text.
func TestAWarmTableEditsPublishTakesTheRenderingItsReadPointVouchesFor(t *testing.T) {
	t.Parallel()
	for _, browserBetween := range []bool{false, true} {
		name := "a conditional delete_row"
		if browserBetween {
			name = "a refused conditional table edit, a browser commit, then a conditional delete_row"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := readPointWarmService(t, readPointTableDoc)
			tableID := readPointBlockOfType(t, service, artifactID, "table")
			paragraphID := readPointBlockHolding(t, service, artifactID, "Charlie paragraph holds")
			op := model.EditOp{Op: "delete_row", Block: tableID, Index: []byte("1")}
			reusedBefore := service.NoteReusedForTest()
			var want string
			if err := joinedWrite(service, func(ctx context.Context) error {
				if browserBetween {
					// The paragraph is no table: the prevalidation of this conditional edit reads
					// the room and refuses the edit, before the write has read the document, in
					// both trees.
					_, err := service.ApplyOps(ctx, artifactID,
						[]model.EditOp{{Op: "delete_row", Block: paragraphID, Index: []byte("1")}}, readPointAgent,
						&model.EditPrecondition{Document: readPointStoredToken(t, service, artifactID)})
					if !isEditRefusal(err) {
						return fmt.Errorf("the table edit of a paragraph answered %v, want its refusal", err)
					}
					editAsPeer(t, service, artifactID, replaceRun("Charlie paragraph holds", "Charlie paragraph as the browser holds"))
				}
				var err error
				if want, err = readPointAnswerOf(t, service, artifactID, op); err != nil {
					return fmt.Errorf("this tree's own operations refused the delete: %w", err)
				}
				_, err = service.ApplyOps(ctx, artifactID, []model.EditOp{op}, readPointAgent,
					&model.EditPrecondition{Document: readPointStoredToken(t, service, artifactID)})
				return err
			}); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if got := service.NoteReusedForTest() - reusedBefore; got != 1 {
				t.Errorf("the room's commit note took %d of the write's renderings, want its one publish's: "+
					"the write's read point vouches for a room that held no pending delete range", got)
			}
			live := service.srv.GetDoc(artifactID)
			if live == nil {
				t.Fatal("the document's room is not resident after the write's publish")
			}
			rendering := service.renderingOf(live)
			if rendering == nil {
				t.Fatal("the resident room holds no rendering state")
			}
			var held, fresh string
			var holds bool
			var readErr error
			live.View(func(view *crdt.ApplyView) {
				if rendering.rendering != nil {
					held, holds = rendering.rendering.markdown, true
				}
				tree, err := pmdoc.ReadInView(view, rendering.fragment)
				if err != nil {
					readErr = err
					return
				}
				fresh, readErr = documentMarkdown(tree)
			})
			if readErr != nil {
				t.Fatalf("render the room's state afresh: %v", readErr)
			}
			if !holds || held != fresh {
				t.Errorf("the room's rendering is\n%s\n(held: %t), want a fresh render of its state\n%s", held, holds, fresh)
			}
			if fresh != want {
				t.Errorf("the room renders\n%s\nwant this tree's own operations' text\n%s", fresh, want)
			}
		})
	}
}

// TestAConditionalEditAfterARefusedTableEditAndABrowserCommitFailsItsPrecondition is a parity
// test, a pass in both trees: the same edits make a version exactly where the base makes one.
// The base's precondition-free edit reads the document (forkLive) before anything of its batch can
// refuse it, so an unconditional table edit the table check refuses still leaves the transaction
// its read point. A browser's commit of another block after that refusal is not in it: a
// conditional edit that carries the room's token as it stands after the commit is checked on the
// read point, and refused with the precondition's failure ("document changed"), and the
// transaction makes no version. Like the edit route (api's document edit handler), the
// transaction names a version of an edit that changed the document, in the edit's own
// transaction, so a conditional edit taken where the base refuses it makes one.
func TestAConditionalEditAfterARefusedTableEditAndABrowserCommitFailsItsPrecondition(t *testing.T) {
	t.Parallel()
	service, artifactID := readPointWarmService(t, readPointTableDoc)
	tableID := readPointBlockOfType(t, service, artifactID, "table")
	paragraphID := readPointBlockHolding(t, service, artifactID, "Charlie paragraph holds")
	versions := latestVersionNumber(t, service, artifactID)
	var conditional error
	if err := joinedWrite(service, func(ctx context.Context) error {
		// The paragraph is no table, so the table check refuses this unconditional edit.
		_, err := service.ApplyOps(ctx, artifactID,
			[]model.EditOp{{Op: "delete_row", Block: paragraphID, Index: []byte("1")}}, readPointAgent, nil)
		if !isEditRefusal(err) {
			return fmt.Errorf("the unconditional table edit of a paragraph answered %v, want its refusal", err)
		}
		editAsPeer(t, service, artifactID, replaceRun("Charlie paragraph holds", "Charlie paragraph as the browser holds"))
		var outcome EditOutcome
		outcome, conditional = service.ApplyOps(ctx, artifactID,
			[]model.EditOp{{Op: "delete_row", Block: tableID, Index: []byte("1")}}, readPointAgent,
			&model.EditPrecondition{Document: readPointStoredToken(t, service, artifactID)})
		if conditional == nil && outcome.Changed {
			if _, err := service.SnapshotVersion(ctx, artifactID, readPointAgent); err != nil {
				return fmt.Errorf("the version of the conditional edit: %w", err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("the write: %v", err)
	}
	var stale *ErrPreconditionFailed
	if !errors.As(conditional, &stale) || !strings.Contains(conditional.Error(), "document changed") {
		t.Errorf("the conditional edit answered %v, want the precondition's refusal (document changed): "+
			"the transaction's read point is the refused edit's, and the browser's commit came after it", conditional)
	}
	if now := latestVersionNumber(t, service, artifactID); now != versions {
		t.Errorf("the transaction left version %d, want the document still at %d: it makes no version", now, versions)
	}
}

// readPointRequireActiveAnchorRefusal fails the test unless err is the refusal a table edit that
// would remove a row or column holding an open ask's or an unresolved comment's anchor answers
// (rejectLiveTableAnchors, checkTableAnchorRows, validateTableEditAnchors).
func readPointRequireActiveAnchorRefusal(t *testing.T, what string, err error) {
	t.Helper()
	var invalid *ErrInvalidOp
	if !errors.As(err, &invalid) {
		t.Fatalf("%s answered %v, want the refusal of a row that holds an open anchor", what, err)
	}
	if !strings.Contains(invalid.Reason, "would remove active anchors") {
		t.Fatalf("%s answered %q, want a refusal naming the active anchors it would remove", what, invalid.Reason)
	}
}

// TestAMixedConditionalBatchGivesTheBasesFirstError is a parity test, a pass in both trees: one
// conditional batch of a replace in a paragraph and a delete_row of a row of a table that an open
// comment's anchor holds answers the first refusal of the two, by the operation it belongs to -
// operation 0 where the replace's phrase is missing, and operation 1 for the anchor where it is
// there - and writes no version either way, warm and cold.
func TestAMixedConditionalBatchGivesTheBasesFirstError(t *testing.T) {
	t.Parallel()
	fixture := readPointTableDoc + "\nAlpha paragraph holds enough words to edit without touching its neighbours.\n"
	for _, row := range []struct {
		name  string
		find  string
		first bool
	}{
		{name: "the replace's phrase is missing", find: "Alpha paragraph never held these words", first: true},
		{name: "the replace's phrase is there", find: "Alpha paragraph holds"},
	} {
		for _, cold := range []bool{false, true} {
			name := row.name + ", warm"
			if cold {
				name = row.name + ", cold"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				service, artifactID := readPointService(t, fixture)
				readPointLoadRoom(t, service, artifactID)
				readPointAnchoredComment(t, service, artifactID, "00000000-0000-4000-8000-000000000041", "first", false)
				tableID := readPointBlockOfType(t, service, artifactID, "table")
				if cold {
					closeDocumentRoom(t, service, artifactID)
				}
				before := readPointMarkdown(t, service, artifactID)
				versions := latestVersionNumber(t, service, artifactID)

				err := joinedWrite(service, func(ctx context.Context) error {
					_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{
						{Op: "replace", Find: row.find, With: "Alpha paragraph now holds"},
						{Op: "delete_row", Block: tableID, Index: []byte("1")},
					}, readPointAgent, &model.EditPrecondition{Document: readPointStoredToken(t, service, artifactID)})
					return err
				})
				if err == nil {
					t.Fatal("the batch was taken, want the first of its two refusals")
				}
				if row.first {
					if !strings.Contains(err.Error(), "operation 0") {
						t.Errorf("the batch answered %v, want operation 0's refusal of the phrase it could not find", err)
					}
				} else {
					if !strings.Contains(err.Error(), "operation 1") {
						t.Errorf("the batch answered %v, want operation 1's refusal for the row's open anchor", err)
					}
					readPointRequireActiveAnchorRefusal(t, "the batch", err)
				}
				if now := readPointMarkdown(t, service, artifactID); now != before {
					t.Errorf("the refused batch left the document\n%s\nwant it as it stood\n%s", now, before)
				}
				if now := latestVersionNumber(t, service, artifactID); now != versions {
					t.Errorf("the refused batch left version %d, want the document still at %d", now, versions)
				}
			})
		}
	}
}

// TestTableDeletesCheckTheirAnchorsAsTheBaseDoes is a parity test, a pass in both trees: two
// successive conditional deletes of row 1 of one table in one write check their anchors on the
// write's own state - the first row's resolved anchor lets it go, and the second delete, which
// checks what was row 2, is refused for that row's open anchor - an unconditional delete of a row
// an open comment anchors is refused too, and a batch whose table refusal comes before another
// operation's error and one where it comes after each answer the refusal the base answers.
func TestTableDeletesCheckTheirAnchorsAsTheBaseDoes(t *testing.T) {
	t.Parallel()
	fixture := readPointTableDoc + "\nAlpha paragraph holds enough words to edit without touching its neighbours.\n"

	t.Run("two successive deletes of row 1 in one write", func(t *testing.T) {
		t.Parallel()
		service, artifactID := readPointService(t, fixture)
		readPointLoadRoom(t, service, artifactID)
		readPointAnchoredComment(t, service, artifactID, "00000000-0000-4000-8000-000000000051", "first", true)
		readPointAnchoredComment(t, service, artifactID, "00000000-0000-4000-8000-000000000052", "second", false)
		tableID := readPointBlockOfType(t, service, artifactID, "table")
		versions := latestVersionNumber(t, service, artifactID)

		var second error
		err := joinedWrite(service, func(ctx context.Context) error {
			if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "delete_row", Block: tableID, Index: []byte("1")}},
				readPointAgent, &model.EditPrecondition{Document: readPointStoredToken(t, service, artifactID)}); err != nil {
				return fmt.Errorf("the first delete, of the row a resolved anchor holds: %w", err)
			}
			_, second = service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "delete_row", Block: tableID, Index: []byte("1")}},
				readPointAgent, nil)
			return second
		})
		readPointRequireActiveAnchorRefusal(t, "the second delete, of what was row 2", err)
		if now := latestVersionNumber(t, service, artifactID); now != versions {
			t.Errorf("the refused write left version %d, want the document still at %d", now, versions)
		}
		if live := documentText(t, service, artifactID); !strings.Contains(live, "| first |") || !strings.Contains(live, "| second |") {
			t.Errorf("the room renders\n%s\nwant both rows still in it: the write was refused whole", live)
		}
	})

	t.Run("an unconditional delete of a row an open comment anchors", func(t *testing.T) {
		t.Parallel()
		service, artifactID := readPointService(t, fixture)
		readPointLoadRoom(t, service, artifactID)
		readPointAnchoredComment(t, service, artifactID, "00000000-0000-4000-8000-000000000053", "first", false)
		tableID := readPointBlockOfType(t, service, artifactID, "table")
		before := readPointMarkdown(t, service, artifactID)

		err := joinedWrite(service, func(ctx context.Context) error {
			_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "delete_row", Block: tableID, Index: []byte("1")}},
				readPointAgent, nil)
			return err
		})
		readPointRequireActiveAnchorRefusal(t, "the unconditional delete", err)
		if now := readPointMarkdown(t, service, artifactID); now != before {
			t.Errorf("the refused delete left the document\n%s\nwant it as it stood\n%s", now, before)
		}
	})

	for _, row := range []struct {
		name string
		ops  func(tableID string) []model.EditOp
	}{
		{
			name: "the table refusal comes before another operation's error",
			ops: func(tableID string) []model.EditOp {
				return []model.EditOp{
					{Op: "delete_row", Block: tableID, Index: []byte("1")},
					{Op: "replace", Find: "Alpha paragraph never held these words", With: "nothing"},
				}
			},
		},
		{
			name: "the table refusal comes after another operation's error",
			ops: func(tableID string) []model.EditOp {
				return []model.EditOp{
					{Op: "replace", Find: "Alpha paragraph never held these words", With: "nothing"},
					{Op: "delete_row", Block: tableID, Index: []byte("1")},
				}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := readPointService(t, fixture)
			readPointLoadRoom(t, service, artifactID)
			readPointAnchoredComment(t, service, artifactID, "00000000-0000-4000-8000-000000000054", "first", false)
			ops := row.ops(readPointBlockOfType(t, service, artifactID, "table"))
			before := readPointMarkdown(t, service, artifactID)

			err := joinedWrite(service, func(ctx context.Context) error {
				_, err := service.ApplyOps(ctx, artifactID, ops, readPointAgent, nil)
				return err
			})
			if err == nil {
				t.Fatal("the batch was taken, want the first of its two refusals")
			}
			// The batch resolves its operations in order, so the first operation's refusal is
			// the one the caller gets, whichever of the two it is.
			if !strings.Contains(err.Error(), "operation 0") {
				t.Errorf("the batch answered %v, want operation 0's refusal", err)
			}
			if now := readPointMarkdown(t, service, artifactID); now != before {
				t.Errorf("the refused batch left the document\n%s\nwant it as it stood\n%s", now, before)
			}
		})
	}
}

// TestAReplacedRoomIsNotTheReadPoint is a new-behaviour test: a warm write's room is closed and
// reloaded between its two operations, healthy, and the replacement room's commits bring it to
// the commit position the read point stood at. A commit of that room to the second operation's
// target releases the operation with errForkReleased and nothing committed, as does one to the
// block the write's first operation touched, which the guard weighs too; a disjoint one lets the
// write commit, with its version and token excluding that edit.
//
// It fails at the base on each released row, through the marker: the base's write holds the fork
// it read, which no commit of the replacement room reaches, so it takes the operation.
func TestAReplacedRoomIsNotTheReadPoint(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// browse is the replacement room's commit, built against that room: a commit of a
		// phrase one paragraph alone holds (readPointCommitOfOneParagraph).
		browse   func(t *testing.T, service *Service, artifactID string) func(*pmdoc.Node) *pmdoc.Node
		released bool
	}{
		{
			name: "a commit of the replacement room to the second operation's target",
			browse: func(t *testing.T, service *Service, artifactID string) func(*pmdoc.Node) *pmdoc.Node {
				return readPointCommitOfOneParagraph(t, service, artifactID, "Bravo paragraph",
					"Bravo paragraph holds enough words to edit without touching its neighbours",
					"Bravo paragraph holds enough words to edit without touching the others")
			},
			released: true,
		},
		{
			name: "a commit of the replacement room to the block the write's first operation touched",
			browse: func(t *testing.T, service *Service, artifactID string) func(*pmdoc.Node) *pmdoc.Node {
				return readPointCommitOfOneParagraph(t, service, artifactID, "Alpha paragraph",
					"Alpha paragraph holds enough words to edit without touching its neighbours",
					"Alpha paragraph holds enough words to edit without touching the others")
			},
			released: true,
		},
		{
			name: "a commit of the replacement room to another block",
			browse: func(t *testing.T, service *Service, artifactID string) func(*pmdoc.Node) *pmdoc.Node {
				return readPointCommitOfOneParagraph(t, service, artifactID, "Charlie paragraph",
					"Charlie paragraph holds", "Charlie paragraph as the browser holds")
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := readPointWarmService(t, readPointProse)
			// One commit before the write, so the read point's room stands past the position a
			// room that loads afresh starts at and the replacement room's own commit can reach
			// the very number the read point stood at. It is stored before the write opens: the
			// close below runs while the write holds the document's advisory lock, and a room
			// with an update still to store would wait there for that lock.
			editAsPeer(t, service, artifactID, replaceRun("Delta paragraph holds", "Delta paragraph as the browser holds"))
			waitForLandedAppends(t, service, artifactID)
			versions := latestVersionNumber(t, service, artifactID)
			at, err := service.CommitPositionForTest(artifactID)
			if err != nil {
				t.Fatalf("read the room's commit position: %v", err)
			}
			state := readPointRoomState(t, service, artifactID)

			var version int
			var updates [][]byte
			writeErr := joinedWrite(service, func(ctx context.Context) error {
				if err := readPointApply(ctx, service, artifactID,
					readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds")...); err != nil {
					return fmt.Errorf("the first operation: %w", err)
				}
				// The room closed and reloaded, healthy: another instance of the same document,
				// which the write's read point does not stand in.
				closeDocumentRoom(t, service, artifactID)
				readPointLoadRoom(t, service, artifactID)
				// The commit is built on the replacement room before the fill, so the read it
				// makes of that room stands nowhere between the fill and the row's own commit,
				// which must be the one bringing the room to the read point's position.
				browse := row.browse(t, service, artifactID)
				readPointFillToPosition(t, service, artifactID, at)
				editAsPeer(t, service, artifactID, browse)
				if err := readPointApply(ctx, service, artifactID,
					readPointReplaceOp("Bravo paragraph holds", "Bravo paragraph now holds")...); err != nil {
					return err
				}
				if row.released {
					return errTookTheOperation
				}
				updates = readPointWriteUpdates(t, ctx, artifactID)
				result, err := service.SnapshotVersion(ctx, artifactID, readPointAgent)
				if err != nil {
					return fmt.Errorf("the version: %w", err)
				}
				version = result.Version.Number
				return nil
			})

			if row.released {
				readPointRequireReleased(t, "the release of an operation after the room was replaced", row.name, writeErr)
				if now := latestVersionNumber(t, service, artifactID); now != versions {
					t.Errorf("the released write left version %d, want the document still at %d", now, versions)
				}
				readPointNotCredited(t, service, artifactID)
				return
			}
			if writeErr != nil {
				t.Fatalf("the write whose room was replaced between its operations: %v", writeErr)
			}
			markdown, token := readPointRendering(t, readPointReplayOf(t, state, updates))
			readPointHoldsVersion(t, service, artifactID, version, markdown, token)
			if strings.Contains(markdown, "Charlie paragraph as the browser holds") {
				t.Errorf("the write's version renders\n%s\nwant nothing of the replacement room's commit in it", markdown)
			}
		})
	}
}

// readPointFillToPosition has a browser commit into the room until its commit position is one
// short of at, so that the commit the row makes next brings the room to the position the read
// point stood at: a room told from the read point's by its position alone would be taken for it.
// A room that stands at or past at already is left as it is, and the test says so in its log.
func readPointFillToPosition(t *testing.T, service *Service, artifactID string, at uint64) {
	t.Helper()
	for index := 0; ; index++ {
		position, err := service.CommitPositionForTest(artifactID)
		if err != nil {
			t.Fatalf("read the replacement room's commit position: %v", err)
		}
		if position+1 >= at {
			if position+1 != at {
				t.Logf("the replacement room stands at commit position %d and the read point's room stood at %d: "+
					"the row's own commit cannot bring the two to the same number", position, at)
			}
			return
		}
		editAsPeer(t, service, artifactID, replaceRun("Delta paragraph", fmt.Sprintf("Delta paragraph (%d)", index)))
	}
}

// TestAFailedRoomRefusesTheWritesNextOperation is a parity test, a pass in both trees: a room
// that fails between a write's two operations, whose recovery waits on the document's advisory
// lock the write holds, refuses the write's next operation at its append with the service's
// unavailable refusal, and nothing of the write commits. A second operation whose document-token
// precondition is stale gets the precondition's error instead, which the base checks first.
func TestAFailedRoomRefusesTheWritesNextOperation(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		stale bool
	}{
		{name: "a valid change that reaches the append"},
		{name: "a second operation with a stale document-token precondition", stale: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := readPointWarmService(t, readPointProse)
			versions := latestVersionNumber(t, service, artifactID)
			stale := readPointStoredToken(t, service, artifactID)

			err := joinedWrite(service, func(ctx context.Context) error {
				if err := readPointApply(ctx, service, artifactID,
					readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds")...); err != nil {
					return fmt.Errorf("the first operation: %w", err)
				}
				service.failRoom(artifactID, errors.New("test: the room failed between the write's operations"))
				var precondition *model.EditPrecondition
				if row.stale {
					// The token of the document before the write's first operation: the write's
					// own state has moved past it.
					precondition = &model.EditPrecondition{Document: stale}
				}
				_, err := service.ApplyOps(ctx, artifactID, readPointReplaceOp("Bravo paragraph holds", "Bravo paragraph now holds"),
					readPointAgent, precondition)
				if err == nil {
					return errTookTheOperation
				}
				return err
			})

			if errors.Is(err, errTookTheOperation) {
				t.Fatal("the second operation was taken although the room had failed")
			}
			if row.stale {
				var mismatch *ErrPreconditionFailed
				if !errors.As(err, &mismatch) {
					t.Fatalf("the second operation answered %v, want the precondition's refusal, which the base checks before the append", err)
				}
			} else if !errors.Is(err, ErrServiceUnavailable) {
				t.Fatalf("the second operation answered %v, want the failed room's refusal, which the route serves as 503", err)
			}
			if now := latestVersionNumber(t, service, artifactID); now != versions {
				t.Errorf("the refused write left version %d, want the document still at %d", now, versions)
			}
			recovery, cancel := context.WithTimeout(context.Background(), recoveryBound)
			defer cancel()
			if err := service.awaitRoomRecovery(recovery, artifactID); err != nil {
				t.Fatalf("wait for the failed room's recovery once the write rolled back: %v", err)
			}
			if live := documentText(t, service, artifactID); strings.Contains(live, "Alpha paragraph now holds") {
				t.Errorf("the recovered room renders\n%s\nwant nothing of the rolled-back write", live)
			}
		})
	}
}

// TestARefusalBeforeTheMutationAbandonsNothing is a parity test, a pass in both trees: a write
// records an edit, an unconditional delete of a row an open anchor holds is refused before the
// mutation and abandons nothing, a browser commits a disjoint edit, and the write's next edit of
// an unaffected block commits on the read point it started from.
func TestARefusalBeforeTheMutationAbandonsNothing(t *testing.T) {
	t.Parallel()
	fixture := readPointTableDoc + "\nAlpha paragraph holds enough words to edit without touching its neighbours.\n" +
		"\nBravo paragraph holds enough words to edit without touching its neighbours.\n"
	service, artifactID := readPointService(t, fixture)
	readPointLoadRoom(t, service, artifactID)
	readPointAnchoredComment(t, service, artifactID, "00000000-0000-4000-8000-000000000061", "first", false)
	tableID := readPointBlockOfType(t, service, artifactID, "table")
	state := readPointRoomState(t, service, artifactID)

	var version int
	var updates [][]byte
	if err := joinedWrite(service, func(ctx context.Context) error {
		if err := readPointApply(ctx, service, artifactID,
			readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds")...); err != nil {
			return fmt.Errorf("the first operation: %w", err)
		}
		_, refused := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "delete_row", Block: tableID, Index: []byte("1")}},
			readPointAgent, nil)
		readPointRequireActiveAnchorRefusal(t, "the delete of the anchored row", refused)
		editAsPeer(t, service, artifactID, replaceRun("Charlie paragraph holds", "Charlie paragraph as the browser holds"))
		if err := readPointApply(ctx, service, artifactID,
			readPointReplaceOp("Bravo paragraph holds", "Bravo paragraph now holds")...); err != nil {
			return fmt.Errorf("the edit after the refusal: %w", err)
		}
		updates = readPointWriteUpdates(t, ctx, artifactID)
		result, err := service.SnapshotVersion(ctx, artifactID, readPointAgent)
		if err != nil {
			return fmt.Errorf("the version: %w", err)
		}
		version = result.Version.Number
		return nil
	}); err != nil {
		t.Fatalf("the write whose middle operation was refused: %v", err)
	}

	markdown, token := readPointRendering(t, readPointReplayOf(t, state, updates))
	readPointHoldsVersion(t, service, artifactID, version, markdown, token)
	for _, want := range []string{"Alpha paragraph now holds", "Bravo paragraph now holds", "| first |"} {
		if !strings.Contains(markdown, want) {
			t.Errorf("the write's version renders\n%s\nwant %q in it: the refusal abandoned nothing", markdown, want)
		}
	}
	if strings.Contains(markdown, "Charlie paragraph as the browser holds") {
		t.Errorf("the write's version renders\n%s\nwant nothing of the browser's commit in it", markdown)
	}
}

// TestAFreshReadFollowsAnAbandonBeforeAnyAppend is a parity test, a pass in both trees: a write's
// first operation changes its state and is refused before it records an update - a mark the
// growth weigh refuses once it has moved it - a browser commits, and the write's next operation
// succeeds on a fresh read point that holds the browser's commit, warm and cold. Beside it,
// docs/fork_released_test.go holds the 503 a write that had already recorded an update gets.
func TestAFreshReadFollowsAnAbandonBeforeAnyAppend(t *testing.T) {
	t.Parallel()
	for _, cold := range []bool{false, true} {
		name := "warm"
		if cold {
			name = "cold"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := readPointWarmService(t, readPointProse)
			if cold {
				closeDocumentRoom(t, service, artifactID)
			}
			// A mark whose author carries more text than a document's anchor marks may hold: the
			// growth weigh refuses it once the operation has moved the write's state, so the
			// operation abandons it with nothing recorded (docs/fork_released_test.go).
			heavy := model.Actor{Kind: "session", ID: "s" + strings.Repeat("a", maxAnchorBytes)}

			var version int
			if err := joinedWrite(service, func(ctx context.Context) error {
				_, refused := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: "c-heavy", By: heavy}, "Delta paragraph", nil)
				if !errors.Is(refused, ErrDocumentTooLarge) {
					return fmt.Errorf("the heavy mark answered %v, want the growth refusal that abandons the write's state", refused)
				}
				if write := joinedLiveWrite(ctx, artifactID); write == nil || len(write.updates) != 0 {
					t.Fatal("the refused operation left the write holding a recorded update, so no fresh read follows it")
				}
				if cold {
					readPointLoadRoom(t, service, artifactID)
				}
				editAsPeer(t, service, artifactID, replaceRun("Charlie paragraph holds", "Charlie paragraph as the browser holds"))
				if err := readPointApply(ctx, service, artifactID,
					readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds")...); err != nil {
					return fmt.Errorf("the operation after the abandon: %w", err)
				}
				result, err := service.SnapshotVersion(ctx, artifactID, readPointAgent)
				if err != nil {
					return fmt.Errorf("the version: %w", err)
				}
				version = result.Version.Number
				return nil
			}); err != nil {
				t.Fatalf("the write whose first operation abandoned before any append: %v", err)
			}

			markdown, _ := readPointVersion(t, service, artifactID, version)
			for _, want := range []string{"Alpha paragraph now holds", "Charlie paragraph as the browser holds"} {
				if !strings.Contains(markdown, want) {
					t.Errorf("the write's version renders\n%s\nwant %q in it: the operation after the abandon read the document afresh", markdown, want)
				}
			}
		})
	}

	t.Run("an operation after an abandon whose replay drained a parked delete of the first's text", func(t *testing.T) {
		t.Parallel()
		service, artifactID := readPointWarmService(t, readPointProse)
		heavy := model.Actor{Kind: "session", ID: "s" + strings.Repeat("a", maxAnchorBytes)}

		var third error
		if err := joinedWrite(service, func(ctx context.Context) error {
			if err := service.JoinWrite(ctx, artifactID); err != nil {
				return fmt.Errorf("open the transaction's write: %w", err)
			}
			write := joinedLiveWrite(ctx, artifactID)
			if write == nil {
				t.Fatal("the transaction holds no write to the document")
			}
			// A delete parked at the read point, waiting on the items the first operation is to
			// author: the abandon's replay applies that operation's update again as a remote one,
			// which retries the parked work and so deletes the text it inserted.
			readPointParkedOnTheWrite(t, service, artifactID, "Alpha paragraph holds", write,
				func(txn *crdt.Transaction, run *crdt.YXmlText) { run.Delete(txn, 0, len(readPointPredictedInsert)) })
			if err := readPointApply(ctx, service, artifactID,
				readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph "+readPointPredictedInsert+"holds")...); err != nil {
				return fmt.Errorf("the first operation: %w", err)
			}
			_, refused := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: "c-heavy-replay", By: heavy}, "Delta paragraph", nil)
			if !errors.Is(refused, ErrDocumentTooLarge) {
				return fmt.Errorf("the second operation answered %v, want the growth refusal that abandons the write's state", refused)
			}
			// The third operation reads the text the first inserted, on the state the abandon's
			// replay left.
			third = readPointApply(ctx, service, artifactID,
				readPointReplaceOp(readPointPredictedInsert+"holds", "still holds")...)
			if third != nil {
				return errTookTheOperation
			}
			return nil
		}); err != nil && !errors.Is(err, errTookTheOperation) {
			t.Fatalf("the write whose second operation abandoned: %v", err)
		}
		// The base's answer: its rebuild replayed the first operation's update with the apply
		// that retries pending work, so the parked delete took the text, and the third operation
		// finds no such quote.
		if third == nil {
			t.Fatalf("the third operation was taken, want the refusal the base gives once the abandon's replay drained the parked delete of its text")
		}
		if !strings.Contains(third.Error(), "not found") {
			t.Fatalf("the third operation answered %v, want the quote it could not find", third)
		}
	})
	// The rows of a write whose operation abandoned (read_point_more_test.go).
	t.Run("the abandon's replay drains a parked delete of paragraph A and the next operation edits only paragraph B",
		readPointAbandonDrainedParkRow)
	t.Run("a joined read after an insertion recorded past the abandon's rebuild, with the browser's edit still parked",
		readPointAbandonParkedDependencyRow)
	t.Run("the abandon's replay rotates the write's client and a delete parked for the old author's clocks takes nothing",
		readPointAbandonRotatedClientRow)
}

// TestAMarginOperationAfterABrowserCommitLands is a parity test, a pass in both trees: a write
// makes a text operation, a browser commits an edit of another block, and the write's margin
// operation - a comment's record, which touches no block and changes no fragment - commits.
func TestAMarginOperationAfterABrowserCommitLands(t *testing.T) {
	t.Parallel()
	service, artifactID := readPointWarmService(t, readPointProse)
	const markID = "00000000-0000-4000-8000-000000000071"
	if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: markID, By: readPointAlice}, "Delta paragraph holds", nil)
		return err
	}); err != nil {
		t.Fatalf("anchor the comment the margin operation records: %v", err)
	}

	if err := joinedWrite(service, func(ctx context.Context) error {
		if err := readPointApply(ctx, service, artifactID,
			readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds")...); err != nil {
			return fmt.Errorf("the text operation: %w", err)
		}
		editAsPeer(t, service, artifactID, replaceRun("Charlie paragraph holds", "Charlie paragraph as the browser holds"))
		return service.ProjectMark(ctx, artifactID, markID, MarkRecord{
			Kind: "comment", By: "user:alice", Text: "the margin record after the browser's commit",
		}, readPointAlice)
	}); err != nil {
		t.Fatalf("the margin operation after the browser's commit: %v", err)
	}

	live := documentText(t, service, artifactID)
	for _, want := range []string{"Alpha paragraph now holds", "Charlie paragraph as the browser holds"} {
		if !strings.Contains(live, want) {
			t.Errorf("the room renders\n%s\nwant %q in it", live, want)
		}
	}
	records := readPointMarginRecords(t, service, artifactID)
	if !strings.Contains(records, "the margin record after the browser's commit") {
		t.Errorf("the room holds the margin records %s, want the one the write projected among them", records)
	}
}

package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func readPointVersionToken(t *testing.T, service *Service, artifactID string, number int) string {
	t.Helper()
	var token *string
	if err := service.store.Pool.QueryRow(context.Background(), `
		select document_token from artifact_versions where artifact_id = $1 and number = $2
	`, artifactID, number).Scan(&token); err != nil {
		t.Fatalf("read version %d's token: %v", number, err)
	}
	if token == nil {
		return ""
	}
	return *token
}

// TestALaterOperationOfAWriteSeesItsEarlierOperations: the second operation of one transaction
// finds the text the first wrote, and the write's version holds both.
func TestALaterOperationOfAWriteSeesItsEarlierOperations(t *testing.T) {
	t.Parallel()
	service, artifactID := readPointGuardWarmService(t)
	var version int
	if err := joinedWrite(service, func(ctx context.Context) error {
		if err := readPointGuardReplace(ctx, service, artifactID, "Alpha paragraph holds", "Alpha paragraph now holds"); err != nil {
			return fmt.Errorf("the first operation: %w", err)
		}
		if err := readPointGuardReplace(ctx, service, artifactID, "Alpha paragraph now holds", "Alpha paragraph now holds both edits and"); err != nil {
			return fmt.Errorf("the second operation, over the first one's text: %w", err)
		}
		result, err := service.SnapshotVersion(ctx, artifactID, readPointGuardAgent)
		version = result.Version.Number
		return err
	}); err != nil {
		t.Fatalf("the write: %v", err)
	}
	if stored := versionMarkdown(t, service.store, artifactID, version); !strings.Contains(stored, "Alpha paragraph now holds both edits and") {
		t.Errorf("version %d renders\n%s\nwant both operations' text", version, stored)
	}
}

// TestAnOperationOverABlockABrowserChangedSinceTheReadIsReleased: a browser types into Bravo
// between a write's two operations, and the second operation edits Bravo. It is released with
// errForkReleased, which the API answers as a 503, and the write commits no version.
func TestAnOperationOverABlockABrowserChangedSinceTheReadIsReleased(t *testing.T) {
	t.Parallel()
	service, artifactID := readPointGuardWarmService(t)
	versions := latestVersionNumber(t, service, artifactID)
	err := joinedWrite(service, func(ctx context.Context) error {
		if err := readPointGuardReplace(ctx, service, artifactID, "Alpha paragraph holds", "Alpha paragraph now holds"); err != nil {
			return fmt.Errorf("the first operation: %w", err)
		}
		readPointGuardBrowserTypes(t, service, artifactID, "Bravo paragraph holds", readPointGuardTyped)
		if err := readPointGuardReplace(ctx, service, artifactID, "Bravo paragraph holds", "Bravo paragraph now holds"); err != nil {
			return err
		}
		return errTookTheOperation
	})
	readPointGuardRequireReleased(t, "the operation over the block the browser changed", err)
	if !errors.Is(err, ErrServiceUnavailable) {
		t.Errorf("the release answered %v, want ErrServiceUnavailable, the route's 503", err)
	}
	readPointGuardReleasedWriteLeftNothing(t, service, artifactID, versions,
		readPointGuardTyped+"Bravo paragraph holds", "Alpha paragraph now holds", "Bravo paragraph now holds")
}

// TestAnOperationThatChangesTheFragmentAfterABrowserChangedItIsReleased: a browser adds a paragraph
// between a write's two operations, and the second operation inserts a block, so both change the
// fragment's list of blocks. The operation is released with errForkReleased and the write commits
// no version.
func TestAnOperationThatChangesTheFragmentAfterABrowserChangedItIsReleased(t *testing.T) {
	t.Parallel()
	service, artifactID := readPointGuardWarmService(t)
	versions := latestVersionNumber(t, service, artifactID)
	const inserted = "Golf paragraph the agent inserts."
	err := joinedWrite(service, func(ctx context.Context) error {
		if err := readPointGuardReplace(ctx, service, artifactID, "Alpha paragraph holds", "Alpha paragraph now holds"); err != nil {
			return fmt.Errorf("the first operation: %w", err)
		}
		readPointGuardBrowserAddsParagraph(t, service, artifactID, readPointGuardNewParagraph)
		if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: inserted}}, readPointGuardAgent, nil); err != nil {
			return err
		}
		return errTookTheOperation
	})
	readPointGuardRequireReleased(t, "the operation that changes the fragment", err)
	readPointGuardReleasedWriteLeftNothing(t, service, artifactID, versions,
		readPointGuardNewParagraph, "Alpha paragraph now holds", inserted)
}

// TestABrowserEditOfAnotherBlockBetweenTwoOperationsLeavesBothWritersEdits: a browser types into
// Charlie between a write's operations on Alpha and Bravo. Both writers' edits stay in the live
// document, and the write's version and its token are the state the write read with its own
// updates, without the browser's words.
func TestABrowserEditOfAnotherBlockBetweenTwoOperationsLeavesBothWritersEdits(t *testing.T) {
	t.Parallel()
	service, artifactID := readPointGuardWarmService(t)
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document's room is not resident")
	}
	state := crdt.EncodeStateAsUpdateV1(room, nil)
	var version int
	var updates [][]byte
	if err := joinedWrite(service, func(ctx context.Context) error {
		if err := readPointGuardReplace(ctx, service, artifactID, "Alpha paragraph holds", "Alpha paragraph now holds"); err != nil {
			return fmt.Errorf("the first operation: %w", err)
		}
		readPointGuardBrowserTypes(t, service, artifactID, "Charlie paragraph holds", readPointGuardTyped)
		if err := readPointGuardReplace(ctx, service, artifactID, "Bravo paragraph holds", "Bravo paragraph now holds"); err != nil {
			return fmt.Errorf("the second operation: %w", err)
		}
		if write := joinedLiveWrite(ctx, artifactID); write != nil {
			updates = slices.Clone(write.updates)
		}
		result, err := service.SnapshotVersion(ctx, artifactID, readPointGuardAgent)
		version = result.Version.Number
		return err
	}); err != nil {
		t.Fatalf("the write beside the browser's edit of another block: %v", err)
	}
	replay := readPointGuardReplay(t, state, updates)
	want, err := documentMarkdown(replay)
	if err != nil {
		t.Fatalf("render the state the write read with its updates: %v", err)
	}
	if got := versionMarkdown(t, service.store, artifactID, version); got != want {
		t.Errorf("version %d renders\n%s\nwant the state the write read with its own updates\n%s", version, got, want)
	}
	wantToken, err := nodeToken(replay)
	if err != nil {
		t.Fatalf("the token of the state the write read with its updates: %v", err)
	}
	if got := readPointVersionToken(t, service, artifactID, version); got != wantToken {
		t.Errorf("version %d carries the token %q, want %q, the state the write read with its own updates", version, got, wantToken)
	}
	live := documentText(t, service, artifactID)
	for _, text := range []string{"Alpha paragraph now holds", "Bravo paragraph now holds", readPointGuardTyped + "Charlie paragraph holds"} {
		if !strings.Contains(live, text) {
			t.Errorf("the room renders\n%s\nwant %q in it", live, text)
		}
	}
}

func TestATopLevelMoveKeepsConcurrentTypingInItsOriginalBlock(t *testing.T) {
	t.Parallel()
	const typedFirst = "Browser fern typed, "
	const typedSecond = "Browser nectar typed, "
	const wantVersion = "Delta paragraph holds enough words to edit without touching its neighbours.\n\n" +
		"Alpha paragraph holds enough words to edit without touching its neighbours.\n\n" +
		"Bravo paragraph now holds enough words to edit without touching its neighbours.\n\n" +
		"Charlie paragraph holds enough words to edit without touching its neighbours.\n"
	for _, cold := range []bool{false, true} {
		for _, conditional := range []bool{false, true} {
			for _, moveFirst := range []bool{false, true} {
				t.Run(fmt.Sprintf("cold=%t/conditional=%t/moveFirst=%t", cold, conditional, moveFirst), func(t *testing.T) {
					t.Parallel()
					service, artifactID := readPointGuardWarmService(t)
					tree, err := service.docTree(context.Background(), artifactID)
					if err != nil {
						t.Fatalf("read the original block ids: %v", err)
					}
					ids := topBlockIDs(tree)
					state := crdt.EncodeStateAsUpdateV1(service.srv.GetDoc(artifactID), nil)
					var precondition *model.EditPrecondition
					if conditional {
						precondition = liveDocumentToken(t, service, artifactID)
						if precondition == nil {
							t.Fatal("the document has no token for the conditional edit")
						}
					}
					if cold {
						closeDocumentRoom(t, service, artifactID)
					}
					ops := []model.EditOp{
						{Op: "replace", Find: "Bravo paragraph holds", With: "Bravo paragraph now holds"},
						{Op: "move", Block: ids[3], Before: "start"},
					}
					if moveFirst {
						ops[0], ops[1] = ops[1], ops[0]
					}
					var version int
					var updates [][]byte
					var token string
					if err := joinedWrite(service, func(ctx context.Context) error {
						for index, op := range ops {
							condition := precondition
							if index > 0 {
								condition = nil
							}
							outcome, err := service.ApplyOps(ctx, artifactID, []model.EditOp{op}, readPointGuardAgent, condition)
							if err != nil {
								return fmt.Errorf("operation %d: %w", index, err)
							}
							if !outcome.Changed {
								return fmt.Errorf("operation %d changed nothing", index)
							}
							if index == 0 && joinedLiveWrite(ctx, artifactID).cold != cold {
								return fmt.Errorf("the write's cold path is %t, want %t", joinedLiveWrite(ctx, artifactID).cold, cold)
							}
							token = outcome.Token
							readPointGuardLoadRoom(t, service, artifactID)
							typed := typedFirst
							if index > 0 {
								typed = typedSecond
							}
							readPointGuardBrowserTypes(t, service, artifactID, "Alpha paragraph holds", typed)
						}
						updates = slices.Clone(joinedLiveWrite(ctx, artifactID).updates)
						result, err := service.SnapshotVersion(ctx, artifactID, readPointGuardAgent)
						version = result.Version.Number
						return err
					}); err != nil {
						t.Fatalf("the move beside concurrent typing: %v", err)
					}
					if len(updates) != 2 {
						t.Fatalf("the write recorded %d updates, want its two operations", len(updates))
					}
					replay := readPointGuardReplay(t, state, updates)
					if got := readPointGuardReplayMarkdown(t, state, updates); got != wantVersion {
						t.Errorf("the read point plus own updates renders\n%s\nwant\n%s", got, wantVersion)
					}
					if got := versionMarkdown(t, service.store, artifactID, version); got != wantVersion {
						t.Errorf("version %d renders\n%s\nwant\n%s", version, got, wantVersion)
					}
					wantToken, err := nodeToken(replay)
					if err != nil {
						t.Fatalf("token of the read point plus own updates: %v", err)
					}
					if got := readPointVersionToken(t, service, artifactID, version); got != wantToken || token != wantToken {
						t.Errorf("stored token %q and operation token %q, want read-point token %q", got, token, wantToken)
					}
					live, err := service.docTree(context.Background(), artifactID)
					if err != nil {
						t.Fatalf("read the published document: %v", err)
					}
					if got, want := topBlockIDs(live), []string{ids[3], ids[0], ids[1], ids[2]}; !slices.Equal(got, want) {
						t.Errorf("published block ids %v, want %v", got, want)
					}
					for _, block := range live.Children {
						text := pmdoc.TextContent(block)
						if block.ID() == ids[0] {
							want := typedSecond + typedFirst + "Alpha paragraph holds enough words to edit without touching its neighbours."
							if text != want {
								t.Errorf("original Alpha block %s holds %q, want %q", ids[0], text, want)
							}
						} else if strings.Contains(text, typedFirst) || strings.Contains(text, typedSecond) {
							t.Errorf("browser text moved to block %s: %q", block.ID(), text)
						}
					}
				})
			}
		}
	}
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

func TestABatchMovingAdjacentBlocksKeepsTypingInTheBlocksTheyPass(t *testing.T) {
	t.Parallel()
	service, artifactID := readPointGuardWarmService(t)
	original, err := service.docTree(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the original block ids: %v", err)
	}
	ids := topBlockIDs(original)
	if err := joinedWrite(service, func(ctx context.Context) error {
		if err := readPointGuardReplace(ctx, service, artifactID, "Bravo paragraph holds", "Bravo paragraph now holds"); err != nil {
			return err
		}
		readPointGuardBrowserTypes(t, service, artifactID, "Alpha paragraph holds", readPointGuardTyped)
		outcome, err := service.ApplyOps(ctx, artifactID, []model.EditOp{
			{Op: "move", Block: ids[2], Before: "start"},
			{Op: "move", Block: ids[3], After: "block:" + ids[2]},
		}, readPointGuardAgent, nil)
		if err == nil && !outcome.Changed {
			return errors.New("the adjacent moves changed nothing")
		}
		return err
	}); err != nil {
		t.Fatalf("move the adjacent blocks beside concurrent typing: %v", err)
	}
	live, err := service.docTree(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the published document: %v", err)
	}
	if got, want := topBlockIDs(live), []string{ids[2], ids[3], ids[0], ids[1]}; !slices.Equal(got, want) {
		t.Fatalf("published block ids %v, want %v", got, want)
	}
	if got, want := pmdoc.TextContent(live.Children[2]), readPointGuardTyped+pmdoc.TextContent(original.Children[0]); got != want {
		t.Errorf("the original Alpha block holds %q, want %q", got, want)
	}
}

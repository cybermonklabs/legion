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

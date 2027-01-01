package docs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func anchorToAMark(service *Service, artifactID, markID string, actor model.Actor) (Anchored, VersionResult, error) {
	var anchored Anchored
	var snapshot VersionResult
	err := joinedWrite(service, func(ctx context.Context) (err error) {
		ctx = WithCommentMarks(ctx)
		if anchored, err = service.VerifyMark(ctx, artifactID, MarkComment, markID); err != nil {
			return err
		}
		if anchored, err = service.JoinMark(ctx, artifactID, MarkComment, markID, anchored); err != nil {
			return err
		}
		if snapshot, err = service.SnapshotVersion(ctx, artifactID, actor); err != nil {
			return err
		}
		return service.ProjectMark(ctx, artifactID, markID, MarkRecord{
			Kind:      "comment",
			By:        MarkAuthorOf(actor),
			CreatedAt: time.Now().UTC().Format(time.RFC3339),
			Text:      "About this.",
		}, actor)
	})
	return anchored, snapshot, err
}

func markedPair(t *testing.T, markID string) processPair {
	t.Helper()
	pair := newSeededProcessPair(t, lostEditDocument)
	if _, err := commentAnchor(pair.taskA, pair.artifactID, markID, "Alpha", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("the mark the later comment anchors to: %v", err)
	}
	pair.runRoomSync(t)
	if err := pair.taskB.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task B's room: %v", err)
	}
	return pair
}

func TestAMarkAnchorDoesNotWaitForTheOtherProcessesHeldAppend(t *testing.T) {
	t.Parallel()
	pair := markedPair(t, "c1")
	bob := model.Actor{Kind: "user", ID: "bob"}
	pair.heldEditOnB(t, 1, bob, replaceRun("Bravo paragraph.", "Bravo paragraph, by bob."))
	defer pair.gateB.release()
	if stored := storedMarkdown(t, pair.database, pair.artifactID); strings.Contains(stored, "by bob") {
		t.Fatalf("the store holds bob's edit %q while its append is held, so nothing here is tested", stored)
	}

	anchored, snapshot, err := anchorToAMark(pair.taskA, pair.artifactID, "c1", model.Actor{Kind: "user", ID: "carol"})

	if err != nil {
		t.Fatalf("a comment anchored to a mark the document already holds: %v", err)
	}
	if stored := storedMarkdown(t, pair.database, pair.artifactID); strings.Contains(stored, "by bob") {
		t.Fatalf("the anchor waited for B's held append: %q", stored)
	}
	if anchored.Quote != "Alpha" {
		t.Fatalf("the verified mark anchored = %#v, want the quote it marks", anchored)
	}
	if snapshot.Version.Number == 0 {
		t.Fatalf("the anchor pinned version %#v, want the version holding its mark", snapshot.Version)
	}
	markdown := versionMarkdown(t, pair.database, pair.artifactID, snapshot.Version.Number)
	if !strings.Contains(markdown, "Alpha") || strings.Contains(markdown, "by bob") {
		t.Fatalf("the pinned version reads %q, want the mark's stored text while B's append stays held", markdown)
	}
	if err := joinedWrite(pair.taskA, func(ctx context.Context) error {
		_, err := pair.taskA.VerifyMark(WithCommentMarks(ctx), pair.artifactID, MarkComment, "c1")
		return err
	}); err != nil {
		t.Fatalf("the mark the pinned version names, read again: %v", err)
	}
}

package docs

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const askStateSpec = "Context.\n\n:::ask{#region urgency=\"med\" multiple=\"false\"}\nWhich region goes first?\n\n- East: The quiet one.\n- West: The busy one.\n:::\n"

func answeredRegion(t *testing.T) (service *Service, artifactID string, version int) {
	t.Helper()
	service, artifactID = newTestService(t)
	service.settle = stagedAhead
	seedServiceText(t, service, artifactID, askStateSpec)
	settleCurrentGeneration(t, service, artifactID)
	version = latestVersionNumber(t, service, artifactID)
	answerBlockAs(t, service, artifactID, "region", "alice", []string{"East"})
	settleCurrentGeneration(t, service, artifactID)
	return service, artifactID, version
}

func answeredByAnEarlierRelease(t *testing.T) (service *Service, artifactID string, version int) {
	t.Helper()
	service, artifactID, version = answeredRegion(t)
	storeEarlierReleasesVersion(t, service, artifactID)
	if stored := latestVersionMarkdown(t, service, artifactID); !strings.Contains(stored, ` state="answered" answered_by="alice"`) {
		t.Fatalf("version %d holds\n%s\nwant the state that an earlier release stored", version, stored)
	}
	return service, artifactID, version
}

func takeAskStateOffTheLiveText(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		withoutStoredAskAttributes(firstAsk(tree))
		return tree
	})
	if live := liveMarkdownOf(t, service, artifactID); live != askStateSpec {
		t.Fatalf("the live text reads\n%s\nwant no state on its question", live)
	}
}

func requireSavedAt(t *testing.T, service *Service, artifactID string, version int) {
	t.Helper()
	ctx := context.Background()
	if changed, err := service.ChangedSinceVersion(ctx, artifactID, liveMarkdownOf(t, service, artifactID)); err != nil || changed {
		t.Errorf("the live text reads as changed since version %d: %t (%v), want the version to hold it", version, changed, err)
	}
	for _, save := range []struct {
		name string
		run  func()
	}{
		{"a save", func() {
			if err := joinedWrite(service, func(ctx context.Context) error {
				_, err := service.SnapshotVersion(ctx, artifactID, model.Actor{Kind: "session", ID: "session-0123456789abcdef"})
				return err
			}); err != nil {
				t.Fatalf("save the document: %v", err)
			}
		}},
		{"a settlement", func() { settleCurrentGeneration(t, service, artifactID) }},
	} {
		save.run()
		if latest := latestVersionNumber(t, service, artifactID); latest != version {
			t.Errorf("%s left version %d, want version %d and no other for a state alone; it holds\n%s",
				save.name, latest, version, latestVersionMarkdown(t, service, artifactID))
		}
	}
}

func TestTheEndOfAQuestionAndItsReopeningSaveNoVersion(t *testing.T) {
	t.Parallel()
	service, artifactID, version := answeredRegion(t)
	requireText(t, service, artifactID, askStateSpec)
	requireSavedAt(t, service, artifactID, version)
	reopenBlockAsk(t, service, artifactID)
	requireSavedAt(t, service, artifactID, version)
	requireText(t, service, artifactID, askStateSpec)
}

func TestAVersionWithTheStateOfAQuestionHoldsTheTextWithoutIt(t *testing.T) {
	t.Parallel()
	service, artifactID, version := answeredByAnEarlierRelease(t)
	takeAskStateOffTheLiveText(t, service, artifactID)
	requireSavedAt(t, service, artifactID, version)
}

func TestASettlementTakesTheStateThatAnEarlierReleaseWroteOffTheLiveText(t *testing.T) {
	t.Parallel()
	service, artifactID, version := answeredRegion(t)
	writeEarlierReleasesAskAttributes(t, service, artifactID)
	requireSavedAt(t, service, artifactID, version)
	requireText(t, service, artifactID, askStateSpec)
}

func TestTheStateOfAQuestionAloneChangesNoBlockOfTheIndex(t *testing.T) {
	t.Parallel()
	const nested = "- The item of a question.\n\n  :::ask{#nested urgency=\"med\" multiple=\"false\"}\n  Which order?\n  :::\n"
	service, artifactID := newTestService(t)
	service.settle = stagedAhead
	seedServiceText(t, service, artifactID, askStateSpec+"\n"+nested)
	settleCurrentGeneration(t, service, artifactID)
	first := latestVersionNumber(t, service, artifactID)
	requireChangedSince := func(after string, want ...string) {
		t.Helper()
		rows, err := service.store.Pool.Query(context.Background(), `
			select type from document_blocks where artifact_id = $1 and changed_version > $2 order by position`, artifactID, first)
		if err != nil {
			t.Fatalf("read the block index: %v", err)
		}
		changed, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the block index: %v", err)
		}
		if !slices.Equal(changed, want) {
			t.Errorf("after %s, the blocks changed since version %d are %v, want %v", after, first, changed, want)
		}
	}
	requireChangedSince("the first version")

	answerBlockAs(t, service, artifactID, "region", "alice", []string{"East"})
	answerBlockAs(t, service, artifactID, "nested", "alice", nil)
	settleCurrentGeneration(t, service, artifactID)
	requireChangedSince("two answers")

	storeEarlierReleasesVersion(t, service, artifactID)
	stored := latestVersionMarkdown(t, service, artifactID)
	opening := strings.Index(stored, ":::ask{#region ")
	question := stored[opening : opening+strings.Index(stored[opening:], "\n:::\n")+len("\n:::")]
	if !strings.Contains(question, ` state="answered"`) {
		t.Fatalf("the question of the stored version reads\n%s\nwant the state that an earlier release stored", question)
	}
	for _, statement := range []string{
		`update document_blocks set text_sha256 = $2 where artifact_id = $1 and block_id = 'region' and $3 <> ''`,
		`update document_block_texts set text = $3 where artifact_id = $1 and block_id = 'region' and $2 <> ''`,
	} {
		if changed, err := service.store.Pool.Exec(context.Background(), statement, artifactID, refs.BlockTextSum(question), question); err != nil || changed.RowsAffected() != 1 {
			t.Fatalf("%s changed %d rows: %v", statement, changed.RowsAffected(), err)
		}
	}

	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[0].Children[0].Text = "Another context."
		return tree
	})
	settleCurrentGeneration(t, service, artifactID)
	requireChangedSince("an edit of a paragraph", "paragraph")
}

func TestTheStoredQuestionDecidesWhetherAnOptionMovesOutOfIt(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		answered bool
		state    map[string]any
		refused  bool
	}{
		{name: "an answered question whose text holds no state", answered: true},
		{name: "an open question whose text says answered", state: map[string]any{"state": "answered", "answered_by": "alice"}, refused: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = stagedAhead
			seedServiceText(t, service, artifactID, askStateSpec)
			settleCurrentGeneration(t, service, artifactID)
			if test.answered {
				answerBlockAs(t, service, artifactID, "region", "alice", []string{"East"})
				settleCurrentGeneration(t, service, artifactID)
			}
			editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				ask := firstAsk(tree)
				withoutStoredAskAttributes(ask)
				maps.Copy(ask.Attrs.Block, test.state)
				return tree
			})
			ctx := context.Background()
			tree := liveTree(t, service, artifactID)
			moves := []model.EditOp{{Op: "move", Block: blockIDOfText(t, tree, "West: The busy one."), Before: "Context."}}
			actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
			_, _, _, previewed := service.PreviewEdit(ctx, artifactID, moves, *liveDocumentToken(t, service, artifactID))
			guard := liveDocumentToken(t, service, artifactID)
			applied := joinedWrite(service, func(ctx context.Context) error {
				_, err := service.ApplyOps(ctx, artifactID, moves, actor, guard)
				return err
			})
			for _, answer := range []struct {
				write string
				err   error
			}{{"a preview", previewed}, {"an edit", applied}} {
				var refusal *ErrInvalidOp
				if refused := errors.As(answer.err, &refusal) && strings.Contains(refusal.Reason, "is an option of the open ask"); refused != test.refused || !refused && answer.err != nil {
					t.Errorf("%s that moves an option out of the question answers %v, want it refused as an option of an open question: %t", answer.write, answer.err, test.refused)
				}
			}
		})
	}
}

func TestTheNoticeOfAnEditNamesNoStateOfAQuestion(t *testing.T) {
	t.Parallel()
	service, artifactID, before := answeredByAnEarlierRelease(t)
	service.editNoticeQuiet = time.Hour
	editAsConnectedPeer(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "alice"}, replaceRun("Context.", "Context, edited."))
	settleCurrentGeneration(t, service, artifactID)
	after := latestVersionNumber(t, service, artifactID)
	notice, scheduled, err := service.readEditNotice(context.Background(), service.store.Pool, artifactID)
	if err != nil || !scheduled || notice.payload.FromVersion != before || notice.payload.ToVersion != after {
		t.Fatalf("the edit leaves the notice %+v, scheduled %t (%v), want one from version %d to version %d", notice, scheduled, err, before, after)
	}
	const want = "--- previous\n+++ current\n@@ -1,4 +1,4 @@\n-Context.\n+Context, edited.\n"
	if !strings.HasPrefix(notice.payload.Diff, want) || strings.Contains(notice.payload.Diff, "answered") {
		t.Errorf("the notice shows\n%s\nwant the edit of the words alone", notice.payload.Diff)
	}
}

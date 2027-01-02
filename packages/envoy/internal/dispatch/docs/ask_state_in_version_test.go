package docs

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const askStateSpec = "Context.\n\n:::ask{#region urgency=\"med\" multiple=\"false\"}\nWhich region goes first?\n\n- East: The quiet one.\n- West: The busy one.\n:::\n"

func answeredInItsVersion(t *testing.T) (service *Service, artifactID string, version int) {
	t.Helper()
	service, artifactID = newTestService(t)
	service.settle = stagedAhead
	seedServiceText(t, service, artifactID, askStateSpec)
	settleCurrentGeneration(t, service, artifactID)
	before := latestVersionNumber(t, service, artifactID)
	answerBlockAs(t, service, artifactID, "region", "alice", []string{"East"})
	settleCurrentGeneration(t, service, artifactID)
	version = latestVersionNumber(t, service, artifactID)
	if version != before+1 || !strings.Contains(latestVersionMarkdown(t, service, artifactID), ` state="answered" answered_by="alice"`) {
		t.Fatalf("version %d after version %d holds\n%s\nwant a version of its own for the answer, which holds its state",
			version, before, latestVersionMarkdown(t, service, artifactID))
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

func TestAVersionWithTheStateOfAQuestionHoldsTheTextWithoutIt(t *testing.T) {
	t.Parallel()
	service, artifactID, version := answeredInItsVersion(t)
	takeAskStateOffTheLiveText(t, service, artifactID)
	requireSavedAt(t, service, artifactID, version)
}

func TestAVersionWithoutTheStateOfAQuestionHoldsTheTextThatKeptIt(t *testing.T) {
	t.Parallel()
	service, artifactID, version := answeredInItsVersion(t)
	if _, err := service.store.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = $2, created_at = now() + 2 * $4::interval where artifact_id = $1 and number = $3`,
		artifactID, askStateSpec, version, answerCommitSlack); err != nil {
		t.Fatalf("store the version without the state: %v", err)
	}
	requireSavedAt(t, service, artifactID, version)
}

func TestAReopeningAfterAnAnswerSavesAVersionOfItsOwn(t *testing.T) {
	t.Parallel()
	service, artifactID, version := answeredInItsVersion(t)
	reopenBlockAsk(t, service, artifactID)
	settleCurrentGeneration(t, service, artifactID)
	if latest := latestVersionNumber(t, service, artifactID); latest != version+1 {
		t.Errorf("the reopening left version %d, want version %d; it holds\n%s", latest, version+1, latestVersionMarkdown(t, service, artifactID))
	}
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
	requireStoredSum := func(after string) {
		t.Helper()
		markdown := latestVersionMarkdown(t, service, artifactID)
		opening := strings.Index(markdown, ":::ask{#region ")
		question := markdown[opening : opening+strings.Index(markdown[opening:], "\n:::\n")+len("\n:::")]
		var sum string
		if err := service.store.Pool.QueryRow(context.Background(), `
			select text_sha256 from document_blocks where artifact_id = $1 and block_id = 'region'`, artifactID).Scan(&sum); err != nil {
			t.Fatalf("read the row of the question: %v", err)
		}
		if want := refs.BlockTextSum(question); sum != want {
			t.Errorf("after %s, the index holds the sum %s of the question, want %s, the sum of its whole text, with which v91.0.0 compares:\n%s", after, sum, want, question)
		}
	}
	requireChangedSince("the first version")

	answerBlockAs(t, service, artifactID, "region", "alice", []string{"East"})
	answerBlockAs(t, service, artifactID, "nested", "alice", nil)
	settleCurrentGeneration(t, service, artifactID)
	if latest := latestVersionMarkdown(t, service, artifactID); strings.Count(latest, ` state="answered"`) != 2 {
		t.Fatalf("the latest version holds\n%s\nwant the state of both answers", latest)
	}
	requireChangedSince("two answers")
	requireStoredSum("two answers")

	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[0].Children[0].Text = "Another context."
		return tree
	})
	settleCurrentGeneration(t, service, artifactID)
	requireChangedSince("an edit of a paragraph", "paragraph")
	requireStoredSum("an edit of a paragraph")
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

func TestAParentsApprovalStaysOverTheStateOfAQuestion(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = stagedAhead
	seedServiceText(t, service, artifactID, askStateSpec)
	settleCurrentGeneration(t, service, artifactID)
	approved := latestVersionNumber(t, service, artifactID)
	if _, err := service.store.Pool.Exec(context.Background(), `
		insert into artifact_reviews (artifact_id, version, state, kind, actor, reason)
		values ($1, $2, 'approved', $3, '{"kind":"session","id":"session-0123456789abcdef"}', 'It serves the parent.')`,
		artifactID, approved, ReviewKindParentOwner); err != nil {
		t.Fatalf("approve version %d for the parent: %v", approved, err)
	}
	requireCarried := func(change string, version int) {
		t.Helper()
		var kind string
		var carries *int
		if err := service.store.Pool.QueryRow(context.Background(), `
			select kind, carries_version from artifact_reviews where artifact_id = $1 and version = $2 and state = 'approved'`,
			artifactID, version).Scan(&kind, &carries); err != nil || kind != ReviewKindParentOwner || carries == nil || *carries != approved {
			t.Errorf("after %s version %d has an approval of the kind %q that carries %v (%v), want the parent's approval of version %d", change, version, kind, carries, err, approved)
		}
	}

	answerBlockAs(t, service, artifactID, "region", "alice", []string{"East"})
	settleCurrentGeneration(t, service, artifactID)
	answered := latestVersionNumber(t, service, artifactID)
	if answered != approved+1 {
		t.Fatalf("the answer left version %d, want version %d of its own", answered, approved+1)
	}
	requireCarried("the answer", answered)

	reopenBlockAsk(t, service, artifactID)
	settleCurrentGeneration(t, service, artifactID)
	if reopened := latestVersionNumber(t, service, artifactID); reopened != answered {
		requireCarried("the reopening", reopened)
	}

	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[0].Children[0].Text = "Another context."
		return tree
	})
	settleCurrentGeneration(t, service, artifactID)
	edited := latestVersionNumber(t, service, artifactID)
	var approvals int
	if err := service.store.Pool.QueryRow(context.Background(),
		`select count(*) from artifact_reviews where artifact_id = $1 and version = $2`, artifactID, edited).Scan(&approvals); err != nil || approvals != 0 {
		t.Errorf("version %d, which changes the words, has %d approvals (%v), want none", edited, approvals, err)
	}
}

func TestACopyOfAnAnsweredQuestionSavesTheStateItsVersionLacks(t *testing.T) {
	t.Parallel()
	service, _, _ := answeredInItsVersion(t)
	copied := createIssueDocument(t, service.store, 1, "# Copy")
	seedServiceText(t, service, copied, askStateSpec)
	settleCurrentGeneration(t, service, copied)
	before, text := latestVersionNumber(t, service, copied), latestVersionMarkdown(t, service, copied)
	if !strings.Contains(text, ` state="answered" answered_by="alice"`) || !strings.Contains(text, " copied_from=") {
		t.Fatalf("the copy's version %d reads\n%s\nwant the state of its source on its question", before, text)
	}
	if _, err := service.store.Pool.Exec(context.Background(),
		`update artifact_versions set markdown = $3 where artifact_id = $1 and number = $2`, copied, before, pmdoc.WithoutAskState(text)); err != nil {
		t.Fatalf("take the state off version %d: %v", before, err)
	}
	if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := service.SnapshotVersion(ctx, copied, model.Actor{Kind: "session", ID: "session-0123456789abcdef"})
		return err
	}); err != nil {
		t.Fatalf("save the copy: %v", err)
	}
	if after := latestVersionNumber(t, service, copied); after != before+1 || latestVersionMarkdown(t, service, copied) != text {
		t.Errorf("the save left version %d of the copy reading\n%s\nwant version %d with the state of its source", after, latestVersionMarkdown(t, service, copied), before+1)
	}
}

func TestTheNoticeOfAnEditNamesNoStateOfAQuestion(t *testing.T) {
	t.Parallel()
	service, artifactID, before := answeredInItsVersion(t)
	service.editNoticeQuiet = time.Hour
	editAsConnectedPeer(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "alice"}, replaceRun("Context.", "Context, edited."))
	settleCurrentGeneration(t, service, artifactID)
	after := latestVersionNumber(t, service, artifactID)
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		withoutStoredAskAttributes(firstAsk(tree))
		return tree
	})
	storeLiveTextAsTheLatestVersion(t, service, artifactID)
	notice, scheduled, err := service.readEditNotice(context.Background(), service.store.Pool, artifactID)
	if err != nil || !scheduled || notice.payload.FromVersion != before || notice.payload.ToVersion != after {
		t.Fatalf("the edit leaves the notice %+v, scheduled %t (%v), want one from version %d to version %d", notice, scheduled, err, before, after)
	}
	const want = "--- previous\n+++ current\n@@ -1,4 +1,4 @@\n-Context.\n+Context, edited.\n"
	if !strings.HasPrefix(notice.payload.Diff, want) || strings.Contains(notice.payload.Diff, "\n-:::ask") || strings.Contains(notice.payload.Diff, "answered") {
		t.Errorf("the notice shows\n%s\nwant the edit of the words alone", notice.payload.Diff)
	}
}

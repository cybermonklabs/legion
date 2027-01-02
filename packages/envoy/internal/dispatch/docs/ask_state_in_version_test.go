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

func TestAVersionWithoutTheStateOfAQuestionIsFollowedByOneThatHoldsIt(t *testing.T) {
	t.Parallel()
	service, artifactID, version := answeredInItsVersion(t)
	if _, err := service.store.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = $2, doc_update_version = doc_update_version - 1 where artifact_id = $1 and number = $3`,
		artifactID, askStateSpec, version); err != nil {
		t.Fatalf("store the version without the state, from before the last update: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	if latest := latestVersionMarkdown(t, service, artifactID); !strings.Contains(latest, ` state="answered" answered_by="alice"`) {
		t.Fatalf("version %d, the newest, reads\n%s\nwant the state of the answer", latestVersionNumber(t, service, artifactID), latest)
	}
	requireSavedAt(t, service, artifactID, version+1)
}

func TestAVersionThatHoldsAStateTypedIntoAnOpenQuestionIsFollowedOnlyWhereTheStateIsWrong(t *testing.T) {
	t.Parallel()
	for _, typed := range []struct {
		state     string
		followers int
	}{{asks.StateOpen, 0}, {asks.StateAnswered, 1}} {
		t.Run(typed.state, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = stagedAhead
			seedServiceText(t, service, artifactID, askStateSpec)
			settleCurrentGeneration(t, service, artifactID)
			withState := strings.Replace(askStateSpec, ` multiple="false"`, ` multiple="false" state="`+typed.state+`"`, 1)
			tree, err := pmdoc.ParseRendering(withState)
			if err != nil {
				t.Fatal(err)
			}
			editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node { return tree })
			version := latestVersionNumber(t, service, artifactID)
			if _, err := service.store.Pool.Exec(context.Background(), `
				update artifact_versions set markdown = $2, doc_update_version = doc_update_version - 1 where artifact_id = $1 and number = $3`,
				artifactID, withState, version); err != nil {
				t.Fatalf("store the version with the typed state, from before the last update: %v", err)
			}
			settleCurrentGeneration(t, service, artifactID)
			want := withState
			if typed.followers > 0 {
				want = askStateSpec
			}
			if latest := latestVersionMarkdown(t, service, artifactID); latest != want {
				t.Errorf("version %d, the newest, reads\n%s\nwant\n%s", latestVersionNumber(t, service, artifactID), latest, want)
			}
			requireSavedAt(t, service, artifactID, version+typed.followers)
		})
	}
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
		`update artifact_versions set markdown = $3, doc_update_version = doc_update_version - 1 where artifact_id = $1 and number = $2`, copied, before, pmdoc.WithoutAskState(text)); err != nil {
		t.Fatalf("store version %d without the state, from before the last update: %v", before, err)
	}
	settleCurrentGeneration(t, service, copied)
	if after := latestVersionNumber(t, service, copied); after != before+1 || latestVersionMarkdown(t, service, copied) != text {
		t.Errorf("the settlement left version %d of the copy reading\n%s\nwant version %d with the state of its source", after, latestVersionMarkdown(t, service, copied), before+1)
	}
}

func TestTheNoticeOfAnEditNamesNoStateOfAQuestion(t *testing.T) {
	t.Parallel()
	service, artifactID, _ := answeredInItsVersion(t)
	service.editNoticeQuiet = time.Hour
	editAsConnectedPeer(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "alice"}, replaceRun("Context.", "Context, edited."))
	settleCurrentGeneration(t, service, artifactID)
	after := latestVersionNumber(t, service, artifactID)
	notice, scheduled, err := service.readEditNotice(context.Background(), service.store.Pool, artifactID)
	if err != nil || !scheduled || notice.payload.FromVersion != 2 || notice.payload.ToVersion != after {
		t.Fatalf("the edit leaves the notice %+v, scheduled %t (%v), want one from version 2, which alice answered, to version %d", notice, scheduled, err, after)
	}
	const want = "--- previous\n+++ current\n@@ -1,4 +1,4 @@\n-Context.\n+Context, edited.\n"
	if !strings.HasPrefix(notice.payload.Diff, want) || strings.Contains(notice.payload.Diff, "answered") {
		t.Errorf("the notice shows\n%s\nwant the edit of the words alone", notice.payload.Diff)
	}
}

func TestEachWayAQuestionReentersItsTextLeavesAVersionThatHoldsItsState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	person := model.Actor{Kind: "user", ID: "alice"}
	again := strings.Replace(askStateSpec, "Context.", "Context, written again.", 1)
	_, question, _ := strings.Cut(askStateSpec, "Context.\n\n")
	save := func(ctx context.Context, service *Service, artifactID string) error {
		_, err := service.SnapshotVersion(ctx, artifactID, person)
		return err
	}
	op := func(ctx context.Context, service *Service, artifactID string, op model.EditOp) error {
		if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{op}, person, nil); err != nil {
			return err
		}
		return save(ctx, service, artifactID)
	}
	for _, way := range []struct {
		name   string
		writes []func(ctx context.Context, service *Service, artifactID string) error
		typed  string
		says   string
	}{
		{name: "an upload of the text from before the answer", says: "written again", writes: []func(context.Context, *Service, string) error{
			func(ctx context.Context, service *Service, artifactID string) error {
				precondition, err := replacementPrecondition(ctx, service, artifactID)
				if err != nil {
					return err
				}
				if _, err := service.ReplaceText(ctx, artifactID, again, person, precondition); err != nil {
					return err
				}
				return save(ctx, service, artifactID)
			},
		}},
		{name: "an edit that takes the question out and one that puts it back", says: "#region", writes: []func(context.Context, *Service, string) error{
			func(ctx context.Context, service *Service, artifactID string) error {
				return op(WithPersonScope(ctx), service, artifactID, model.EditOp{Op: "delete", Block: "region"})
			},
			func(ctx context.Context, service *Service, artifactID string) error {
				return op(ctx, service, artifactID, model.EditOp{Op: "insert", After: "end", Markdown: question})
			},
		}},
		{name: "an edit of the text around the question", says: "written again", writes: []func(context.Context, *Service, string) error{
			func(ctx context.Context, service *Service, artifactID string) error {
				return op(ctx, service, artifactID, model.EditOp{Op: "replace", Find: "Context.", With: "Context, written again."})
			},
		}},
		{name: "a suggestion on the text around the question, accepted", says: "written again", writes: []func(context.Context, *Service, string) error{
			func(ctx context.Context, service *Service, artifactID string) error {
				_, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkSuggestion, ID: "s1", By: person}, "Context.", nil)
				return err
			},
			func(ctx context.Context, service *Service, artifactID string) error {
				if err := service.AcceptSuggestion(ctx, artifactID, "", "s1", "Context, written again.", person); err != nil {
					return err
				}
				return save(ctx, service, artifactID)
			},
		}},
		{name: "the page's undo or paste", typed: again, says: "written again"},
		{name: "the page's undo or paste, saved by a comment before its settlement", typed: again, says: "written again", writes: []func(context.Context, *Service, string) error{save}},
	} {
		t.Run(way.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = stagedAhead
			seedServiceText(t, service, artifactID, askStateSpec)
			settleCurrentGeneration(t, service, artifactID)
			answeredAt := time.Now().UTC().Add(-5 * time.Minute)
			change := asks.Answered(model.AskAnswer{User: "alice", Selected: []string{"East"}, At: answeredAt})
			change.Who, change.At = person, answeredAt
			settleAskAs(t, service, artifactID, "region", blockAskOn(t, service, artifactID, "region").ID, person, change)
			settleCurrentGeneration(t, service, artifactID)
			if way.typed != "" {
				typed, err := pmdoc.ParseRendering(way.typed)
				if err != nil {
					t.Fatal(err)
				}
				editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node { return typed })
			}
			for _, write := range way.writes {
				if err := joinedWriteContext(ctx, service, func(ctx context.Context) error { return write(ctx, service, artifactID) }); err != nil {
					t.Fatalf("write the document: %v", err)
				}
			}
			settleCurrentGeneration(t, service, artifactID)
			if latest := latestVersionMarkdown(t, service, artifactID); !strings.Contains(latest, way.says) || !strings.Contains(latest, ` state="answered" answered_by="alice"`) {
				t.Errorf("version %d, the newest, reads\n%s\nwant it to hold %q and the state of the answer", latestVersionNumber(t, service, artifactID), latest, way.says)
			}
		})
	}
}

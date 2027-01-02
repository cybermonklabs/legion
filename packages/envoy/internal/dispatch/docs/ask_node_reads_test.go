package docs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// If this test fails because it is brittle, delete it.
func TestACopysIDResolvesThroughItsNodesCopiedFromWhateverItsLineHolds(t *testing.T) {
	t.Parallel()
	service, original := newTestService(t)
	service.settle = time.Hour
	ctx := context.Background()
	seedServiceText(t, service, original, "Context\n\n"+shipBlock)
	settleCurrentGeneration(t, service, original)
	source := blockAskOn(t, service, original, "ship")
	copied := createIssueDocument(t, service.store, 1, "# Copy")
	seedServiceText(t, service, copied, "Record\n\n"+shipBlock)
	settleCurrentGeneration(t, service, copied)
	want := text.Refs(text.ExtractAt("dispatch://DOC-1/ask/"+source.ID, text.Origins{}))[0]
	requireShipResolvesToItsSource := func(version string) {
		t.Helper()
		meta, err := refs.QuestionMap(ctx, service.store.Pool, model.Actor{}, copied, refs.NewQuestionBlocksCache())
		if err != nil {
			t.Fatalf("read the question map of the copy over %s: %v", version, err)
		}
		if meta.HasPendingCopies() {
			meta, err = refs.QuestionMapCopies(ctx, service.store.Pool, *model.ServerViewer, model.Actor{}, meta)
			if err != nil {
				t.Fatalf("read the source of the copy over %s: %v", version, err)
			}
		}
		if questions := meta.Questions; questions["ship"] != want {
			t.Fatalf("the question map of the copy over %s = %#v; want ship resolving to its source %#v through its node's copied_from", version, questions, want)
		}
	}
	settled := latestVersionMarkdown(t, service, copied)
	requireNoAskServerAttributes(t, copied, settled)
	requireShipResolvesToItsSource("its settled version, which names no source")

	const opener = `:::ask{#ship urgency="med" multiple="false"`
	misnamed := strings.Replace(settled, opener, opener+" "+copiedFrom(t, service, "11111111-1111-4111-8111-111111111111", original), 1)
	if misnamed == settled {
		t.Fatalf("the copy's settled version reads:\n%s\nwant an opener %s to write another source on", settled, opener)
	}
	if _, err := service.store.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, $2, $3, '[{"kind":"session","id":"session-0123456789abcdef"}]')
	`, copied, latestVersionNumber(t, service, copied)+1, misnamed); err != nil {
		t.Fatalf("write the version of the copy that names another source: %v", err)
	}
	requireShipResolvesToItsSource("a version that names another source")
}

func TestTheTextsAsksReadTheAnswerOffTheAsksNodeNotItsRow(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	ctx := context.Background()
	seedServiceText(t, service, artifactID, "Context\n\n"+shipBlock)
	settleCurrentGeneration(t, service, artifactID)
	ask := blockAskOn(t, service, artifactID, "ship")
	rowAnswer, err := json.Marshal(model.AskAnswer{User: "bob", Selected: []string{"Yes"}, At: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatalf("encode the row's answer: %v", err)
	}
	facts.LetRowsDiffer(t, service.store.Pool)
	if _, err := service.store.Pool.Exec(ctx, `update asks set state = 'answered', answer = $2 where id = $1`, ask.ID, rowAnswer); err != nil {
		t.Fatalf("answer the ask's row alone, as the release before writes it: %v", err)
	}
	read, err := service.TextWithAsks(ctx, artifactID, false)
	if err != nil {
		t.Fatalf("read the text: %v", err)
	}
	if len(read.Asks) != 1 || read.Asks[0].State != asks.StateOpen || read.Asks[0].AnsweredBy != "" {
		t.Fatalf("the text's asks with the row answered by bob and the node open = %s, want ship open with no answerer, as its node holds it", askLines(read.Asks))
	}

	answerAskOnItsNode(t, service, ask.ID, model.AskAnswer{User: "alice", Selected: []string{"No"}, At: time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)})
	if read, err = service.TextWithAsks(ctx, artifactID, false); err != nil {
		t.Fatalf("read the text: %v", err)
	}
	const answered = `#ship state="answered" answered_by="alice" answered_at="2026-11-20T10:00:00Z" selected=["No"]` + "\n"
	if got := askLines(read.Asks); got != answered {
		t.Fatalf("the text's asks once the node holds alice's answer = %s, want %s", got, answered)
	}
}

func TestTheTextsAsksRefuseAnAnswerStateTheNodeHoldsOutsideTheThree(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	ctx := context.Background()
	seedServiceText(t, service, artifactID, "Context\n\n"+shipBlock)
	settleCurrentGeneration(t, service, artifactID)
	ask := blockAskOn(t, service, artifactID, "ship")
	facts.LetRowsDiffer(t, service.store.Pool)
	if _, err := service.store.Pool.Exec(ctx, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('ask', $1, 'answer_state', 'value', 'half-answered', now(), '{"kind":"user","id":"alice"}'::jsonb, 0, true)
	`, ask.ID); err != nil {
		t.Fatalf("state an answer_state of none of the three on the ask's node: %v", err)
	}
	if read, err := service.TextWithAsks(ctx, artifactID, false); !errors.Is(err, asks.ErrNodeAnswerUnreadable) {
		t.Fatalf("the text of a document whose ask's node holds the answer state half-answered = %s, %v, want ErrNodeAnswerUnreadable", askLines(read.Asks), err)
	}
}

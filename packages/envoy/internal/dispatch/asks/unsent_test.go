package asks

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAReopeningTakesBackTheAnswerQueuedBeforeIt(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	ask := seedAsk(t, database, question("Who follows?"))
	x := begin(t, database)
	for _, settlement := range []struct {
		change Change
		leaves string
	}{
		{Answered(model.AskAnswer{User: alice.ID, Text: new("Ship it on Monday."), At: followLockAt}), StateAnswered},
		{Reopened(), StateOpen},
	} {
		settled, err := x.unsent.planSettle(ctx, ask, by(settlement.change, alice, followLockAt))
		if err != nil {
			t.Fatalf("plan the ask %s: %v", settlement.leaves, err)
		}
		if err := x.writes.Queue(settled.Queue); err != nil {
			t.Fatalf("queue the ask %s: %v", settlement.leaves, err)
		}
		if last, planned := x.unsent.Settled(ask); !planned || last.Ask.State != settlement.leaves {
			t.Fatalf("the transaction leaves the ask %q (%t), want %s", last.Ask.State, planned, settlement.leaves)
		}
	}
	x.commit()

	rows, err := database.Pool.Query(ctx, NodeAnswerTuples(`$1`), ask)
	if err != nil {
		t.Fatalf("read the ask's node: %v", err)
	}
	stated, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var kind, toKind, to string
		var asserted bool
		if err := row.Scan(&kind, &toKind, &to, &asserted); err != nil || !asserted {
			return "", err
		}
		return kind + "=" + to, nil
	})
	if err != nil {
		t.Fatalf("read the ask's node: %v", err)
	}
	stated = slices.DeleteFunc(stated, func(fact string) bool { return fact == "" })
	if want := []string{graphstore.TupleAnswerState + "=" + StateOpen}; !slices.Equal(stated, want) {
		t.Fatalf("the reopened ask's node states %q, want %q: the answer queued before the reopening is taken back", stated, want)
	}
}

func TestUnsentAnswersNothingOnceTheQueueWent(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	document := seedDocument(t, database, "spec")
	named := model.AskApprovalDocument{ArtifactID: document, Name: "spec", Version: 1, RequestedVersion: 1}
	block, approval := seedAsk(t, database, blockQuestion(document)), seedAsk(t, database, request(named))
	quoting := question("Who follows the crew?")
	quoting.Anchor = &model.Anchor{ArtifactID: document, Quote: "the crew"}
	quote := seedAsk(t, database, quoting)
	settleAsk(t, database, approval, withdrawn())

	x := begin(t, database)
	x.wrote(rewordTo("Who follows the crew?")(ctx, x.unsent, x.lock, block))
	x.wrote(settleTo(NowReopened(alice, followLockAt))(ctx, x.unsent, x.lock, approval))
	refreshed, err := RefreshAnchors(ctx, x.unsent, x.lock, []RefreshedAnchor{{ID: quote, Quote: "a crew"}}, alice)
	if err != nil {
		t.Fatal(err)
	}
	x.wrote(Ask{}, refreshed[0], nil)
	kept := func() map[string]bool {
		_, settled := x.unsent.Settled(approval)
		return map[string]bool{
			"Blocks": len(x.unsent.Blocks(document)) > 0, "Approval": x.unsent.Approval(document) != nil, "Settled": settled,
			"Anchors": len(x.unsent.Anchors(document)) > 0,
		}
	}
	for reader, answers := range kept() {
		if !answers {
			t.Errorf("%s answers nothing while the queue waits", reader)
		}
	}
	if err := x.writes.Send(ctx); err != nil {
		t.Fatalf("send the queue: %v", err)
	}
	for reader, answers := range kept() {
		if answers {
			t.Errorf("%s answers from the queue after it went", reader)
		}
	}
	if _, _, err := rewordTo("Who leads?")(ctx, x.unsent, x.lock, block); !errors.Is(err, writequeue.ErrSealed) {
		t.Errorf("a write after the queue went: %v, want ErrSealed", err)
	}
}

func TestWithoutAQueueNothingIsWrittenOrKept(t *testing.T) {
	var unsent *Unsent
	if _, _, err := rewordTo("Who leads?")(context.Background(), unsent, store.OwnerLock{}, "ask"); !errors.Is(err, writequeue.ErrNoQueue) {
		t.Fatalf("reword without a queue: %v, want ErrNoQueue", err)
	}
	if kept := unsent.Anchors("document"); len(kept) != 0 {
		t.Fatalf("anchors kept without a queue: %v", kept)
	}
}

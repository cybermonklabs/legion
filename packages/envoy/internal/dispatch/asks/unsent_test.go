package asks

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/writequeue"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

func TestAReopeningTakesBackTheAnswerQueuedBeforeIt(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	ask := seedFollowLockAsk(t, database)
	alice := model.Actor{Kind: "user", ID: "alice"}
	writeFollowLockNode(t, database, graphstore.AskNode(ask, "FLOCK", nil, alice, followLockAt))
	if _, err := database.Pool.Exec(ctx, `update asks set node_kind = $2, node_address = id::text where id = $1`, ask, graphstore.KindAsk); err != nil {
		t.Fatalf("name the ask's node on its row: %v", err)
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	writes := writequeue.New(tx, writequeue.Hooks{})
	unsent := NewUnsent(writes)
	for _, settlement := range []struct {
		change Change
		leaves string
	}{
		{Answered(model.AskAnswer{User: alice.ID, Text: new("Ship it on Monday."), At: followLockAt}), StateAnswered},
		{Reopened(), StateOpen},
	} {
		settlement.change.Who, settlement.change.At = alice, followLockAt
		settled, err := unsent.PlanSettle(ctx, ask, settlement.change)
		if err != nil {
			t.Fatalf("plan the ask %s: %v", settlement.leaves, err)
		}
		if err := writes.Queue(settled.Queue); err != nil {
			t.Fatalf("queue the ask %s: %v", settlement.leaves, err)
		}
		if last, planned := unsent.Settled(ask); !planned || last.Ask.State != settlement.leaves {
			t.Fatalf("the transaction leaves the ask %q (%t), want %s", last.Ask.State, planned, settlement.leaves)
		}
	}
	if err := writes.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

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

func TestAPartsReadMadeAheadIsNotUsedOnceTheQueueWent(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	id := seedFollowLockAsk(t, database)
	ask := model.Ask{
		ID: id, IssueKey: new("FLOCK-1"), Author: model.Actor{Kind: "user", ID: "alice"},
		Question: "Who follows?", State: StateOpen, Options: []model.AskOption{{Label: "The crew"}},
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	writes := writequeue.New(tx, writequeue.Hooks{})
	unsent := NewUnsent(writes)
	ahead := &pgx.Batch{}
	if err := unsent.QueueReads(ahead, id); err != nil {
		t.Fatalf("queue the reads of the ask: %v", err)
	}
	if err := tx.SendBatch(ctx, ahead).Close(); err != nil {
		t.Fatalf("read the ask: %v", err)
	}
	before, err := refs.ReadItemIndex(ctx, tx, refs.ItemAsk, id)
	if err != nil {
		t.Fatalf("read the ask's parts: %v", err)
	}
	reader := refs.NewReader(ctx, tx, ask.Author, "ask", id, text.Origins{})
	parts, err := refs.PlanAskParts(before, reader, ask, refs.AskIndexedText(ask, false), followLockAt)
	if err != nil {
		t.Fatalf("plan the ask's parts: %v", err)
	}
	if err := writes.Queue(func(b *store.WriteBatch) error {
		parts.Queue(b)
		return nil
	}); err != nil {
		t.Fatalf("queue the ask's parts: %v", err)
	}
	if err := writes.Send(ctx); err != nil {
		t.Fatalf("send the queue: %v", err)
	}
	stored, err := refs.ReadItemIndex(ctx, tx, refs.ItemAsk, id)
	if err != nil {
		t.Fatalf("read the ask's parts after the queue went: %v", err)
	}
	if reflect.DeepEqual(stored, before) {
		t.Fatal("the queue changed no part of the ask")
	}
	got, err := unsent.Parts(ctx, tx, id)
	if err != nil {
		t.Fatalf("the ask's parts after the queue went: %v", err)
	}
	if !reflect.DeepEqual(got, stored) {
		t.Fatalf("the ask's parts after the queue went = %+v, want what its writes left: %+v", got, stored)
	}
}

func TestWithoutAQueueUnsentRefusesAPlanAndKeepsNothing(t *testing.T) {
	var unsent *Unsent
	if err := unsent.QueueReads(&pgx.Batch{}, "ask"); !errors.Is(err, writequeue.ErrNoQueue) {
		t.Fatalf("queue reads: %v, want ErrNoQueue", err)
	}
	if _, err := unsent.PlanSettle(context.Background(), "ask", Reopened()); !errors.Is(err, writequeue.ErrNoQueue) {
		t.Fatalf("plan a settlement: %v, want ErrNoQueue", err)
	}
	unsent.KeepAnchor("ask", model.Anchor{ArtifactID: "document"})
	if kept := unsent.Anchors("document"); len(kept) != 0 {
		t.Fatalf("anchors kept without a queue: %v", kept)
	}
}

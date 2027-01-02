//go:build testhooks

package asks

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestSettleWritesFactsAlone(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	given := model.AskAnswer{User: alice.ID, Selected: []string{}, Text: new("The porcupine follows."), At: followLockAt}
	changed := model.AskAnswer{User: alice.ID, Selected: []string{}, Text: new("The wombat follows."), At: followLockAt.Add(time.Hour)}

	id := seedAsk(t, database, question("Who follows?"))
	finds := func(word string) bool {
		t.Helper()
		var found bool
		if err := database.Pool.QueryRow(ctx, `select search @@ plainto_tsquery('english', $2) from asks where id = $1::text::uuid`, id, word).Scan(&found); err != nil {
			t.Fatal(err)
		}
		return found
	}
	for _, step := range []struct {
		name   string
		ending Ending
		state  string
		finds  string
		loses  string
	}{
		{"an answer", NowAnswered(given, alice, nil), StateAnswered, "porcupine", "wombat"},
		{"another answer", NowReanswered(changed, alice, nil, Given{User: alice.ID, At: given.At}), StateAnswered, "wombat", "porcupine"},
	} {
		settleAsk(t, database, id, step.ending)
		if stored := storedAsk(t, database, id); stored.State != step.state || *stored.Answer.Text != *step.ending.change.Answer.Text {
			t.Errorf("%s reads %+v", step.name, stored)
		}
		if !finds(step.finds) || finds(step.loses) {
			t.Errorf("after %s the search finds %q: %t, and %q: %t", step.name, step.finds, finds(step.finds), step.loses, finds(step.loses))
		}
	}
	var replies []string
	if err := database.Pool.QueryRow(ctx, `select array_agg(login order by login) from user_threads where thread_id = $1::text::uuid`, id).Scan(&replies); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(replies, []string{alice.ID}) {
		t.Errorf("the thread stands in the Reply rows of %q, want the person who answered", replies)
	}

	closed := seedAsk(t, database, question("Who closes?"))
	for _, step := range []struct {
		name   string
		ending Ending
		state  string
	}{
		{"a decline", NowResolved(Resolution(model.AskResolutionDeclined, "Not now.", alice, followLockAt)), StateResolved},
		{"a reopening", NowReopened(alice, followLockAt.Add(time.Hour)), StateOpen},
	} {
		settleAsk(t, database, closed, step.ending)
		var state string
		if err := database.Pool.QueryRow(ctx, `select state from asks where id = $1::text::uuid`, closed).Scan(&state); err != nil {
			t.Fatal(err)
		}
		if stored := storedAsk(t, database, closed); stored.State != step.state || state != step.state {
			t.Errorf("after %s the question reads %s and its row says %s, want %s", step.name, stored.State, state, step.state)
		}
	}
	for _, step := range []struct {
		name    string
		change  func(context.Context, *Unsent, store.OwnerLock, string, string, model.Actor, time.Time) (Following, error)
		follows bool
	}{
		{"a follow", Follow, true},
		{"an unfollow", Unfollow, false},
	} {
		changeFollow(t, database, step.name, func(ctx context.Context, x transaction) (Following, error) {
			return step.change(ctx, x.unsent, x.lock, closed, "reader", alice, followLockAt)
		})
		if follows, err := FollowsUnchecked(ctx, database.Pool, closed, "reader"); err != nil || follows != step.follows {
			t.Errorf("after %s the session follows the question: %t, %v", step.name, follows, err)
		}
	}
}

func TestTheSecondOfTwoAnswersAtOneMomentIsRefused(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	id := seedAsk(t, database, question("Who answers?"))

	late := beginWithoutLock(t, database)
	defer late.tx.Rollback(ctx)
	held, err := readHeldAnswer(ctx, late.tx, id)
	if err != nil {
		t.Fatal(err)
	}
	change := by(Answered(model.AskAnswer{User: "bob", Selected: []string{"No"}, At: followLockAt}), model.Actor{Kind: "user", ID: "bob"}, followLockAt)
	change.From = StateOpen
	settled, err := planSettle(id, change, held)
	if err != nil {
		t.Fatal(err)
	}
	settleAsk(t, database, id, answered("The first answer."))
	if err := store.RunWrite(ctx, late.tx, settled.queue); !errors.Is(err, errStateMoved) {
		t.Errorf("the second answer: %v, want %v", err, errStateMoved)
	}
	if stored := storedAsk(t, database, id); stored.Answer == nil || stored.Answer.User != alice.ID {
		t.Errorf("after the second answer the question reads %+v, want the first", stored)
	}
}

func TestASecondEndingComesFromTheFirstBeforeTheirEvents(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	id := seedAsk(t, database, question("Who follows?"))
	settleAsk(t, database, id, withdrawn())

	x := begin(t, database)
	opened, opens, err := Settle(ctx, x.unsent, x.lock, id, NowReopened(alice, followLockAt))
	if err != nil {
		t.Fatal(err)
	}
	given, answers, err := Settle(ctx, x.unsent, x.lock, id, answered("The crew."))
	if err != nil {
		t.Fatal(err)
	}
	x.wrote(opened, opens, nil)
	x.wrote(given, answers, nil)
	x.commit()
	if given.State != StateAnswered {
		t.Errorf("the second ending left the question %s, want it answered", given.State)
	}
	requireStored(t, database, given)
}

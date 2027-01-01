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

const leftByTheReleaseBefore = `
	update asks set answer = '{"left": "answer"}', resolution = '{"left": "resolution"}' where id = $1::text::uuid`

func repeatedColumns(t *testing.T, database *store.Store, id string) string {
	t.Helper()
	var held string
	if err := database.Pool.QueryRow(context.Background(), `
		select concat_ws(' ', coalesce(a.answer::text, 'no answer'), coalesce(a.resolution::text, 'no resolution'),
			(select count(*) from ask_followers f where f.ask_id = a.id))
		from asks a where a.id = $1::text::uuid
	`, id).Scan(&held); err != nil {
		t.Fatalf("read the row of ask %s: %v", id, err)
	}
	return held
}

func TestSettleWritesFactsAlone(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	given := model.AskAnswer{User: alice.ID, Selected: []string{}, Text: new("The porcupine follows."), At: followLockAt}
	changed := model.AskAnswer{User: alice.ID, Selected: []string{}, Text: new("The wombat follows."), At: followLockAt.Add(time.Hour)}
	const left = `{"left": "answer"} {"left": "resolution"} 0`

	id := seedAsk(t, database, question("Who follows?"))
	if held := repeatedColumns(t, database, id); held != "no answer no resolution 0" {
		t.Errorf("a new question holds %s, and its asker follows it in the graph alone", held)
	}
	if _, err := database.Pool.Exec(ctx, leftByTheReleaseBefore, id); err != nil {
		t.Fatal(err)
	}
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
		if held := repeatedColumns(t, database, id); held != left {
			t.Errorf("%s left the columns %s, want them as they were: %s", step.name, held, left)
		}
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
	if _, err := database.Pool.Exec(ctx, leftByTheReleaseBefore, closed); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name   string
		ending Ending
		state  string
	}{
		{"a decline", NowResolved(Resolution(model.AskResolutionDeclined, "Not now.", alice, followLockAt)), StateResolved},
		{"a reopening", NowReopened(alice, followLockAt.Add(time.Hour)), StateOpen},
	} {
		settleAsk(t, database, closed, step.ending)
		if held := repeatedColumns(t, database, closed); held != left {
			t.Errorf("%s left the columns %s, want them as they were: %s", step.name, held, left)
		}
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
		if held := repeatedColumns(t, database, closed); held != left {
			t.Errorf("%s left the columns %s, want them as they were: %s", step.name, held, left)
		}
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

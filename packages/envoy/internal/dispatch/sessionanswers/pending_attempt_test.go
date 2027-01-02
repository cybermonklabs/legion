package sessionanswers

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestPendingAnswersAtACutKeepTheirQueueTime(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	at := f.now.Add(-time.Hour)
	cut := at.Add(time.Minute)
	target := "session:" + answersReader
	post := f.message(fixtureMessage{author: alice, body: "/cost", target: &target, at: at})
	f.messageCreated(post)
	f.messageDelivery(post, answersReader, "steer", "pending", at)
	f.intent("message", post.ID, target, answersReader, "direct", "steer", "pending", at, nil)
	f.exec(`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at)
		values ($1, $2, 2, 'btw', $3, 'pending', $4)`, post.ID, target, answersReader, cut.Add(-time.Second))
	f.exec(`insert into delivery_intents (post_kind, post_id, target, attempt, event_id, addressee, reason,
		delivery, dedupe_id, created_at)
		select 'message', $1::uuid, $2, 2, id, $3, 'direct', 'btw', $1::text || ':btw', $4
		from events where type = 'message.created' and payload->>'id' = $1::text`,
		post.ID, target, answersReader, cut.Add(time.Second))
	f.send()
	var before, delivery string
	if err := f.database.Pool.QueryRow(t.Context(), `
		select i.post_id::text, (select newest.delivery from delivery_intents newest
			where newest.post_id = i.post_id and newest.target = i.target and newest.created_at <= $2
			order by newest.attempt desc limit 1)
		from delivery_intents i where i.target = $1 and i.created_at <= $2
		and i.created_at = (select e.created_at from events e where e.id = i.event_id)`, target, cut).Scan(&before, &delivery); err != nil {
		t.Fatal(err)
	}
	if before != post.ID || delivery != "steer" {
		t.Fatalf("by the older builds' queue: post %s in mode %s, want %s in steer", before, delivery, post.ID)
	}
	f.exec(`alter table delivery_intents rename to copied_queue`)
	f.send()
	for _, read := range []struct {
		name    string
		at      time.Time
		outcome model.SessionAnswerCommandOutcome
	}{
		{"before the retry entered the queue", cut, model.SessionAnswerCommandNotKnown},
		{"after the retry entered the queue", cut.Add(2 * time.Second), ""},
	} {
		items, err := List(asof.WithCut(t.Context(), asof.CutAt(read.at)), f.database.Pool, *model.ServerViewer,
			answersReader, at.Add(-time.Hour), true, true)
		if err != nil {
			t.Fatalf("%s: %v", read.name, err)
		}
		if len(items) != 1 || items[0].ID != before || items[0].CommandOutcome != read.outcome {
			t.Fatalf("%s: got %+v, want post %s once with outcome %q", read.name, items, before, read.outcome)
		}
	}
}

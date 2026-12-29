package asof_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A message that a build before release 1 writes is a comment with the same id (comments.moved),
// which the bridge makes in the message's own transaction. So a read at a cut reads it as a
// comment: from its message's time, with the body that the message's edit after the cut replaced
// and the edit time each message.* event gave it, and with its attempt dated by its
// message.delivery receipt, which names no target. A read at a cut before the message holds no
// comment.
func TestTheShadowsReadAMovedPostAtACut(t *testing.T) {
	w := newWorld(t)
	at := func(clock string) time.Time { return when(t, "2026-11-10T"+clock+":00Z") }
	w.project("MOVE", "carol", at("08:00"))
	issue := newIssue("MOVE-1", "MOVE", 1, "A moved post", at("08:00"))
	w.insertIssue(issue)
	w.issueEvent("issue.created", issue, at("08:00"))

	const id = "8c3f4e5d-6a7b-4c8d-9e0f-1a2b3c4d5e6f"
	key, target := "MOVE-1", "session:s1"
	message := model.Message{ID: id, IssueKey: &key, Author: alice, Body: "The first words.", Target: &target,
		CreatedAt: at("09:00"), Deliveries: []model.MessageDelivery{}}
	w.exec(`insert into messages (id, issue_key, author, body, target, created_at) values ($1, $2, $3, $4, $5, $6)`,
		id, key, w.encode(alice), message.Body, target, message.CreatedAt)
	w.event(issueOwned(key), "message.created", alice, messagePayload(message), message.CreatedAt)
	w.exec(`insert into message_deliveries (message_id, attempt, delivery, session_id, state, created_at)
		values ($1, 1, 'btw', 's1', 'sent', $2)`, id, message.CreatedAt)
	w.event(issueOwned(key), "message.delivery", alice, model.MessageDeliveryEventPayload{
		MessageID: id, Attempt: 1, Delivery: "btw", SessionID: "s1", State: "sent",
	}, at("09:10"))
	// The base's edit: the history row of the body it replaces, the row's body and edited_at, and
	// its message.edited.
	edited := message
	edited.Body, edited.EditedAt = "The second words.", new(at("10:00"))
	w.keepReplacedBody("message_id", id, message.Body, at("10:00"))
	w.exec(`update messages set body = $2, edited_at = $3 where id = $1`, id, edited.Body, *edited.EditedAt)
	w.event(issueOwned(key), "message.edited", alice, messagePayload(edited), at("10:00"))

	// The session's answer, written to nobody, which a person sent again at 09:30: its mention has that
	// time, and its receipt names no target either.
	const answer = "9d4a5f6e-7b8c-4d9e-8f10-2b3c4d5e6f70"
	replied := model.Message{ID: answer, IssueKey: &key, Author: model.Actor{Kind: "session", ID: "s1"}, Body: "The answer.",
		Target: &target, InReplyTo: new(id), CreatedAt: at("09:20"), Deliveries: []model.MessageDelivery{}}
	w.exec(`insert into messages (id, issue_key, author, body, target, in_reply_to, created_at) values ($1, $2, $3, $4, $5, $6, $7)`,
		answer, key, w.encode(replied.Author), replied.Body, target, id, replied.CreatedAt)
	w.event(issueOwned(key), "message.answered", replied.Author, messagePayload(replied), replied.CreatedAt)
	w.exec(`insert into message_deliveries (message_id, attempt, delivery, session_id, state, created_at)
		values ($1, 1, 'aside', 's1', 'sent', $2)`, answer, at("09:30"))
	w.event(issueOwned(key), "message.delivery", alice, model.MessageDeliveryEventPayload{
		MessageID: answer, Attempt: 1, Delivery: "aside", SessionID: "s1", State: "sent",
	}, at("09:40"))

	read := func(id string, cut time.Time) [][]string {
		t.Helper()
		rows, err := w.database.Pool.Query(asof.WithCut(context.Background(), asof.CutAt(cut)), `
			select c.body, coalesce(to_char(c.edited_at at time zone 'UTC', 'HH24:MI'), '-') as edited,
				coalesce(d.state, '-') as state, coalesce(d.session_id, '-') as session, coalesce(d.delivery, '-') as delivery
			from comments c left join comment_deliveries d on d.comment_id = c.id
			where c.id = $1`, id)
		var got [][]string
		for _, row := range scanAll(t, rows, err) {
			got = append(got, []string{row["body"].(string), row["edited"].(string), row["state"].(string),
				row["session"].(string), row["delivery"].(string)})
		}
		return got
	}
	for _, cut := range []struct {
		name, id string
		at       time.Time
		want     [][]string
	}{
		{"before the message", id, at("08:30"), nil},
		{"before the receipt", id, at("09:05"), [][]string{{"The first words.", "-", "", "-", ""}}},
		{"after the receipt", id, at("09:30"), [][]string{{"The first words.", "-", "sent", "s1", "btw"}}},
		{"after the edit", id, at("10:30"), [][]string{{"The second words.", "10:00", "sent", "s1", "btw"}}},
		{"that is an answer, before its Retry", answer, at("09:25"), [][]string{{"The answer.", "-", "-", "-", "-"}}},
		{"that is an answer, after its Retry's receipt", answer, at("09:50"), [][]string{{"The answer.", "-", "sent", "s1", "aside"}}},
	} {
		if got := read(cut.id, cut.at); !slices.EqualFunc(got, cut.want, slices.Equal[[]string]) {
			t.Errorf("the moved post %s reads %q, want %q", cut.name, got, cut.want)
		}
	}
}

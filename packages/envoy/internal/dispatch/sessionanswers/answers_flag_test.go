package sessionanswers

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// answerShape is what a reader is told of one item: its kind, its relation, its targeted mark and
// its command outcome.
type answerShape struct {
	kind, relation string
	targeted       bool
	outcome        model.SessionAnswerCommandOutcome
}

// The fixture has a private project, and each seed is a person's, inside the list's window: a
// direct post to the reader S, a broadcast copy to S, a reply in S's direct conversation to a post
// S wrote, a post carried to a role whose attempt release 1's relay sent to S, a post on the
// private project's issue that mentions S, a post carried to the role whose attempt the relay sent
// to another holder H, and a direct command to S that S took and a stop failed. S's attempts are
// sent or queued, and the command's failed.
//
// (1) Every reader gets each seed with no issue and no document whose attempt reached S, a viewer
// that reads no project included, and the issue's post only where it reads the project; H's post
// is in H's list and not in S's. (2) A reader that declares targetedComments gets each item S's
// attempt reached as a comment marked targeted, with its relation and command outcome. (3) A
// reader that does not declare it gets a message marked targeted, with its relation and command
// outcome, where a message frame reached S: an attempt whose send receipt is a message.delivery, and
// one release 1 sent again after the base, whose receipt says so. It gets every other item as a
// comment with no mark, one whose send repeated the base's send of a mention among them. Each read
// is made at the present and at a cut.
func TestTheAnswersFlagMarksEachItemTheSessionsAttemptReached(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	at := f.now.Add(-time.Hour)
	const holder, role = "session-holder", "role:reviewer"
	toReader := "session:" + answersReader
	f.exec(`insert into projects (key, name, default_assignee, visibility) values ('AN', 'Answers', 'alice', 'private')`)
	f.issue("AN-1", 1, "The private plan", nil, nil)
	f.event(issueOwner("AN-1"), "issue.created", alice, map[string]any{"title": "The private plan", "status": "backlog"}, at.Add(-time.Second))

	commentReceipt := func(owner eventOwner, post, target, session, state string, at time.Time) {
		var direct *string
		if owner.key == "" {
			direct = &session
		}
		f.event(owner, "comment.delivery", alice, model.CommentDeliveryEventPayload{
			CommentID: post, Target: target, Attempt: 1, Delivery: "steer", SessionID: &session,
			State: state, DirectSessionID: direct,
		}, at)
	}
	repeated := func(owner eventOwner, post string, asMessage bool, at time.Time) {
		payload := model.CommentDeliveryEventPayload{
			CommentID: post, Target: toReader, Attempt: 1, Delivery: "steer", SessionID: new(answersReader),
			State: "sent", Duplicate: true, DeliveredAsMessage: asMessage,
		}
		if owner.key == "" {
			payload.DirectSessionID = new(answersReader)
		}
		f.event(owner, "comment.delivery", alice, payload, at)
	}
	// carried is a post the base wrote to the role, which the mirror carried with its attempt;
	// release 1's relay sent that attempt to session, which then owns the post.
	carried := func(body, session string, at time.Time) string {
		m := f.message(fixtureMessage{author: alice, body: body, target: new(role), at: at})
		f.messageCreated(m)
		f.attempt(`insert into message_deliveries (message_id, attempt, delivery, session_id, state, created_at)
			values ($1, 1, 'steer', '', 'pending', $2)`, m.ID, at)
		f.send()
		f.exec(`update comment_deliveries set session_id = $3, state = 'sent'
			where comment_id = $1 and target = $2 and attempt = 1`, m.ID, role, session)
		f.exec(`select mirror_move_owner($1::uuid, $2)`, m.ID, session)
		commentReceipt(eventOwner{}, m.ID, role, session, "sent", at.Add(time.Second))
		f.sendReceipt(model.IntentPostMessage, m.ID, role, at)
		return m.ID
	}

	direct := uuid.NewString()
	f.exec(`insert into comments (id, direct_session_id, author, body, created_at, send_key_form) values ($1, $2, $3, 'Are you free?', $4, 'message')`,
		direct, answersReader, f.encode(alice), at)
	f.event(eventOwner{}, "comment.created", alice, model.CommentEventPayload{Comment: model.Comment{
		ID: direct, DirectSessionID: new(answersReader), Author: alice, Body: "Are you free?", CreatedAt: at,
		Mentions: []model.Mention{}, Deliveries: []model.CommentDelivery{},
	}}, at)
	f.attempt(`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at)
		values ($1, $2, 1, 'steer', $3, 'sent', $4)`, direct, toReader, answersReader, at)
	commentReceipt(eventOwner{}, direct, toReader, answersReader, "sent", at)
	f.sendReceipt(model.IntentPostComment, direct, toReader, at)

	broadcastCopy := f.message(fixtureMessage{author: alice, body: "Stand down.", target: &toReader, at: at.Add(time.Second)})
	f.messageCreated(broadcastCopy)
	f.exec(`
		with sent as (
			insert into broadcasts (author, body, delivery) values ($1, 'Stand down.', 'steer') returning id
		)
		update messages set broadcast_id = (select id from sent), broadcast_position = 0 where id = $2
	`, f.encode(alice), broadcastCopy.ID)
	f.messageDelivery(broadcastCopy, answersReader, "steer", "queued", broadcastCopy.CreatedAt)
	commentReceipt(eventOwner{}, broadcastCopy.ID, toReader, answersReader, "queued", broadcastCopy.CreatedAt)
	f.sendReceipt(model.IntentPostBroadcast, broadcastCopy.ID, toReader, broadcastCopy.CreatedAt)

	own := f.message(fixtureMessage{author: reader, body: "The queue is done.", target: &toReader, at: at.Add(2 * time.Second)})
	reply := f.message(fixtureMessage{author: alice, body: "Thanks, now the pool.", target: &toReader, inReplyTo: own, at: at.Add(3 * time.Second)})
	f.messageCreated(reply)
	f.baseDelivery(reply, answersReader, "steer", "sent", reply.CreatedAt)

	toRole := carried("Review the queue.", answersReader, at.Add(4*time.Second))

	mention := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The plan is ready for you.", at: at.Add(6 * time.Second)})
	f.commentCreated(mention)
	f.commentDelivery(mention, answersReader, "sent", mention.CreatedAt)
	commentReceipt(issueOwner("AN-1"), mention.ID, toReader, answersReader, "sent", mention.CreatedAt)
	f.sendReceipt(model.IntentPostComment, mention.ID, toReader, mention.CreatedAt)

	repeatedMention := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The base sent this mention.", at: at.Add(6 * time.Second)})
	f.commentCreated(repeatedMention)
	f.commentDelivery(repeatedMention, answersReader, "sent", repeatedMention.CreatedAt)
	repeated(issueOwner("AN-1"), repeatedMention.ID, false, repeatedMention.CreatedAt)
	f.sendReceipt(model.IntentPostComment, repeatedMention.ID, toReader, repeatedMention.CreatedAt)

	repeatedMessage := f.message(fixtureMessage{author: alice, body: "The base sent this message.", target: &toReader, at: at.Add(7 * time.Second)})
	f.messageCreated(repeatedMessage)
	f.messageDelivery(repeatedMessage, answersReader, "steer", "sent", repeatedMessage.CreatedAt)
	repeated(eventOwner{}, repeatedMessage.ID, true, repeatedMessage.CreatedAt)
	f.sendReceipt(model.IntentPostMessage, repeatedMessage.ID, toReader, repeatedMessage.CreatedAt)

	toHolder := carried("Review the pool.", holder, at.Add(7*time.Second))

	command := f.message(fixtureMessage{author: alice, body: "/compact", target: &toReader, at: at.Add(8 * time.Second)})
	f.messageCreated(command)
	f.attempt(`
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, error, accepted_at, accepted_as,
		                                requested_by, created_at)
		values ($1, 1, 'steer', $2, 'failed', $3, $4, 'user_turn', $5, $6)
	`, command.ID, answersReader, stoppedBeforeCommand, at.Add(9*time.Second), f.encode(alice), command.CreatedAt)
	f.event(eventOwner{}, "message.delivery", reader, model.MessageDeliveryEventPayload{
		MessageID: command.ID, Attempt: 1, Delivery: "steer", SessionID: answersReader,
		Target: toReader, State: "failed", Error: stoppedBeforeCommand,
	}, at.Add(10*time.Second))
	f.sendReceipt(model.IntentPostMessage, command.ID, toReader, at.Add(10*time.Second))
	f.send()

	noProject := model.Viewer{Person: "bob", Open: true, AnyPrivate: true}
	member := model.Viewer{Person: "alice", Open: true, AnyPrivate: true, Sees: []string{"AN"}}
	directPosts := []string{direct, broadcastCopy.ID, reply.ID, toRole, repeatedMessage.ID, command.ID}
	flagged := map[string]answerShape{
		direct:           {model.SessionAnswerKindComment, model.SessionAnswerRelationSentYouMessage, true, ""},
		broadcastCopy.ID: {model.SessionAnswerKindComment, model.SessionAnswerRelationSentYouMessage, true, ""},
		reply.ID:         {model.SessionAnswerKindComment, model.SessionAnswerRelationRepliedToYourMessage, true, ""},
		toRole:           {model.SessionAnswerKindComment, model.SessionAnswerRelationSentYouMessage, true, ""},
		mention.ID:       {model.SessionAnswerKindComment, model.SessionAnswerRelationMentionedYou, true, ""},
		command.ID:       {model.SessionAnswerKindComment, model.SessionAnswerRelationSentYouMessage, true, model.SessionAnswerCommandNotSent},

		repeatedMention.ID: {model.SessionAnswerKindComment, model.SessionAnswerRelationMentionedYou, true, ""},
		repeatedMessage.ID: {model.SessionAnswerKindComment, model.SessionAnswerRelationSentYouMessage, true, ""},
	}
	unflagged := map[string]answerShape{}
	for id, shape := range flagged {
		shape.targeted = false
		if id == reply.ID || id == repeatedMessage.ID || id == command.ID {
			shape.kind, shape.targeted = model.SessionAnswerKindMessage, true
		}
		unflagged[id] = shape
	}
	cut := asof.CutAt(at.Add(12 * time.Second))
	for _, when := range []struct {
		name  string
		ctx   context.Context
		since time.Time
	}{
		{"at the present", t.Context(), f.now.Add(-72 * time.Hour)},
		{"at a cut", asof.WithCut(t.Context(), cut), cut.Time().Add(-72 * time.Hour)},
	} {
		list := func(t *testing.T, viewer model.Viewer, session string, targetedComments bool) map[string]answerShape {
			t.Helper()
			items, err := List(when.ctx, f.database.Pool, viewer, session, when.since, true, targetedComments)
			if err != nil {
				t.Fatal(err)
			}
			got := make(map[string]answerShape, len(items))
			for _, item := range items {
				got[item.ID] = answerShape{item.Kind, item.Relation, item.Targeted, item.CommandOutcome}
			}
			return got
		}
		for _, targetedComments := range []bool{false, true} {
			name := "step 1 " + when.name
			if targetedComments {
				name += " with targeted_comments"
			}
			t.Run(name, func(t *testing.T) {
				for _, read := range []struct {
					name    string
					viewer  model.Viewer
					session string
					want    []string
				}{
					{"S's list to a viewer that reads no project", noProject, answersReader, directPosts},
					{"S's list to the private project's member", member, answersReader, append([]string{mention.ID, repeatedMention.ID}, directPosts...)},
					{"H's list to a viewer that reads no project", noProject, holder, []string{toHolder}},
				} {
					got := list(t, read.viewer, read.session, targetedComments)
					want := make(map[string]bool, len(read.want))
					for _, id := range read.want {
						want[id] = true
					}
					listed := make(map[string]bool, len(got))
					for id := range got {
						listed[id] = true
					}
					if !maps.Equal(listed, want) {
						t.Errorf("%s lists %v, want %v", read.name, listed, want)
					}
				}
			})
		}
		t.Run("step 2 "+when.name, func(t *testing.T) {
			if got := list(t, member, answersReader, true); !maps.Equal(got, flagged) {
				t.Errorf("a reader that sends targeted_comments is told %v, want %v", got, flagged)
			}
		})
		t.Run("step 3 "+when.name, func(t *testing.T) {
			if got := list(t, member, answersReader, false); !maps.Equal(got, unflagged) {
				t.Errorf("a reader that sends no targeted_comments is told %v, want %v", got, unflagged)
			}
		})
	}
}

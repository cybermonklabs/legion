package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func claimIssue(t *testing.T, database *store.Store, issueKey string, holder model.Actor) {
	t.Helper()
	holderJSON, err := json.Marshal(holder)
	if err != nil {
		t.Fatalf("encode claim holder: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		update issues set claimed_by = $2, claimed_at = now() where key = $1
	`, issueKey, holderJSON); err != nil {
		t.Fatalf("claim issue %s: %v", issueKey, err)
	}
}

func mentionOf(sessionID string) []model.Mention {
	return []model.Mention{{Target: "session:" + sessionID, Delivery: "steer", SessionID: new(sessionID)}}
}

func treeQuestion(author model.Actor, under string, askedOf *string) model.Event {
	issue := new("T-1")
	payload := model.NewAskOpenedEventPayload(model.Ask{
		ID: "0b7c2e4a-3f1d-4c55-9a8e-6d2f1b3c4e5f", IssueKey: issue, Author: author, Question: "Why do the reads come first?",
		State: "open", AskedOf: askedOf,
	}, model.ReferenceChanges{}, "")
	payload.Under = under
	return model.Event{IssueKey: issue, Type: "ask.opened", Actor: author, Payload: payload}
}

func TestClaimantRouteReachesTheSessionHoldingTheIssue(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	claimant := model.Actor{Kind: "session", ID: "session-claimant"}
	asker := model.Actor{Kind: "session", ID: "session-asker"}
	other := model.Actor{Kind: "session", ID: "session-other"}
	writer := model.Actor{Kind: "session", ID: "session-writer"}
	messenger := model.Actor{Kind: "session", ID: "session-messenger"}
	const (
		issueTopic     = "notifications.dispatch.issue.T-1."
		claimantTopic  = "notifications.agent.session-claimant"
		askerTopic     = "notifications.agent.session-asker"
		writerTopic    = "notifications.agent.session-writer"
		messengerTopic = "notifications.agent.session-messenger"
		commentID      = "8f14e45f-ceea-467a-9c1e-1b4d9a3f1c2b"
		messageID      = "5a660655-04ad-4ce0-8a9b-93dd03c412b7"
	)
	issue := new("T-1")
	askEvent := func(eventType string, actor model.Actor, askID string) model.Event {
		ask := answeredPayload(model.Ask{ID: askID, IssueKey: issue, Question: "Ship it?", State: "answered"})
		if eventType == model.AskAnswered.Type() {
			return model.AskAnswered.New(model.Event{IssueKey: issue}, actor, ask)
		}
		return model.Event{IssueKey: issue, Type: eventType, Actor: actor, Payload: ask.AskEventPayload}
	}
	withdrawalEvent := func(id string) model.Event {
		event := treeQuestion(alice, "", nil)
		payload := event.Payload.(model.AskOpenedEventPayload)
		payload.ID, payload.Author = id, asker
		payload.WithdrawnAnswer = &model.AskAnswer{User: alice.ID, Selected: []string{"Ship"}}
		event.Payload = payload
		return event
	}
	unfollowedAsk := func(t *testing.T, database *store.Store) string {
		t.Helper()
		id := seedAsk(t, database, "T-1", asker, "Ship it?")
		changeFollower(t, database, id, func(ctx context.Context, unsent *asks.Unsent, lock store.OwnerLock) (asks.Following, error) {
			return asks.Unfollow(ctx, unsent, lock, id, asker.ID, asker, time.Now())
		})
		return id
	}
	commentEvent := func(eventType string, actor model.Actor, comment model.Comment) model.Event {
		comment.IssueKey = issue
		if comment.ID == "" {
			comment.ID = commentID
		}
		return model.Event{IssueKey: issue, Type: eventType, Actor: actor, Payload: model.CommentEventPayload{
			Comment: comment,
		}}
	}
	messageEvent := func(eventType string, actor model.Actor, message model.Message) model.Event {
		message.ID = messageID
		message.IssueKey = issue
		return model.Event{IssueKey: issue, Type: eventType, Actor: actor, Payload: model.MessageEventPayload{Message: message}}
	}

	for _, tc := range []struct {
		name        string
		route       *string
		claim       *model.Actor
		arrange     func(t *testing.T, database *store.Store) (model.Event, string)
		forceNotify bool
		deliveries  map[string]string
		want        []string
		wantErr     error
	}{
		{
			name:  "a person's answer to an ask another session opened reaches the asker and the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return askEvent("ask.answered", alice, seedAsk(t, database, "T-1", asker, "Ship it?")), ""
			},
			want: []string{issueTopic + "ask.answered", claimantTopic, askerTopic},
		},
		{
			name:  "a withdrawal reaches the asker and claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return withdrawalEvent(seedAsk(t, database, "T-1", asker, "Ship it?")), ""
			},
			want: []string{issueTopic + "ask.opened", claimantTopic, askerTopic},
		},
		{
			name:  "an answer skips an asker who stopped following it",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return askEvent("ask.answered", alice, unfollowedAsk(t, database)), ""
			},
			want: []string{issueTopic + "ask.answered", claimantTopic},
		},
		{
			name:  "a withdrawal skips an asker who stopped following it",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return withdrawalEvent(unfollowedAsk(t, database)), ""
			},
			want: []string{issueTopic + "ask.opened", claimantTopic},
		},
		{
			name: "a withdrawal never reaches people credited on the spec as a new question",
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				makePrimary(t, database, seedDocument(t, database, issue, "spec", writer, []model.Actor{writer}))
				event := treeQuestion(alice, "dispatch://T-1", nil)
				payload := event.Payload.(model.AskOpenedEventPayload)
				payload.WithdrawnAnswer = &model.AskAnswer{User: alice.ID, Selected: []string{"Ship"}}
				event.Payload = payload
				return event, ""
			},
			want: []string{issueTopic + "ask.opened"},
		},
		{
			name:  "a person's reply in a person's thread on the issue's spec reaches the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				seedDocument(t, database, issue, "spec", writer, []model.Actor{writer})
				root := seedComment(t, database, "T-1", alice, "Is the order right?", nil)
				return commentEvent("comment.created", alice, model.Comment{Body: "And the retry?", ReplyTo: &root}), ""
			},
			want: []string{issueTopic + "comment.created", claimantTopic},
		},
		{
			name:  "a person's hand-back reaches the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return askEvent("ask.handed_back", alice, seedAsk(t, database, "T-1", asker, "Ship it?")), ""
			},
			want: []string{issueTopic + "ask.handed_back", claimantTopic, askerTopic},
		},
		{
			name:  "a person's resolution of an ask reaches the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return askEvent("ask.resolved", alice, seedAsk(t, database, "T-1", asker, "Ship it?")), ""
			},
			want: []string{issueTopic + "ask.resolved", claimantTopic, askerTopic},
		},
		{
			name:  "a person's question written under the issue and asked of nobody reaches the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return treeQuestion(alice, "dispatch://T-1", nil), ""
			},
			want: []string{issueTopic + "ask.opened", claimantTopic},
		},
		{
			name: "a person's question written under the issue and asked of nobody reaches the spec's writer where no session claims the issue",
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				makePrimary(t, database, seedDocument(t, database, issue, "spec", writer, []model.Actor{writer}))
				return treeQuestion(alice, "dispatch://T-1", nil), ""
			},
			want: []string{issueTopic + "ask.opened", writerTopic},
		},
		{
			name:  "a person's question in no tree does not reach the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return treeQuestion(alice, "", nil), ""
			},
			want: []string{issueTopic + "ask.opened"},
		},
		{
			name:  "a person's question written under the issue and asked of a person does not reach the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return treeQuestion(alice, "dispatch://T-1", new("bob")), ""
			},
			want: []string{issueTopic + "ask.opened"},
		},
		{
			name:  "an agent's question written under the issue does not reach the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return treeQuestion(other, "dispatch://T-1", nil), ""
			},
			want: []string{issueTopic + "ask.opened"},
		},
		{
			name:  "a person's edit of a comment reaches the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return commentEvent("comment.edited", alice, model.Comment{Body: "Ship it Tuesday."}), ""
			},
			want: []string{issueTopic + "comment.edited", claimantTopic},
		},
		{
			name:  "a person's delete of a comment reaches the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return commentEvent("comment.deleted", alice, model.Comment{}), ""
			},
			want: []string{issueTopic + "comment.deleted", claimantTopic},
		},
		{
			name:  "a person's edit of a message reaches the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return messageEvent("message.edited", alice, model.Message{Body: "Ship it Tuesday."}), ""
			},
			want: []string{issueTopic + "message.edited", claimantTopic},
		},
		{
			name:  "a person's delete of a message reaches the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return messageEvent("message.deleted", alice, model.Message{}), ""
			},
			want: []string{issueTopic + "message.deleted", claimantTopic},
		},
		{
			name:  "a person's delete of a message its own target already had reaches the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return messageEvent("message.deleted", alice, model.Message{Target: new("session:session-other")}), ""
			},
			want: []string{issueTopic + "message.deleted", claimantTopic},
		},
		{
			name:  "a person's resolution of a thread reaches the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				root := seedComment(t, database, "T-1", alice, "Is the order right?", nil)
				return commentEvent("comment.resolved", alice, model.Comment{ID: root, Resolved: true}), ""
			},
			want: []string{issueTopic + "comment.resolved", claimantTopic},
		},
		{
			name:  "a person's reopening of a thread reaches the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				root := seedComment(t, database, "T-1", alice, "Is the order right?", nil)
				return commentEvent("comment.reopened", alice, model.Comment{ID: root}), ""
			},
			want: []string{issueTopic + "comment.reopened", claimantTopic},
		},
		{
			name:  "a person's untargeted message reaches the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return messageEvent("message.created", alice, model.Message{Body: "Ship it."}), ""
			},
			want: []string{issueTopic + "message.created", claimantTopic},
		},
		{
			name:  "a person's untargeted reply to an agent's message reaches its author and the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				root := seedMessage(t, database, "T-1", messenger, "Status?", nil)
				return messageEvent("message.answered", alice, model.Message{Body: "Green.", InReplyTo: &root}), ""
			},
			want: []string{issueTopic + "message.answered", claimantTopic, messengerTopic},
		},
		{
			name:  "an agent's comment does not reach the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return commentEvent("comment.created", other, model.Comment{Body: "Done."}), ""
			},
			want: []string{issueTopic + "comment.created"},
		},
		{
			name:  "an agent's message does not reach the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return messageEvent("message.created", other, model.Message{Body: "Done."}), ""
			},
			want: []string{issueTopic + "message.created"},
		},
		{
			name:  "an agent's resolution of its own ask does not reach the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return askEvent("ask.resolved", asker, seedAsk(t, database, "T-1", asker, "Ship it?")), ""
			},
			want: []string{issueTopic + "ask.resolved"},
		},
		{
			name:  "an agent's comment that notifies still does not reach the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return commentEvent("comment.edited", other, model.Comment{Body: "Done, edited."}), ""
			},
			forceNotify: true,
			want:        []string{issueTopic + "comment.edited"},
		},
		{
			name:  "an agent's delete of a comment that notifies still does not reach the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return commentEvent("comment.deleted", other, model.Comment{}), ""
			},
			forceNotify: true,
			want:        []string{issueTopic + "comment.deleted"},
		},
		{
			name:  "an agent's edit of a message that notifies still does not reach the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return messageEvent("message.edited", other, model.Message{Body: "Done, edited."}), ""
			},
			forceNotify: true,
			want:        []string{issueTopic + "message.edited"},
		},
		{
			name:  "an agent's delete of a message that notifies still does not reach the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return messageEvent("message.deleted", other, model.Message{}), ""
			},
			forceNotify: true,
			want:        []string{issueTopic + "message.deleted"},
		},
		{
			name:  "a person's targeted message does not reach the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return messageEvent("message.created", alice, model.Message{Body: "Ship it.", Target: new("session:session-other")}), ""
			},
			want: []string{issueTopic + "message.created"},
		},
		{
			name: "a person's comment on an unclaimed issue reaches no claimant",
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return commentEvent("comment.created", alice, model.Comment{Body: "Ship it."}), ""
			},
			want: []string{issueTopic + "comment.created"},
		},
		{
			name:  "a person's comment on an issue a person claimed reaches no claimant",
			claim: &model.Actor{Kind: "user", ID: "bob"},
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return commentEvent("comment.created", alice, model.Comment{Body: "Ship it."}), ""
			},
			want: []string{issueTopic + "comment.created"},
		},
		{
			name:  "a claimant that is the issue's route is reached once",
			route: new("session:session-claimant"),
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return commentEvent("comment.created", alice, model.Comment{Body: "Ship it."}), ""
			},
			want: []string{issueTopic + "comment.created", claimantTopic},
		},
		{
			name:  "a claimant that follows the ask is reached once",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return askEvent("ask.answered", alice, seedAsk(t, database, "T-1", claimant, "Ship it?")), ""
			},
			want: []string{issueTopic + "ask.answered", claimantTopic},
		},
		{
			name:  "a claimant that wrote the commented document is reached once",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				doc := seedDocument(t, database, issue, "spec", claimant, []model.Actor{claimant})
				return model.Event{IssueKey: issue, Type: "comment.created", Actor: alice, Payload: model.CommentEventPayload{Comment: model.Comment{ID: commentID, Anchor: anchorOn(doc)}}}, ""
			},
			want: []string{issueTopic + "comment.created", claimantTopic},
		},
		{
			name:  "a person's new comment mentioning the claimant is left to the mention that reached it",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return commentEvent("comment.created", alice, model.Comment{
					Body: "@session-claimant ship it.", Mentions: mentionOf(claimant.ID),
				}), ""
			},
			deliveries: map[string]string{claimant.ID: "sent"},
			want:       []string{issueTopic + "comment.created"},
		},
		{
			name:  "a person's new comment whose mention of the claimant failed reaches the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return commentEvent("comment.created", alice, model.Comment{
					Body: "@session-claimant ship it.", Mentions: mentionOf(claimant.ID),
				}), ""
			},
			deliveries: map[string]string{claimant.ID: "failed"},
			want:       []string{issueTopic + "comment.created", claimantTopic},
		},
		{
			name:  "a person's new comment whose mention of the claimant is being sent holds the claimant's copy back",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return commentEvent("comment.created", alice, model.Comment{
					Body: "@session-claimant ship it.", Mentions: mentionOf(claimant.ID),
				}), ""
			},
			deliveries: map[string]string{claimant.ID: "pending"},
			want:       []string{issueTopic + "comment.created"},
			wantErr:    errMentionPending,
		},
		{
			name:  "a person's new comment whose mention of the claimant recorded no attempt reaches the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return commentEvent("comment.created", alice, model.Comment{
					Body: "@session-claimant ship it.", Mentions: mentionOf(claimant.ID),
				}), ""
			},
			want: []string{issueTopic + "comment.created", claimantTopic},
		},
		{
			name:  "a person's thread reply mentioning the claimant is left to the mention",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				root := seedComment(t, database, "T-1", alice, "Is the order right?", nil)
				return commentEvent("comment.created", alice, model.Comment{
					Body: "@session-claimant is it?", ReplyTo: &root, Mentions: mentionOf(claimant.ID),
				}), ""
			},
			deliveries: map[string]string{claimant.ID: "sent"},
			want:       []string{issueTopic + "comment.created"},
		},
		{
			name:  "a person's ask reply mentioning the claimant is left to the mention",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				askID := seedAsk(t, database, "T-1", asker, "Ship it?")
				return commentEvent("comment.created", alice, model.Comment{
					Body: "@session-claimant yes.", AskID: &askID, Mentions: mentionOf(claimant.ID),
				}), ""
			},
			deliveries: map[string]string{claimant.ID: "sent"},
			want:       []string{issueTopic + "comment.created", askerTopic},
		},
		{
			name:  "a person's ask reply mentioning a claimant that follows the ask reaches only the other follower",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				askID := seedAsk(t, database, "T-1", asker, "Ship it?")
				seedFollower(t, database, askID, claimant.ID)
				return commentEvent("comment.created", alice, model.Comment{
					Body: "@session-claimant yes.", AskID: &askID, Mentions: mentionOf(claimant.ID),
				}), ""
			},
			deliveries: map[string]string{claimant.ID: "sent"},
			want:       []string{issueTopic + "comment.created", askerTopic},
		},
		{
			name:  "a person's ask reply mentioning the asker is left to the mention that reached it",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				askID := seedAsk(t, database, "T-1", asker, "Ship it?")
				return commentEvent("comment.created", alice, model.Comment{
					Body: "@session-asker yes.", AskID: &askID, Mentions: mentionOf(asker.ID),
				}), ""
			},
			deliveries: map[string]string{asker.ID: "sent"},
			want:       []string{issueTopic + "comment.created", claimantTopic},
		},
		{
			name:  "a person's ask reply whose mention of the asker failed reaches the asker as a follower",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				askID := seedAsk(t, database, "T-1", asker, "Ship it?")
				return commentEvent("comment.created", alice, model.Comment{
					Body: "@session-asker yes.", AskID: &askID, Mentions: mentionOf(asker.ID),
				}), ""
			},
			deliveries: map[string]string{asker.ID: "failed"},
			want:       []string{issueTopic + "comment.created", claimantTopic, askerTopic},
		},
		{
			name:  "a person's ask reply whose mention of the asker is being sent holds the asker's copy back",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				askID := seedAsk(t, database, "T-1", asker, "Ship it?")
				return commentEvent("comment.created", alice, model.Comment{
					Body: "@session-asker yes.", AskID: &askID, Mentions: mentionOf(asker.ID),
				}), ""
			},
			deliveries: map[string]string{asker.ID: "pending"},
			want:       []string{issueTopic + "comment.created", claimantTopic},
			wantErr:    errMentionPending,
		},
		{
			name:  "a person's edit of an ask reply mentioning the claimant reaches it",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				askID := seedAsk(t, database, "T-1", asker, "Ship it?")
				seedFollower(t, database, askID, claimant.ID)
				return commentEvent("comment.edited", alice, model.Comment{
					Body: "@session-claimant yes, Tuesday.", AskID: &askID, Mentions: mentionOf(claimant.ID),
				}), ""
			},
			deliveries: map[string]string{claimant.ID: "sent"},
			want:       []string{issueTopic + "comment.edited", claimantTopic, askerTopic},
		},
		{
			name:  "a person's delete of an ask reply reaches the claimant and the ask's followers",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				askID := seedAsk(t, database, "T-1", asker, "Ship it?")
				seedFollower(t, database, askID, claimant.ID)
				return commentEvent("comment.deleted", alice, model.Comment{AskID: &askID}), ""
			},
			want: []string{issueTopic + "comment.deleted", claimantTopic, askerTopic},
		},
		{
			name:  "a person's delete of a reply to an agent's message reaches its author and the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				root := seedMessage(t, database, "T-1", messenger, "Status?", nil)
				return messageEvent("message.deleted", alice, model.Message{InReplyTo: &root}), ""
			},
			want: []string{issueTopic + "message.deleted", claimantTopic, messengerTopic},
		},
		{
			name:  "a person's issue update does not reach the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return model.Event{IssueKey: issue, Type: "issue.updated", Actor: alice, Payload: model.IssueEventPayload{Issue: model.Issue{Title: "Renamed"}}}, ""
			},
			want: []string{issueTopic + "issue.updated"},
		},
		{
			name:  "a person's named version of the issue's document does not reach the claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				return model.Event{IssueKey: issue, Type: "artifact.version", Actor: alice, Payload: model.ArtifactVersionEventPayload{
					Version: model.Version{Named: true},
				}}, ""
			},
			want: []string{issueTopic + "artifact.version"},
		},
		{
			name:  "a person's comment on a project document reaches its writer and no claimant",
			claim: &claimant,
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				doc := seedDocument(t, database, nil, "plan", writer, []model.Actor{writer})
				return model.Event{ArtifactID: new(doc), Project: "TT", Type: "comment.created", Actor: alice, Payload: model.CommentEventPayload{Comment: model.Comment{ID: commentID}}}, "plan"
			},
			want: []string{"notifications.dispatch.document.TT.plan.comment.created", writerTopic},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", tc.route)
			if tc.claim != nil {
				claimIssue(t, database, "T-1", *tc.claim)
			}
			event, slug := tc.arrange(t, database)
			written := event
			event.ID = 100
			event.CreatedAt = fixtureTime
			event.Notify = tc.forceNotify || events.NewBroker().Notify(event)
			raw, err := json.Marshal(event.Payload)
			if err != nil {
				t.Fatalf("encode payload: %v", err)
			}
			if event.Payload, err = model.DecodeEventPayload(event.Type, raw); err != nil {
				t.Fatalf("decode payload: %v", err)
			}
			comment, _ := commentOf(event)
			for sessionID, outcome := range tc.deliveries {
				seedMentionDelivery(t, database, comment.ID, sessionID, outcome)
			}
			if event.Type == "comment.created" {
				seedIntents(t, database, event, comment.ID)
			}
			var holder string
			if tc.claim != nil && tc.claim.Kind == "session" {
				holder = tc.claim.ID
			}
			publisher := &recordingPublisher{}
			err = publish(context.Background(), Deps{Store: database, Publisher: publisher, Broker: events.NewBroker()}, event, slug, routing{route: tc.route, claimant: holder}, map[string]struct{}{})
			if tc.wantErr == nil && err != nil {
				t.Fatalf("publish %s: %v", event.Type, err)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("publish %s returned %v, want %v", event.Type, err, tc.wantErr)
			}
			if got := topicsOf(publisher.all()); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("topics = %#v, want %#v", got, tc.want)
			}
			requireRecordedAsLookedUp(t, database, written, tc.want)
		})
	}
}

func TestRunRecordsTheClaimantRouteSoARetryDoesNotRepublishIt(t *testing.T) {
	t.Parallel()
	const (
		issueTopic    = "notifications.dispatch.issue.T-1.ask.answered"
		projectTopic  = "notifications.dispatch.issue.TT.T-1.ask.answered"
		claimantTopic = "notifications.agent.session-claimant"
		askerTopic    = "notifications.agent.session-asker"
	)
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	claimIssue(t, database, "T-1", model.Actor{Kind: "session", ID: "session-claimant"})
	askID := seedAsk(t, database, "T-1", model.Actor{Kind: "session", ID: "session-asker"}, "Ship it?")
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "ask.answered", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: answeredPayload(model.Ask{ID: askID, IssueKey: new("T-1"), Question: "Ship it?", State: "answered"}),
	})
	publisher := &recordingPublisher{failTopic: askerTopic}
	stop, retryNow := startRetryTest(t, outboxOn(database, publisher, broker))
	defer stop()

	waitFor(t, "the first attempt backed off after reaching the claimant", func() bool {
		destinations, attempts := publishedDestinations(t, database, event.ID)
		return attempts > 0 && slices.Contains(destinations, claimantTopic)
	})
	if destinations, _ := publishedDestinations(t, database, event.ID); !reflect.DeepEqual(destinations, []string{issueTopic, projectTopic, claimantTopic}) {
		t.Fatalf("published_destinations after the first attempt = %#v, want the issue subjects and the claimant", destinations)
	}
	publisher.setFailTopic("")
	retryNow(event.ID)
	waitFor(t, "the retry published the event", func() bool {
		return publishedAt(t, database, event.ID) != nil
	})
	if got, want := topicsOf(publisher.all()), []string{issueTopic, claimantTopic, projectTopic, askerTopic}; !reflect.DeepEqual(got, want) {
		t.Fatalf("topics across both attempts = %#v, want each once: %#v", got, want)
	}
	if destinations, _ := publishedDestinations(t, database, event.ID); !reflect.DeepEqual(destinations, []string{issueTopic, projectTopic, claimantTopic, askerTopic}) {
		t.Fatalf("published_destinations after the retry = %#v", destinations)
	}
}

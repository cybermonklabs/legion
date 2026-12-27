package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAThreadsRecipientIsTheMentionItsFirstPostWasWrittenWith: a first post written to a session
// keeps it as the target of its message shape, of a person's reply that names nobody and of a
// Retry through the message route, and one written to nobody has none and nothing to retry there,
// after an edit by either build gives the post another mention. So does a reply a base process
// wrote to a session or to nobody, whose message keeps its target, while a reply release one wrote
// has its one mention, an added one included. The comment's read marks the added mention alone with
// added_at, and the edit's event carries no such member.
//
// Production change that fails it: a reader that counts the mentions the post holds now.
func TestAThreadsRecipientIsTheMentionItsFirstPostWasWrittenWith(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newDirectPostRig(t)
	const written, added = "session:" + directSession, "session:" + outsideSession
	baseUnder := func(t *testing.T, parent, target *string) string {
		t.Helper()
		var id string
		if err := rig.database.Pool.QueryRow(ctx, `
			insert into messages (issue_key, author, body, in_reply_to, target)
			values ($1, '{"kind":"user","id":"alice"}', 'Can this ship?', $2, $3) returning id::text`, rig.issue, parent, target).Scan(&id); err != nil {
			t.Fatalf("write the base's message: %v", err)
		}
		if target == nil {
			return id
		}
		if _, err := storetest.ExecAttempts(ctx, rig.database.Pool, `
			insert into message_deliveries (message_id, attempt, delivery, session_id, state, envelope_id, requested_by)
			values ($1, 1, 'steer', $2, 'sent', 'envelope-base', '{"kind":"user","id":"alice"}')`, id, directSession); err != nil {
			t.Fatalf("write the attempt of the base's message: %v", err)
		}
		return id
	}
	base := func(t *testing.T, target *string) string {
		t.Helper()
		return baseUnder(t, nil, target)
	}
	baseReply := func(t *testing.T, target *string) string {
		t.Helper()
		return baseUnder(t, new(baseUnder(t, nil, nil)), target)
	}
	route := func(t *testing.T, target *string) string {
		t.Helper()
		input := map[string]any{"body": "Can this ship?"}
		if target != nil {
			input["target"], input["delivery"] = *target, "steer"
		}
		return createIssueMessage(t, rig.handler, rig.issue, input, "alice").ID
	}
	const edited = "Can this ship? [beta](dispatch://agent/" + outsideSession + ")"
	releaseOneEdit := func(t *testing.T, id string) {
		t.Helper()
		editMentionedComment(t, rig.handler, id, edited)
		var marked bool
		if err := rig.database.Pool.QueryRow(ctx, `
			select payload::text like '%added_at%' from events where type = 'comment.edited' and payload->>'id' = $1`, id).Scan(&marked); err != nil || marked {
			t.Fatalf("the edit's event carries added_at: %v, %v; want an event without it", marked, err)
		}
	}
	baseEdit := func(t *testing.T, id string) {
		t.Helper()
		if _, err := rig.database.Pool.Exec(ctx, `
			with edit as (update comments set body = $2, edited_at = now() where id = $1 returning id, edited_at)
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id, added_at)
			select id, $3, 'steer', $4, edited_at from edit`, id, edited, added, outsideSession); err != nil {
			t.Fatalf("edit the comment as a base process does: %v", err)
		}
	}
	for _, row := range []struct {
		name   string
		write  func(*testing.T, *string) string
		target *string
		edit   func(*testing.T, string)
		reply  bool
	}{
		{name: "a base message to a session, edited on release one", write: base, target: new(written), edit: releaseOneEdit},
		{name: "a base message to a session, edited on the base", write: base, target: new(written), edit: baseEdit},
		{name: "a base message to nobody, edited on release one", write: base, edit: releaseOneEdit},
		{name: "a base message to nobody, edited on the base", write: base, edit: baseEdit},
		{name: "a message route's post to a session, edited on release one", write: route, target: new(written), edit: releaseOneEdit},
		{name: "a message route's post to nobody, edited on release one", write: route, edit: releaseOneEdit},
		{name: "a base reply to a session, edited on release one", write: baseReply, target: new(written), edit: releaseOneEdit, reply: true},
		{name: "a base reply to a session, edited on the base", write: baseReply, target: new(written), edit: baseEdit, reply: true},
		{name: "a base reply to nobody, edited on release one", write: baseReply, edit: releaseOneEdit, reply: true},
		{name: "a base reply to nobody, edited on the base", write: baseReply, edit: baseEdit, reply: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			want := deref(row.target)
			post := row.write(t, row.target)
			row.edit(t, post)

			single := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+rig.issue+"/messages/"+post, nil, "alice")
			requireTaken(t, "read the post at its issue's message route", single, http.StatusOK)
			if got := deref(decodeBody[messageRead](t, single).Message.Target); got != want {
				t.Errorf("the issue's message route gives the target %q, want the one it was written with, %q", got, want)
			}
			if got := targetOf(t, rig, post); got != want {
				t.Errorf("the v2 message route gives the target %q, want the one it was written with, %q", got, want)
			}
			listed := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+rig.issue+"/messages", nil, "alice")
			requireTaken(t, "list the issue's messages", listed, http.StatusOK)
			for _, read := range decodeBody[[]messageRead](t, listed) {
				for _, message := range append(read.Replies, read.Message) {
					if got := deref(message.Target); message.ID == post && got != want {
						t.Errorf("the issue's list gives the target %q, want %q", got, want)
					}
				}
			}

			comment := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/comments/"+post, nil, "alice")
			requireTaken(t, "read the comment", comment, http.StatusOK)
			marks := map[string]bool{}
			for _, mention := range decodeBody[commentRead](t, comment).Comment.Mentions {
				marks[mention.Target] = mention.AddedAt != nil
			}
			if wantMentions := 1 + min(len(want), 1); len(marks) != wantMentions || !marks[added] || marks[written] {
				t.Errorf("the comment's mentions marked added = %v, want %d mentions with %s alone marked", marks, wantMentions, added)
			}

			if !row.reply {
				reply := createIssueMessage(t, rig.handler, rig.issue, map[string]any{"body": "It is green now.", "in_reply_to": post}, "alice")
				if got := deref(reply.Target); got != want || (want == "") != (len(reply.Deliveries) == 0) {
					t.Errorf("a person's reply that names nobody has target %q and %d attempts, want %q", got, len(reply.Deliveries), want)
				}
				if want == "" {
					editMentionedComment(t, rig.handler, reply.ID, edited)
					if got := targetOf(t, rig, reply.ID); got != added {
						t.Errorf("a release-one reply that an edit gave a mention has target %q, want its one mention %s", got, added)
					}
				}
			}

			retried := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+post+"/deliveries", map[string]any{"delivery": "btw"}, "alice")
			if want == "" {
				if retried.Code != http.StatusNotFound || !strings.Contains(retried.Body.String(), `"MESSAGE_NOT_FOUND"`) {
					t.Errorf("a Retry through the message route of a post written to nobody: status=%d body=%s, want 404 MESSAGE_NOT_FOUND", retried.Code, retried.Body.String())
				}
				return
			}
			if retried.Code != http.StatusCreated {
				t.Fatalf("a Retry through the message route: status=%d body=%s, want 201", retried.Code, retried.Body.String())
			}
			attempt := decodeBody[model.MessageDelivery](t, retried)
			var target string
			if err := rig.database.Pool.QueryRow(ctx, `
				select target from comment_deliveries where comment_id = $1 and post_attempt = $2`, post, attempt.Attempt).Scan(&target); err != nil || target != written {
				t.Errorf("the Retry's attempt goes to %q (%v), want %s", target, err, written)
			}
		})
	}
}

// targetOf is the target GET /api/v2/messages/{id} gives post, "" for none.
func targetOf(t *testing.T, rig *directPostRig, post string) string {
	t.Helper()
	read := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/messages/"+post, nil, "alice")
	requireTaken(t, "read "+post+" at the v2 message route", read, http.StatusOK)
	return deref(decodeBody[model.Message](t, read).Target)
}

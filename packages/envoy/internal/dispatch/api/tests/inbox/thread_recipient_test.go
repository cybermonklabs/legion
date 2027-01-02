//go:build testhooks

package inbox_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAThreadsRecipientIsTheMentionItsFirstPostWasWrittenWith: a first post written to a session
// keeps it as the target of its message shape, of a person's reply that names nobody and of a
// Retry through the message route, and one written to nobody has none and nothing to retry there,
// after an edit by either build gives the post another mention. A reply keeps the session it was
// written to in the same way, whichever build wrote it, and one written to nobody has none. A
// session's answer, whose comment is written to nobody, has the target of the attempt it answers, and
// a Retry goes there, as the release before copied it into the answer. A base post keeps its
// message's target, and a release-one post has no message. The comment's read marks the added mention
// alone with added_at, and says of the comment of a message alone that it moved; the edit's event
// carries neither member.
//
// Production change that fails it: a reader that counts the mentions the post holds now, one that
// takes a session's answer for a post to nobody, or a comment read that leaves out moved.
func TestAThreadsRecipientIsTheMentionItsFirstPostWasWrittenWith(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := testserver.NewDirectPostRig(t)
	const written, added = "session:" + apitest.DirectSession, "session:" + apitest.StrangerSession
	baseUnder := func(t *testing.T, parent, target *string) string {
		t.Helper()
		var id string
		if err := rig.Database.Pool.QueryRow(ctx, `
			insert into messages (issue_key, author, body, in_reply_to, target)
			values ($1, '{"kind":"user","id":"alice"}', 'Can this ship?', $2, $3) returning id::text`, rig.Issue, parent, target).Scan(&id); err != nil {
			t.Fatalf("write the base's message: %v", err)
		}
		if target == nil {
			return id
		}
		if _, err := rig.Database.Pool.Exec(ctx, `
			insert into message_deliveries (message_id, attempt, delivery, session_id, state, envelope_id, requested_by)
			values ($1, 1, 'steer', $2, 'sent', 'envelope-base', '{"kind":"user","id":"alice"}')`, id, apitest.DirectSession); err != nil {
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
	releaseOneReply := func(t *testing.T, target *string) string {
		t.Helper()
		input := map[string]any{"body": "Can this ship?", "reply_to": base(t, nil)}
		if target != nil {
			input["mentions"], input["delivery"] = []map[string]any{{"target": *target}}, "steer"
		}
		return apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, rig.Handler, rig.Issue, input)).ID
	}
	answer := func(t *testing.T, _ *string) string {
		t.Helper()
		answered := apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/messages/"+base(t, new(written))+"/reply", map[string]any{
			"actor": map[string]any{"kind": "session", "id": apitest.DirectSession}, "attempt": 1, "body": "Can this ship?",
		})
		apitest.RequireTaken(t, "answer the base's message", answered, http.StatusCreated)
		return apitest.DecodeBody[model.Message](t, answered).ID
	}
	route := func(t *testing.T, target *string) string {
		t.Helper()
		input := map[string]any{"body": "Can this ship?"}
		if target != nil {
			input["target"], input["delivery"] = *target, "steer"
		}
		return apitest.CreateIssueMessage(t, rig.Handler, rig.Issue, input, "alice").ID
	}
	const edited = "Can this ship? [beta](dispatch://agent/" + apitest.StrangerSession + ")"
	releaseOneEdit := func(t *testing.T, id string) {
		t.Helper()
		apitest.EditMentionedComment(t, rig.Handler, id, edited)
		var marked bool
		if err := rig.Database.Pool.QueryRow(ctx, `
			select payload::text like '%added_at%' or payload ? 'moved'
			from events where type = 'comment.edited' and payload->>'id' = $1`, id).Scan(&marked); err != nil || marked {
			t.Fatalf("the edit's event carries added_at or moved: %v, %v; want an event without them", marked, err)
		}
	}
	baseEdit := func(t *testing.T, id string) {
		t.Helper()
		if _, err := rig.Database.Pool.Exec(ctx, `
			with edit as (update comments set body = $2, edited_at = now() where id = $1 returning id, edited_at)
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id, added_at)
			select id, $3, 'steer', $4, edited_at from edit`, id, edited, added, apitest.StrangerSession); err != nil {
			t.Fatalf("edit the comment as a base process does: %v", err)
		}
	}
	for _, row := range []struct {
		name         string
		write        func(*testing.T, *string) string
		target, want *string
		edit         func(*testing.T, string)
		reply        bool
		alone        bool
	}{
		{name: "a base message to a session, edited on release one", write: base, target: new(written), want: new(written), edit: releaseOneEdit},
		{name: "a base message to a session, edited on the base", write: base, target: new(written), want: new(written), edit: baseEdit},
		{name: "a base message to nobody, edited on release one", write: base, edit: releaseOneEdit},
		{name: "a base message to nobody, edited on the base", write: base, edit: baseEdit},
		{name: "a message route's post to a session, edited on release one", write: route, target: new(written), want: new(written), edit: releaseOneEdit, alone: true},
		{name: "a message route's post to nobody, edited on release one", write: route, edit: releaseOneEdit, alone: true},
		{name: "a base reply to a session, edited on release one", write: baseReply, target: new(written), want: new(written), edit: releaseOneEdit, reply: true},
		{name: "a base reply to a session, edited on the base", write: baseReply, target: new(written), want: new(written), edit: baseEdit, reply: true},
		{name: "a base reply to nobody, edited on release one", write: baseReply, edit: releaseOneEdit, reply: true},
		{name: "a base reply to nobody, edited on the base", write: baseReply, edit: baseEdit, reply: true},
		{name: "a release-one reply to a session, edited on release one", write: releaseOneReply, target: new(written), want: new(written), edit: releaseOneEdit, reply: true, alone: true},
		{name: "a release-one reply to a session, edited on the base", write: releaseOneReply, target: new(written), want: new(written), edit: baseEdit, reply: true, alone: true},
		{name: "a release-one reply to nobody, edited on release one", write: releaseOneReply, edit: releaseOneEdit, reply: true, alone: true},
		{name: "a release-one reply to nobody, edited on the base", write: releaseOneReply, edit: baseEdit, reply: true, alone: true},
		{name: "a session's answer, edited on the base", write: answer, want: new(written), edit: baseEdit, reply: true, alone: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			want := core.DerefForTest(row.want)
			post := row.write(t, row.target)
			row.edit(t, post)

			var side *string
			err := rig.Database.Pool.QueryRow(ctx, `select target from messages where id = $1`, post).Scan(&side)
			if row.alone != errors.Is(err, pgx.ErrNoRows) || err != nil && !row.alone || core.DerefForTest(side) != want && !row.alone {
				t.Errorf("the message's target = %q (%v), want %q", core.DerefForTest(side), err, want)
			}

			single := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/issues/"+rig.Issue+"/messages/"+post, nil, "alice")
			apitest.RequireTaken(t, "read the post at its issue's message route", single, http.StatusOK)
			if got := core.DerefForTest(apitest.DecodeBody[conversations.MessageReadForTest](t, single).Message.Target); got != want {
				t.Errorf("the issue's message route gives the target %q, want %q", got, want)
			}
			if got := targetOf(t, rig, post); got != want {
				t.Errorf("the v2 message route gives the target %q, want %q", got, want)
			}
			listed := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/issues/"+rig.Issue+"/messages", nil, "alice")
			apitest.RequireTaken(t, "list the issue's messages", listed, http.StatusOK)
			for _, read := range apitest.DecodeBody[[]conversations.MessageReadForTest](t, listed) {
				for _, message := range append(read.Replies, read.Message) {
					if got := core.DerefForTest(message.Target); message.ID == post && got != want {
						t.Errorf("the issue's list gives the target %q, want %q", got, want)
					}
				}
			}

			comment := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/comments/"+post, nil, "alice")
			apitest.RequireTaken(t, "read the comment", comment, http.StatusOK)
			read := apitest.DecodeBody[conversationkit.CommentReadForTest](t, comment).Comment
			if read.Moved == row.alone {
				t.Errorf("the comment's read gives moved %v, want %v", read.Moved, !row.alone)
			}
			marks := map[string]bool{}
			for _, mention := range read.Mentions {
				marks[mention.Target] = mention.AddedAt != nil
			}
			if wantMentions := 1 + min(len(core.DerefForTest(row.target)), 1); len(marks) != wantMentions || !marks[added] || marks[written] {
				t.Errorf("the comment's mentions marked added = %v, want %d mentions with %s alone marked", marks, wantMentions, added)
			}

			if !row.reply {
				reply := apitest.CreateIssueMessage(t, rig.Handler, rig.Issue, map[string]any{"body": "It is green now.", "in_reply_to": post}, "alice")
				if got := core.DerefForTest(reply.Target); got != want || (want == "") != (len(reply.Deliveries) == 0) {
					t.Errorf("a person's reply that names nobody has target %q and %d attempts, want %q", got, len(reply.Deliveries), want)
				}
				if want == "" {
					apitest.EditMentionedComment(t, rig.Handler, reply.ID, edited)
					if got := targetOf(t, rig, reply.ID); got != "" {
						t.Errorf("a release-one reply written to nobody has target %q after an edit gave it a mention, want none", got)
					}
				}
			}

			retried := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/messages/"+post+"/deliveries", map[string]any{"delivery": "btw"}, "alice")
			if want == "" {
				if retried.Code != http.StatusNotFound || !strings.Contains(retried.Body.String(), `"MESSAGE_NOT_FOUND"`) {
					t.Errorf("a Retry through the message route of a post written to nobody: status=%d body=%s, want 404 MESSAGE_NOT_FOUND", retried.Code, retried.Body.String())
				}
				return
			}
			if retried.Code != http.StatusCreated {
				t.Fatalf("a Retry through the message route: status=%d body=%s, want 201", retried.Code, retried.Body.String())
			}
			attempt := apitest.DecodeBody[model.MessageDelivery](t, retried)
			var mode string
			if err := rig.Database.Pool.QueryRow(ctx, `
				select delivery from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3`, post, want, attempt.Attempt).Scan(&mode); err != nil || mode != "btw" {
				t.Errorf("the Retry's attempt at %s has mode %q (%v), want btw", want, mode, err)
			}
		})
	}
}

// TestAMessageRoutesPostMentionsItsTargetAlone: a post through the message route goes to its target,
// or to nobody where it has none, whichever sessions and roles its text or a text that it quotes
// names, and an edit there gives it no mention. A person's reply that quotes such a text and names no
// target, and a Retry, go to the target. No other session and no role receives a send or a copy of
// any of them, and the text still names its people.
//
// Production change that fails it: a message route that takes the parties its text names, as a
// comment route does.
func TestAMessageRoutesPostMentionsItsTargetAlone(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	const target = "session:" + apitest.DirectSession
	const named = "Ask [beta](dispatch://agent/" + apitest.StrangerSession + ") and [the owner](dispatch://role/" + apitest.DirectRole + ")."
	requireWokenOf := func(t *testing.T, post, want string) {
		t.Helper()
		if want != "" {
			testserver.AwaitIntentsSettled(t, rig.Database, post)
		}
		apitest.AwaitPublished(t, rig.Database, post)
		var woken []string
		for _, request := range rig.Listened.Since(0) {
			if request.Path == "/v1/messages/send" && strings.HasPrefix(request.IdempotencyKey, post) {
				woken = append(woken, "session:"+request.Session)
			}
		}
		for _, topic := range rig.Published.TopicsAbout(t, post) {
			if strings.HasPrefix(topic, contracts.AgentTopicPrefix) || strings.HasPrefix(topic, contracts.RoleTopicPrefix) {
				woken = append(woken, topic)
			}
		}
		slices.Sort(woken)
		if woken = slices.Compact(woken); !slices.Equal(woken, strings.Fields(want)) {
			t.Errorf("the post %s woke %q, want %q alone", post, woken, want)
		}
	}
	requirePartiesOf := func(t *testing.T, post, want string) {
		t.Helper()
		var mentions, attempts string
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			select coalesce((select string_agg(target, ' ' order by target) from comment_mentions where comment_id = $1), ''),
			       coalesce((select string_agg(distinct target, ' ') from comment_deliveries where comment_id = $1), '')`, post).Scan(&mentions, &attempts); err != nil {
			t.Fatalf("read the parties of %s: %v", post, err)
		}
		if mentions != want || attempts != want {
			t.Errorf("the post mentions %q and has attempts at %q, want %q alone", mentions, attempts, want)
		}
	}
	for _, row := range []struct{ name, target, edit string }{
		{"to a session, edited at v1", target, "/api/v1/messages/"},
		{"to a session, edited at v2", target, "/api/v2/messages/"},
		{"to nobody, edited at v1", "", "/api/v1/messages/"},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := map[string]any{"body": named}
			if row.target != "" {
				input["target"], input["delivery"] = row.target, "steer"
			}
			post := apitest.CreateIssueMessage(t, rig.Handler, rig.Issue, input, "alice")
			requirePartiesOf(t, post.ID, row.target)

			edited := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, row.edit+post.ID, map[string]any{
				"body": named + " And [gamma](dispatch://agent/" + apitest.DirectSession + "-gamma).",
			}, "alice")
			apitest.RequireTaken(t, "edit the message", edited, http.StatusOK)
			requirePartiesOf(t, post.ID, row.target)

			reply := apitest.CreateIssueMessage(t, rig.Handler, rig.Issue, map[string]any{
				"body": "> " + named + "\n\nIt is green now.", "in_reply_to": post.ID, "in_reply_to_block": "b1", "quote": "the owner",
			}, "alice")
			if got := core.DerefForTest(reply.Target); got != row.target {
				t.Errorf("a reply that names nobody has target %q, want %q", got, row.target)
			}
			requirePartiesOf(t, reply.ID, row.target)
			requireWokenOf(t, reply.ID, row.target)
			if row.target == "" {
				requireWokenOf(t, post.ID, "")
				return
			}
			retried := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/messages/"+post.ID+"/deliveries", map[string]any{"delivery": "btw"}, "alice")
			apitest.RequireTaken(t, "retry the message", retried, http.StatusCreated)
			requirePartiesOf(t, post.ID, row.target)
			requireWokenOf(t, post.ID, row.target)
		})
	}
}

func targetOf(t *testing.T, rig *testserver.DirectPostRig, post string) string {
	t.Helper()
	read := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/messages/"+post, nil, "alice")
	apitest.RequireTaken(t, "read "+post+" at the v2 message route", read, http.StatusOK)
	thread := apitest.DecodeBody[struct {
		model.Message
		Replies []model.Message `json:"replies"`
	}](t, read)
	for _, message := range append(thread.Replies, thread.Message) {
		if message.ID == post {
			return core.DerefForTest(message.Target)
		}
	}
	t.Fatalf("the thread of %s holds no such message: %s", post, read.Body.String())
	return ""
}

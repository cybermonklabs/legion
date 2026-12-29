package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAThreadsRecipientIsTheMentionItsFirstPostWasWrittenWith: a first post written to a session
// keeps it as the target of its message shape, of a person's reply that names nobody and of a
// Retry through the message route, and one written to nobody has none and nothing to retry there,
// after an edit by either build gives the post another mention. A reply keeps the session it was
// written to in the same way, whichever build wrote it, and one written to nobody, a session's answer
// among them, has none. A base post keeps its message's target, and a release-one post has no
// message. The comment's read marks the added mention alone with added_at, and says of the comment
// of a message alone that it moved; the edit's event carries neither member.
//
// Production change that fails it: a reader that counts the mentions the post holds now, or a
// comment read that leaves out moved.
func TestAThreadsRecipientIsTheMentionItsFirstPostWasWrittenWith(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newDirectPostRig(t)
	const written, added = "session:" + directSession, "session:" + strangerSession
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
		if _, err := rig.database.Pool.Exec(ctx, `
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
	releaseOneReply := func(t *testing.T, target *string) string {
		t.Helper()
		input := map[string]any{"body": "Can this ship?", "reply_to": base(t, nil)}
		if target != nil {
			input["mentions"], input["delivery"] = []map[string]any{{"target": *target}}, "steer"
		}
		return decodeMentionedComment(t, postMentionedComment(t, rig.handler, rig.issue, input)).ID
	}
	answer := func(t *testing.T, _ *string) string {
		t.Helper()
		answered := bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+base(t, new(written))+"/reply", map[string]any{
			"actor": map[string]any{"kind": "session", "id": directSession}, "attempt": 1, "body": "Can this ship?",
		})
		requireTaken(t, "answer the base's message", answered, http.StatusCreated)
		return decodeBody[model.Message](t, answered).ID
	}
	route := func(t *testing.T, target *string) string {
		t.Helper()
		input := map[string]any{"body": "Can this ship?"}
		if target != nil {
			input["target"], input["delivery"] = *target, "steer"
		}
		return createIssueMessage(t, rig.handler, rig.issue, input, "alice").ID
	}
	const edited = "Can this ship? [beta](dispatch://agent/" + strangerSession + ")"
	releaseOneEdit := func(t *testing.T, id string) {
		t.Helper()
		editMentionedComment(t, rig.handler, id, edited)
		var marked bool
		if err := rig.database.Pool.QueryRow(ctx, `
			select payload::text like '%added_at%' or payload ? 'moved'
			from events where type = 'comment.edited' and payload->>'id' = $1`, id).Scan(&marked); err != nil || marked {
			t.Fatalf("the edit's event carries added_at or moved: %v, %v; want an event without them", marked, err)
		}
	}
	baseEdit := func(t *testing.T, id string) {
		t.Helper()
		if _, err := rig.database.Pool.Exec(ctx, `
			with edit as (update comments set body = $2, edited_at = now() where id = $1 returning id, edited_at)
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id, added_at)
			select id, $3, 'steer', $4, edited_at from edit`, id, edited, added, strangerSession); err != nil {
			t.Fatalf("edit the comment as a base process does: %v", err)
		}
	}
	for _, row := range []struct {
		name  string
		write func(*testing.T, *string) string
		// target is whom the post is written to, and want whom its message goes to after the edit.
		target, want *string
		edit         func(*testing.T, string)
		reply        bool
		// alone marks a post with no message: one that release one wrote.
		alone bool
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
		{name: "a session's answer, edited on the base", write: answer, edit: baseEdit, reply: true, alone: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			want := deref(row.want)
			post := row.write(t, row.target)
			row.edit(t, post)

			var side *string
			err := rig.database.Pool.QueryRow(ctx, `select target from messages where id = $1`, post).Scan(&side)
			if row.alone != errors.Is(err, pgx.ErrNoRows) || err != nil && !row.alone || deref(side) != want && !row.alone {
				t.Errorf("the message's target = %q (%v), want %q", deref(side), err, want)
			}

			single := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+rig.issue+"/messages/"+post, nil, "alice")
			requireTaken(t, "read the post at its issue's message route", single, http.StatusOK)
			if got := deref(decodeBody[messageRead](t, single).Message.Target); got != want {
				t.Errorf("the issue's message route gives the target %q, want %q", got, want)
			}
			if got := targetOf(t, rig, post); got != want {
				t.Errorf("the v2 message route gives the target %q, want %q", got, want)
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
			read := decodeBody[commentRead](t, comment).Comment
			if read.Moved == row.alone {
				t.Errorf("the comment's read gives moved %v, want %v", read.Moved, !row.alone)
			}
			marks := map[string]bool{}
			for _, mention := range read.Mentions {
				marks[mention.Target] = mention.AddedAt != nil
			}
			if wantMentions := 1 + min(len(deref(row.target)), 1); len(marks) != wantMentions || !marks[added] || marks[written] {
				t.Errorf("the comment's mentions marked added = %v, want %d mentions with %s alone marked", marks, wantMentions, added)
			}

			if !row.reply {
				reply := createIssueMessage(t, rig.handler, rig.issue, map[string]any{"body": "It is green now.", "in_reply_to": post}, "alice")
				if got := deref(reply.Target); got != want || (want == "") != (len(reply.Deliveries) == 0) {
					t.Errorf("a person's reply that names nobody has target %q and %d attempts, want %q", got, len(reply.Deliveries), want)
				}
				if want == "" {
					editMentionedComment(t, rig.handler, reply.ID, edited)
					if got := targetOf(t, rig, reply.ID); got != "" {
						t.Errorf("a release-one reply written to nobody has target %q after an edit gave it a mention, want none", got)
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
			var mode string
			if err := rig.database.Pool.QueryRow(ctx, `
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
	rig := newDirectPostRig(t)
	const target = "session:" + directSession
	const named = "Ask [beta](dispatch://agent/" + strangerSession + ") and [the owner](dispatch://role/" + directRole + ")."
	requireWokenOf := func(t *testing.T, post, want string) {
		t.Helper()
		if want != "" {
			awaitIntentsSettled(t, rig.database, post)
		}
		awaitPublished(t, rig.database, post)
		var woken []string
		for _, request := range rig.listened.since(0) {
			if request.path == "/v1/messages/send" && strings.HasPrefix(request.idempotencyKey, post) {
				woken = append(woken, "session:"+request.session)
			}
		}
		for _, topic := range rig.published.topicsAbout(t, post) {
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
		if err := rig.database.Pool.QueryRow(context.Background(), `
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
			post := createIssueMessage(t, rig.handler, rig.issue, input, "alice")
			requirePartiesOf(t, post.ID, row.target)

			edited := dispatchRequest(t, rig.handler, http.MethodPatch, row.edit+post.ID, map[string]any{
				"body": named + " And [gamma](dispatch://agent/" + directSession + "-gamma).",
			}, "alice")
			requireTaken(t, "edit the message", edited, http.StatusOK)
			requirePartiesOf(t, post.ID, row.target)

			reply := createIssueMessage(t, rig.handler, rig.issue, map[string]any{
				"body": "> " + named + "\n\nIt is green now.", "in_reply_to": post.ID, "in_reply_to_block": "b1", "quote": "the owner",
			}, "alice")
			if got := deref(reply.Target); got != row.target {
				t.Errorf("a reply that names nobody has target %q, want %q", got, row.target)
			}
			requirePartiesOf(t, reply.ID, row.target)
			requireWokenOf(t, reply.ID, row.target)
			if row.target == "" {
				requireWokenOf(t, post.ID, "")
				return
			}
			retried := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+post.ID+"/deliveries", map[string]any{"delivery": "btw"}, "alice")
			requireTaken(t, "retry the message", retried, http.StatusCreated)
			requirePartiesOf(t, post.ID, row.target)
			requireWokenOf(t, post.ID, row.target)
		})
	}
}

// TestAMessageRoutesRetryOfARolePostGoesToTheRolesHolder: a base message to a role with no issue
// reads, once a session owns its conversation, that session as its target, and a Retry of it through
// the message route still goes to the role it was written to, so to whoever holds the role now.
//
// Production change that fails it: a Retry that goes by the target a read gives, which no mention
// of the post names.
func TestAMessageRoutesRetryOfARolePostGoesToTheRolesHolder(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	post := rig.carriedMessage(t, model.Actor{Kind: "user", ID: "alice"}, "role:"+directRole, strangerSession, "sent", directText("A post to the role"))
	if got, want := targetOf(t, rig, post), "session:"+strangerSession; got != want {
		t.Fatalf("the post reads target %q, want its owner %q", got, want)
	}
	retried := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+post+"/deliveries", map[string]any{"delivery": "btw"}, "alice")
	requireTaken(t, "retry the post through the message route", retried, http.StatusCreated)
	awaitIntentsSettled(t, rig.database, post)
	var target, session string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select target, coalesce(session_id, '') from comment_deliveries where comment_id = $1 and attempt = $2`,
		post, decodeBody[model.MessageDelivery](t, retried).Attempt).Scan(&target, &session); err != nil {
		t.Fatalf("read the Retry's attempt: %v", err)
	}
	if target != "role:"+directRole || session != directSession {
		t.Errorf("the Retry went to %s and reached %q, want role:%s and its holder %s", target, session, directRole, directSession)
	}
}

// targetOf is the target that post has in the thread GET /api/v2/messages/{id} answers, "" for none.
func targetOf(t *testing.T, rig *directPostRig, post string) string {
	t.Helper()
	read := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/messages/"+post, nil, "alice")
	requireTaken(t, "read "+post+" at the v2 message route", read, http.StatusOK)
	thread := decodeBody[struct {
		model.Message
		Replies []model.Message `json:"replies"`
	}](t, read)
	for _, message := range append(thread.Replies, thread.Message) {
		if message.ID == post {
			return deref(message.Target)
		}
	}
	t.Fatalf("the thread of %s holds no such message: %s", post, read.Body.String())
	return ""
}

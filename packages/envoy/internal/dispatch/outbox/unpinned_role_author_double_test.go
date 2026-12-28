package outbox

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func TestAnUnnamedRoleMentionPinnedToTheThreadAuthorShowsItTheCommentTwice(t *testing.T) {
	t.Parallel()
	const role = "mentioned-and-held-by-nobody-this-read-can-name"
	const author = "ses_wrote_the_thread_root"
	const claimant = "ses_claims_the_issue"
	ctx := poolguard.WithTransactionTracking(context.Background())
	target := "role:" + role
	route := target

	rig := newRoleRig(t)
	rig.silent(t, contracts.RoleTopicPrefix+role)
	wrote := rig.receiver(t, author)
	claims := rig.receiver(t, claimant)

	alice := model.Actor{Kind: "user", ID: "alice"}
	seedIssue(t, rig.database, "T-1", &route)
	claimIssue(t, rig.database, "T-1", model.Actor{Kind: "session", ID: claimant})
	rootID := seedComment(t, rig.database, "T-1", model.Actor{Kind: "session", ID: author}, "Who is on this?", nil)
	body := "@" + target + " are you there?"
	commentID := seedComment(t, rig.database, "T-1", alice, body, &rootID)
	comment := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{ID: commentID, IssueKey: new("T-1"), Body: body, ReplyTo: &rootID,
				Mentions: []model.Mention{{Target: target, Delivery: "steer"}}},
			SuppressRoute: true, SuppressedRoute: route, MentionsDecideRoutes: true,
		},
	})
	seedCreatedAttempt(t, rig.database, commentID, target, "steer")

	holding(t, rig.deps()).scan(ctx, unfenced{})

	eventKey := fmt.Sprintf("dispatch-%d", comment.ID)
	mentionKey := contracts.AgentSendDedupeKey(author, model.CommentMentionIdempotencyKey(commentID, target, "steer"))
	_, _, reached := eventState(t, rig.database, comment.ID)
	authorSubject := contracts.LegacyAgentSubject(author)
	if !slices.Contains(reached, authorSubject) {
		t.Fatalf("the comment reached %v, want %s among them: no mention of it names the thread root's author, so its copy goes in the pass that reads the event; held back for the unnamed mention it would wait out that attempt's lease (model.DeliveryClaimLapse = %v), which is what every unrelated session paid before this head",
			reached, authorSubject, model.DeliveryClaimLapse)
	}
	copies := wrote.receivedNow(t, rig.client)
	if len(copies) != 1 {
		t.Fatalf("%s was sent %+v in the pass that read event %d, want its author copy alone", author, copies, comment.ID)
	}
	if copies[0].DedupeKey == mentionKey {
		t.Fatalf("the thread author's copy is keyed %q, the key the mention of %s carries at that session, want the event's own key %q: a copy so keyed makes comment N reach this destination under a mention's key and comment N+1 under its own, which TestR17UnrelatedAuthorCopyOrder reads as an owner's events out of order",
			copies[0].DedupeKey, target, eventKey)
	}
	if copies[0].DedupeKey != eventKey {
		t.Fatalf("the thread author's copy is keyed %q, want the event's own key %q: a session no mention of the comment names is published to as if it had not been mentioned",
			copies[0].DedupeKey, eventKey)
	}

	claimantSubject := contracts.LegacyAgentSubject(claimant)
	if slices.Contains(reached, claimantSubject) {
		t.Fatalf("the comment reached %v, want %s not among them: that session claims the issue, so its copy waits for an attempt that names no session yet and whose role this read can name no holder for",
			reached, claimantSubject)
	}
	if got := claims.receivedNow(t, rig.client); len(got) != 0 {
		t.Fatalf("%s was sent %+v while the mention of %s was live and named no session, want nothing: the sender can pin that mention to the issue's claimant", claimant, got, target)
	}
	if at := publishedAt(t, rig.database, comment.ID); at != nil {
		t.Fatalf("published_at = %v while a live attempt of %s names no session and the copies the owner's own work names wait for it", at, target)
	}
	attempts, _ := nextAttempt(t, rig.database, comment.ID)
	if attempts != 0 {
		t.Fatalf("attempt_count = %d while those copies wait on an unpinned mention, want 0: a wait is no failure", attempts)
	}

	if _, err := rig.database.Pool.Exec(ctx, `
		update comment_deliveries set state = 'sent', session_id = coalesce(session_id, $2)
		where comment_id = $1 and target = $3
	`, commentID, author, target); err != nil {
		t.Fatalf("settle the mention of %s on %s: %v", target, author, err)
	}
	dueNow(t, rig.database, comment.ID)

	holding(t, rig.deps()).scan(ctx, unfenced{})

	if publishedAt(t, rig.database, comment.ID) == nil {
		attempts, failure, reached := eventState(t, rig.database, comment.ID)
		t.Fatalf("the comment was not published once the mention of %s settled: attempt_count %d, publish_error %v, reached %v",
			target, attempts, failure, reached)
	}
	copies = wrote.receivedNow(t, rig.client)
	if len(copies) != 1 || copies[0].DedupeKey != eventKey {
		t.Fatalf("%s was sent %+v once its mention settled, want the one author copy under %q: the mention's own send carries %q, which this copy does not claim, so that host is shown the comment twice",
			author, copies, eventKey, mentionKey)
	}
}

func TestAnUnnamedRoleMentionPinnedToAFollowerShowsItTheCommentTwice(t *testing.T) {
	t.Parallel()
	const role = "mentioned-and-held-by-nobody-this-read-can-name"
	const follower = "ses_follows_the_ask"
	const claimant = "ses_claims_the_issue"
	ctx := poolguard.WithTransactionTracking(context.Background())
	target := "role:" + role

	rig := newRoleRig(t)
	rig.silent(t, contracts.RoleTopicPrefix+role)
	follows := rig.receiver(t, follower)
	claims := rig.receiver(t, claimant)

	alice := model.Actor{Kind: "user", ID: "alice"}
	seedIssue(t, rig.database, "T-1", nil)
	claimIssue(t, rig.database, "T-1", model.Actor{Kind: "session", ID: claimant})
	askID := seedAsk(t, rig.database, "T-1", model.Actor{Kind: "session", ID: follower}, "Who is on this?")
	body := "@" + target + " are you there?"
	commentID := seedComment(t, rig.database, "T-1", alice, body, nil)
	comment := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{ID: commentID, IssueKey: new("T-1"), Body: body, AskID: &askID,
				Mentions: []model.Mention{{Target: target, Delivery: "steer"}}},
		},
	})
	seedCreatedAttempt(t, rig.database, commentID, target, "steer")

	holding(t, rig.deps()).scan(ctx, unfenced{})

	eventKey := fmt.Sprintf("dispatch-%d", comment.ID)
	mentionKey := contracts.AgentSendDedupeKey(follower, model.CommentMentionIdempotencyKey(commentID, target, "steer"))
	_, _, reached := eventState(t, rig.database, comment.ID)
	followerSubject := contracts.LegacyAgentSubject(follower)
	if !slices.Contains(reached, followerSubject) {
		t.Fatalf("the comment reached %v, want %s among them: no mention of it names the ask's follower, so its copy goes in the pass that reads the event; held back for the unnamed mention it would wait out that attempt's lease (model.DeliveryClaimLapse = %v), which is what every unrelated session paid before this head",
			reached, followerSubject, model.DeliveryClaimLapse)
	}
	copies := follows.receivedNow(t, rig.client)
	if len(copies) != 1 {
		t.Fatalf("%s was sent %+v in the pass that read event %d, want its follower copy alone", follower, copies, comment.ID)
	}
	if copies[0].DedupeKey == mentionKey {
		t.Fatalf("the follower's copy is keyed %q, the key the mention of %s carries at that session, want the event's own key %q: a copy so keyed makes comment N reach this destination under a mention's key and comment N+1 under its own, which TestR17UnrelatedAuthorCopyOrder reads as an owner's events out of order",
			copies[0].DedupeKey, target, eventKey)
	}
	if copies[0].DedupeKey != eventKey {
		t.Fatalf("the follower's copy is keyed %q, want the event's own key %q: a session no mention of the comment names is published to as if it had not been mentioned",
			copies[0].DedupeKey, eventKey)
	}

	claimantSubject := contracts.LegacyAgentSubject(claimant)
	if slices.Contains(reached, claimantSubject) {
		t.Fatalf("the comment reached %v, want %s not among them: that session claims the issue, so its copy waits for an attempt that names no session yet and whose role this read can name no holder for",
			reached, claimantSubject)
	}
	if got := claims.receivedNow(t, rig.client); len(got) != 0 {
		t.Fatalf("%s was sent %+v while the mention of %s was live and named no session, want nothing: the sender can pin that mention to the issue's claimant", claimant, got, target)
	}

	if _, err := rig.database.Pool.Exec(ctx, `
		update comment_deliveries set state = 'sent', session_id = coalesce(session_id, $2)
		where comment_id = $1 and target = $3
	`, commentID, follower, target); err != nil {
		t.Fatalf("settle the mention of %s on %s: %v", target, follower, err)
	}
	dueNow(t, rig.database, comment.ID)

	holding(t, rig.deps()).scan(ctx, unfenced{})

	if publishedAt(t, rig.database, comment.ID) == nil {
		attempts, failure, reached := eventState(t, rig.database, comment.ID)
		t.Fatalf("the comment was not published once the mention of %s settled: attempt_count %d, publish_error %v, reached %v",
			target, attempts, failure, reached)
	}
	copies = follows.receivedNow(t, rig.client)
	if len(copies) != 1 || copies[0].DedupeKey != eventKey {
		t.Fatalf("%s was sent %+v once its mention settled, want the one follower copy under %q: the mention's own send carries %q, which this copy does not claim, so that host is shown the comment twice",
			follower, copies, eventKey, mentionKey)
	}
}

func TestAnUnnamedRoleMentionPinnedToAPrimaryDocumentAuthorShowsItTheCommentTwice(t *testing.T) {
	t.Parallel()
	const role = "mentioned-and-held-by-nobody-this-read-can-name"
	const writer = "ses_wrote_the_spec"
	ctx := poolguard.WithTransactionTracking(context.Background())
	target := "role:" + role

	rig := newRoleRig(t)
	rig.silent(t, contracts.RoleTopicPrefix+role)
	wrote := rig.receiver(t, writer)

	alice := model.Actor{Kind: "user", ID: "alice"}
	seedIssue(t, rig.database, "T-1", nil)
	writerActor := model.Actor{Kind: "session", ID: writer}
	seedSpec(t, rig.database, "T-1", writerActor, []model.Actor{writerActor})
	body := "@" + target + " are you there?"
	commentID := seedComment(t, rig.database, "T-1", alice, body, nil)
	comment := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{ID: commentID, IssueKey: new("T-1"), Body: body,
				Mentions: []model.Mention{{Target: target, Delivery: "steer"}}},
		},
	})
	seedCreatedAttempt(t, rig.database, commentID, target, "steer")

	holding(t, rig.deps()).scan(ctx, unfenced{})

	eventKey := fmt.Sprintf("dispatch-%d", comment.ID)
	mentionKey := contracts.AgentSendDedupeKey(writer, model.CommentMentionIdempotencyKey(commentID, target, "steer"))
	_, _, reached := eventState(t, rig.database, comment.ID)
	writerSubject := contracts.LegacyAgentSubject(writer)
	if !slices.Contains(reached, writerSubject) {
		t.Fatalf("the comment reached %v, want %s among them: no mention of it names the session the issue's primary document credits, so its copy goes in the pass that reads the event; held back for the unnamed mention it would wait out that attempt's lease (model.DeliveryClaimLapse = %v), which is what every unrelated session paid before this head",
			reached, writerSubject, model.DeliveryClaimLapse)
	}
	copies := wrote.receivedNow(t, rig.client)
	if len(copies) != 1 {
		t.Fatalf("%s was sent %+v in the pass that read event %d, want its document author copy alone", writer, copies, comment.ID)
	}
	if copies[0].DedupeKey == mentionKey {
		t.Fatalf("the primary document author's copy is keyed %q, the key the mention of %s carries at that session, want the event's own key %q: a copy so keyed makes comment N reach this destination under a mention's key and comment N+1 under its own, which TestR17UnrelatedAuthorCopyOrder reads as an owner's events out of order",
			copies[0].DedupeKey, target, eventKey)
	}
	if copies[0].DedupeKey != eventKey {
		t.Fatalf("the primary document author's copy is keyed %q, want the event's own key %q: a session no mention of the comment names is published to as if it had not been mentioned",
			copies[0].DedupeKey, eventKey)
	}

	if _, err := rig.database.Pool.Exec(ctx, `
		update comment_deliveries set state = 'sent', session_id = coalesce(session_id, $2)
		where comment_id = $1 and target = $3
	`, commentID, writer, target); err != nil {
		t.Fatalf("settle the mention of %s on %s: %v", target, writer, err)
	}
	dueNow(t, rig.database, comment.ID)

	holding(t, rig.deps()).scan(ctx, unfenced{})

	if publishedAt(t, rig.database, comment.ID) == nil {
		attempts, failure, reached := eventState(t, rig.database, comment.ID)
		t.Fatalf("the comment was not published once the mention of %s settled: attempt_count %d, publish_error %v, reached %v",
			target, attempts, failure, reached)
	}
	copies = wrote.receivedNow(t, rig.client)
	if len(copies) != 1 || copies[0].DedupeKey != eventKey {
		t.Fatalf("%s was sent %+v once its mention settled, want the one document author copy under %q: the mention's own send carries %q, which this copy does not claim, so that host is shown the comment twice",
			writer, copies, eventKey, mentionKey)
	}
}

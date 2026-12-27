package outbox

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	copiedMention = "s-copied"
	copiedTarget  = "session:" + copiedMention
)

func (rig *compatibleRig) firstSend(t *testing.T, post, target string, event int64) contracts.DispatchCommentSend {
	t.Helper()
	return contracts.DispatchCommentSend{Attempt: 1, Mode: "steer", CommentID: post, Target: target, EventKey: envelopeKey(event)}
}

func TestACopyNamesEachSendThatMayHaveReachedASession(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		answers []string
		named   bool
	}{
		{"stored", []string{answersStored}, true},
		{"pending", []string{answersOutage}, true},
		{"refused", []string{answersModeRefused}, false},
		{"refused after a try whose result is not known", []string{answersMaybeStored, answersModeRefused}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCompatibleRig(t, map[string]string{compatibleClaimant: answersStored, copiedMention: row.answers[0]}, nil)
			comment := rig.mention(t, "s-copied, please read this.", nil, copiedTarget)
			created := eventOfPost(t, rig.database, "comment.created", comment)
			intent := requireCommittedIntents(t, rig.database, comment, 1)[0]
			rig.scanWithEachCopyRefused(t)
			for _, answer := range row.answers[1:] {
				rig.listener.answer(copiedMention, answer)
				dueIntent(t, rig.database, intent.ID)
				rig.dueEvent(t, created)
				rig.scanWithEachCopyRefused(t)
			}
			rig.dueEvent(t, created)
			rig.box.scan(testwait.Context(t), unfenced{})

			var want []contracts.DispatchCommentSend
			if row.named {
				want = append(want, rig.firstSend(t, comment, copiedTarget, created))
			}
			copied := rig.copyTo(t, compatibleClaimant, created)
			if sends, listed := copySends(t, copied); !listed || !slices.Equal(sends, want) {
				t.Errorf("the claimant's copy names %+v (listed %t), want %+v", sends, listed, want)
			}
			if copied.EventID != envelopeKey(created) || copied.DedupeKey != envelopeKey(created) {
				t.Errorf("the copy has event id %q and key %q, want the event's own on both", copied.EventID, copied.DedupeKey)
			}
		})
	}
}

func TestOnlyACopyOfAMarkedEventHasAList(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, form string
		listed     bool
	}{
		{"a comment with the comment form that mentions nobody", "comment", true},
		{"a comment from before the forms", "", false},
		{"a comment with the message form that mentions nobody", "message", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCompatibleRig(t, map[string]string{compatibleClaimant: answersStored}, nil)
			comment := rig.mention(t, "A comment for whoever works the issue.", nil)
			laterExec(t, rig.database, "the comment's key form", `update comments set send_key_form = nullif($2, '') where id = $1`, comment, row.form)
			created := eventOfPost(t, rig.database, "comment.created", comment)
			rig.scan(t)
			if sends, listed := copySends(t, rig.copyTo(t, compatibleClaimant, created)); listed != row.listed || len(sends) != 0 {
				t.Errorf("the copy names %+v (listed %t), want an empty list only where the event is marked (%t)", sends, listed, row.listed)
			}
			rig.published.mu.Lock()
			defer rig.published.mu.Unlock()
			for _, item := range rig.published.items {
				if item.EventID == envelopeKey(created) && item.Topic != contracts.LegacyAgentSubject(compatibleClaimant) {
					if _, listed := copySends(t, item); listed {
						t.Errorf("the frame on %s has a list, want one on a session's copy alone", item.Topic)
					}
				}
			}
		})
	}
}

func TestARolesCopyKeepsTheListOfItsFirstTry(t *testing.T) {
	t.Parallel()
	const holder = "s-holder"
	const role = "reviewer"
	rig := newCompatibleRig(t, map[string]string{holder: answersStored, copiedMention: answersOutage}, map[string]string{role: holder})
	laterExec(t, rig.database, "the issue's route", `update issues set route = $2 where key = $1`, relayIssue, "role:"+role)
	comment := rig.mention(t, "s-copied, please read this.", nil, copiedTarget)
	created := eventOfPost(t, rig.database, "comment.created", comment)
	intent := requireCommittedIntents(t, rig.database, comment, 1)[0]
	rig.scanWithEachCopyRefused(t)
	rig.listener.answer(copiedMention, answersModeRefused)
	dueIntent(t, rig.database, intent.ID)
	rig.dueEvent(t, created)
	rig.scanWithEachCopyRefused(t)
	rig.pass(t)
	rig.dueEvent(t, created)
	rig.box.scan(testwait.Context(t), unfenced{})

	want := []contracts.DispatchCommentSend{rig.firstSend(t, comment, copiedTarget, created)}
	if sends, listed := copySends(t, rig.copyTo(t, holder, created)); !listed || !slices.Equal(sends, want) {
		t.Errorf("the role's copy names %+v (listed %t), want its first list, %+v", sends, listed, want)
	}
	if sends, listed := copySends(t, rig.copyTo(t, compatibleClaimant, created)); !listed || len(sends) != 0 {
		t.Errorf("the claimant's copy names %+v (listed %t), want none: the mention was refused by then", sends, listed)
	}
}

func TestAMentionKeptForARoleStandsForNoSessionsCopy(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		marked, holds bool
		want          int
	}{
		{"a marked event, the role still unheld", true, false, 1},
		{"a marked event, the claimant holds the role now", true, true, 1},
		{"an event from before the marks", false, false, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			role := legionclaim.RoleToken("t", relayIssue, "reviewer")
			const follower = "s-follower"
			rig := newCompatibleRig(t, map[string]string{compatibleClaimant: answersStored, follower: answersStored}, nil)
			ask := seedAsk(t, rig.database, relayIssue, model.Actor{Kind: "user", ID: "alice"}, "Who reads this?")
			seedFollower(t, rig.database, ask, follower)
			comment := rig.mention(t, "the reviewer, please read this.", map[string]any{"ask_id": ask}, "role:"+role)
			if !row.marked {
				laterExec(t, rig.database, "a comment from before the forms", `update comments set send_key_form = null where id = $1`, comment)
			}
			created := eventOfPost(t, rig.database, "comment.created", comment)
			rig.scanWithEachCopyRefused(t)
			attempt := commentAttempt(t, rig.database, comment, "role:"+role, 1)
			if attempt.state != "queued" || attempt.sessionID != nil {
				t.Fatalf("the role mention's attempt reads %+v, want queued with no session", attempt)
			}
			if row.holds {
				rig.listener.moveRole(role, compatibleClaimant)
			}
			rig.dueEvent(t, created)
			rig.box.scan(testwait.Context(t), unfenced{})
			for _, session := range []string{compatibleClaimant, follower} {
				if got := countOfCopies(rig.listener.lanes.of(session), envelopeKey(created)); got != row.want {
					t.Errorf("%s was handed %d copies, want %d", session, got, row.want)
					continue
				}
				if row.want == 0 {
					continue
				}
				want := []contracts.DispatchCommentSend{rig.firstSend(t, comment, "role:"+role, created)}
				if sends, listed := copySends(t, rig.copyTo(t, session, created)); !listed || !slices.Equal(sends, want) {
					t.Errorf("%s's copy names %+v (listed %t), want the kept mention, %+v", session, sends, listed, want)
				}
			}
		})
	}
}

func TestAHeldCopyIsMarkedWhenItIsSent(t *testing.T) {
	t.Parallel()
	const role, holder = "reviewer", "s-holder"
	for _, row := range []struct {
		name                   string
		role, unmarked, listed bool
		unknown                bool
		recipient              string
	}{
		{name: "a session's, the refused send stored nothing", listed: true, recipient: copiedMention},
		{name: "a session's, an earlier try's result is not known", listed: true, unknown: true, recipient: copiedMention},
		{name: "a role's, the refused send stored nothing", role: true, listed: true, recipient: holder},
		{name: "a role's, an earlier try's result is not known", role: true, listed: true, unknown: true, recipient: holder},
		{name: "a session's, of an event from before the marks", unmarked: true, recipient: copiedMention},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCompatibleRig(t, map[string]string{copiedMention: answersModeRefused}, map[string]string{role: holder})
			comment := rig.mention(t, "s-copied, please read this.", nil, copiedTarget)
			if row.unmarked {
				laterExec(t, rig.database, "a comment from before the forms", `update comments set send_key_form = null where id = $1`, comment)
			}
			created := eventOfPost(t, rig.database, "comment.created", comment)
			rig.scanWithEachCopyRefused(t)
			laterExec(t, rig.database, "the attempt's earlier result",
				`update comment_deliveries set unknown_result = $2 where comment_id = $1`, comment, row.unknown)
			laterExec(t, rig.database, "the event, published", `update events set published_at = now() where id <= $1`, created)
			key := contracts.AgentSendDedupeKey(copiedMention, model.CommentMentionIdempotencyKey(comment, copiedTarget, "steer"))
			destination := contracts.LegacyAgentSubject(copiedMention)
			if row.role {
				destination, key = contracts.RoleTopicPrefix+role, contracts.RoleForwardDedupePrefix+key
			}
			laterExec(t, rig.database, "the copy that an older process held", `
				insert into comment_fallback_copies (comment_id, destination, event_id, session_id) values ($1, $2, $3, $4)
			`, comment, destination, created, copiedMention)
			if _, failed, _ := rig.box.publishFallbackCopies(testwait.Context(t), unfenced{}); failed {
				t.Fatal("the fallback pass failed")
			}
			var want []contracts.DispatchCommentSend
			if row.unknown {
				want = append(want, rig.firstSend(t, comment, copiedTarget, created))
			}
			copied := rig.copyTo(t, row.recipient, created)
			if sends, listed := copySends(t, copied); listed != row.listed || !slices.Equal(sends, want) {
				t.Errorf("the held copy names %+v (listed %t), want %+v (listed %t)", sends, listed, want, row.listed)
			}
			if copied.EventID != envelopeKey(created) || copied.DedupeKey != key {
				t.Errorf("the held copy has event id %q and key %q, want the event's id and main's key %q", copied.EventID, copied.DedupeKey, key)
			}
		})
	}
}

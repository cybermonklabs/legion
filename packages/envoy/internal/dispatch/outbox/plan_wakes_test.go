package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/session"
)

func seedIssuedWake(t *testing.T, rig *roleRig, issue, goalID, holder string, architect bool) model.Event {
	t.Helper()
	ctx := t.Context()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	itemID, wakeID := uuid.NewString(), uuid.NewString()
	const revision, reason = int64(1), "check_due"
	if _, err := tx.Exec(ctx, `
		insert into plan_owner_items (item_id, issue_key, block_id, title, state, holder_session, revision, updated_at, updated_by)
		values ($1, $2, $3, 'Wait for a result', 'open', $4, $5, now(), '{"kind":"user","id":"alice"}')
	`, itemID, issue, "wake-"+itemID, holder, revision); err != nil {
		t.Fatal(err)
	}
	event, err := rig.broker.Append(ctx, tx, model.Event{
		IssueKey: new(issue), Type: "goal.wake", Actor: model.Actor{Kind: "system", ID: "dispatch"},
		Payload: map[string]any{"goal_id": goalID, "issue": issue, "item_id": itemID, "revision": revision, "wake_id": wakeID, "reason": reason},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `
		insert into plan_goal_wakes (wake_id, goal_id, issue_key, item_id, revision, terminal, reason, due_at, event_id, holder_session, architect_route)
		values ($1, $2, $3, $4, $5, false, $6, now(), $7, $8, $9)
	`, wakeID, goalID, issue, itemID, revision, reason, event.ID, holder, architect); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return event
}

func requireWakeCopy(t *testing.T, rig *roleRig, holder string, event model.Event) contracts.Envelope {
	t.Helper()
	subject := "notifications.agent." + holder
	if got := storedCopies(t, rig.client, subject); got != 1 {
		t.Fatalf("%s stored %d messages, want one wake", subject, got)
	}
	message, err := rig.client.LastStoredMessage(t.Context(), subject)
	if err != nil {
		t.Fatal(err)
	}
	var envelope contracts.Envelope
	if err := json.Unmarshal(message.Data, &envelope); err != nil {
		t.Fatal(err)
	}
	var delivery struct {
		Type    string         `json:"type"`
		Payload map[string]any `json:"payload"`
	}
	if err := json.Unmarshal([]byte(envelope.Payload), &delivery); err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(event.Payload)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(delivery.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if delivery.Type != "goal.wake" || string(got) != string(want) || envelope.SourceEventID != fmt.Sprint(event.ID) {
		t.Fatalf("wake on %s = %s %s (source event %s), want goal.wake %s (source event %d)", subject, delivery.Type, got, envelope.SourceEventID, want, event.ID)
	}
	return envelope
}

func TestGoalWakeRoutesToOneDirectSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, holder, want string
		gone               bool
	}{
		{name: "named_item_holder", holder: "item-holder", want: "item-holder"},
		{name: "unresponsive_item_holder", holder: "unresponsive-holder", want: "unresponsive-holder"},
		{name: "no_item_holder", want: "current-goal-holder"},
		{name: "gone_item_holder", holder: "gone-holder", gone: true, want: "current-goal-holder"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newRoleRig(t)
			const issue = "TT-1"
			seedIssue(t, rig.database, issue, new("session:ordinary-route"))
			seedDeliveryGoal(t, rig.database, firstGoalID, issue, "session", new("former-goal-holder"), nil)
			wake := seedIssuedWake(t, rig, issue, firstGoalID, tc.holder, false)
			if _, err := rig.database.Pool.Exec(t.Context(), `
				update dispatch_goals set holder_session = 'current-goal-holder' where goal_id = $1
			`, firstGoalID); err != nil {
				t.Fatal(err)
			}
			if _, err := rig.database.Pool.Exec(t.Context(), `
				update plan_owner_items set holder_session = 'different-item-holder' where issue_key = $1
			`, issue); err != nil {
				t.Fatal(err)
			}
			deps := rig.deps()
			deps.WakeSessionGone = func(_ context.Context, holder string) (bool, error) {
				if holder == "" || holder != tc.holder {
					return false, fmt.Errorf("expected the issued item holder %q, queried %q", tc.holder, holder)
				}
				return tc.gone, nil
			}
			outbox := holding(t, deps)
			outbox.scan(t.Context(), unfenced{})

			requireGoalDestinations(t, rig.database, wake, "notifications.agent."+tc.want)
			requireWakeCopy(t, rig, tc.want, wake)
			if got := storedCopies(t, rig.client, "notifications.>"); got != 1 {
				t.Errorf("JetStream holds %d messages, want only the wake for %s", got, tc.want)
			}
		})
	}
}

func TestGoalWakeRetriesUnreadableItemHolderWithoutPublishing(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const issue, holder, follower = "TT-1", "item-holder", "issue-follower"
	seedIssue(t, rig.database, issue, new("session:ordinary-route"))
	seedDeliveryGoal(t, rig.database, firstGoalID, issue, "session", new("goal-holder"), nil)
	person := model.Actor{Kind: "user", ID: "alice"}
	root := seedThreadComment(t, rig.database, issue, "", person, nil)
	chooseThread(t, rig.database, root, follower, true)
	control := appendIssueCommentEvent(t, rig.database, rig.broker, issue, "comment.created", person,
		model.Comment{ID: seedThreadComment(t, rig.database, issue, "", person, &root), ReplyTo: &root})
	wake := seedIssuedWake(t, rig, issue, firstGoalID, holder, false)
	lookupErr := errors.New("the Envoy session registry did not answer")
	deps := rig.deps()
	deps.WakeSessionGone = func(_ context.Context, id string) (bool, error) {
		if id != holder {
			return false, fmt.Errorf("expected lookup of %s, got %s", holder, id)
		}
		return false, lookupErr
	}
	outbox := holding(t, deps)
	outbox.scan(t.Context(), unfenced{})

	const legacyIssue = "notifications.dispatch.issue.TT-1.comment.created"
	const projectIssue = "notifications.dispatch.issue.TT.TT-1.comment.created"
	const followerTopic = "notifications.agent." + follower
	requireGoalDestinations(t, rig.database, control, legacyIssue, projectIssue, followerTopic,
		"notifications.agent.ordinary-route", "notifications.agent.goal-holder")
	if got := storedCopies(t, rig.client, "notifications.dispatch.issue.>"); got != 2 {
		t.Errorf("issue topics hold %d messages, want only the two forms of the ordinary comment", got)
	}
	if got := storedCopies(t, rig.client, followerTopic); got != 1 {
		t.Errorf("the follower's topic holds %d messages, want only the ordinary comment", got)
	}
	row := readEventRow(t, rig.database, wake.ID)
	_, failure, _ := eventState(t, rig.database, wake.ID)
	if row.publishedAt != nil || row.attempts != 1 || row.nextAttempt == nil || len(row.destinations) != 0 ||
		!strings.Contains(publishFailure(failure), "the Envoy session registry did not answer") {
		t.Fatalf("unreadable holder settled as %+v, failure = %s; want one backed-off attempt without a send", row, publishFailure(failure))
	}
	if got := storedCopies(t, rig.client, "notifications.>"); got != 5 {
		t.Fatalf("JetStream holds %d messages after failed lookup, want only the five ordinary comment copies", got)
	}

	lookupErr = nil
	makeDue(t, rig.database, wake)
	outbox.scan(t.Context(), unfenced{})

	requireGoalDestinations(t, rig.database, wake, "notifications.agent."+holder)
	requireWakeCopy(t, rig, holder, wake)
	if got := storedCopies(t, rig.client, "notifications.>"); got != 6 {
		t.Errorf("JetStream holds %d messages after retry, want the ordinary comment copies and the item holder's wake", got)
	}
}

func TestGoalWakeRetryKeepsTheFirstRecipientWhenSettlementFails(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const issue, oldHolder = "TT-1", "former-goal-holder"
	seedIssue(t, rig.database, issue, nil)
	seedDeliveryGoal(t, rig.database, firstGoalID, issue, "session", new(oldHolder), nil)
	wake := seedIssuedWake(t, rig, issue, firstGoalID, "", false)
	// NATS can store the wake before Dispatch records that it did. Refuse that record only.
	if _, err := rig.database.Pool.Exec(t.Context(), fmt.Sprintf(`
		alter table events add constraint refuse_wake_settlement check (id <> %d or published_at is null)
	`, wake.ID)); err != nil {
		t.Fatal(err)
	}
	first := holding(t, rig.deps())
	if _, err := scanBatch(t.Context(), first.deps, unfenced{}, first.instance); err == nil || !strings.Contains(err.Error(), "refuse_wake_settlement") {
		t.Fatalf("first scan: %v; want the settlement write to fail", err)
	}
	before := requireWakeCopy(t, rig, oldHolder, wake)
	if row := readEventRow(t, rig.database, wake.ID); row.publishedAt != nil || len(row.destinations) != 0 {
		t.Fatalf("first scan settled the wake despite the fault: %+v", row)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `alter table events drop constraint refuse_wake_settlement`); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update dispatch_goals set holder_session = 'current-goal-holder' where goal_id = $1
	`, firstGoalID); err != nil {
		t.Fatal(err)
	}

	holding(t, rig.deps()).scan(t.Context(), unfenced{})

	requireGoalDestinations(t, rig.database, wake, "notifications.agent."+oldHolder)
	after := requireWakeCopy(t, rig, oldHolder, wake)
	if before.EventID != after.EventID || before.DedupeKey == "" || before.DedupeKey != after.DedupeKey {
		t.Errorf("wake retry changed the event's delivery identity: (%q, %q) to (%q, %q)", before.EventID, before.DedupeKey, after.EventID, after.DedupeKey)
	}
	if got := storedCopies(t, rig.client, "notifications.>"); got != 1 {
		t.Errorf("JetStream holds %d messages after retry, want only the wake for the first recipient", got)
	}
}

func TestGoalWakeCannotUseAnIssuedRouteOfAnotherIssue(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const issue = "TT-1"
	seedIssue(t, rig.database, issue, new("session:ordinary-route"))
	seedDeliveryGoal(t, rig.database, firstGoalID, issue, "architect_role", nil, nil)
	rig.claim(t, "legion-tt-tt-1-architect", "issue-architect", session.SessionEntry{SelfSubscribed: true})
	wake := seedIssuedWake(t, rig, issue, firstGoalID, "", true)
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('TT-2', 'TT', 2, 'Another issue', '{"kind":"user","id":"alice"}', 'U')
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `update plan_goal_wakes set issue_key = 'TT-2' where event_id = $1`, wake.ID); err != nil {
		t.Fatal(err)
	}

	holding(t, rig.deps()).scan(t.Context(), unfenced{})

	if row := readEventRow(t, rig.database, wake.ID); row.publishedAt != nil || row.nextAttempt == nil || len(row.destinations) != 0 {
		t.Errorf("a wake linked to another issue settled as %+v, want a retry and no destination", row)
	}
	if got := storedCopies(t, rig.client, "notifications.>"); got != 0 {
		t.Errorf("a wake linked to another issue stored %d messages, want none", got)
	}
}

func TestGoalWakeArchitectRetryFollowsTheRole(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const issue, role = "TT-1", "legion-tt-tt-1-architect"
	seedIssue(t, rig.database, issue, new("session:ordinary-route"))
	seedDeliveryGoal(t, rig.database, firstGoalID, issue, "architect_role", nil, nil)
	rig.claimRegisteredAt(t, role, "former-architect", session.LiveWindow+time.Minute)
	rig.silent(t, "notifications.role.>")
	wake := seedIssuedWake(t, rig, issue, firstGoalID, "item-holder", true)
	outbox := holding(t, rig.deps())
	outbox.scan(t.Context(), unfenced{})

	if row := readEventRow(t, rig.database, wake.ID); row.publishedAt != nil || row.nextAttempt == nil {
		t.Fatalf("unresponsive architect settled as %+v, want a pending role delivery", row)
	}
	if got := storedCopies(t, rig.client, "notifications.>"); got != 0 {
		t.Fatalf("unresponsive architect's wake stored %d messages, want none", got)
	}

	rig.claim(t, role, "current-architect", session.SessionEntry{SelfSubscribed: true})
	makeDue(t, rig.database, wake)
	outbox.scan(t.Context(), unfenced{})

	requireGoalDestinations(t, rig.database, wake, "notifications.role."+role)
	requireWakeCopy(t, rig, "current-architect", wake)
	if got := storedCopies(t, rig.client, "notifications.>"); got != 1 {
		t.Errorf("JetStream holds %d messages after the claim moved, want only the current architect's wake", got)
	}
}

func TestGoalWakeRoleExpiryDoesNotDiscloseTheDelivery(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const issue, role, ordinaryRole = "TT-1", "legion-tt-tt-1-architect", "ordinary-expiry"
	ordinary := rig.routedEvent(t, issue, ordinaryRole, model.Actor{Kind: "user", ID: "alice"})
	seedDeliveryGoal(t, rig.database, firstGoalID, issue, "architect_role", nil, nil)
	wake := seedIssuedWake(t, rig, issue, firstGoalID, "item-holder", true)
	outbox := holding(t, rig.deps())
	outbox.scan(t.Context(), unfenced{})
	requireGoalDestinations(t, rig.database, wake, "notifications.role."+role)
	kept := keptCopies(t, rig.client, role)
	if len(kept) != 1 || kept[0].SourceEventID != fmt.Sprint(wake.ID) {
		t.Fatalf("role kept %v, want the wake %d", kept, wake.ID)
	}
	expireUpTo(t, rig, outbox, unfenced{}, role, wake.ID, maxRoleKeeps)
	expireUpTo(t, rig, outbox, unfenced{}, ordinaryRole, ordinary.ID, maxRoleKeeps)
	outbox.scan(t.Context(), unfenced{})

	rows := expiryRows(t, rig.database, wake.ID, role)
	if len(rows) != maxRoleKeeps || rows[maxRoleKeeps-1].outcome == nil ||
		*rows[maxRoleKeeps-1].outcome != expiryUndelivered || !rows[maxRoleKeeps-1].settled {
		t.Errorf("wake expiry rows = %+v, want all %d attempts and the last settled as undelivered", rows, maxRoleKeeps)
	}
	records := undeliveredRecords(t, rig.database, issue)
	if len(records) != 1 || records[0].Payload.(model.RoleUndeliveredEventPayload).EventID != ordinary.ID {
		t.Errorf("public expiry receipts = %+v, want only the ordinary event %d", records, ordinary.ID)
	}
	var notes, ordinaryNotes int
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select count(*), count(*) filter (where event_id = $2)
		from outbox_role_undelivered_notes where issue_key = $1
	`, issue, ordinary.ID).Scan(&notes, &ordinaryNotes); err != nil {
		t.Fatal(err)
	}
	if notes != 1 || ordinaryNotes != 1 {
		t.Errorf("issue message notes = %d (%d ordinary), want exactly the ordinary note", notes, ordinaryNotes)
	}
	if got := storedCopies(t, rig.client, "notifications.dispatch.issue.TT-1.role.undelivered"); got != 1 {
		t.Errorf("issue topic holds %d expiry receipts, want only the ordinary one", got)
	}
}

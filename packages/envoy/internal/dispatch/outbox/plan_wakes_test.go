package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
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

func seedWakeTargetIssues(t *testing.T, rig *roleRig) {
	t.Helper()
	seedIssue(t, rig.database, "TT-1", nil)
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee, visibility) values
			('PRIVATE', 'Private', 'alice@example.com', 'private'),
			('PUBLIC', 'Public', 'alice@example.com', 'public');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('PRIVATE-1', 'PRIVATE', 1, 'Private wait target', '{"kind":"user","id":"alice"}', 'U'),
			('PUBLIC-1', 'PUBLIC', 1, 'Public wait target', '{"kind":"user","id":"alice"}', 'U'),
			('TT-2', 'TT', 2, 'Same-project wait target', '{"kind":"user","id":"alice"}', 'V');
		insert into people (email, member_kind) values ('alice@example.com', 'full'), ('bob@example.com', 'full');
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ('PRIVATE', 'person', 'alice@example.com', '{"kind":"user","id":"alice"}');
		insert into session_owners (session_id, login) values ('replacement-holder', 'alice@example.com');
	`); err != nil {
		t.Fatal(err)
	}
}

func seedTerminalWake(t *testing.T, rig *roleRig, holder, kind, target, reason string, architect bool) model.Event {
	t.Helper()
	event := seedIssuedWake(t, rig, "TT-1", firstGoalID, holder, architect)
	if _, err := rig.database.Pool.Exec(t.Context(), `
		with issued as (
			update plan_goal_wakes set terminal = true, wait_started_at = due_at, target_kind = $2, target_ref = $3, reason = $4
			where event_id = $1 returning event_id
		)
		update events set payload = payload - 'reason' where id in (select event_id from issued)
	`, event.ID, kind, target, reason); err != nil {
		t.Fatal(err)
	}
	event.Payload.(map[string]any)["reason"] = reason
	return event
}

func registerWakeRecipient(t *testing.T, rig *roleRig, id, principal string, projects ...string) {
	t.Helper()
	if err := rig.sessions.Put(id, session.SessionEntry{
		MachineID: "test-machine", SelfSubscribed: true, Principal: principal, Projects: projects,
		AdmissionToken: uuid.NewString(),
	}); err != nil {
		t.Fatal(err)
	}
}

func terminalWakeDeps(rig *roleRig) Deps {
	deps := rig.deps()
	deps.WakeRecipient = roles.NewBuckets(rig.client, roles.Windows{Now: roleRigNow}).WakeRecipient
	deps.ResolveWakeViewer = access.Resolve
	return deps
}

func TestTerminalGoalWakeWaitsForTheOutboxDatabaseGate(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const holder = "replacement-holder"
	seedWakeTargetIssues(t, rig)
	registerWakeRecipient(t, rig, holder, "person:alice@example.com", "TT", "PRIVATE")
	seedDeliveryGoal(t, rig.database, firstGoalID, "TT-1", "session", new(holder), nil)
	wake := seedTerminalWake(t, rig, holder, "issue", "PRIVATE-1", "issue_done", false)
	wake.Project = "TT"
	item := &batchEvent{pendingEvent: pendingEvent{event: wake, routing: routing{wake: goalWakeRoute{
		terminal: true, pinned: holder, reason: "issue_done", targetKind: "issue", targetRef: "PRIVATE-1",
	}}}}
	deps := terminalWakeDeps(rig)
	deps.lanes = newLanes(func() {})
	deps.ResolveWakeViewer = func(ctx context.Context, db store.Queryer, actor model.Actor) (model.Viewer, error) {
		if deps.lanes.statements.TryLock() {
			deps.lanes.unlock()
			return model.Viewer{}, errors.New("project access read ran outside the outbox database gate")
		}
		return access.Resolve(ctx, db, actor)
	}
	waiting := make(chan struct{}, 1)
	deps.lanes.afterGateWait = notify(waiting)
	ctx := poolguard.WithTransactionTracking(testwait.Context(t))
	deps.lanes.lock()
	tx, err := deps.Store.Pool.Begin(ctx)
	if err != nil {
		deps.lanes.unlock()
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() {
		_ = tx.Rollback(context.Background())
		deps.lanes.unlock()
	})
	defer release()
	authorized := make(chan error, 1)
	go func() { authorized <- authorizeTerminalGoalWake(ctx, deps, item, &destination{id: holder}) }()
	select {
	case err := <-authorized:
		t.Fatalf("terminal wake authorization returned before the database gate opened: %v", err)
	case <-waiting:
		release()
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := testwait.Receive(t, "terminal wake authorization", authorized); err != nil {
		t.Fatalf("authorized wake failed after the database gate opened: %v", err)
	}
}

func TestTerminalGoalWakeChecksActualRecipient(t *testing.T) {
	t.Parallel()
	const original, replacement = "original-holder", "replacement-holder"
	t.Run("direct_replacement", func(t *testing.T) {
		t.Parallel()
		rig := newRoleRig(t)
		seedWakeTargetIssues(t, rig)
		registerWakeRecipient(t, rig, original, "person:alice@example.com", "TT", "PRIVATE")
		registerWakeRecipient(t, rig, replacement, "person:bob@example.com", "TT", "PRIVATE")
		seedDeliveryGoal(t, rig.database, firstGoalID, "TT-1", "session", new(original), nil)
		wake := seedTerminalWake(t, rig, "", "issue", "PRIVATE-1", "issue_done", false)
		if _, err := rig.database.Pool.Exec(t.Context(), `
			update dispatch_goals set holder_session = $2 where goal_id = $1
		`, firstGoalID, replacement); err != nil {
			t.Fatal(err)
		}
		outbox := holding(t, terminalWakeDeps(rig))
		outbox.scan(t.Context(), unfenced{})
		if copies := storedCopies(t, rig.client, "notifications.>"); copies != 0 {
			t.Fatalf("unauthorized direct replacement left %d stored copies of the private wake, want none", copies)
		}
		var pinned *string
		if err := rig.database.Pool.QueryRow(t.Context(), `select delivery_session from plan_goal_wakes where event_id = $1`,
			wake.ID).Scan(&pinned); err != nil || pinned != nil {
			t.Fatalf("a denied recipient was pinned: %v (read error: %v)", pinned, err)
		}

		if _, err := rig.database.Pool.Exec(t.Context(), `
			insert into project_access (project_key, principal_kind, principal, added_by)
			values ('PRIVATE', 'person', 'bob@example.com', '{"kind":"user","id":"alice"}')
		`); err != nil {
			t.Fatal(err)
		}
		makeDue(t, rig.database, wake)
		if _, err := rig.database.Pool.Exec(t.Context(), fmt.Sprintf(`
			alter table events add constraint refuse_terminal_wake_settlement check (id <> %d or published_at is null)
		`, wake.ID)); err != nil {
			t.Fatal(err)
		}
		if _, err := scanBatch(t.Context(), outbox.deps, unfenced{}, outbox.instance); err == nil || !strings.Contains(err.Error(), "refuse_terminal_wake_settlement") {
			t.Fatalf("authorized send: %v; want the settlement write to fail", err)
		}
		before := requireWakeCopy(t, rig, replacement, wake)
		if _, err := rig.database.Pool.Exec(t.Context(), `alter table events drop constraint refuse_terminal_wake_settlement`); err != nil {
			t.Fatal(err)
		}
		outbox.scan(t.Context(), unfenced{})
		requireGoalDestinations(t, rig.database, wake, "notifications.agent."+replacement)
		after := requireWakeCopy(t, rig, replacement, wake)
		if before.EventID != after.EventID || before.DedupeKey == "" || before.DedupeKey != after.DedupeKey {
			t.Fatalf("terminal wake retry changed identity from (%q, %q) to (%q, %q)", before.EventID, before.DedupeKey, after.EventID, after.DedupeKey)
		}
		if after.Topic != "notifications.dispatch.issue.TT.TT-1.goal.wake" {
			t.Fatalf("terminal copy names %q, want its source event topic rather than a replayable agent topic", after.Topic)
		}
		if copies := storedCopies(t, rig.client, "notifications.>"); copies != 1 {
			t.Fatalf("direct retry stored %d copies, want only the newly authorized recipient's copy", copies)
		}
	})
	t.Run("architect_handoff", func(t *testing.T) {
		t.Parallel()
		rig := newRoleRig(t)
		seedWakeTargetIssues(t, rig)
		const role = "legion-tt-tt-1-architect"
		seedDeliveryGoal(t, rig.database, firstGoalID, "TT-1", "architect_role", nil, nil)
		wake := seedTerminalWake(t, rig, original, "issue", "PRIVATE-1", "issue_done", true)
		outbox := holding(t, terminalWakeDeps(rig))
		outbox.scan(t.Context(), unfenced{})
		if copies := keptCopies(t, rig.client, role); len(copies) != 0 {
			t.Fatalf("an unclaimed role stored %d private wakes for an unknown next holder, want none", len(copies))
		}

		rig.claim(t, role, replacement, session.SessionEntry{
			SelfSubscribed: true, Principal: "person:bob@example.com", Projects: []string{"TT"},
			AdmissionToken: uuid.NewString(),
		})
		makeDue(t, rig.database, wake)
		outbox.scan(t.Context(), unfenced{})
		if copies := storedCopies(t, rig.client, "notifications.>"); copies != 0 {
			t.Fatalf("unauthorized architect left %d stored copies of the private wake, want none", copies)
		}

		rig.claim(t, role, original, session.SessionEntry{
			SelfSubscribed: true, Principal: "person:alice@example.com", Projects: []string{"TT", "PRIVATE"},
			AdmissionToken: uuid.NewString(),
		})
		makeDue(t, rig.database, wake)
		outbox.scan(t.Context(), unfenced{})
		requireGoalDestinations(t, rig.database, wake, "notifications.role."+role)
		copy := requireWakeCopy(t, rig, original, wake)
		if copy.Topic != "notifications.dispatch.issue.TT.TT-1.goal.wake" {
			t.Fatalf("terminal forward names %q, want its source event topic rather than a replayable role topic", copy.Topic)
		}
		if copies := storedCopies(t, rig.client, "notifications.>"); copies != 1 {
			t.Fatalf("architect retry stored %d copies, want only the authorized holder's copy", copies)
		}
	})
	t.Run("public_same_project_and_time", func(t *testing.T) {
		t.Parallel()
		rig := newRoleRig(t)
		seedWakeTargetIssues(t, rig)
		if _, err := rig.database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'TT'`); err != nil {
			t.Fatal(err)
		}
		const role = "legion-tt-tt-1-architect"
		seedDeliveryGoal(t, rig.database, firstGoalID, "TT-1", "architect_role", nil, nil)
		public := seedTerminalWake(t, rig, "", "issue", "PUBLIC-1", "issue_done", true)
		same := seedTerminalWake(t, rig, "", "issue", "TT-2", "issue_done", true)
		timed := seedIssuedWake(t, rig, "TT-1", firstGoalID, "", true)
		outbox := holding(t, terminalWakeDeps(rig))
		outbox.scan(t.Context(), unfenced{})
		copies := keptCopies(t, rig.client, role)
		if len(copies) != 2 || copies[0].SourceEventID != fmt.Sprint(same.ID) || copies[1].SourceEventID != fmt.Sprint(timed.ID) {
			t.Fatalf("unclaimed architect kept %+v, want only same-project wake %d and time wake %d", copies, same.ID, timed.ID)
		}
		for i, want := range []string{"issue_done", "check_due"} {
			var delivery struct {
				Payload model.GoalWake `json:"payload"`
			}
			if err := json.Unmarshal([]byte(copies[i].Payload), &delivery); err != nil || delivery.Payload.Reason != want {
				t.Fatalf("kept wake %s reason = %q, error %v; want %q", copies[i].SourceEventID, delivery.Payload.Reason, err, want)
			}
		}
		if _, err := rig.database.Pool.Exec(t.Context(), `
			update people set member_kind = 'restricted' where email = 'bob@example.com';
			insert into project_access (project_key, principal_kind, principal, added_by)
			values ('TT', 'person', 'bob@example.com', '{"kind":"user","id":"alice"}');
		`); err != nil {
			t.Fatal(err)
		}
		rig.claim(t, role, replacement, session.SessionEntry{
			SelfSubscribed: true, Principal: "person:bob@example.com", Projects: []string{"TT"},
			AdmissionToken: uuid.NewString(),
		})
		makeDue(t, rig.database, public)
		outbox.scan(t.Context(), unfenced{})
		if row := readEventRow(t, rig.database, public.ID); row.publishedAt != nil || len(row.destinations) != 0 {
			t.Fatalf("restricted architect received a wake for a public project outside its access: %+v", row)
		}
		if _, err := rig.database.Pool.Exec(t.Context(), `
			update people set member_kind = 'full' where email = 'bob@example.com';
		`); err != nil {
			t.Fatal(err)
		}
		makeDue(t, rig.database, public)
		outbox.scan(t.Context(), unfenced{})
		for _, wake := range []model.Event{public, same, timed} {
			requireGoalDestinations(t, rig.database, wake, "notifications.role."+role)
		}
		requireWakeCopy(t, rig, replacement, public)
		if copies := storedCopies(t, rig.client, "notifications.agent."+replacement); copies != 1 {
			t.Fatalf("architect stored %d agent copies, want one public-target wake after the claim", copies)
		}
	})
	t.Run("pull_request_attributed_project", func(t *testing.T) {
		t.Parallel()
		rig := newRoleRig(t)
		seedWakeTargetIssues(t, rig)
		if _, err := rig.database.Pool.Exec(t.Context(), `
			update projects set default_repo = 'acme/widget' where key = 'TT';
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, attribution_complete)
			values
				('Acme/Widget', 1, repeat('a', 40), 'one', 'main', 'merged', 'PRIVATE-1', 'title', true),
				('Acme/Widget', 2, repeat('b', 40), 'two', 'main', 'merged', null, 'none', true);
		`); err != nil {
			t.Fatal(err)
		}
		registerWakeRecipient(t, rig, replacement, "person:bob@example.com", "TT")
		seedDeliveryGoal(t, rig.database, firstGoalID, "TT-1", "session", new(replacement), nil)
		attributed := seedTerminalWake(t, rig, "", "pull_request", "acme/widget#1", "pr_merged", false)
		unattributed := seedTerminalWake(t, rig, "", "pull_request", "acme/widget#2", "pr_merged", false)
		outbox := holding(t, terminalWakeDeps(rig))
		outbox.scan(t.Context(), unfenced{})
		if copies := storedCopies(t, rig.client, "notifications.>"); copies != 0 {
			t.Fatalf("the waiter project's default repository authorized %d PR wakes, want none", copies)
		}

		registerWakeRecipient(t, rig, original, "person:alice@example.com", "TT", "PRIVATE")
		if _, err := rig.database.Pool.Exec(t.Context(), `
			update dispatch_goals set holder_session = $2 where goal_id = $1
		`, firstGoalID, original); err != nil {
			t.Fatal(err)
		}
		makeDue(t, rig.database, attributed, unattributed)
		outbox.scan(t.Context(), unfenced{})
		requireWakeCopy(t, rig, original, attributed)
		if row := readEventRow(t, rig.database, unattributed.ID); row.publishedAt != nil || len(row.destinations) != 0 {
			t.Fatalf("unattributed PR wake settled as %+v, want no recipient until its project is proven", row)
		}
	})
	t.Run("ask_on_private_document", func(t *testing.T) {
		t.Parallel()
		rig := newRoleRig(t)
		seedWakeTargetIssues(t, rig)
		var ask string
		if err := rig.database.Pool.QueryRow(t.Context(), `
			with document as (
				insert into artifacts (project_key, slug, name, kind, created_by)
				values ('PRIVATE', 'waits-md', 'waits.md', 'doc', '{"kind":"user","id":"alice"}')
				returning id
			)
			insert into asks (artifact_id, author, question)
			select id, '{"kind":"user","id":"alice"}', 'Proceed?' from document returning id::text
		`).Scan(&ask); err != nil {
			t.Fatal(err)
		}
		registerWakeRecipient(t, rig, replacement, "person:bob@example.com", "TT")
		seedDeliveryGoal(t, rig.database, firstGoalID, "TT-1", "session", new(replacement), nil)
		wake := seedTerminalWake(t, rig, "", "ask", ask, "ask_answered", false)
		outbox := holding(t, terminalWakeDeps(rig))
		outbox.scan(t.Context(), unfenced{})
		if copies := storedCopies(t, rig.client, "notifications.>"); copies != 0 {
			t.Fatalf("private document ask stored %d copies for an unauthorized recipient", copies)
		}

		registerWakeRecipient(t, rig, replacement, "person:alice@example.com", "TT", "PRIVATE")
		makeDue(t, rig.database, wake)
		outbox.scan(t.Context(), unfenced{})
		requireWakeCopy(t, rig, replacement, wake)
	})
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

func TestGoalWakeKeepsOrderAfterAnUnreadableHolder(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const issue, holder = "TT-1", "item-holder"
	seedIssue(t, rig.database, issue, nil)
	seedDeliveryGoal(t, rig.database, firstGoalID, issue, "session", new(holder), nil)
	first := seedIssuedWake(t, rig, issue, firstGoalID, holder, false)
	second := seedIssuedWake(t, rig, issue, firstGoalID, holder, false)
	appendEvents(t, rig.database, rig.broker, model.Event{
		IssueKey: new(issue), Type: "issue.updated", Actor: model.Actor{Kind: "system", ID: "dispatch"},
		Payload: map[string]any{"key": issue},
	})
	deps := rig.deps()
	lookups := 0
	deps.WakeSessionGone = func(_ context.Context, id string) (bool, error) {
		if id != holder {
			return false, fmt.Errorf("expected lookup of %s, got %s", holder, id)
		}
		lookups++
		if lookups == 1 {
			return false, errors.New("the Envoy session registry did not answer")
		}
		return false, nil
	}
	outbox := holding(t, deps)
	scan := func() {
		t.Helper()
		if _, err := scanBatch(t.Context(), outbox.deps, unfenced{}, outbox.instance); err != nil {
			t.Fatal(err)
		}
	}
	scan()
	_, failure, _ := eventState(t, rig.database, first.ID)
	if !strings.Contains(publishFailure(failure), "the Envoy session registry did not answer") {
		t.Fatalf("the first wake did not exercise the registry failure: %v", failure)
	}
	if publishedAt(t, rig.database, second.ID) != nil {
		t.Fatalf("wake %d published before earlier wake %d to the same holder", second.ID, first.ID)
	}
	for _, topic := range []string{contracts.LegacyDispatchIssueSubject(issue, "issue.updated"),
		contracts.DispatchIssueSubject("TT", issue, "issue.updated")} {
		if count := storedCopies(t, rig.client, topic); count != 1 {
			t.Errorf("an unknown wake recipient held the owner's topic %s: got %d copies, want one", topic, count)
		}
	}
	if _, err := rig.database.Pool.Exec(t.Context(),
		`update events set next_attempt_at = now() + interval '1 hour' where id = $1`, first.ID); err != nil {
		t.Fatal(err)
	}
	makeDue(t, rig.database, second)
	scan()
	if publishedAt(t, rig.database, second.ID) != nil {
		t.Fatalf("wake %d published while earlier wake %d was backed off", second.ID, first.ID)
	}
	makeDue(t, rig.database, first, second)
	scan()
	for _, event := range []model.Event{first, second} {
		requireGoalDestinations(t, rig.database, event, "notifications.agent."+holder)
	}
}

func TestGoalWakeDenialsDoNotDelayTimedWakeAtWindowLimit(t *testing.T) {
	t.Parallel()
	for _, denied := range []int{batchSize - 1, batchSize} {
		t.Run(fmt.Sprintf("%d_older_denials", denied), func(t *testing.T) {
			const issue, recipient = "TT-1", "waiting-recipient"
			rig := newRoleRig(t)
			seedWakeTargetIssues(t, rig)
			registerWakeRecipient(t, rig, recipient, "person:bob@example.com", "TT", "PRIVATE")
			seedDeliveryGoal(t, rig.database, firstGoalID, issue, "session", new(recipient), nil)
			for range denied {
				seedTerminalWake(t, rig, "", "issue", "PRIVATE-1", "issue_done", false)
			}
			deps := terminalWakeDeps(rig)
			deps.Logger = slog.New(slog.DiscardHandler)
			box := holding(t, deps)
			box.scan(t.Context(), unfenced{})
			var refused int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events
				where issue_key = $1 and type = 'goal.wake' and published_at is null
				and publish_error like '%does not see the wait target''s project%'`, issue).Scan(&refused); err != nil || refused != denied {
				t.Fatalf("Dispatch tried and denied %d of %d terminal wakes: %v", refused, denied, err)
			}
			if copies := storedCopies(t, rig.client, "notifications.agent."+recipient); copies != 0 {
				t.Fatalf("unauthorized recipient got %d terminal wakes", copies)
			}
			if _, err := rig.database.Pool.Exec(t.Context(), `update events set next_attempt_at = now() + interval '5 minutes'
				where issue_key = $1 and type = 'goal.wake' and published_at is null`, issue); err != nil {
				t.Fatal(err)
			}
			timed := seedIssuedWake(t, rig, issue, firstGoalID, "", false)
			box.scan(t.Context(), unfenced{})
			row := readEventRow(t, rig.database, timed.ID)
			if row.publishedAt == nil {
				t.Fatalf("due time wake %d was not sent behind %d old authorization denials (next attempt: %v)",
					timed.ID, refused, row.nextAttempt)
			}
			requireWakeCopy(t, rig, recipient, timed)
		})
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

package outbox

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/session"
)

const (
	firstGoalID  = "00000000-0000-4000-8000-000000000001"
	secondGoalID = "00000000-0000-4000-8000-000000000002"
)

func seedDeliveryGoal(t *testing.T, database *store.Store, id, issue, kind string, holder, endReason *string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into dispatch_goals
			(goal_id, issue_key, holder_kind, holder_session, started_by, started_at, ended_at, end_reason, open_item_ids)
		values ($1, $2, $3, $4, '{"kind":"user","id":"alice"}', now(),
			case when $5::text is not null then now() end, $5, '{}')
	`, id, issue, kind, holder, endReason); err != nil {
		t.Fatalf("seed goal %s: %v", id, err)
	}
}

func goalDeliveryEvent(issue, eventType, goalID string, fields map[string]any) model.Event {
	fields["goal_id"], fields["issue"], fields["at"] = goalID, issue, fixtureTime
	actor := model.Actor{Kind: "user", ID: "alice"}
	if eventType == "goal.ended" {
		actor = model.Actor{Kind: "system", ID: "dispatch"}
	}
	return model.Event{IssueKey: new(issue), Type: eventType, Actor: actor, Payload: fields}
}

func requireGoalDestinations(t *testing.T, database *store.Store, event model.Event, want ...string) {
	t.Helper()
	row := readEventRow(t, database, event.ID)
	got := slices.Sorted(slices.Values(row.destinations))
	if row.publishedAt == nil || !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		_, failure, _ := eventState(t, database, event.ID)
		t.Errorf("%s (event %d): published=%t, destinations=%v, error=%s; want exactly %v",
			event.Type, event.ID, row.publishedAt != nil, got, publishFailure(failure), want)
	}
}

func TestGoalLifecycleSendsOnlyToTheSessionsForEachEvent(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const issue = "TT-1"
	seedIssue(t, rig.database, issue, new("session:ordinary-route"))
	claimIssue(t, rig.database, issue, model.Actor{Kind: "session", ID: "claimant"})
	seedDeliveryGoal(t, rig.database, firstGoalID, issue, "session", new("moved-to"), new("items_complete"))
	seedDeliveryGoal(t, rig.database, secondGoalID, issue, "session", new("stopped-holder"), new("stopped"))
	seedDeliveryGoal(t, rig.database, "00000000-0000-4000-8000-000000000003", issue, "session", new("active-holder"), nil)
	startHolder := map[string]any{"kind": "session", "session_id": "initial-holder"}
	moveHolder := map[string]any{"kind": "session", "session_id": "moved-to"}
	events := appendEvents(t, rig.database, rig.broker,
		goalDeliveryEvent(issue, "goal.started", firstGoalID, map[string]any{
			"holder": startHolder, "objective": map[string]any{"title": "Finish the test issue", "spec": nil, "plan_link": nil},
		}),
		goalDeliveryEvent(issue, "goal.moved", firstGoalID, map[string]any{"from": startHolder, "to": moveHolder}),
		goalDeliveryEvent(issue, "goal.ended", firstGoalID, map[string]any{"end_reason": "items_complete", "open_item_ids": []string{}}),
		goalDeliveryEvent(issue, "goal.stopped", secondGoalID, map[string]any{
			"stopped_by": map[string]any{"kind": "user", "id": "alice"}, "open_item_ids": []string{},
		}),
	)

	holding(t, rig.deps()).scan(t.Context(), unfenced{})

	requireGoalDestinations(t, rig.database, events[0], "notifications.agent.initial-holder")
	requireGoalDestinations(t, rig.database, events[1], "notifications.agent.initial-holder", "notifications.agent.moved-to")
	requireGoalDestinations(t, rig.database, events[2], "notifications.agent.moved-to")
	requireGoalDestinations(t, rig.database, events[3], "notifications.agent.stopped-holder")
	for _, event := range events {
		event.Project = "TT"
		wire, err := envelope(event, "")
		if err != nil {
			t.Fatal(err)
		}
		if subjects := OwnerSubjects(event, wire); len(subjects) != 0 {
			t.Errorf("OwnerSubjects for %s = %v, want none", event.Type, subjects)
		}
	}
	for topic, want := range map[string]uint64{
		"notifications.dispatch.issue.>":     0,
		"notifications.agent.initial-holder": 2,
		"notifications.agent.moved-to":       2,
		"notifications.agent.stopped-holder": 1,
		"notifications.agent.>":              5,
	} {
		if got := storedCopies(t, rig.client, topic); got != want {
			t.Errorf("%s stored %d copies, want %d", topic, got, want)
		}
	}
}

func TestGoalMoveToArchitectSendsOnlyToFormerDirectSession(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const issue, role = "TT-1", "legion-tt-tt-1-architect"
	const formerTopic = "notifications.agent.former-direct"
	seedIssue(t, rig.database, issue, new("session:ordinary-route"))
	rig.claim(t, role, "current-architect", session.SessionEntry{SelfSubscribed: true})
	rig.silent(t, "notifications.role.>")
	received := subscribe(t, rig.conn, formerTopic)
	seedDeliveryGoal(t, rig.database, firstGoalID, issue, "architect_role", nil, nil)
	event := appendEvent(t, rig.database, rig.broker, goalDeliveryEvent(issue, "goal.moved", firstGoalID, map[string]any{
		"from": map[string]any{"kind": "session", "session_id": "former-direct"},
		"to":   map[string]any{"kind": "architect_role", "session_id": "current-architect"},
	}))

	holding(t, rig.deps()).scan(t.Context(), unfenced{})

	requireGoalDestinations(t, rig.database, event, formerTopic)
	if got := storedCopies(t, rig.client, formerTopic); got != 1 {
		t.Fatalf("%s stored %d copies, want one", formerTopic, got)
	}
	if got := storedCopies(t, rig.client, "notifications.agent.>"); got != 1 {
		t.Errorf("agent subjects stored %d copies, want only the former holder's copy", got)
	}
	if got := storedCopies(t, rig.client, "notifications.dispatch.issue.>"); got != 0 {
		t.Errorf("issue subjects stored %d copies, want none", got)
	}
	envelope, payload := eventPayload(t, received, formerTopic)
	want := map[string]any{
		"goal_id": firstGoalID,
		"issue":   issue,
		"at":      fixtureTime.Format(time.RFC3339Nano),
		"from":    map[string]any{"kind": "session", "session_id": "former-direct"},
		"to":      map[string]any{"kind": "architect_role", "session_id": "current-architect"},
	}
	if envelope.SourceEventID != fmt.Sprint(event.ID) || !reflect.DeepEqual(payload, want) {
		t.Fatalf("event %s carried %v, want event %d with %v", envelope.SourceEventID, payload, event.ID, want)
	}
}

func TestGoalMoveFromArchitectSendsOnlyToNewDirectSession(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const issue, role = "TT-1", "legion-tt-tt-1-architect"
	const newSession, newTopic = "new-direct", "notifications.agent.new-direct"
	seedIssue(t, rig.database, issue, new("session:ordinary-route"))
	rig.claim(t, role, "former-architect", session.SessionEntry{SelfSubscribed: true})
	rig.silent(t, "notifications.role.>")
	seedDeliveryGoal(t, rig.database, firstGoalID, issue, "session", new(newSession), nil)
	event := appendEvent(t, rig.database, rig.broker, goalDeliveryEvent(issue, "goal.moved", firstGoalID, map[string]any{
		"from": map[string]any{"kind": "architect_role", "session_id": "former-architect"},
		"to":   map[string]any{"kind": "session", "session_id": newSession},
	}))
	holding(t, rig.deps()).scan(t.Context(), unfenced{})

	requireGoalDestinations(t, rig.database, event, newTopic)
	for topic, want := range map[string]uint64{
		newTopic:                         1,
		"notifications.agent.>":          1,
		"notifications.role.>":           0,
		"notifications.dispatch.issue.>": 0,
		contracts.LegacyDispatchIssueSubject(issue, "goal.moved"): 0,
	} {
		if got := storedCopies(t, rig.client, topic); got != want {
			t.Errorf("%s stored %d copies, want %d", topic, got, want)
		}
	}
}

func TestGoalArchitectLifecycleUsesTheIssuesRoleOnlyWhenItEnds(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const issue, role = "TT-1", "legion-tt-tt-1-architect"
	seedIssue(t, rig.database, issue, new("session:ordinary-route"))
	rig.claim(t, role, "current-architect", session.SessionEntry{SelfSubscribed: true})
	rig.claim(t, "legion-yy-yy-1-architect", "other-architect", session.SessionEntry{SelfSubscribed: true})
	rig.silent(t, "notifications.role.>")
	seedDeliveryGoal(t, rig.database, firstGoalID, issue, "architect_role", nil, new("issue_done"))
	seedDeliveryGoal(t, rig.database, secondGoalID, issue, "architect_role", nil, nil)
	startedFields := func() map[string]any {
		return map[string]any{
			"holder":    map[string]any{"kind": "architect_role", "session_id": nil},
			"objective": map[string]any{"title": "Finish the test issue", "spec": nil, "plan_link": nil},
		}
	}
	events := appendEvents(t, rig.database, rig.broker,
		goalDeliveryEvent(issue, "goal.started", firstGoalID, startedFields()),
		goalDeliveryEvent(issue, "goal.ended", firstGoalID, map[string]any{"end_reason": "issue_done", "open_item_ids": []string{}}),
		goalDeliveryEvent(issue, "goal.started", secondGoalID, startedFields()),
	)
	outbox := holding(t, rig.deps())
	outbox.scan(t.Context(), unfenced{})

	requireGoalDestinations(t, rig.database, events[0])
	requireGoalDestinations(t, rig.database, events[1], "notifications.role."+role)
	requireGoalDestinations(t, rig.database, events[2])
	forward, err := rig.client.LastStoredMessage(t.Context(), "notifications.agent.current-architect")
	if err != nil {
		t.Errorf("read architect's forward: %v", err)
	} else if got := envelopeEventID(t, forward.Data); got != events[1].ID {
		t.Errorf("architect received event %d, want goal.ended event %d", got, events[1].ID)
	}

	if _, err := rig.database.Pool.Exec(t.Context(), `update dispatch_goals set ended_at = now(), end_reason = 'stopped' where goal_id = $1`, secondGoalID); err != nil {
		t.Fatal(err)
	}
	rig.claimRegisteredAt(t, role, "current-architect", session.GoneHorizon+time.Minute)
	stopped := appendEvent(t, rig.database, rig.broker, goalDeliveryEvent(issue, "goal.stopped", secondGoalID, map[string]any{
		"stopped_by": map[string]any{"kind": "user", "id": "alice"}, "open_item_ids": []string{},
	}))
	outbox.scan(t.Context(), unfenced{})

	requireGoalDestinations(t, rig.database, stopped, "notifications.role."+role)
	kept := keptCopies(t, rig.client, role)
	if len(kept) != 1 || kept[0].SourceEventID != fmt.Sprint(stopped.ID) {
		t.Errorf("%s's kept lane has %v, want only goal.stopped event %d", bus.KeptRoleSubject(role), kept, stopped.ID)
	}
	for topic, want := range map[string]uint64{"notifications.dispatch.issue.>": 0, "notifications.agent.>": 1} {
		if got := storedCopies(t, rig.client, topic); got != want {
			t.Errorf("%s stored %d copies, want %d", topic, got, want)
		}
	}
}

func TestGoalTerminalEventCannotRouteToAGoalOfAnotherIssue(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	seedIssue(t, rig.database, "TT-1", new("session:ordinary-route"))
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into projects (key, name, owner, default_assignee, visibility)
		values ('YY', 'Private', 'alice', 'alice', 'private');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('YY-1', 'YY', 1, 'Private issue', '{"kind":"user","id":"alice"}', 'U')
	`); err != nil {
		t.Fatal(err)
	}
	seedDeliveryGoal(t, rig.database, firstGoalID, "YY-1", "session", new("private-holder"), new("issue_done"))
	event := appendEvent(t, rig.database, rig.broker, goalDeliveryEvent("TT-1", "goal.ended", firstGoalID, map[string]any{
		"end_reason": "issue_done", "open_item_ids": []string{},
	}))

	holding(t, rig.deps()).scan(t.Context(), unfenced{})

	row := readEventRow(t, rig.database, event.ID)
	if row.publishedAt != nil || row.attempts != 1 || len(row.destinations) != 0 {
		t.Errorf("cross-project goal reference had published=%t, attempts=%d, destinations=%v; want one failed attempt with no send",
			row.publishedAt != nil, row.attempts, row.destinations)
	}
	if got := storedCopies(t, rig.client, "notifications.>"); got != 0 {
		t.Errorf("cross-project goal reference stored %d messages, want none", got)
	}
}

func TestGoalHolderOfAPersonsCommentIsReadAtPublication(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, claimant string
		want           []string
	}{
		{name: "no claimant", want: []string{"current-holder", "thread-follower"}},
		{name: "other claimant", claimant: "claimant", want: []string{"claimant", "current-holder", "thread-follower"}},
		{name: "same claimant", claimant: "current-holder", want: []string{"current-holder", "thread-follower"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newRoleRig(t)
			const issue = "TT-1"
			seedIssue(t, rig.database, issue, nil)
			if tc.claimant != "" {
				claimIssue(t, rig.database, issue, model.Actor{Kind: "session", ID: tc.claimant})
			}
			person := model.Actor{Kind: "user", ID: "alice"}
			root := seedThreadComment(t, rig.database, issue, "", person, nil)
			chooseThread(t, rig.database, root, "thread-follower", true)
			reply := model.Comment{ID: seedThreadComment(t, rig.database, issue, "", person, &root), ReplyTo: &root}
			seedDeliveryGoal(t, rig.database, firstGoalID, issue, "session", new("former-holder"), nil)
			comment := appendIssueCommentEvent(t, rig.database, rig.broker, issue, "comment.created", person, reply)
			if _, err := rig.database.Pool.Exec(t.Context(), `update dispatch_goals set holder_session = 'current-holder' where goal_id = $1`, firstGoalID); err != nil {
				t.Fatal(err)
			}
			agent := model.Actor{Kind: "session", ID: "writer"}
			agentComment := model.Comment{ID: seedThreadComment(t, rig.database, issue, "", agent, nil)}
			control := appendIssueCommentEvent(t, rig.database, rig.broker, issue, "comment.created", agent, agentComment)

			holding(t, rig.deps()).scan(t.Context(), unfenced{})

			want := []string{"notifications.dispatch.issue.TT-1.comment.created", "notifications.dispatch.issue.TT.TT-1.comment.created"}
			requireGoalDestinations(t, rig.database, control, want...)
			for _, holder := range tc.want {
				want = append(want, "notifications.agent."+holder)
			}
			requireGoalDestinations(t, rig.database, comment, want...)
			if got := storedCopies(t, rig.client, "notifications.agent.>"); got != uint64(len(tc.want)) {
				t.Errorf("stream stored %d agent copies, want %d", got, len(tc.want))
			}
		})
	}
}

func TestGoalArchitectCommentUsesAnExistingSessionRouteOnce(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const issue, role, holder = "TT-1", "legion-tt-tt-1-architect", "current-architect"
	seedIssue(t, rig.database, issue, nil)
	seedDeliveryGoal(t, rig.database, firstGoalID, issue, "architect_role", nil, nil)
	rig.claim(t, role, holder, session.SessionEntry{SelfSubscribed: true})
	person := model.Actor{Kind: "user", ID: "alice"}
	post := func() model.Event {
		comment := model.Comment{ID: seedThreadComment(t, rig.database, issue, "", person, nil)}
		return appendIssueCommentEvent(t, rig.database, rig.broker, issue, "comment.created", person, comment)
	}
	outbox := holding(t, rig.deps())
	first := post()
	outbox.scan(t.Context(), unfenced{})
	const legacyOwner, projectOwner = "notifications.dispatch.issue.TT-1.comment.created", "notifications.dispatch.issue.TT.TT-1.comment.created"
	requireGoalDestinations(t, rig.database, first, legacyOwner, projectOwner, "notifications.role."+role)
	if got := storedCopies(t, rig.client, "notifications.agent."+holder); got != 1 {
		t.Errorf("unclaimed issue: the architect received %d comments, want 1", got)
	}

	claimIssue(t, rig.database, issue, model.Actor{Kind: "session", ID: holder})
	second := post()
	write, err := SelectWriteDestinations(t.Context(), rig.deps(), []int64{second.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(write) != 1 || len(write[0].Items) != 1 || write[0].Items[0].Kind != "session" ||
		write[0].Items[0].ID != holder {
		t.Errorf("write recipients = %+v, want exactly the architect's existing session route", write)
	}
	outbox.scan(t.Context(), unfenced{})
	requireGoalDestinations(t, rig.database, second, legacyOwner, projectOwner, "notifications.agent."+holder)
	if got := storedCopies(t, rig.client, "notifications.agent."+holder); got != 2 {
		t.Errorf("claimed issue: the architect received %d comments in all, want 2", got)
	}
}

func TestGoalRoleExpiryDoesNotDiscloseTheDelivery(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const issue, goalRole, ordinaryRole = "TT-1", "legion-tt-tt-1-architect", "ordinary-expiry"
	ordinary := rig.routedEvent(t, issue, ordinaryRole, model.Actor{Kind: "user", ID: "alice"})
	seedDeliveryGoal(t, rig.database, firstGoalID, issue, "architect_role", nil, new("issue_done"))
	ended := appendEvent(t, rig.database, rig.broker, goalDeliveryEvent(issue, "goal.ended", firstGoalID, map[string]any{
		"end_reason": "issue_done", "open_item_ids": []string{},
	}))
	outbox := holding(t, rig.deps())
	outbox.scan(t.Context(), unfenced{})
	expireUpTo(t, rig, outbox, unfenced{}, goalRole, ended.ID, maxRoleKeeps)
	expireUpTo(t, rig, outbox, unfenced{}, ordinaryRole, ordinary.ID, maxRoleKeeps)
	outbox.scan(t.Context(), unfenced{})

	rows := expiryRows(t, rig.database, ended.ID, goalRole)
	if len(rows) != maxRoleKeeps || rows[maxRoleKeeps-1].outcome == nil ||
		*rows[maxRoleKeeps-1].outcome != expiryUndelivered || !rows[maxRoleKeeps-1].settled {
		t.Errorf("goal expiry rows = %+v, want all %d attempts and the last settled as undelivered", rows, maxRoleKeeps)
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
		t.Errorf("issue topic stored %d expiry receipts, want just the ordinary one", got)
	}
}

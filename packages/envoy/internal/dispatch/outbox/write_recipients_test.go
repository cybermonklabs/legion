package outbox

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/roleresolution"
)

func TestWriteRecipientSelectionKeepsAgentAnswerPartiesWithoutNotify(t *testing.T) {
	item := &batchEvent{pendingEvent: pendingEvent{event: model.Event{
		Type: "ask.answered", Actor: model.Actor{Kind: "session", ID: "writer"},
		Payload: map[string]any{"named_targets": []any{"session:recipient", "role:reviewer"}},
	}}}
	item.item.Topic = "notifications.dispatch.issue.T-1"
	selected, err := eventDestinations(item, &lookups{})
	if err != nil {
		t.Fatal(err)
	}
	if len(selected.list) != 3 {
		t.Fatalf("destinations = %#v, want owner, session and role", selected.list)
	}
}

func TestTheReportOfAnUnsubscribeNamesNobody(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	seedIssue(t, rig.database, "T-1", new("session:router"))
	itself := model.Actor{Kind: "session", ID: "planner"}
	for _, tc := range []struct {
		name  string
		actor model.Actor
		more  map[string]any
		names bool
	}{
		{"a session's report", itself, map[string]any{"request_event_id": 1, "reported": true}, false},
		{"a removal that an older build stored", model.Actor{Kind: "user", ID: "alice"}, map[string]any{"request_event_id": 1}, true},
	} {
		payload := map[string]any{"session_id": "planner", "by": tc.actor, "topics": []any{"notifications.dispatch.issue.T-1.>"}}
		maps.Copy(payload, tc.more)
		event := appendEvent(t, rig.database, rig.broker, model.Event{
			IssueKey: new("T-1"), Type: "subscription.removed", Actor: tc.actor, Payload: payload,
		})
		chosen, err := SelectWriteDestinations(t.Context(), rig.deps(), []int64{event.ID})
		if err != nil || len(chosen) != 1 {
			t.Fatalf("%s: %+v (%v), want the destinations of one event", tc.name, chosen, err)
		}
		if named := len(chosen[0].Subjects)+len(chosen[0].Items) > 0; named != tc.names {
			t.Errorf("%s: the write's answer names topics %q and recipients %+v, want some: %v", tc.name, chosen[0].Subjects, chosen[0].Items, tc.names)
		}
	}
}

type architectScopeReader struct {
	heldRoles
	read func(context.Context, string) (roleresolution.SessionEntry, error)
}

func (r architectScopeReader) Holder(ctx context.Context, id string) (roleresolution.SessionEntry, error) {
	return r.read(ctx, id)
}

func TestWriteRecipientSelectionReadsArchitectScopeOncePerPass(t *testing.T) {
	ctx := t.Context()
	first := childArchitectScope{"PUB-1", "PRIV"}
	second := childArchitectScope{"PUB-2", "PRIV"}
	scopes := map[childArchitectScope]string{first: "holder", second: "holder"}
	look := &lookups{
		privateArchitectProjects: map[string]bool{"PRIV": true},
		architects: map[string]architectRoute{
			first.issue: {session: "holder"}, second.issue: {session: "holder"},
		},
	}
	for _, tc := range []struct {
		name    string
		stamp   int64
		err     error
		pending bool
	}{
		{name: "unreadable", stamp: 2, err: context.DeadlineExceeded, pending: true},
		{name: "registered service", stamp: 2},
		{name: "stale service", stamp: 1, pending: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			deps := Deps{Sessions: architectScopeReader{read: func(gotCtx context.Context, id string) (roleresolution.SessionEntry, error) {
				if gotCtx != ctx || id != "holder" {
					t.Fatalf("scope lookup selected %q with original context = %t", id, gotCtx == ctx)
				}
				reads++
				return roleresolution.SessionEntry{UpdatedAt: 2, CredentialAt: tc.stamp}, tc.err
			}}}
			look.checkChildArchitectScopes(ctx, deps.readArchitectScope, scopes)
			for scope := range scopes {
				route, err := look.issueArchitect(scope.issue, scope.childProject, "holder")
				if err != nil || route.scopePending != tc.pending || route.routeOutsideScope != tc.pending {
					t.Errorf("%s architect pending = %t, route outside scope = %t, error = %v, want both scope flags = %t",
						scope.issue, route.scopePending, route.routeOutsideScope, err, tc.pending)
				}
			}
			if reads != 1 {
				t.Errorf("read holder registration %d times for two facts, want 1", reads)
			}
		})
	}
}

func TestAPrivateChildFactWaitsForAnArchitectWhoCanReadIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, next string
		vacant     bool
	}{
		{name: "limited", next: "limited"},
		{name: "authorized", next: "authorized"},
		{name: "vacant_before_limited", next: "limited", vacant: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			privateChildFactWaitsForArchitect(t, tc.next, tc.vacant)
		})
	}
}

func privateChildFactWaitsForArchitect(t *testing.T, next string, vacant bool) {
	t.Helper()
	ctx := t.Context()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "TT-1", new("session:limited"))
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into projects (key, name, default_assignee, visibility) values ('PRIV', 'Private', 'alice', 'private')`)
	exec(`insert into issues (key, project_key, number, title, created_by, rank, parent_key)
		values ('PRIV-1', 'PRIV', 1, 'Private child', '{"kind":"user","id":"alice"}', 'V', 'TT-1')`)
	exec(`update issues set labels = array['legion'] where key = 'TT-1'`)
	if !vacant {
		exec(`insert into issue_role_session_holders (issue_key, role, session, claim, daemon_proven)
			values ('TT-1', 'architect', 'limited', 'parent-architect', true)`)
	}
	fact := appendEvent(t, database, broker, model.Event{
		IssueKey: new("TT-1"), Type: contracts.DispatchChildStatus, Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: map[string]any{contracts.DispatchChildKeyField: "PRIV-1", "from": "todo", "to": "in_progress"},
	})
	publisher := &recordingPublisher{}
	expanded := false
	deps := Deps{Store: database, Broker: broker, Publisher: publisher, Sessions: architectScopeReader{
		read: func(_ context.Context, holder string) (roleresolution.SessionEntry, error) {
			projects := []string{"TT"}
			if expanded && holder == next {
				projects = append(projects, "PRIV")
			}
			return roleresolution.SessionEntry{Projects: projects, BrokerToken: true, UpdatedAt: 1, CredentialAt: 1}, nil
		},
	}}
	outbox := holding(t, deps)
	outbox.scan(ctx, unfenced{})
	var owed, reached []string
	var published bool
	if err := database.Pool.QueryRow(ctx,
		`select owed_keys, published_destinations, published_at is not null from events where id = $1`,
		fact.ID).Scan(&owed, &reached, &published); err != nil {
		t.Fatal(err)
	}
	ownerTopics := []string{"notifications.dispatch.issue.TT-1.child.status", "notifications.dispatch.issue.TT.TT-1.child.status"}
	topics := func() []string {
		var got []string
		for _, envelope := range publisher.all() {
			got = append(got, envelope.Topic)
		}
		return got
	}
	if got := topics(); published || !slices.Equal(owed, []string{model.OwedIssueArchitect}) || !slices.Equal(got, ownerTopics) {
		t.Fatalf("private fact reached %v, published=%t, owed=%v. Want only %v with custody retained", got, published, owed, ownerTopics)
	}
	if slices.Contains(reached, contracts.LegacyAgentSubject("limited")) {
		t.Fatalf("private fact recorded its unreadable route as reached: %v", reached)
	}
	exec(`update issues set route = 'session:replacement-route' where key = 'TT-1'`)
	selected, err := SelectWriteDestinations(ctx, deps, []int64{fact.ID})
	if err != nil || len(selected) != 1 {
		t.Fatalf("read the fact's pending recipients: %+v, %v", selected, err)
	}
	if !selected[0].AwaitingArchitect || len(selected[0].Subjects) != 0 || len(selected[0].Items) != 0 {
		t.Fatalf("write selection for an architect-only fact = %+v, want only pending custody", selected[0])
	}
	if vacant {
		exec(`insert into issue_role_session_holders (issue_key, role, session, claim, daemon_proven)
			values ('TT-1', 'architect', $1, 'parent-architect', true)`, next)
	} else {
		exec(`update issue_role_session_holders set session = $1 where issue_key = 'TT-1' and role = 'architect'`, next)
	}
	expanded = true
	exec(`update events set next_attempt_at = now() - interval '1 second' where id = $1`, fact.ID)
	outbox.scan(ctx, unfenced{})
	want := append(ownerTopics, contracts.LegacyAgentSubject(next))
	if got := topics(); !slices.Equal(got, want) || publishedAt(t, database, fact.ID) == nil {
		t.Fatalf("private fact reached %v after the handover, want %v and the original fact settled", got, want)
	}
}

func TestAPrivateChildFactKeepsItsOrdinaryRoleRoute(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	ctx := t.Context()
	const role, holder = "child-reviewer", "ses_child_reviewer"
	rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true, Projects: []string{"TT", "PRIV"}})
	recv := rig.receiver(t, holder)
	seedIssue(t, rig.database, "TT-1", new("role:"+role))
	if _, err := rig.database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, visibility)
		values ('PRIV', 'Private', 'alice', 'private')`); err != nil {
		t.Fatal(err)
	}
	fact := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("TT-1"), Type: contracts.DispatchChildStatus, Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: map[string]any{contracts.DispatchChildKeyField: "PRIV-1", "from": "in_progress", "to": "done"},
	})
	holding(t, rig.deps()).scan(ctx, unfenced{})
	if got := recv.receivedNow(t, rig.client); len(got) != 1 || got[0].EventID != envelopeKey(fact.ID) {
		t.Fatalf("the scoped ordinary role holder received %v, want the private child fact %d", got, fact.ID)
	}
}

func TestWriteRecipientSelectionListsADispatchFormDestinationAsRouted(t *testing.T) {
	topic := "notifications.dispatch.issue.T-1.comment.created"
	var answer model.WriteEventDestinations
	for _, subject := range []string{
		topic, contracts.LegacyAgentSubject("s1"), dispatchForm(t, contracts.NoProject, "s2"), dispatchForm(t, "TT", "s3"),
	} {
		routedTo(&answer, subject)
	}
	want := []model.WriteRecipient{
		{Kind: "session", ID: "s1", State: "routed"},
		{Kind: "session", ID: "s2", State: "routed"},
		{Kind: "session", ID: "s3", State: "routed"},
	}
	if !reflect.DeepEqual(answer.Subjects, []string{topic}) || !reflect.DeepEqual(answer.Items, want) {
		t.Fatalf("the answer lists subjects %v and recipients %+v, want %v and %+v", answer.Subjects, answer.Items, []string{topic}, want)
	}
}

type refusedRecipientQuery struct {
	store.Queryer
	part string
	err  error
	hits int
}

func (q *refusedRecipientQuery) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, q.part) {
		q.hits++
		return nil, q.err
	}
	return q.Queryer.Query(ctx, sql, args...)
}

func TestAFailedRecipientLookupLeavesAnotherOwnersRouteAvailable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "TT-1", nil)
	seedSecondIssue(t, database, "TT-2")
	ctx := t.Context()
	alice := model.Actor{Kind: "user", ID: "alice"}
	ask := seedAsk(t, database, "TT-1", model.Actor{Kind: "session", ID: "asker"}, "Approve?")
	for _, tc := range []struct {
		name, queryPart string
		event           model.Event
	}{
		{"carried approval", "select answer.id", model.Event{
			ID: 1, IssueKey: new("TT-1"), Actor: alice, Type: "ask.answered",
			Payload: map[string]any{"id": ask, "kind": "approval", "named_targets": []any{"session:explicit-answer-party"}},
		}},
		{"private project", "from projects where key = any", model.Event{
			ID: 2, IssueKey: new("TT-1"), Actor: alice, Type: contracts.DispatchChildStatus, Notify: true,
			Payload: map[string]any{contracts.DispatchChildKeyField: "PRIV-1"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := &batchEvent{pendingEvent: pendingEvent{event: tc.event, routing: routing{route: new("session:should-not-send")}}}
			unrelated := &batchEvent{pendingEvent: pendingEvent{
				event:   model.Event{ID: 3, IssueKey: new("TT-2"), Actor: alice, Type: "issue.updated", Notify: true},
				routing: routing{route: new("session:other-owner")},
			}}
			want := newWanted()
			for _, item := range []*batchEvent{bad, unrelated} {
				_, _ = eventDestinations(item, want)
			}
			fault := errors.New("one recipient statement refused")
			db := &refusedRecipientQuery{Queryer: database.Pool, part: tc.queryPart, err: fault}
			found, err := loadLookups(ctx, db, want)
			if err != nil || db.hits != 1 {
				t.Fatalf("batch lookup hit the planted fault %d times and returned %v, want the other reads retained", db.hits, err)
			}
			selected, err := eventDestinations(bad, found)
			if !errors.Is(err, fault) {
				t.Fatalf("affected event error = %v, want %v", err, fault)
			}
			if slices.ContainsFunc(selected.list, func(d destination) bool {
				return d.subject == contracts.LegacyAgentSubject("should-not-send")
			}) {
				t.Fatalf("affected event selected its route without the recipient lookup: %+v", selected.list)
			}
			if tc.name == "carried approval" && !slices.ContainsFunc(selected.list, func(d destination) bool {
				return d.subject == contracts.LegacyAgentSubject("explicit-answer-party")
			}) {
				t.Fatalf("affected answer's destinations = %+v, want its explicitly named party despite the lookup failure", selected.list)
			}
			other, err := eventDestinations(unrelated, found)
			if err != nil || !slices.ContainsFunc(other.list, func(d destination) bool {
				return d.subject == contracts.LegacyAgentSubject("other-owner")
			}) {
				t.Fatalf("unrelated event's destinations = %+v, error %v; want the other owner's route", other, err)
			}
		})
	}
}

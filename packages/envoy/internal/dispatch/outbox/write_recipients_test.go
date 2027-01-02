package outbox

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	envoystore "github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/roleresolution"
)

func TestWriteRecipientSelectionKeepsAgentAnswerPartiesWithoutNotify(t *testing.T) {
	item := &batchEvent{pendingEvent: pendingEvent{event: model.Event{
		Type: "ask.answered", Actor: model.Actor{Kind: "session", ID: "writer"},
		Payload: answeredPayload(model.Ask{}, "session:recipient", "role:reviewer"),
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
		name     string
		actor    model.Actor
		reported bool
		names    bool
	}{
		{"a session's report", itself, true, false},
		{"a removal that an older build stored", model.Actor{Kind: "user", ID: "alice"}, false, true},
	} {
		event := appendEvent(t, rig.database, rig.broker, model.SubscriptionRemoved.New(model.Event{IssueKey: new("T-1")}, tc.actor, model.SubscriptionRemovedEventPayload{
			SessionID: "planner", By: tc.actor, Topics: []string{"notifications.dispatch.issue.T-1.>"}, RequestEventID: 1, Reported: tc.reported,
		}))
		chosen, err := SelectWriteDestinations(t.Context(), t.Context, rig.deps(), []int64{event.ID})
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
	rig := newRoleRig(t)
	database, broker := rig.database, rig.broker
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
		Payload: model.ChildStatusEventPayload{ChildKey: "PRIV-1", From: "todo", To: "in_progress"},
	})
	expanded := false
	deps := rig.guardedDeps(t, nil)
	deps.Sessions = architectScopeReader{
		read: func(_ context.Context, holder string) (roleresolution.SessionEntry, error) {
			projects := []string{"TT"}
			if expanded && holder == next {
				projects = append(projects, "PRIV")
			}
			return roleresolution.SessionEntry{Projects: projects, BrokerToken: true, UpdatedAt: 1, CredentialAt: 1}, nil
		},
	}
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
		for sequence := uint64(1); ; {
			message, err := rig.client.NextStoredMessage(ctx, "notifications.>", sequence)
			if errors.Is(err, natsgo.ErrMsgNotFound) {
				return got
			}
			if err != nil {
				t.Fatalf("read notification subjects from sequence %d: %v", sequence, err)
			}
			if !strings.HasPrefix(message.Subject, bus.ControllerDeliveryPermits) &&
				!strings.HasPrefix(message.Subject, bus.ControllerDeliveryDuplicates) {
				got = append(got, message.Subject)
			}
			sequence = message.Sequence + 1
		}
	}
	if got := topics(); published || !slices.Equal(owed, []string{model.OwedIssueArchitect}) || !slices.Equal(got, ownerTopics) {
		t.Fatalf("private fact reached %v, published=%t, owed=%v. Want only %v with custody retained", got, published, owed, ownerTopics)
	}
	if slices.Contains(reached, contracts.LegacyAgentSubject("limited")) {
		t.Fatalf("private fact recorded its unreadable route as reached: %v", reached)
	}
	exec(`update issues set route = 'session:replacement-route' where key = 'TT-1'`)
	selected, err := SelectWriteDestinations(ctx, t.Context, deps, []int64{fact.ID})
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
		Payload: model.ChildStatusEventPayload{ChildKey: "PRIV-1", From: "in_progress", To: "done"},
	})
	holding(t, rig.guardedDeps(t, nil)).scan(ctx, unfenced{})
	if got := recv.receivedNow(t, rig.client); len(got) != 1 || got[0].EventID != envelopeKey(fact.ID) {
		t.Fatalf("the scoped ordinary role holder received %v, want the private child fact %d", got, fact.ID)
	}
}

func TestATopLevelWorkCommentReachesItsArchitectWithoutAPrimaryDocument(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	ctx := t.Context()
	const architect = "ses_work_architect"
	rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{SelfSubscribed: true})
	rig.claim(t, "work-architect", architect, roleresolution.SessionEntry{SelfSubscribed: true})
	controller := rig.receiver(t, feedHolder)
	receiver := rig.receiver(t, architect)
	seedIssue(t, rig.database, "TT-1", new("role:"+feedRole))
	if _, err := rig.database.Pool.Exec(ctx, `insert into issue_role_session_holders
		(issue_key, role, session, claim, daemon_proven) values ('TT-1', 'architect', $1, 'work-architect', true)`, architect); err != nil {
		t.Fatal(err)
	}
	var hasPrimary bool
	if err := rig.database.Pool.QueryRow(ctx, `select exists(select 1 from artifacts
		where issue_key = 'TT-1' and is_primary)`).Scan(&hasPrimary); err != nil || hasPrimary {
		t.Fatalf("primary document present=%t, error=%v, want a readable issue without a primary document", hasPrimary, err)
	}
	author := model.Actor{Kind: "user", ID: "alice"}
	post := seedThreadComment(t, rig.database, "TT-1", "", author, nil)
	event := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("TT-1"), Type: "comment.created", Actor: author, Notify: true,
		Payload: model.CommentEventPayload{Comment: model.Comment{ID: post, Body: "The repaired pipeline reached staging."}},
	})

	deps := rig.guardedDeps(t, map[string]string{feedRole: feedHolder})
	deps.ControllerDeliveryGate = false
	outbox := holding(t, deps)
	outbox.scan(ctx, unfenced{})
	if got := receiver.receivedNow(t, rig.client); len(got) != 0 {
		t.Fatalf("architect got %v while the controller delivery gate was off, want no direct copy", got)
	}
	owed, next, _, _ := eventRecord(t, rig.database, event.ID)
	if next == nil || publishedAt(t, rig.database, event.ID) != nil {
		t.Fatalf("work comment %d owes %v with next attempt %v, want an unpublished retry", event.ID, owed, next)
	}
	dueNow(t, rig.database, event.ID)
	outbox.deps.ControllerDeliveryGate = true
	outbox.scan(ctx, unfenced{})
	if got := controller.receivedNow(t, rig.client); len(got) != 0 {
		t.Fatalf("controller got %d copies of the work comment, want none", len(got))
	}
	if got := receiver.receivedNow(t, rig.client); len(got) != 1 || got[0].EventID != envelopeKey(event.ID) {
		t.Fatalf("architect got %v, want one copy of the top-level work comment %d", got, event.ID)
	}
}

func TestATopLevelWorkCommentWaitsForANonControllerArchitect(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	ctx := t.Context()
	const issue, successor = "TT-1", "ses_work_architect_successor"
	rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{SelfSubscribed: true})
	controller := rig.receiver(t, feedHolder)
	architect := rig.receiver(t, successor)
	seedIssue(t, rig.database, issue, nil)
	if _, err := rig.database.Pool.Exec(ctx, `insert into issue_role_session_holders
		(issue_key, role, session, claim, daemon_proven) values ($1, 'architect', $2, 'work-architect', true)`, issue, feedHolder); err != nil {
		t.Fatal(err)
	}

	listener := newStandInListener(t, map[string]string{feedHolder: answersStored}, nil)
	handler, background := relayAPI(t, rig.database, rig.broker, listener.url)
	deps := rig.guardedDeps(t, map[string]string{feedRole: feedHolder})
	deps.Intents = background.RelayIntent
	outbox := holding(t, deps)
	alice := model.Actor{Kind: "user", ID: "alice"}
	post := seedThreadComment(t, rig.database, issue, "", alice, nil)
	event := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(issue), Type: "comment.created", Actor: alice, Notify: true,
		Payload: model.CommentEventPayload{Comment: model.Comment{ID: post, Body: "The repaired pipeline reached staging."}},
	})

	outbox.scan(ctx, unfenced{})
	if got := controller.receivedNow(t, rig.client); len(got) != 0 {
		t.Fatalf("controller got %d automatic copies of work comment %d, want zero", len(got), event.ID)
	}
	owed, next, attempts, _ := eventRecord(t, rig.database, event.ID)
	if !slices.Equal(owed, []string{model.OwedIssueArchitect}) || next == nil || attempts != 0 || publishedAt(t, rig.database, event.ID) != nil {
		t.Fatalf("work comment owes %v with next attempt %v after %d failures, want unpublished and waiting only for an architect", owed, next, attempts)
	}
	selected, err := SelectWriteDestinations(ctx, t.Context, deps, []int64{event.ID})
	if err != nil || len(selected) != 1 || !selected[0].AwaitingArchitect || len(selected[0].Items) != 0 {
		t.Fatalf("write selection = %+v (%v), want an architect wait and no direct recipient", selected, err)
	}

	root := seedThreadComment(t, rig.database, issue, "", model.Actor{Kind: "session", ID: feedHolder}, nil)
	reply := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(issue), Type: "comment.created", Actor: alice, Notify: true,
		Payload: model.CommentEventPayload{Comment: model.Comment{ID: seedThreadComment(t, rig.database, issue, "", alice, &root), ReplyTo: &root}},
	})
	mention := createdID(t, "explicit mention", dispatchAs(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "Can you confirm receipt?", "mentions": []map[string]any{{"target": "session:" + feedHolder}}}))
	intents := requireCommittedIntents(t, rig.database, mention, 1)
	outbox.scan(ctx, unfenced{})
	if got := controller.receivedNow(t, rig.client); len(got) != 1 || got[0].EventID != envelopeKey(reply.ID) {
		t.Fatalf("controller got %v from the outbox, want one copy of the explicit reply %d", got, reply.ID)
	}
	relay := relayRig{database: rig.database, listener: listener}
	relay.requireSentInOrder(t, feedHolder, intents)

	if _, err := rig.database.Pool.Exec(ctx, `update issue_role_session_holders set session = $2
		where issue_key = $1 and role = 'architect'`, issue, successor); err != nil {
		t.Fatal(err)
	}
	dueNow(t, rig.database, event.ID)
	outbox.scan(ctx, unfenced{})
	var copies int
	for _, item := range architect.receivedNow(t, rig.client) {
		if item.EventID == envelopeKey(event.ID) {
			copies++
		}
	}
	if copies != 1 || publishedAt(t, rig.database, event.ID) == nil {
		t.Fatalf("successor got %d copies of work comment %d, want one and publication settled", copies, event.ID)
	}
}

func TestAWorkReplyReachesItsArchitectWhenTheOldRouteNamesAController(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	ctx := t.Context()
	const issue, architect = "TT-1", "ses_work_reply_architect"
	entry := roleresolution.SessionEntry{SelfSubscribed: true}
	rig.claim(t, feedRole, feedHolder, entry)
	rig.claim(t, "work-architect", architect, entry)
	controller := rig.receiver(t, feedHolder)
	receiver := rig.receiver(t, architect)
	seedIssue(t, rig.database, issue, new("role:"+feedRole))
	if _, err := rig.database.Pool.Exec(ctx, `insert into issue_role_session_holders
		(issue_key, role, session, claim, daemon_proven) values ($1, 'architect', $2, 'work-architect', true)`,
		issue, architect); err != nil {
		t.Fatal(err)
	}
	author := model.Actor{Kind: "user", ID: "alice"}
	root := seedThreadComment(t, rig.database, issue, "", author, nil)
	reply := seedThreadComment(t, rig.database, issue, "", author, &root)
	event := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(issue), Type: "comment.created", Actor: author, Notify: true,
		Payload: model.CommentEventPayload{Comment: model.Comment{ID: reply, ReplyTo: &root, Body: "The pipeline finished staging."}},
	})

	holding(t, rig.guardedDeps(t, map[string]string{feedRole: feedHolder})).scan(ctx, unfenced{})
	if got := controller.receivedNow(t, rig.client); len(got) != 0 {
		t.Errorf("controller got %d automatic replies, want zero", len(got))
	}
	if got := receiver.receivedNow(t, rig.client); len(got) != 1 || got[0].EventID != envelopeKey(event.ID) {
		t.Fatalf("architect got %d copies of unanchored work reply %d, want one", len(got), event.ID)
	}
}

func TestAReplyStillReachesItsAuthorWhoClaimsControllerJustBeforePublish(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	ctx := t.Context()
	const issue = "TT-1"
	entry := roleresolution.SessionEntry{SelfSubscribed: true}
	recipient := rig.receiver(t, feedHolder)
	seedIssue(t, rig.database, issue, new("session:"+feedHolder))
	parent := seedMessage(t, rig.database, issue, model.Actor{Kind: "session", ID: feedHolder}, "The original message", nil)
	person := model.Actor{Kind: "user", ID: "alice"}
	reply := seedMessage(t, rig.database, issue, person, "Here is the answer", &parent)
	event := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(issue), Type: "message.created", Actor: person, Notify: true,
		Payload: model.MessageEventPayload{Message: model.Message{ID: reply, InReplyTo: &parent}},
	})
	deps := rig.deps()
	claimed := false
	deps.Publisher = rig.client
	deps.RoleClaims = replyClaimRead{Buckets: deps.RoleClaims.(*roleresolution.Buckets), read: func(map[string]struct{}) {
		if !claimed {
			rig.claim(t, feedRole, feedHolder, entry)
			claimed = true
		}
	}}
	holding(t, deps).scan(ctx, unfenced{})
	if !claimed {
		t.Fatal("the recipient did not take the controller role after the batch's selection read")
	}
	if got := recipient.receivedNow(t, rig.client); len(got) != 1 || got[0].EventID != envelopeKey(event.ID) {
		t.Fatalf("the newly claimed controller received %v, want its addressed reply %d once", got, event.ID)
	}
}

func TestAnAgentCommentAnswerReachesItsAuthorWhoClaimsTheFirstControllerRoleBeforePublish(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	ctx := t.Context()
	const issue = "TT-1"
	seedIssue(t, rig.database, issue, nil)
	recipient := rig.receiver(t, feedHolder)
	author := model.Actor{Kind: "session", ID: feedHolder}
	answerer := model.Actor{Kind: "session", ID: "ses_comment_answerer"}
	question := seedComment(t, rig.database, issue, author, "Can the change ship?", nil)
	reply := seedComment(t, rig.database, issue, answerer, "The change can ship.", &question)
	answer := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(issue), Type: "comment.answered", Actor: answerer, Notify: false,
		Payload: model.CommentEventPayload{Comment: model.Comment{ID: reply, ReplyTo: &question, Answers: &question, Body: "The change can ship."}},
	})
	deps := rig.deps()
	selected, err := SelectWriteDestinations(ctx, t.Context, deps, []int64{answer.ID})
	if err != nil || len(selected) != 1 || !reflect.DeepEqual(selected[0].Items, []model.WriteRecipient{{Kind: "session", ID: feedHolder, State: "routed"}}) {
		t.Fatalf("write selection before the first controller claim = %+v (%v), want the addressed author's session", selected, err)
	}
	claimed := false
	deps.Publisher = rig.client
	deps.RoleClaims = replyClaimRead{Buckets: deps.RoleClaims.(*roleresolution.Buckets), read: func(map[string]struct{}) {
		if !claimed {
			rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{SelfSubscribed: true})
			claimed = true
		}
	}}

	holding(t, deps).scan(ctx, unfenced{})
	if !claimed || publishedAt(t, rig.database, answer.ID) == nil {
		t.Fatalf("controller claimed before the send = %t, want a claim and a settled answer", claimed)
	}
	if got := recipient.receivedNow(t, rig.client); len(got) != 1 || got[0].EventID != envelopeKey(answer.ID) {
		t.Fatalf("the newly claimed controller received %v, want its explicitly addressed comment answer %d once", got, answer.ID)
	}
}

type replyClaimRead struct {
	*roleresolution.Buckets
	read func(map[string]struct{})
}

func (r replyClaimRead) ReadControllerHolders(ctx context.Context) (map[string]struct{}, error) {
	holders, err := r.Buckets.ReadControllerHolders(ctx)
	if err == nil {
		r.read(holders)
	}
	return holders, err
}

type replyClaimPublisher struct {
	Publisher
	sending func()
	before  func(contracts.Envelope)
}

func (p replyClaimPublisher) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return replyClaimWindow{Sender: p.Publisher.WindowUntil(deadline), sending: p.sending, before: p.before}
}

type replyClaimWindow struct {
	envoybustest.Sender
	sending func()
	before  func(contracts.Envelope)
}

func (w replyClaimWindow) BatchRefusals(items []bus.BatchItem) ([]error, error) {
	w.sending()
	return w.Sender.BatchRefusals(items)
}

func (w replyClaimWindow) PublishBatchAsync(ctx context.Context, items []bus.BatchItem) bus.BatchSends {
	w.sending()
	return w.Sender.PublishBatchAsync(ctx, items)
}

func (w replyClaimWindow) PublishAutomaticBatch(ctx context.Context, items []bus.AutomaticDeliveryBatchItem) bus.BatchSends {
	w.sending()
	return w.Sender.PublishAutomaticBatch(ctx, items)
}

func (w replyClaimWindow) Request(subject string, item contracts.Envelope, opts envoybustest.RequestOptions) <-chan error {
	w.sending()
	return w.Sender.Request(subject, item, opts)
}

func (w replyClaimWindow) PublishAsync(item contracts.Envelope) <-chan error {
	w.sending()
	w.before(item)
	return w.Sender.PublishAsync(item)
}

func (w replyClaimWindow) PublishStoredAsync(subject string, item contracts.Envelope, msgID string, identity *envoybustest.KeptCopyIdentity) <-chan error {
	w.sending()
	w.before(item)
	return w.Sender.PublishStoredAsync(subject, item, msgID, identity)
}

func TestAnAddressedAnswerRemainsOwedThroughControllerReleaseAndReacquisition(t *testing.T) {
	t.Parallel()
	t.Run("issue_thread", func(t *testing.T) { addressedAnswerSurvivesControllerRelease(t, false) })
	t.Run("ask_thread_after_unfollow", func(t *testing.T) { addressedAnswerSurvivesControllerRelease(t, true) })
}

func addressedAnswerSurvivesControllerRelease(t *testing.T, inAsk bool) {
	t.Helper()
	rig := newRoleRig(t)
	ctx := t.Context()
	const issue = "TT-1"
	entry := roleresolution.SessionEntry{SelfSubscribed: true}
	rig.claim(t, feedRole, feedHolder, entry)
	recipient := rig.receiver(t, feedHolder)
	seedIssue(t, rig.database, issue, nil)
	author := model.Actor{Kind: "session", ID: feedHolder}
	answerer := model.Actor{Kind: "session", ID: "ses_comment_answerer"}
	question := seedComment(t, rig.database, issue, author, "May the change ship?", nil)
	reply := seedComment(t, rig.database, issue, answerer, "The change may ship.", &question)
	kind := "comment.answered"
	payload := model.CommentEventPayload{Comment: model.Comment{ID: reply, ReplyTo: &question, Answers: &question, Body: "The change may ship."}}
	if inAsk {
		ask := seedAsk(t, rig.database, issue, model.Actor{Kind: "user", ID: "alice"}, "What can ship?")
		seedFollower(t, rig.database, ask, feedHolder)
		changeFollower(t, rig.database, ask, func(ctx context.Context, unsent *asks.Unsent, lock store.OwnerLock) (asks.Following, error) {
			return asks.Unfollow(ctx, unsent, lock, ask, feedHolder, author, time.Now())
		})
		if _, err := rig.database.Pool.Exec(ctx, `update comments set ask_id = $1, reply_to = null where id in ($2, $3)`, ask, question, reply); err != nil {
			t.Fatalf("record the two comments in the ask thread: %v", err)
		}
		kind = "comment.created"
		payload.ReplyTo, payload.AskID = nil, &ask
	}
	answer := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(issue), Type: kind, Actor: answerer, Notify: false, Payload: payload,
	})
	if _, err := rig.registry.Remove(ctx, feedHolder, []string{contracts.RoleTopicPrefix + feedRole}, envoystore.RoleReleaseAuthority{Force: true}, nil); err != nil {
		t.Fatalf("release the author's controller claim: %v", err)
	}
	deps := rig.deps()
	roles := deps.RoleClaims.(*roleresolution.Buckets)
	var sending atomic.Bool
	releasedAtSelection, reacquired := false, false
	reclaim := func() {
		if reacquired {
			return
		}
		rig.claim(t, feedRole, feedHolder, entry)
		claim, err := rig.registry.RoleClaimFromLeader(ctx, feedRole)
		if err != nil || claim.HolderSessionID != feedHolder {
			t.Fatalf("reacquire the author's controller claim: %+v, %v", claim, err)
		}
		reacquired = true
	}
	deps.RoleClaims = replyClaimRead{Buckets: roles, read: func(holders map[string]struct{}) {
		if reacquired {
			return
		}
		if _, alreadyHeld := holders[feedHolder]; alreadyHeld {
			t.Fatalf("the author's controller claim is present before reacquisition: %v", holders)
		}
		if sending.Load() {
			t.Log("the final controller read saw the author's role vacant")
		} else {
			releasedAtSelection = true
		}
	}}
	key := envelopeKey(answer.ID)
	deps.Publisher = replyClaimPublisher{Publisher: deps.Publisher, sending: func() { sending.Store(true) }, before: func(item contracts.Envelope) {
		if item.EventID == key && item.Topic == contracts.DispatchIssueSubject("TT", issue, answer.Type) {
			if publishedAt(t, rig.database, answer.ID) != nil {
				t.Fatal("the outbox settled the answer before the author's reacquisition")
			}
			claim, err := rig.registry.RoleClaimFromLeader(ctx, feedRole)
			if err != nil || claim.HolderSessionID != "" {
				t.Fatalf("the author's controller role at the shared reacquisition point is %+v, want vacant: %v", claim, err)
			}
			reclaim()
		}
	}}

	publisher := holding(t, deps)
	publisher.scan(ctx, unfenced{})
	if !sending.Load() || !releasedAtSelection || !reacquired || publishedAt(t, rig.database, answer.ID) == nil {
		t.Fatalf("answer %d: sends began=%t, author released at selection=%t, reacquired=%t, event settled=%t",
			answer.ID, sending.Load(), releasedAtSelection, reacquired, publishedAt(t, rig.database, answer.ID) != nil)
	}
	publisher.scan(ctx, unfenced{})
	var copies int
	for _, item := range recipient.receivedNow(t, rig.client) {
		if item.EventID == key {
			copies++
		}
	}
	if copies != 1 {
		t.Fatalf("the author reacquired controller and the outbox settled answer %d, but the inbox had %d copies, want one", answer.ID, copies)
	}
	_, _, destinations := eventState(t, rig.database, answer.ID)
	if !slices.Contains(destinations, contracts.LegacyAgentSubject(feedHolder)) && !slices.Contains(destinations, contracts.AgentSubject("TT", feedHolder)) {
		t.Fatalf("the outbox recorded destinations %v for answer %d, want the author's session", destinations, answer.ID)
	}
}

func TestAnAddressedReplyLeavesOutASessionThatLeftTheThreadUnlessAMentionOrAControllerRoleKeepsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		mentioned  bool
		controller bool
		want       bool
	}{
		{name: "a session that left the thread", want: false},
		{name: "a session that left the thread whose failed mention decides its copy", mentioned: true, want: true},
		{name: "a current controller that left the thread", controller: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newRoleRig(t)
			const issue = "TT-1"
			seedIssue(t, rig.database, issue, nil)
			if tc.controller {
				rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{SelfSubscribed: true})
			}
			alice := model.Actor{Kind: "user", ID: "alice"}
			leaver := model.Actor{Kind: "session", ID: feedHolder}
			stayer := model.Actor{Kind: "session", ID: "ses_thread_stayer"}
			root := seedThreadComment(t, rig.database, issue, "", alice, nil)
			own := seedThreadComment(t, rig.database, issue, "", leaver, &root)
			seedThreadComment(t, rig.database, issue, "", stayer, &root)
			chooseThread(t, rig.database, root, leaver.ID, false)
			reply := seedThreadComment(t, rig.database, issue, "", alice, &root)
			var mentioned []string
			if tc.mentioned {
				seedMentionDelivery(t, rig.database, reply, leaver.ID, "failed")
				mentioned = append(mentioned, leaver.ID)
			}
			event := appendIssueCommentEvent(t, rig.database, rig.broker, issue, "comment.created", alice,
				model.Comment{ID: reply, ReplyTo: &root, Answers: &own}, mentioned...)
			if tc.mentioned {
				seedIntents(t, rig.database, event, reply)
			}
			selected, err := SelectWriteDestinations(t.Context(), t.Context, rig.deps(), []int64{event.ID})
			if err != nil || len(selected) != 1 {
				t.Fatalf("write selection of the reply %d = %+v (%v), want one", event.ID, selected, err)
			}
			sessions := map[string]bool{}
			for _, item := range selected[0].Items {
				if item.Kind == "session" {
					sessions[item.ID] = true
				}
			}
			if !sessions[stayer.ID] || sessions[leaver.ID] != tc.want {
				t.Fatalf("the reply that answers %s's comment names sessions %v; want %s named %t and %s, which stayed, named",
					leaver.ID, sessions, leaver.ID, tc.want, stayer.ID)
			}
		})
	}
}

func TestAutomaticFactsWaitForANonControllerArchitect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, kind     string
		late           bool
		otherArchitect bool
	}{
		{name: "child status", kind: contracts.DispatchChildStatus},
		{name: "human document edit", kind: "artifact.human_edited"},
		{name: "claim after direct destinations were chosen", kind: "artifact.human_edited", late: true},
		{name: "ordinary route claims after planning", kind: "artifact.human_edited", late: true, otherArchitect: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRoleRig(t)
			ctx := t.Context()
			const issue, successor = "TT-1", "ses_fact_architect_successor"
			entry := roleresolution.SessionEntry{SelfSubscribed: true}
			var route *string
			initialControllers := map[string]string{}
			if tc.late {
				rig.claim(t, "work-architect", feedHolder, entry)
				route = new("session:" + feedHolder)
			} else {
				rig.claim(t, feedRole, feedHolder, entry)
				initialControllers[feedRole] = feedHolder
			}
			gate := rig.serveDeliveryAuthority(t, initialControllers)
			controller := rig.receiver(t, feedHolder)
			architect := rig.receiver(t, successor)
			seedIssue(t, rig.database, issue, route)
			architectSession := feedHolder
			if tc.otherArchitect {
				architectSession = successor
			}
			if _, err := rig.database.Pool.Exec(ctx, `insert into issue_role_session_holders
				(issue_key, role, session, claim, daemon_proven) values ($1, 'architect', $2, 'work-architect', true)`,
				issue, architectSession); err != nil {
				t.Fatal(err)
			}
			author := model.Actor{Kind: "user", ID: "alice"}
			var payload any
			if tc.kind == contracts.DispatchChildStatus {
				if _, err := rig.database.Pool.Exec(ctx, `insert into issues
					(key, project_key, number, title, created_by, rank, parent_key)
					values ('TT-2', 'TT', 2, 'Child project work', '{"kind":"user","id":"alice"}', 'X', $1)`,
					issue); err != nil {
					t.Fatal(err)
				}
				payload = model.ChildStatusEventPayload{ChildKey: "TT-2", From: "todo", To: "in_progress"}
			} else {
				payload = model.ArtifactHumanEditedEventPayload{ArtifactID: seedDocument(t, rig.database, new(issue), "notes", author)}
			}
			event := appendEvent(t, rig.database, rig.broker, model.Event{
				IssueKey: new(issue), Type: tc.kind, Actor: author, Notify: true, Payload: payload,
			})

			deps := rig.deps()
			deps.ControllerDeliveryGate = true
			claimed := !tc.late
			if tc.late {
				deps.Publisher = rig.client
				deps.RoleClaims = replyClaimRead{Buckets: deps.RoleClaims.(*roleresolution.Buckets), read: func(map[string]struct{}) {
					if !claimed {
						if err := rig.claimWithDeliveryAuthority(ctx, gate, feedRole, feedHolder, entry); err != nil {
							t.Error(err)
							return
						}
						claimed = true
					}
				}}
			}
			outbox := holding(t, deps)
			outbox.scan(ctx, unfenced{})
			if !claimed {
				t.Fatal("the holder did not take the controller role after the batch's selection read")
			}
			if got := controller.receivedNow(t, rig.client); len(got) != 0 {
				t.Fatalf("controller got %d automatic copies of %s %d, want zero", len(got), tc.kind, event.ID)
			}
			if tc.otherArchitect {
				if got := architect.receivedNow(t, rig.client); len(got) != 1 || got[0].EventID != envelopeKey(event.ID) || publishedAt(t, rig.database, event.ID) == nil {
					t.Fatalf("eligible architect got %v, want one copy of %s %d and a settled event", got, tc.kind, event.ID)
				}
				return
			}
			owed, _, attempts, _ := eventRecord(t, rig.database, event.ID)
			if !slices.Equal(owed, []string{model.OwedIssueArchitect}) || attempts != 0 || publishedAt(t, rig.database, event.ID) != nil {
				t.Fatalf("fact owes %v after %d failures, want unpublished and waiting only for the issue architect", owed, attempts)
			}
			if _, err := rig.database.Pool.Exec(ctx, `update issue_role_session_holders set session = $2
				where issue_key = $1 and role = 'architect'`, issue, successor); err != nil {
				t.Fatal(err)
			}
			dueNow(t, rig.database, event.ID)
			outbox.scan(ctx, unfenced{})
			if got := architect.receivedNow(t, rig.client); len(got) != 1 || got[0].EventID != envelopeKey(event.ID) || publishedAt(t, rig.database, event.ID) == nil {
				t.Fatalf("successor got %v, want one copy of %s %d and a settled event", got, tc.kind, event.ID)
			}
		})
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
			ID: 1, IssueKey: new("TT-1"), Actor: alice, Type: "ask.answered", Notify: true,
			Payload: answeredPayload(model.Ask{ID: ask, Kind: "approval"}, "session:explicit-answer-party"),
		}},
		{"private project", "from projects where key = any", model.Event{
			ID: 2, IssueKey: new("TT-1"), Actor: alice, Type: contracts.DispatchChildStatus, Notify: true,
			Payload: model.ChildStatusEventPayload{ChildKey: "PRIV-1"},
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
			if tc.name == "carried approval" {
				read, err := loadLookups(ctx, database.Pool, nil, want)
				if err != nil {
					t.Fatal(err)
				}
				selected, err := eventDestinations(bad, read)
				if err != nil || !slices.ContainsFunc(selected.list, func(d destination) bool {
					return d.subject == contracts.LegacyAgentSubject("should-not-send")
				}) {
					t.Fatalf("a notifying approval with a successful read did not select its ordinary route: %+v, %v", selected.list, err)
				}
			}
			fault := errors.New("one recipient statement refused")
			db := &refusedRecipientQuery{Queryer: database.Pool, part: tc.queryPart, err: fault}
			found, err := loadLookups(ctx, db, nil, want)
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

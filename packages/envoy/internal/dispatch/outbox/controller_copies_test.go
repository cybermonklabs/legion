package outbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/session"
)

func TestControllerOnlyGetsDeliberateOutboxCopies(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const issue = "TT-1"
	const holder = "ses_current_controller"
	const other = "ses_other_recipient"
	const role = "legion-zz-controller"
	const vacant = "legion-tt-controller"
	const alias = "issue-reviewer"
	person := model.Actor{Kind: "user", ID: "alice"}
	controller := model.Actor{Kind: "session", ID: holder}
	participant := model.Actor{Kind: "session", ID: other}
	acting := model.Actor{Kind: "user", ID: "alice", Act: &model.ActorAct{Session: "ses_person_agent"}}
	seedIssue(t, rig.database, issue, nil)
	exec := func(t *testing.T, query string, args ...any) {
		t.Helper()
		if _, err := rig.database.Pool.Exec(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(t, `insert into projects (key, name, default_assignee) values ('ZZ', 'Other project', 'alice')`)
	rig.claim(t, role, holder, session.SessionEntry{Delivery: session.DeliveryConsumer})
	rig.claim(t, alias, holder, session.SessionEntry{Delivery: session.DeliveryConsumer})

	ownedRoot := seedComment(t, rig.database, issue, controller, "Controller started this thread.", nil)
	ownedReply := seedComment(t, rig.database, issue, participant, "A later participant.", &ownedRoot)
	otherRoot := seedComment(t, rig.database, issue, participant, "Another agent started this thread.", nil)
	otherReply := seedComment(t, rig.database, issue, controller, "Controller only participated.", &otherRoot)
	ownedMessage := seedMessage(t, rig.database, issue, controller, "Controller started this message thread.", nil)
	ownedMessageReply := seedMessage(t, rig.database, issue, participant, "A later message.", &ownedMessage)
	otherMessage := seedMessage(t, rig.database, issue, participant, "Another agent started this message thread.", nil)
	otherMessageReply := seedMessage(t, rig.database, issue, controller, "Controller only replied.", &otherMessage)
	ownedAsk := seedAsk(t, rig.database, issue, controller, "Controller asked this question.")
	otherAsk := seedAsk(t, rig.database, issue, participant, "Controller follows this question.")
	seedFollower(t, rig.database, ownedAsk, other)
	seedFollower(t, rig.database, otherAsk, holder)

	for _, tc := range []struct {
		name, kind, route, claimant string
		actor                       model.Actor
		payload                     map[string]any
		wantSessions                []string
		wantRoles                   []string
	}{
		{name: "route to a session in another project", kind: "issue.updated", route: "session:" + holder},
		{name: "route to a claimed controller role", kind: "issue.updated", route: "role:" + role},
		{name: "route to a vacant controller role", kind: "issue.updated", route: "role:" + vacant},
		{name: "route to another role held by the controller", kind: "issue.updated", route: "role:" + alias},
		{name: "current claimant", kind: "comment.created", claimant: holder, route: "session:" + other, wantSessions: []string{other}},
		{name: "previous claimant", kind: "issue.released", route: "session:" + other, payload: map[string]any{"previous_claim": map[string]any{"actor": controller}}, wantSessions: []string{other}},
		{name: "unsubscribed session", kind: "subscription.removed", route: "session:" + other, payload: map[string]any{"session_id": holder}, wantSessions: []string{other}},
		{name: "ask follower change", kind: "ask.follower_removed", payload: map[string]any{"session_id": holder}},
		{name: "thread follower change", kind: "thread.follower_added", payload: map[string]any{"session_id": holder}},
		{name: "prior comment participant", kind: "comment.created", payload: map[string]any{"reply_to": otherReply}, wantSessions: []string{other}},
		{name: "prior message participant", kind: "message.answered", payload: map[string]any{"in_reply_to": otherMessageReply}, route: "session:" + other, wantSessions: []string{other}},
		{name: "root comment author overlaps route and claimant", kind: "comment.created", payload: map[string]any{"reply_to": ownedReply}, route: "session:" + holder, claimant: holder, wantSessions: []string{holder, other}},
		{name: "agent replies under root comment", kind: "comment.created", actor: participant, payload: map[string]any{"reply_to": ownedRoot}},
		{name: "agent acting for person replies under root comment", kind: "comment.created", actor: acting, payload: map[string]any{"reply_to": ownedReply}, wantSessions: []string{other}},
		{name: "root author hears a nested message reply", kind: "message.answered", payload: map[string]any{"in_reply_to": ownedMessageReply}, wantSessions: []string{holder, other}},
		{name: "root author does not hear a resolution", kind: "comment.resolved", payload: map[string]any{"id": ownedRoot}},
		{name: "ask author hears a person answer", kind: "ask.answered", payload: map[string]any{"id": ownedAsk}, wantSessions: []string{holder, other}},
		{name: "ask author hears a person reply", kind: "comment.created", payload: map[string]any{"ask_id": ownedAsk}, wantSessions: []string{holder, other}},
		{name: "ask author does not hear an agent reply", kind: "comment.created", actor: model.Actor{Kind: "session", ID: "ses_third"}, payload: map[string]any{"ask_id": ownedAsk}, wantSessions: []string{other}},
		{name: "ask author does not hear an agent acting for a person", kind: "ask.answered", actor: acting, payload: map[string]any{"id": ownedAsk}, wantSessions: []string{other}},
		{name: "an answer does not reach a mere follower", kind: "ask.answered", payload: map[string]any{"id": otherAsk}, wantSessions: []string{other}},
		{name: "an answer explicitly names a session", kind: "ask.answered", payload: map[string]any{"id": otherAsk, "named_targets": []string{"session:" + holder, "session:" + holder}}, wantSessions: []string{holder, other}},
		{name: "an answer explicitly names a role", kind: "ask.answered", route: "role:" + role, payload: map[string]any{"id": otherAsk, "named_targets": []string{"role:" + role}}, wantSessions: []string{other}, wantRoles: []string{role}},
		{name: "an answer names the holder and their role", kind: "ask.answered", payload: map[string]any{"id": otherAsk, "named_targets": []string{"session:" + holder, "role:" + role}}, wantSessions: []string{other}, wantRoles: []string{role}},
		{name: "an answer explicitly names a vacant role", kind: "ask.answered", payload: map[string]any{"id": otherAsk, "named_targets": []string{"role:" + vacant}}, wantSessions: []string{other}, wantRoles: []string{vacant}},
		{name: "an agent names a role and session for a person", kind: "ask.answered", actor: acting, payload: map[string]any{"id": otherAsk, "named_targets": []string{"role:" + role, "session:" + holder, "session:" + other}}, wantSessions: []string{other}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var route *string
			if tc.route != "" {
				route = &tc.route
			}
			exec(t, `update issues set route = $2, claimed_by = null, claimed_at = null where key = $1`, issue, route)
			if tc.claimant != "" {
				claimIssue(t, rig.database, issue, model.Actor{Kind: "session", ID: tc.claimant})
			}
			actor := tc.actor
			if actor.Kind == "" {
				actor = person
			}
			event := appendEvent(t, rig.database, rig.broker, model.Event{IssueKey: new(issue), Type: tc.kind, Actor: actor, Payload: tc.payload})
			assertControllerCopyRecipients(t, rig, event, []string{holder, other}, map[string]string{role: holder, vacant: "", alias: holder}, tc.wantSessions, tc.wantRoles)
			if slices.Contains(tc.wantSessions, holder) || slices.Contains(tc.wantRoles, role) {
				assertRawControllerContact(t, lastControllerCopy(t, rig, holder), event.ID, true)
			}
			if slices.Contains(tc.wantRoles, vacant) {
				copies := keptCopies(t, rig.client, vacant)
				if len(copies) == 0 {
					t.Fatal("no copy kept for the named role")
				}
				assertRawControllerContact(t, copies[len(copies)-1], event.ID, true)
			}
			if tc.name == "ask author hears a person answer" {
				assertRawControllerContact(t, lastControllerCopy(t, rig, other), event.ID, false)
			}
			if tc.name == "root comment author overlaps route and claimant" {
				stored, err := rig.client.JS().GetLastMsg(bus.Stream, contracts.LegacyDispatchIssueSubject(issue, event.Type))
				if err != nil {
					t.Fatal(err)
				}
				var owner contracts.Envelope
				if err := json.Unmarshal(stored.Data, &owner); err != nil {
					t.Fatal(err)
				}
				assertRawControllerContact(t, owner, event.ID, false)
			}
		})
	}
}

func TestControllerClaimIsReadAtBothAudienceAndPublication(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const issue = "TT-1"
	const holder = "ses_controller_after_write"
	const role = "legion-tt-controller"
	seedIssue(t, rig.database, issue, new("session:"+holder))
	person := model.Actor{Kind: "user", ID: "alice"}
	root := seedComment(t, rig.database, issue, model.Actor{Kind: "session", ID: holder}, "I started this thread.", nil)
	reply := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(issue), Type: "comment.created", Actor: person,
		Payload: map[string]any{"reply_to": root},
	})
	assertControllerCopyRecipients(t, rig, reply, []string{holder}, nil, []string{holder}, nil)
	assertRawControllerContact(t, lastControllerCopy(t, rig, holder), reply.ID, true)

	event := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(issue), Type: "issue.updated", Actor: person,
	})
	assertControllerWriteRecipients(t, rig, event, []string{holder}, nil)
	rig.claimRegisteredAt(t, role, holder, session.LiveWindow+time.Second)
	assertControllerCopyRecipients(t, rig, event, []string{holder}, map[string]string{role: holder}, nil, nil)
}

func TestControllerClaimAlsoFiltersHeldCommentCopies(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const issue = "T-1"
	const role = "legion-tt-controller"
	const holder = "ses_controller_after_hold"
	const other = "ses_ordinary_reader"
	person := model.Actor{Kind: "user", ID: "alice"}
	controller := model.Actor{Kind: "session", ID: holder}
	seedIssue(t, rig.database, issue, nil)
	root := seedComment(t, rig.database, issue, controller, "The controller started this thread.", nil)
	ask := seedAsk(t, rig.database, issue, controller, "The controller asked this question.")
	expected := make(map[int64]bool)
	contact := make(map[int64]bool)
	for _, tc := range []struct {
		session, replyTo, askID, target string
		roleCopy, acting, wantsCopy     bool
	}{
		{session: holder},
		{session: holder, roleCopy: true},
		{session: holder, target: "session:" + holder, wantsCopy: true},
		{session: holder, target: "role:" + role, roleCopy: true, wantsCopy: true},
		{session: holder, target: "session:" + holder, acting: true},
		{session: holder, target: "role:" + role, roleCopy: true, acting: true},
		{session: holder, target: "session:" + holder, roleCopy: true, wantsCopy: true},
		{session: holder, replyTo: root, wantsCopy: true},
		{session: holder, askID: ask, wantsCopy: true},
		{session: other, wantsCopy: true},
	} {
		actor := person
		if tc.acting {
			actor.Act = &model.ActorAct{Session: "ses_acting_agent"}
		}
		comment := seedComment(t, rig.database, issue, actor, "A held reply.", nil)
		if tc.target != "" {
			seedDelivery(t, rig.database, comment, tc.target, tc.session, "failed")
		}
		e := appendEvent(t, rig.database, rig.broker, model.Event{
			IssueKey: new(issue), Type: "comment.created", Actor: actor,
			Payload: map[string]any{"id": comment, "reply_to": tc.replyTo, "ask_id": tc.askID},
		})
		expected[e.ID] = tc.wantsCopy
		if tc.wantsCopy {
			contact[e.ID] = tc.session == holder
		}
		if _, err := rig.database.Pool.Exec(t.Context(), `update events set published_at = now() where id = $1`, e.ID); err != nil {
			t.Fatal(err)
		}
		destination := contracts.LegacyAgentSubject(tc.session)
		if tc.roleCopy {
			destination = contracts.RoleTopicPrefix + role
		}
		if _, err := rig.database.Pool.Exec(t.Context(), `
			insert into comment_fallback_copies (comment_id, destination, event_id, session_id)
			values ($1, $2, $3, $4)
		`, comment, destination, e.ID, tc.session); err != nil {
			t.Fatal(err)
		}
	}
	rig.claim(t, role, holder, session.SessionEntry{Delivery: session.DeliveryConsumer})
	holding(t, rig.deps()).publishFallbackCopies(t.Context(), unfenced{})
	for id, want := range expected {
		var published, settled bool
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select published, settled_at is not null
			from comment_fallback_copies where event_id = $1
		`, id).Scan(&published, &settled); err != nil {
			t.Fatal(err)
		}
		if published != want || !settled {
			t.Errorf("held event %d: published=%v, settled=%v, want published=%v and settled", id, published, settled, want)
		}
	}
	if got := storedCopies(t, rig.client, contracts.LegacyAgentSubject(holder)); got != 5 {
		t.Errorf("controller got %d held copies, want two replies and three named mentions", got)
	}
	if got := storedCopies(t, rig.client, contracts.LegacyAgentSubject(other)); got != 1 {
		t.Errorf("ordinary reader got %d held copies, want 1", got)
	}
	for id, count := range map[string]int{holder: 5, other: 1} {
		seq := uint64(1)
		for range count {
			stored, err := rig.client.NextStoredMessage(t.Context(), contracts.LegacyAgentSubject(id), seq)
			if err != nil {
				t.Fatal(err)
			}
			item := envelopeOf(t, stored)
			var raw struct {
				ID int64 `json:"id"`
			}
			if err := json.Unmarshal([]byte(item.Payload), &raw); err != nil {
				t.Fatal(err)
			}
			want, ok := contact[raw.ID]
			if !ok {
				t.Fatalf("unexpected held copy %s", item.EventID)
			}
			assertRawControllerContact(t, item, raw.ID, want)
			delete(contact, raw.ID)
			seq = stored.Sequence + 1
		}
	}
	if len(contact) != 0 {
		t.Errorf("did not read the held copies of events %v", contact)
	}
}

func TestControllerClaimReadFailureDefersOnlyUnclassifiedCopies(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const issue = "TT-1"
	const routed = "ses_unclassified"
	const addressed = "ses_deliberate_answer_recipient"
	seedIssue(t, rig.database, issue, new("session:"+routed))
	person := model.Actor{Kind: "user", ID: "alice"}
	ask := seedAsk(t, rig.database, issue, person, "Who should take this?")
	e := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(issue), Type: "ask.answered", Actor: person,
		Payload: map[string]any{"id": ask, "named_targets": []string{"session:" + addressed}},
	})
	deps := rig.deps()
	deps.RoleClaims = unreadableRoleClaims{}
	answers, err := SelectWriteDestinations(t.Context(), deps, []int64{e.ID})
	if !errors.Is(err, errRoleBucketUnreachable) || len(answers) != 1 {
		t.Fatalf("write audience = %+v, %v, want role-claim read error", answers, err)
	}
	if got := answers[0]; len(got.Subjects) != 2 || len(got.Items) != 1 || got.Items[0].ID != addressed {
		t.Errorf("partial audience = %+v, want owner topics and explicit recipient %s", got, addressed)
	}
	holding(t, deps).scan(t.Context(), unfenced{})
	if publishedAt(t, rig.database, e.ID) != nil {
		t.Error("outbox marked an event published before it classified the routed recipient")
	}
	attempts, failure, _ := eventState(t, rig.database, e.ID)
	if attempts == 0 || failure == nil {
		t.Errorf("outbox did not record the claim read failure: %d attempts, %s", attempts, publishFailure(failure))
	}
	if got := storedCopies(t, rig.client, contracts.LegacyAgentSubject(routed)); got != 0 {
		t.Errorf("unclassified session got %d copies, want 0", got)
	}
	if got := storedCopies(t, rig.client, contracts.LegacyAgentSubject(addressed)); got != 1 {
		t.Errorf("explicit answer recipient got %d copies, want 1", got)
	}
}

func TestControllerMentionFallbackRequiresAPersonAndTheActualAddress(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const issue = "T-1"
	const holder = "ses_mentioned_controller"
	const role = "legion-tt-controller"
	const other = "ses_other_mention"
	seedIssue(t, rig.database, issue, nil)
	rig.claim(t, role, holder, session.SessionEntry{Delivery: session.DeliveryConsumer})
	const alias = "also-reviewer"
	rig.claim(t, alias, holder, session.SessionEntry{Delivery: session.DeliveryConsumer})
	for _, tc := range []struct {
		name, route, target, session, attempt string
		acting, want                          bool
	}{
		{name: "failed session mention", route: "session:" + holder, target: "session:" + holder, session: holder, attempt: "failed", want: true},
		{name: "abandoned session mention", route: "session:" + holder, target: "session:" + holder, session: holder, attempt: "abandoned", want: true},
		{name: "abandoned role mention", route: "role:" + role, target: "role:" + role, session: holder, attempt: "abandoned", want: true},
		{name: "unbound role mention on a session route", route: "session:" + holder, target: "role:" + role, attempt: "abandoned", want: true},
		{name: "unbound alias mention that resolves to the controller", route: "session:" + holder, target: "role:" + alias, attempt: "failed", want: true},
		{name: "a delivered unbound role mention needs no second copy", route: "session:" + holder, target: "role:" + role, attempt: "sent"},
		{name: "session mention on a role route", route: "role:" + role, target: "session:" + holder, session: holder, attempt: "failed", want: true},
		{name: "acting user cannot use a session mention fallback", route: "session:" + holder, target: "session:" + holder, session: holder, attempt: "abandoned", acting: true},
		{name: "acting user cannot use a role mention fallback", route: "role:" + role, target: "role:" + role, session: holder, attempt: "failed", acting: true},
		{name: "mention of someone else does not permit the route", route: "session:" + holder, target: "session:" + other, session: other, attempt: "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := rig.database.Pool.Exec(t.Context(), `update issues set route = $2 where key = $1`, issue, tc.route); err != nil {
				t.Fatal(err)
			}
			actor := model.Actor{Kind: "user", ID: "alice"}
			if tc.acting {
				actor.Act = &model.ActorAct{Session: "ses_acting_agent"}
			}
			comment := seedComment(t, rig.database, issue, actor, "A mention.", nil)
			seedDelivery(t, rig.database, comment, tc.target, tc.session, tc.attempt)
			event := appendEvent(t, rig.database, rig.broker, model.Event{
				IssueKey: new(issue), Type: "comment.created", Actor: actor,
				Payload: map[string]any{
					"id": comment, "mentions": []any{map[string]any{"target": tc.target}},
					"suppress_route": tc.route == tc.target, "suppressed_route": tc.route, "suppressed_route_session_id": tc.session,
				},
			})
			subject := contracts.LegacyAgentSubject(holder)
			before := storedCopies(t, rig.client, subject)
			holding(t, rig.deps()).scan(t.Context(), unfenced{})
			if publishedAt(t, rig.database, event.ID) == nil {
				attempts, failure, _ := eventState(t, rig.database, event.ID)
				t.Fatalf("event %d not published: %d attempts, %s", event.ID, attempts, publishFailure(failure))
			}
			want := uint64(0)
			if tc.want {
				want = 1
			}
			if got := storedCopies(t, rig.client, subject) - before; got != want {
				t.Errorf("controller got %d copies, want %d", got, want)
			}
			if tc.want {
				item := lastControllerCopy(t, rig, holder)
				assertRawControllerContact(t, item, event.ID, true)
				if tc.session != "" {
					wantKey := contracts.AgentSendDedupeKey(holder, model.CommentMentionIdempotencyKey(comment, tc.target, "steer"))
					if item.DedupeKey != wantKey {
						t.Errorf("controller copy key = %q, want mention key %q", item.DedupeKey, wantKey)
					}
				}
			}
			var state string
			if err := rig.database.Pool.QueryRow(t.Context(), `select state from comment_deliveries where comment_id = $1`, comment).Scan(&state); err != nil {
				t.Fatal(err)
			}
			wantState := tc.attempt
			if wantState == "abandoned" {
				wantState = "failed"
			}
			if state != wantState {
				t.Errorf("attempt state = %q, want %q", state, wantState)
			}
		})
	}
}

func TestControllerNestedReplyRetriesWhenClaimsCannotBeRead(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const issue = "TT-1"
	const holder = "ses_unread_controller"
	seedIssue(t, rig.database, issue, nil)
	rig.claim(t, "legion-tt-controller", holder, session.SessionEntry{Delivery: session.DeliveryConsumer})
	person := model.Actor{Kind: "user", ID: "alice"}
	root := seedMessage(t, rig.database, issue, model.Actor{Kind: "session", ID: holder}, "Root.", nil)
	mid := seedMessage(t, rig.database, issue, person, "First reply.", &root)
	event := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(issue), Type: "message.answered", Actor: person, Payload: map[string]any{"in_reply_to": mid},
	})
	deps := rig.deps()
	deps.RoleClaims = unreadableRoleClaims{}
	if _, err := SelectWriteDestinations(t.Context(), deps, []int64{event.ID}); !errors.Is(err, errRoleBucketUnreachable) {
		t.Errorf("write audience error = %v, want role-claim read error", err)
	}
	holding(t, deps).scan(t.Context(), unfenced{})
	if publishedAt(t, rig.database, event.ID) != nil {
		t.Fatal("the event settled with its nested reply still owed")
	}
	dueNow(t, rig.database, event.ID)
	assertControllerCopyRecipients(t, rig, event, []string{holder}, nil, []string{holder}, nil)
}

func TestControllerAnswerNamingGoneHolderAndRoleKeepsOneCopy(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const issue = "TT-1"
	const holder = "ses_gone_controller"
	const role = "legion-tt-controller"
	seedIssue(t, rig.database, issue, nil)
	rig.claimRegisteredAt(t, role, holder, session.GoneHorizon+time.Minute)
	person := model.Actor{Kind: "user", ID: "alice"}
	ask := seedAsk(t, rig.database, issue, person, "Go ahead?")
	event := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(issue), Type: "ask.answered", Actor: person,
		Payload: map[string]any{"id": ask, "named_targets": []string{"session:" + holder, "role:" + role}},
	})
	assertControllerCopyRecipients(t, rig, event, []string{holder}, map[string]string{role: ""}, nil, []string{role})
}

func assertControllerWriteRecipients(t *testing.T, rig *roleRig, event model.Event, wantSessions, wantRoles []string) {
	t.Helper()
	answers, err := SelectWriteDestinations(t.Context(), rig.deps(), []int64{event.ID})
	if err != nil || len(answers) != 1 {
		t.Fatalf("write audience for event %d: %+v, %v", event.ID, answers, err)
	}
	var gotSessions, gotRoles []string
	for _, item := range answers[0].Items {
		switch item.Kind {
		case "session":
			gotSessions = append(gotSessions, item.ID)
		case "role":
			gotRoles = append(gotRoles, item.ID)
		default:
			t.Errorf("unexpected recipient: %+v", item)
		}
	}
	if got, want := len(answers[0].Subjects), 2; got != want {
		t.Errorf("owner subjects = %v, want %d", answers[0].Subjects, want)
	}
	if !slices.Equal(sortedRecipientIDs(gotSessions), sortedRecipientIDs(wantSessions)) || !slices.Equal(sortedRecipientIDs(gotRoles), sortedRecipientIDs(wantRoles)) {
		t.Errorf("write audience sessions %v / roles %v, want sessions %v / roles %v", gotSessions, gotRoles, wantSessions, wantRoles)
	}
}

func sortedRecipientIDs(ids []string) []string {
	out := slices.Clone(ids)
	slices.Sort(out)
	return out
}

func lastControllerCopy(t *testing.T, rig *roleRig, sessionID string) contracts.Envelope {
	t.Helper()
	stored, err := rig.client.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(sessionID))
	if err != nil {
		t.Fatal(err)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil {
		t.Fatal(err)
	}
	return item
}

func assertRawControllerContact(t *testing.T, item contracts.Envelope, eventID int64, want bool) {
	t.Helper()
	var raw struct {
		ID      int64           `json:"id"`
		Contact json.RawMessage `json:"controller_contact"`
	}
	if err := json.Unmarshal([]byte(item.Payload), &raw); err != nil {
		t.Fatal(err)
	}
	if item.Source != "dispatch" || item.SourceEventID != fmt.Sprint(eventID) ||
		item.EventID != fmt.Sprintf("dispatch-%d", eventID) || raw.ID != eventID {
		t.Fatalf("raw frame has identity %s/%s/%s, payload id %d; want Dispatch event %d",
			item.Source, item.SourceEventID, item.EventID, raw.ID, eventID)
	}
	if want && string(raw.Contact) != "true" {
		t.Errorf("raw copy %s to %s lacks controller_contact:true", item.EventID, item.Topic)
	}
	if !want && raw.Contact != nil {
		t.Errorf("automatic raw copy %s to %s carries controller_contact:%s", item.EventID, item.Topic, raw.Contact)
	}
}

func assertControllerCopyRecipients(t *testing.T, rig *roleRig, event model.Event, sessions []string, roleHolders map[string]string, wantSessions, wantRoles []string) {
	t.Helper()
	assertControllerWriteRecipients(t, rig, event, wantSessions, wantRoles)
	before := make(map[string]uint64)
	for _, id := range sessions {
		before[id] = storedCopies(t, rig.client, contracts.LegacyAgentSubject(id))
	}
	beforeKept := make(map[string]int)
	for id := range roleHolders {
		beforeKept[id] = len(keptCopies(t, rig.client, id))
	}
	outbox := holding(t, rig.deps())
	outbox.scan(t.Context(), unfenced{})
	if publishedAt(t, rig.database, event.ID) == nil {
		attempts, failure, _ := eventState(t, rig.database, event.ID)
		t.Fatalf("event %d not published: %d attempts, %s", event.ID, attempts, publishFailure(failure))
	}
	for _, id := range sessions {
		want := uint64(0)
		if slices.Contains(wantSessions, id) || slices.ContainsFunc(wantRoles, func(role string) bool { return roleHolders[role] == id }) {
			want = 1
		}
		if got := storedCopies(t, rig.client, contracts.LegacyAgentSubject(id)) - before[id]; got != want {
			t.Errorf("session %s got %d new copies, want %d", id, got, want)
		}
	}
	for id, holder := range roleHolders {
		want := 0
		if holder == "" && slices.Contains(wantRoles, id) {
			want = 1
		}
		if got := len(keptCopies(t, rig.client, id)) - beforeKept[id]; got != want {
			t.Errorf("role %s got %d new kept copies, want %d", id, got, want)
		}
	}
}

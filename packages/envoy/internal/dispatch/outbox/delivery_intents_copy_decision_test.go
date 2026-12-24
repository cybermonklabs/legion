package outbox

import (
	"context"
	"maps"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/roles"
)

func TestAKeptRouteCopyOfACommentWithIntentsFollowsItsMentions(t *testing.T) {
	t.Parallel()
	role := legionclaim.RoleToken("t", "T-1", "reviewer")
	roleTarget := "role:" + role
	const session = "s1"
	for _, row := range []struct {
		name        string
		target      string
		sessionID   string
		intentState string
		wantState   sendState
		wantKeys    func(comment string) map[string]string
	}{
		{
			name: "the comment mentions the role", target: roleTarget, intentState: "kept", wantState: skipped,
		},
		{
			name: "the comment mentions a session", target: "session:" + session, sessionID: session, intentState: "sent",
			wantState: unsent,
			wantKeys: func(comment string) map[string]string {
				return map[string]string{session: contracts.AgentSendDedupeKey(session,
					model.CommentMentionIdempotencyKey(comment, "session:"+session, "steer"))}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			const comment = "00000000-0000-0000-0009-000000000001"
			const eventID = int64(9101)
			seedDelivery(t, database, comment, row.target, row.sessionID, "sent")
			if row.intentState == "kept" {
				if _, err := database.Pool.Exec(ctx, `update comment_deliveries set state = 'queued' where comment_id = $1`, comment); err != nil {
					t.Fatalf("settle the mention's attempt queued, as the listener's keep for the role: %v", err)
				}
			}
			addressee := row.sessionID
			if addressee == "" {
				addressee = role
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq,
					addressee, reason, delivery, dedupe_id, state, settled_at)
				values ('comment', $1, $2, 1, $3, 'issue:T-1', 1, $4, 'mention', 'steer', $5, $6, now())
			`, comment, row.target, eventID, addressee, model.CommentMentionIdempotencyKey(comment, row.target, "steer"), row.intentState); err != nil {
				t.Fatalf("seed the mention's settled intent: %v", err)
			}
			event := model.Event{
				ID: eventID, IssueKey: new("T-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: map[string]any{
					"id":               comment,
					"mentions":         []any{map[string]any{"target": row.target, "delivery": "steer", "session_id": nil}},
					"suppress_route":   row.target == roleTarget,
					"suppressed_route": roleTarget,
				},
				Notify: true, CreatedAt: fixtureTime,
			}
			item, err := envelope(event, "", nil)
			if err != nil {
				t.Fatalf("envelope: %v", err)
			}
			batched := &batchEvent{
				pendingEvent: pendingEvent{event: event, routing: routing{route: new(roleTarget)}},
				item:         item,
				delivered:    map[string]struct{}{},
			}
			deps := Deps{Store: database}
			want := newWanted()
			_, _ = eventDestinations(ctx, deps, batched, want)
			found, err := loadLookups(ctx, database.Pool, want)
			if err != nil {
				t.Fatalf("load the batch's lookups: %v", err)
			}
			to, err := eventDestinations(ctx, deps, batched, found)
			if err != nil {
				t.Fatalf("the event's destinations: %v", err)
			}
			var route *destination
			for index := range to.list {
				if to.list[index].subject == contracts.RoleTopicPrefix+role {
					route = &to.list[index]
				}
			}
			if route == nil || route.postIntentComment == "" {
				t.Fatalf("the event's destinations hold no route copy decided by the comment's intents: %+v", to.list)
			}
			route.forward = forwardOf(role, item, roles.Resolution{State: roles.Unclaimed}, nil, time.Now())
			if route.forward.keptFor != role {
				t.Fatalf("the route's forward for an unclaimed role keeps for %q, want %q", route.forward.keptFor, role)
			}
			send := &chainSend{dest: *route}
			state, err := decideIntentCopy(ctx, deps, send)
			if err != nil {
				t.Fatalf("decide the route's copy: %v", err)
			}
			if state != row.wantState {
				t.Fatalf("the route's kept copy is decided %v, want %v", state, row.wantState)
			}
			if row.wantKeys == nil {
				return
			}
			if wantKeys := row.wantKeys(comment); !maps.Equal(send.dest.forward.settledKeys, wantKeys) {
				t.Fatalf("the kept copy carries the mention keys %v, want %v", send.dest.forward.settledKeys, wantKeys)
			}
			if send.intentKey != "" {
				t.Fatalf("the kept copy goes under %q, want the event's own key", send.intentKey)
			}
		})
	}
}

func TestACopyGoesOutWhileARoleMentionTheSessionDoesNotHoldIsStillPending(t *testing.T) {
	t.Parallel()
	const role = "d4-reviewer"
	const holder = "s-d4-role-holder"
	const other = "s-d4-role-other"
	listener := newStandInListener(t,
		map[string]string{holder: answersStored, other: answersStored},
		map[string]string{role: holder})
	listener.failRoleLookup(role)
	rig := newRelayRig(t, listener)
	claimIssue(t, rig.database, relayIssue, model.Actor{Kind: "session", ID: other})
	comment := rig.mention(t, "the reviewer, please read the order.", nil, "role:"+role)
	intent := requireCommittedIntents(t, rig.database, comment, 1)[0]
	created := eventOfPost(t, rig.database, "comment.created", comment)

	rig.runRelay(t, nil)
	awaitFailedTry(t, rig.database, intent.ID, 1)
	waitFor(t, "the comment's event settled the batch that tried the role mention", func() bool {
		_, due := nextAttempt(t, rig.database, created)
		return due != nil
	})

	pending := intentByID(t, rig.database, intent.ID)
	if pending.State != model.IntentPending {
		t.Fatalf("the role mention's intent reads %s, want it still pending: the listener's role lookup is down, "+
			"and the copy's decision is what this test is about (%+v)", pending.State, pending)
	}
	if copies := countOfCopies(listener.lanes.of(other), envelopeKey(created)); copies != 1 {
		t.Fatalf("%s's subject holds %d copies of the comment's event %d (%+v), want the one it is owed: %s holds "+
			"none of the comment's roles, so its copy waits for no mention of it",
			other, copies, created, listener.lanes.of(other), other)
	}
	if session := commentAttemptSession(t, rig.database, comment, "role:"+role, 1); session != nil {
		t.Fatalf("the role mention's attempt names the session %q, want none: this test reads the copy decision made "+
			"while an attempt of a role names no session", *session)
	}
}

func commentAttemptSession(t *testing.T, database *store.Store, comment, target string, attempt int) *string {
	t.Helper()
	var session *string
	if err := database.Pool.QueryRow(context.Background(), `
		select session_id from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3
	`, comment, target, attempt).Scan(&session); err != nil {
		t.Fatalf("read the session the attempt %s/%s/%d names: %v", comment, target, attempt, err)
	}
	return session
}

func TestACopyBoundForASessionNoMentionCanNameAsksTheAttemptsNothing(t *testing.T) {
	t.Parallel()
	const mentioned = "s-decide-mentioned"
	const claimant = "s-decide-claimant"
	listener := newStandInListener(t, map[string]string{mentioned: answersStored, claimant: answersStored}, nil)
	rig := newRelayRig(t, listener)
	claimIssue(t, rig.database, relayIssue, model.Actor{Kind: "session", ID: claimant})
	comment := rig.mention(t, "s-decide-mentioned, the order holds.", nil, "session:"+mentioned)
	intent := requireCommittedIntents(t, rig.database, comment, 1)[0]
	created := eventOfPost(t, rig.database, "comment.created", comment)

	tracer := &statementTracer{}
	deps := rig.deps(t)
	deps.Store = tracedStore(t, rig.database, tracer)
	rig.runRelayOn(t, deps, nil)
	awaitIntentSettled(t, rig.database, intent.ID)
	waitFor(t, "the comment's event published", func() bool {
		return publishedAt(t, rig.database, created) != nil
	})

	asked := tracer.matching("from comment_deliveries d", "left join comment_mentions m on m.comment_id = d.comment_id")
	if len(asked) != 1 {
		t.Fatalf("the batch ran %d copy-decision reads (%+v), want the one for %s: no mention of this comment can "+
			"name %s, so its copy asks the attempts nothing", len(asked), asked, mentioned, claimant)
	}
}

func TestTheRelaysSettleFencesItsHoldAfterItsWrites(t *testing.T) {
	t.Parallel()
	const session = "s-fence-order"
	listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
	rig := newRelayRig(t, listener)
	target := "session:" + session
	comment := rig.mention(t, "s-fence-order, the hold's lock goes last.", nil, target)
	intent := requireCommittedIntents(t, rig.database, comment, 1)[0]

	var mu sync.Mutex
	var fenced []string
	relay := rig.relay
	deps := rig.deps(t)
	deps.Intents = func(
		ctx context.Context, relayed model.DeliveryIntent, turn *model.SendTurn, fence model.Fence,
	) (model.IntentOutcome, error) {
		recorded := fence
		recorded.Hold = func(ctx context.Context, tx pgx.Tx) error {
			state := "unread"
			if err := tx.QueryRow(ctx, `
				select state from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3
			`, relayed.PostID, relayed.Target, relayed.Attempt).Scan(&state); err != nil {
				state = "unread: " + err.Error()
			}
			mu.Lock()
			fenced = append(fenced, state)
			mu.Unlock()
			return fence.Lock(ctx, tx)
		}
		return relay(ctx, relayed, turn, recorded)
	}
	rig.runRelayOn(t, deps, nil)
	if settled := awaitIntentSettled(t, rig.database, intent.ID); settled.State != model.IntentSent {
		t.Fatalf("the mention's intent settled as %+v, want sent", settled)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(fenced) != 1 || fenced[0] != model.DeliveryStateSent {
		t.Fatalf("the settle's fence read the attempt as %v, want [%s] once: the hold's lock is the last statement "+
			"before the commit, so the attempt row is written by the time the fence runs",
			fenced, model.DeliveryStateSent)
	}
}

func TestTheRelayStampsTheIntentsFirstTry(t *testing.T) {
	t.Parallel()
	const session = "s-first-tried"
	listener := newStandInListener(t, map[string]string{session: answersStored}, nil)
	rig := newRelayRig(t, listener)
	comment := rig.mention(t, "s-first-tried, the first try is stamped.", nil, "session:"+session)
	intent := requireCommittedIntents(t, rig.database, comment, 1)[0]
	if intent.FirstTriedAt != nil {
		t.Fatalf("the comment's write committed the intent %+v with a first try stamped, want none: the relay stamps it", intent)
	}

	rig.runRelay(t, nil)
	settled := awaitIntentSettled(t, rig.database, intent.ID)
	if settled.State != model.IntentSent {
		t.Fatalf("the mention's intent settled as %+v, want sent", settled)
	}
	if settled.FirstTriedAt == nil {
		t.Fatalf("the settled intent %+v names no first try, want the moment the relay took its claim for the send: "+
			"the listener take-over window is counted from it", settled)
	}
	if settled.ClaimedAt == nil || settled.FirstTriedAt.After(*settled.ClaimedAt) {
		t.Fatalf("the settled intent's first try %v is after its claim %v, want the claim of the try that stamped it",
			settled.FirstTriedAt, settled.ClaimedAt)
	}
}

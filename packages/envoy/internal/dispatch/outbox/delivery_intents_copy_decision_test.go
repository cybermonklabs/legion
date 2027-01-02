package outbox

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/roleresolution"
)

// An issue routed to a role no session holds keeps the route's copy of a new comment for that
// role's next holder (roleForward.keep). For a comment whose mentions are delivery intents
// (dispatch://INFRA-7343, D4), that keep is decided by the comment's own mentions, as the base's
// batch decided it (TD10316f's finding 1):
//   - "the comment mentions the role": the listener kept the mention for the role (attempt
//     queued), so the role's next holder is handed the comment by that keep, and the route's
//     copy is skipped. Kept as well, it would reach that holder a second time, under the event's
//     own key, which no host drops.
//   - "the comment mentions a session": the relay delivered the mention to s1, so the keep carries
//     s1's mention key (contracts.Envelope.MentionDedupeKeys), and s1, claiming the role next,
//     drops the copy.
//   - "a Retry delivered the mention of another role": attempt 1 is still pending for s1, and a
//     later attempt reached that role's next holder. The keep carries both keys, since attempt 1
//     may have landed at s1.
//   - "a Retry delivered a mention that an edit added": attempt 1 is of the edit's event, whose
//     own keep carries its key, so this event's keep leaves it out: s1's host would drop the
//     second of two copies under one key.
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
		retriedTo   string
		ofAnEdit    bool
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
					model.CommentMentionIdempotencyKey(comment, "session:"+session, "steer", 1))}
			},
		},
		{
			name: "a Retry delivered the mention of another role", target: "role:r-moved", sessionID: session,
			intentState: "pending", retriedTo: "s2", wantState: unsent,
			wantKeys: func(comment string) map[string]string {
				return map[string]string{
					session: contracts.AgentSendDedupeKey(session, model.CommentMentionIdempotencyKey(comment, "role:r-moved", "steer", 1)),
					"s2":    contracts.AgentSendDedupeKey("s2", model.CommentMentionIdempotencyKey(comment, "role:r-moved", "steer", 2)),
				}
			},
		},
		{
			name: "a Retry delivered a mention that an edit added", target: "role:r-moved", sessionID: session,
			intentState: "pending", retriedTo: "s2", ofAnEdit: true, wantState: unsent,
			wantKeys: func(comment string) map[string]string {
				return map[string]string{
					"s2": contracts.AgentSendDedupeKey("s2", model.CommentMentionIdempotencyKey(comment, "role:r-moved", "steer", 2)),
				}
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
			rig := &relayRig{database: database}
			const mentionIntent = `
				insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq,
					addressee, reason, delivery, dedupe_id, state, settled_at)
				values ('comment', $1, $2, $3, $4, 'issue:T-1', 1, $5, 'mention', 'steer', $6, $7, case when $7 <> 'pending' then now() end)`
			firstEvent := eventID
			if row.ofAnEdit {
				firstEvent++
			}
			execOne(t, rig, "seed the mention's intent", mentionIntent, comment, row.target, 1, firstEvent, addressee,
				model.CommentMentionIdempotencyKey(comment, row.target, "steer", 1), row.intentState)
			if row.retriedTo != "" {
				execOne(t, rig, "leave attempt 1 pending",
					`update comment_deliveries set state = 'pending' where comment_id = $1`, comment)
				execOne(t, rig, "record the Retry's delivery", `
					insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
					values ($1, $2, 2, 'steer', $3, 'sent')
				`, comment, row.target, row.retriedTo)
				execOne(t, rig, "seed the Retry's intent", mentionIntent, comment, row.target, 2, eventID, row.retriedTo,
					model.CommentMentionIdempotencyKey(comment, row.target, "steer", 2), "sent")
			}
			event := model.Event{
				ID: eventID, IssueKey: new("T-1"), Project: "TT", Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: model.CommentEventPayload{Comment: model.Comment{ID: comment, Mentions: []model.Mention{{Target: row.target, Delivery: "steer"}}}, SuppressRoute: row.target == roleTarget, SuppressedRoute: roleTarget},
				Notify:  true, CreatedAt: fixtureTime,
			}
			item, err := envelope(event, "", nil)
			if err != nil {
				t.Fatalf("envelope: %v", err)
			}
			batched := &batchEvent{
				pendingEvent: pendingEvent{event: event, routing: routing{route: new(roleTarget)}},
				item:         item,
				delivered:    recordedSet{},
			}
			deps := Deps{Store: database}
			want := newWanted()
			_, _ = eventDestinations(batched, want)
			found, err := loadLookups(ctx, database.Pool, nil, want)
			if err != nil {
				t.Fatalf("load the batch's lookups: %v", err)
			}
			to, err := eventDestinations(batched, found)
			if err != nil {
				t.Fatalf("the event's destinations: %v", err)
			}
			var route *destination
			for index := range to.list {
				if to.list[index].subject == subjectnamestest.RoleTopic(role) {
					route = &to.list[index]
				}
			}
			if route == nil || route.postIntentComment == "" {
				t.Fatalf("the event's destinations hold no route copy decided by the comment's intents: %+v", to.list)
			}
			route.forward = forwardOf("", role, item, roleresolution.Resolution{State: roleresolution.Unclaimed}, nil, time.Now())
			if route.forward.keptFor != role {
				t.Fatalf("the route's forward for an unclaimed role keeps for %q, want %q", route.forward.keptFor, role)
			}
			send := &chainSend{event: batched, dest: *route}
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

	const (
		comment = "00000000-0000-0000-0009-000000000002"
		other   = "role:other"
		free    = ""
		holder  = "s-holder"
	)
	mentionOf := func(target string) string { return comment + ":" + target + ":steer" }
	sessionsKey := map[string]string{session: "agent." + session + "." + mentionOf("session:"+session)}
	rolesKey := map[string]string{session: "envoy.role.forward.publish." + mentionOf(other)}
	through := &toldRoles{}
	for _, row := range []struct {
		name   string
		sender rolesend.Sender
		holder string
		// others are the holders of the other roles that the comment mentions.
		others   map[string]string
		mentions []mention
		arrange  string
		want     sendState
		keys     map[string]string
		settled  map[string]string
	}{
		{name: "a mention of a session is on its way", mentions: []mention{{"session:" + session, session, "pending"}},
			want: waiting, settled: sessionsKey},
		{name: "a pending attempt reads abandoned", mentions: []mention{{"session:" + session, session, "queued"}, {"session:" + session, session, "sent"}},
			want: unsent, keys: map[string]string{session: sessionsKey[session] + ":2"}},
		{name: "the session target names a failed mention without a pinned session",
			mentions: []mention{{"session:" + session, "", "failed"}}, want: unsent, keys: sessionsKey},
		{name: "the role's own mention was taken beside one on its way", mentions: []mention{{roleTarget, "", "kept"}, {"session:" + session, session, "pending"}},
			want: skipped},
		{name: "an older build's message intent names the attempt too", mentions: []mention{{"session:" + session, session, "pending"}}, want: waiting, settled: sessionsKey,
			arrange: `
				insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id)
				select 'message', post_id, target, attempt, addressee, reason, delivery, dedupe_id from delivery_intents where post_id = $1`},
		{name: "the first attempt is of the edit that added the mention", mentions: []mention{{"session:" + session, session, "pending"}}, want: unsent,
			arrange: `update delivery_intents set event_id = event_id + 1 where post_id = $1`},
		{name: "a later attempt, abandoned, overtook the one on its way", want: unsent,
			mentions: []mention{{"session:" + session, session, "pending"}, {"session:" + session, session, "pending"}},
			arrange:  `update comment_deliveries set created_at = now() - interval '80 hours', claimed_at = null where comment_id = $1 and attempt = 2`},
		{name: "through the role service, a mention is on its way to another role", sender: through, holder: free,
			mentions: []mention{{other, session, "pending"}}, want: waiting, settled: rolesKey},
		{name: "through the role service, a mention of another role arrived", sender: through, holder: holder,
			mentions: []mention{{other, session, "sent"}}, want: unsent, keys: rolesKey},
		{name: "through the role service, a mention of the session arrived", sender: through, holder: holder,
			mentions: []mention{{"session:" + session, session, "sent"}}, want: unsent, keys: sessionsKey},
		{name: "through the role service, a mention reached the holder", sender: through, holder: session,
			mentions: []mention{{other, session, "sent"}, {"session:s-later", "s-later", "pending"}}, want: skipped},
		{name: "through the role service, the mention of the holder failed", sender: through, holder: session,
			mentions: []mention{{other, session, "failed"}}, want: unsent, keys: rolesKey},
		{name: "through the role service, the session target names the holder without a pinned session", sender: through, holder: session,
			mentions: []mention{{"session:" + session, "", "sent"}}, want: skipped},
		{name: "through the role service, the session target names a failed mention without a pinned session", sender: through, holder: holder,
			mentions: []mention{{"session:" + session, "", "failed"}}, want: unsent, keys: sessionsKey},
		{name: "through the role service, the role's failed mention names no session", sender: through, holder: session,
			mentions: []mention{{roleTarget, "", "failed"}}, want: unsent,
			keys: map[string]string{session: "envoy.role.forward.publish." + mentionOf(roleTarget)}},
		{name: "through the role service, the Retry's stored key names the failed mention", sender: through, holder: session,
			mentions: []mention{{roleTarget, "", "failed"}, {roleTarget, "", "failed"}}, want: unsent,
			keys: map[string]string{session: "envoy.role.forward.publish." + mentionOf(roleTarget) + ":2"}},
		{name: "through the role service, an earlier answer to a mention that reached another session was lost", sender: through, holder: holder,
			mentions: []mention{{other, session, replied}}, arrange: lostAnswer, want: unsent,
			keys: map[string]string{session: rolesKey[session], holder: rolesKey[session]}},
		{name: "through the role service, an earlier answer to a mention that was kept was lost", sender: through, holder: holder,
			mentions: []mention{{other, "", "kept"}}, arrange: lostAnswer, want: unsent},
		{name: "through the role service, an earlier answer to a mention that was kept for another role of the holder's was lost", sender: through, holder: holder, others: map[string]string{"other": holder},
			mentions: []mention{{other, "", "kept"}}, arrange: lostAnswer, want: unsent},
		{name: "through the role service, a mention is kept for another role of the holder's", sender: through, holder: holder, others: map[string]string{"other": holder},
			mentions: []mention{{other, "", "kept"}}, want: unsent},
		{name: "through the role service, a mention is kept for a role that another session holds", sender: through, holder: holder, others: map[string]string{"other": session},
			mentions: []mention{{other, "", "kept"}}, want: unsent},
		{name: "through the role service, the lost answer comes before the holder's failed mention", sender: through, holder: holder,
			mentions: []mention{{"role:a-failed", holder, "failed"}, {other, session, replied}}, arrange: lostAnswer, want: unsent,
			keys: map[string]string{session: rolesKey[session], holder: rolesKey[session]}},
		{name: "through the role service, of two lost answers the holder has the mention of the attempt that names it", sender: through, holder: holder,
			mentions: []mention{{other, holder, "failed"}, {other, session, replied}}, arrange: twoLostAnswers, want: unsent,
			keys: map[string]string{session: rolesKey[session] + ":2", holder: rolesKey[session]}},
		{name: "through the role service, the lost answer is of a mention of another event", sender: through, holder: holder,
			mentions: []mention{{other, session, replied}}, want: unsent, keys: rolesKey,
			arrange: lostAnswerOfAnother},
		{name: "through the role service, an earlier answer to a mention that another session was handed and has not answered was lost", sender: through, holder: holder,
			mentions: []mention{{other, session, "sent"}}, arrange: lostAnswer, want: unsent, keys: rolesKey},
		{name: "through the role service, the earlier answer was lost by the older build's intent of the attempt", sender: through, holder: holder,
			mentions: []mention{{other, session, replied}}, want: unsent,
			keys: map[string]string{session: rolesKey[session], holder: rolesKey[session]},
			arrange: `
				insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, created_at, last_error)
				select 'message', post_id, target, attempt, addressee, reason, delivery, dedupe_id, created_at - interval '1 second', '` + rolesend.UnconfirmedCause + `'
				from delivery_intents where post_id = $1`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			event := model.Event{ID: 9102, IssueKey: new("T-1"), Project: "T", Seq: 1, Type: "comment.created",
				Actor: model.Actor{Kind: "user", ID: "alice"}, Notify: true, CreatedAt: fixtureTime}
			var targets []string
			for _, mentioned := range row.mentions {
				seedMention(t, database, comment, mentioned)
				targets = append(targets, mentioned.target)
			}
			seedIntents(t, database, event, comment)
			if row.arrange != "" {
				if _, err := database.Pool.Exec(t.Context(), row.arrange, comment); err != nil {
					t.Fatalf("arrange that %s: %v", row.name, err)
				}
			}
			holders := standInRoles{Windows: roleresolution.Windows{Now: roleRigNow}, listener: newStandInListener(t, nil, row.others)}
			deps := Deps{Store: database, RoleSender: row.sender, RoleClaims: holders, Sessions: holders}
			resolution := roleresolution.Resolution{State: roleresolution.Unclaimed}
			if row.holder != "" {
				resolution = roleresolution.Resolution{State: roleresolution.Live, Holder: row.holder}
			}
			decide := func() (sendState, *chainSend) {
				t.Helper()
				send := &chainSend{event: &batchEvent{pendingEvent: pendingEvent{event: event}}, dest: destination{subject: subjectnamestest.RoleTopic(role), role: role,
					postIntentComment: comment, postIntentTargets: targets,
					forward: eventRoleForward(deps, &batchEvent{pendingEvent: pendingEvent{event: event}}, role, roleResolution{resolution: resolution, at: time.Now()})}}
				state, err := decideIntentCopy(t.Context(), deps, send)
				if err != nil {
					t.Fatalf("decide the role's copy: %v", err)
				}
				if send.intentKey != "" {
					t.Errorf("the role's copy goes under %q, want the event's own key", send.intentKey)
				}
				return state, send
			}
			state, send := decide()
			if state != row.want || !maps.Equal(send.dest.forward.settledKeys, row.keys) {
				t.Fatalf("the role's copy is decided %v with the mention keys %v, want %v with %v", state, send.dest.forward.settledKeys, row.want, row.keys)
			}
			if row.settled == nil {
				return
			}
			settleMentions(t, database, comment, model.DeliveryStateSent)
			if state, send = decide(); state != unsent || !maps.Equal(send.dest.forward.settledKeys, row.settled) {
				t.Fatalf("once the mention settled, the role's copy is decided %v with the mention keys %v, want it sent with %v",
					state, send.dest.forward.settledKeys, row.settled)
			}
		})
	}
}

type mention struct{ target, session, outcome string }

const replied = "answered"

func seedMention(t *testing.T, database *store.Store, comment string, of mention) {
	t.Helper()
	settled, ends := map[string]string{"kept": `state = 'queued'`, replied: `reply_id = comment_id`}[of.outcome]
	if !ends {
		seedDelivery(t, database, comment, of.target, of.session, of.outcome)
		return
	}
	seedDelivery(t, database, comment, of.target, of.session, model.DeliveryStateSent)
	if _, err := database.Pool.Exec(t.Context(),
		`update comment_deliveries set `+settled+` where comment_id = $1 and target = $2 and state = 'sent'`, comment, of.target); err != nil {
		t.Fatalf("settle the mention of %s %s: %v", of.target, of.outcome, err)
	}
}

const (
	lostAnswer          = `update delivery_intents set last_error = '` + rolesend.UnconfirmedCause + `' where post_id = $1 and target = 'role:other'`
	lostAnswerOfAnother = `update delivery_intents set last_error = '` + rolesend.UnconfirmedCause + `', event_id = event_id + 1 where post_id = $1 and target = 'role:other'`
	lostAnswerOfFirst   = `update delivery_intents set first_tried_at = now(), last_error = '` + rolesend.UnconfirmedCause + `' where post_id = $1 and attempt = 1`
	lostAndRunOut       = `update delivery_intents set first_tried_at = now() - interval '100 hours', last_error = '` + rolesend.UnconfirmedCause + `' where post_id = $1`
	twoLostAnswers      = `update delivery_intents set last_error = '` + rolesend.UnconfirmedCause + `' where post_id = $1`
	ofAMessage          = `update delivery_intents set post_kind = 'message', reason = 'direct', dedupe_id = post_id::text || ':' || delivery`

	// tryBegins is what a try writes before its send. A process that stops during the send leaves no more.
	tryBegins         = `update delivery_intents set first_tried_at = coalesce(first_tried_at, now()), last_error = null where post_id = $1`
	lostAndTriedAgain = `update delivery_intents set first_tried_at = now(), last_error = '` + rolesend.UnconfirmedCause + `' where post_id = $1`
	tryIsUndone       = `update delivery_intents set first_tried_at = null where post_id = $1`
	tryTookNothing    = `update delivery_intents set first_tried_at = now(), last_error = 'Envoy did not take it' where post_id = $1`
	keptForItsRole    = `with kept as (update delivery_intents set first_tried_at = now(), state = 'queued' where post_id = $1) update comment_deliveries set state = 'queued' where comment_id = $1`
	lostThenKept      = `with kept as (update delivery_intents set state = 'queued', last_error = '` + rolesend.UnconfirmedCause + `' where post_id = $1) update comment_deliveries set state = 'queued' where comment_id = $1`
	retriedAsBtw      = `update comment_deliveries set delivery = 'btw' where comment_id = $1`
	mentionedAsBtw    = `update comment_mentions set delivery = 'btw' where comment_id = $1`
	lostThenToNext    = `with sent as (update delivery_intents set state = 'sent', last_error = '` + rolesend.UnconfirmedCause + `' where post_id = $1) update comment_deliveries set session_id = 's-next', state = 'sent' where comment_id = $1`
	lostThenAnswered  = `with sent as (update delivery_intents set state = 'sent', last_error = '` + rolesend.UnconfirmedCause + `' where post_id = $1) update comment_deliveries set session_id = 's-next', state = 'sent', reply_id = comment_id where comment_id = $1`
	deliveredToNext   = `with sent as (update delivery_intents set first_tried_at = now(), state = 'sent' where post_id = $1) update comment_deliveries set session_id = 's-next', state = 'sent' where comment_id = $1`
)

func TestTheKeyOfASessionsCopyBesideARolesMention(t *testing.T) {
	t.Parallel()
	const comment, other, reader, next = "00000000-0000-0000-0009-000000000003", "role:other", "s-reader", "s-next"
	keyOf := func(target string) string { return "envoy.role.forward.publish." + comment + ":" + target + ":steer" }
	event := model.Event{ID: 9103, IssueKey: new("T-1"), Project: "T", Seq: 1, Type: "comment.created",
		Actor: model.Actor{Kind: "user", ID: "alice"}, Notify: true, CreatedAt: fixtureTime}
	onItsWay := []mention{{other, "", "pending"}}
	for _, row := range []struct {
		name     string
		mentions []mention
		// arrange runs before the batch reads the comment's intents, and meanwhile between that read and
		// the decision, where the batch and the intent pass relay them.
		arrange, meanwhile string
		// heldAtSend is who held the mention's role at the send, nobodyHeld for nobody, and empty where the relay's
		// read had no answer.
		heldAtSend string
		// holds is whether the session of the copy holds the mention's role at the decision, takes the modes that
		// its record gives, each where it is nil, and unread whether that record does not answer. claimedAgain is
		// whether the session had given the role up since the send, and took it again, and epochUnknown whether the
		// relay's read told no epoch.
		takes           []string
		unread          bool
		holds           bool
		claimedAgain    bool
		epochUnknown    bool
		waits           bool
		atListener      bool
		byTheIntentPass bool
		skip            bool
		key             string
	}{
		{name: "another session answered the mention", mentions: []mention{{other, next, replied}}, arrange: lostAnswer, key: keyOf(other)},
		{name: "none: another session was handed the mention and has not answered it, so it can give the role up with the mention unread", mentions: []mention{{other, next, "sent"}}, arrange: lostAnswer},
		{name: "the mention failed, naming another session", mentions: []mention{{other, next, "failed"}}, arrange: lostAnswer, key: keyOf(other)},
		{name: "beside a mention of the reader that failed", mentions: []mention{{"role:a-failed", reader, "failed"}, {other, next, replied}}, arrange: lostAnswer, key: keyOf(other)},
		{name: "beside a mention that the reader got", mentions: []mention{{other, next, "sent"}, {"role:z-read", reader, "sent"}}, arrange: lostAnswer, skip: true},
		{name: "the reader held the role at the send whose answer was lost", mentions: []mention{{other, next, replied}}, arrange: lostAnswer, heldAtSend: reader, key: keyOf(other)},
		{name: "the reader held the role at the send of a carried message whose answer was lost", mentions: []mention{{other, next, replied}},
			arrange: ofAMessage + `, last_error = '` + rolesend.UnconfirmedCause + `' where post_id = $1`, heldAtSend: reader, key: keyOf(other)},
		{name: "none: another session held the role at the send whose answer was lost", mentions: []mention{{other, next, replied}}, arrange: lostAnswer, heldAtSend: next},
		{name: "none: nobody held the role at the send whose answer was lost", mentions: []mention{{other, next, replied}}, arrange: lostAnswer, heldAtSend: nobodyHeld},
		{name: "none: nobody held the role at the send whose answer was lost, and the mention failed", mentions: []mention{{other, "", "failed"}}, arrange: lostAnswer, heldAtSend: nobodyHeld},
		{name: "none: the answer of a try was lost while nobody could be read, and the next one was kept", mentions: onItsWay, arrange: tryBegins, meanwhile: lostThenKept},
		{name: "none: the reader held the role at the send whose answer was lost, and the next one was kept", mentions: onItsWay, arrange: tryBegins, meanwhile: lostThenKept, heldAtSend: reader},
		{name: "the answer of a try for the reader was lost, and the next one was kept for it", mentions: onItsWay, arrange: tryBegins, meanwhile: lostThenKept, heldAtSend: reader, holds: true, skip: true},
		{name: "not decided: a process stopped during the send, while the reader held the role", mentions: onItsWay, arrange: tryBegins, heldAtSend: reader, waits: true},
		{name: "none: a process stopped during the send, while another session held the role", mentions: onItsWay, arrange: tryBegins, heldAtSend: next},
		{name: "of another event's mention", mentions: []mention{{other, next, replied}}, arrange: lostAnswerOfAnother},
		{name: "of two lost answers, the one of the attempt that names the reader", mentions: []mention{{other, reader, "failed"}, {other, next, replied}}, arrange: twoLostAnswers, key: keyOf(other)},
		{name: "of two lost answers, the one of the attempt that a stop left without a name", mentions: []mention{{other, "", "failed"}, {other, next, replied}}, arrange: twoLostAnswers, key: keyOf(other)},
		{name: "of two lost answers for another session, the newest", mentions: []mention{{other, next, "failed"}, {other, next, replied}}, arrange: twoLostAnswers, key: keyOf(other) + ":2"},
		{name: "of two mentions", mentions: []mention{{"role:a", next, replied}, {"role:B", next, replied}}, arrange: twoLostAnswers, key: keyOf("role:B")},
		{name: "not decided: a process stopped during the send, and who held the role at it is not known", mentions: onItsWay, arrange: tryBegins, waits: true},
		{name: "a process stopped during the send, and another session answered the next try", mentions: onItsWay, arrange: tryBegins, meanwhile: lostThenAnswered, key: keyOf(other)},
		{name: "none: a process stopped during the send, and another session was handed the next try and has not answered it", mentions: onItsWay, arrange: tryBegins, meanwhile: lostThenToNext},
		{name: "not decided: within the batch's read a try loses its answer, and the next one begins", mentions: onItsWay, meanwhile: lostAndTriedAgain, waits: true},
		{name: "the role service keeps the mention for the reader, which held the role at the send", mentions: onItsWay, meanwhile: keptForItsRole, heldAtSend: reader, holds: true, skip: true},
		{name: "the role service keeps a carried message for the reader, which held the role at the send", mentions: onItsWay,
			arrange: ofAMessage + ` where post_id = $1`, meanwhile: keptForItsRole, heldAtSend: reader, holds: true, skip: true},
		{name: "none: the role service keeps the mention for the reader, which has given the role up since and taken it again", mentions: onItsWay, meanwhile: keptForItsRole, heldAtSend: reader, holds: true, claimedAgain: true},
		{name: "none: the role service keeps the mention for the reader, and the epoch of its claim at the send is not known", mentions: onItsWay, meanwhile: keptForItsRole, heldAtSend: reader, holds: true, epochUnknown: true},
		{name: "none: the role service keeps a mention that was sent while another session held the reader's role", mentions: onItsWay, meanwhile: keptForItsRole, heldAtSend: next, holds: true},
		{name: "none: the role service keeps a mention that was sent while nobody held the reader's role", mentions: onItsWay, meanwhile: keptForItsRole, heldAtSend: nobodyHeld, holds: true},
		{name: "none: the role service keeps a mention, and who held the reader's role at the send is not known", mentions: onItsWay, meanwhile: keptForItsRole, holds: true},
		{name: "none: the role service keeps the mention for the reader, which has given the role up", mentions: onItsWay, meanwhile: keptForItsRole, heldAtSend: reader},
		{name: "none: the role service keeps the mention for the reader's role, and the reader lacks its mode", mentions: onItsWay, meanwhile: keptForItsRole, heldAtSend: reader, holds: true, takes: []string{"btw"}},
		{name: "none: a Retry in a mode that the reader lacks is kept for the reader's role", mentions: onItsWay, arrange: retriedAsBtw, meanwhile: keptForItsRole, heldAtSend: reader, holds: true, takes: []string{"steer"}},
		{name: "a Retry in a mode that the reader takes is kept for the reader's role", mentions: onItsWay, arrange: mentionedAsBtw, meanwhile: keptForItsRole, heldAtSend: reader, holds: true, takes: []string{"steer"}, skip: true},
		{name: "not decided: the role service keeps the mention for the reader's role, and the reader's record does not answer", mentions: onItsWay, meanwhile: keptForItsRole, heldAtSend: reader, holds: true, unread: true, waits: true},
		{name: "none: the role service keeps the mention for another session's role", mentions: onItsWay, meanwhile: keptForItsRole},
		{name: "not decided: the answer of a try for another session was lost, and the next one goes to the reader, which holds the role now", mentions: []mention{{other, next, "pending"}}, arrange: lostAnswer, holds: true, waits: true},
		{name: "not decided: a try for another session took nothing, and the next one goes to the reader, which holds the role now", mentions: []mention{{other, next, "pending"}}, arrange: tryTookNothing, holds: true, waits: true},
		{name: "not decided: the answer of a try for another session was lost, who held the role at it is not known, and the next one goes to that session", mentions: []mention{{other, next, "pending"}}, arrange: lostAnswer, waits: true},
		{name: "none: the answer of a try was lost, and a later attempt that is on its way stands in its place", mentions: []mention{{other, "", "pending"}, {other, next, "pending"}}, arrange: lostAnswerOfFirst, heldAtSend: reader},
		{name: "none: the answer of a try was lost, and a Retry delivered since, since the first attempt goes out again where the Retry ends unread", mentions: []mention{{other, "", "pending"}, {other, next, "sent"}}, arrange: lostAnswerOfFirst, heldAtSend: reader},
		{name: "none: a try for the reader took nothing, and a Retry delivered since", mentions: []mention{{other, reader, "pending"}, {other, next, "sent"}}, arrange: tryTookNothing, heldAtSend: reader},
		{name: "the answer of a try was lost, and the mention's time has run out", mentions: []mention{{other, "", "resumed"}}, arrange: lostAndRunOut, key: keyOf(other)},
		{name: "none: at listener a try goes to another session, which its attempt names, though the reader holds the role now", mentions: []mention{{other, next, "pending"}}, arrange: lostAnswer, holds: true, atListener: true},
		{name: "none: the mention is on its way to another session, which holds the role, and that session's record does not answer", mentions: onItsWay, unread: true},
		{name: "none: the role service keeps the mention for another session, whose record does not answer", mentions: onItsWay, meanwhile: keptForItsRole, unread: true},
		{name: "not decided: at listener the record of the role's holder does not answer", mentions: onItsWay, unread: true, atListener: true, waits: true},
		{name: "none: the first try is on its way", mentions: onItsWay, meanwhile: tryBegins},
		{name: "none: a try is on its way after one that took nothing", mentions: onItsWay, arrange: tryTookNothing, meanwhile: tryBegins},
		{name: "none: within the batch's read the intent pass makes a first try and undoes it", mentions: onItsWay, arrange: tryBegins, meanwhile: tryIsUndone},
		{name: "none: the intent pass sends the first try", mentions: onItsWay, arrange: tryBegins, byTheIntentPass: true},
		{name: "not decided: the intent pass sends a person's Retry", mentions: []mention{{other, next, "failed"}, {other, "", "pending"}}, arrange: tryBegins, byTheIntentPass: true, waits: true},
		{name: "none: at listener the intent pass sends a person's Retry, and another session holds the role", mentions: []mention{{other, next, "failed"}, {other, "", "pending"}}, arrange: tryBegins, byTheIntentPass: true, atListener: true},
		{name: "none: within the batch's read the intent pass delivers the mention", mentions: onItsWay, arrange: tryBegins, meanwhile: deliveredToNext},
		{name: "none: within the batch's read the intent pass makes a try that takes nothing", mentions: onItsWay, arrange: tryBegins, meanwhile: tryTookNothing},
		{name: "none: the mention reached another session at once", mentions: onItsWay, meanwhile: deliveredToNext},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			var targets []string
			for _, mentioned := range row.mentions {
				seedMention(t, database, comment, mentioned)
				targets = append(targets, mentioned.target)
			}
			seedIntents(t, database, event, comment)
			run := func(statement string) {
				if statement == "" {
					return
				}
				if _, err := database.Pool.Exec(t.Context(), statement, comment); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			read := func(relaying *relayingIntents) []eventIntent {
				found := &lookups{eventIntents: map[int64][]eventIntent{}}
				if err := loadEventIntents(t.Context(), database.Pool, relaying, []int64{event.ID}, found); err != nil {
					t.Fatalf("read the comment's intents: %v", err)
				}
				return found.intentsOfEvent(event.ID)
			}
			relaying := &relayingIntents{}
			if row.byTheIntentPass {
				for _, one := range read(nil) {
					if one.intent.State == model.IntentPending {
						relaying.take(one.intent)
					}
				}
			}
			run(row.arrange)
			holders := standInRoles{Windows: roleresolution.Windows{Now: roleRigNow}, listener: newStandInListener(t, nil, map[string]string{"other": next})}
			if row.holds {
				holders.listener.moveRole("other", reader)
			}
			epochAtSend := new(int64(holders.listener.epochOf("other")))
			if row.epochUnknown {
				epochAtSend = nil
			}
			if row.claimedAgain {
				holders.listener.moveRole("other", "")
				holders.listener.moveRole("other", reader)
			}
			recordHolderAtSend(t, database, comment, row.heldAtSend, epochAtSend)
			lost := lostAnswersOf(read(relaying))
			run(row.meanwhile)
			sessions := recordedSessions{standInRoles: holders, takes: row.takes}
			var want error
			if row.waits {
				want = errIntentCopyWaits
			}
			if row.unread {
				sessions.err = errors.New("the session's record does not answer")
			}
			deps := Deps{Store: database, RoleSender: &toldRoles{}, RoleClaims: holders, Sessions: sessions, relaying: relaying}
			if row.atListener {
				deps.RoleSender = nil
			}
			skip, key, err := decidePostIntentCopy(t.Context(), deps, comment, event.ID, reader, targets, lost)
			if !errors.Is(err, want) || skip != row.skip || key != row.key {
				t.Errorf("the copy for %s is skipped: %t, with the key %q (%v), want %t with %q", reader, skip, key, err, row.skip, row.key)
			}
		})
	}
}

const nobodyHeld = "nobody"

// recordHolderAtSend has each intent of comment say that session held its role at the send under epoch, or nobodyHeld,
// or nothing where session is empty.
func recordHolderAtSend(t *testing.T, database *store.Store, comment, session string, epoch *int64) {
	t.Helper()
	if session == "" {
		return
	}
	if session == nobodyHeld {
		session, epoch = "", nil
	}
	if _, err := database.Pool.Exec(t.Context(),
		`update delivery_intents set holder_at_send = $2, holder_epoch_at_send = $3 where post_id = $1`, comment, session, epoch); err != nil {
		t.Fatalf("record who held the role at the send: %v", err)
	}
}

// After a lost answer the copy that goes to the issue's role carries the mention's key for each session that may have
// the mention, so that the one that takes the issue's role later drops the copy.
func TestARolesCopyCarriesTheKeyOfALostMentionForTheSessionsThatMayHaveIt(t *testing.T) {
	t.Parallel()
	const comment, other, held, holds = "00000000-0000-0000-0009-000000000004", "role:other", "s-held", "s-holds"
	event := model.Event{ID: 9104, IssueKey: new("T-1"), Project: "T", Seq: 1, Type: "comment.created",
		Actor: model.Actor{Kind: "user", ID: "alice"}, Notify: true, CreatedAt: fixtureTime}
	for _, row := range []struct {
		name               string
		heldAtSend, holder string
		then               string
		want               []string
	}{
		{"the session that held the mention's role has given it up", held, holds, lostThenAnswered, []string{held}},
		{"nobody holds the issue's role now", held, "", lostThenAnswered, []string{held}},
		{"the session that held the mention's role holds the issue's role", held, held, lostThenAnswered, []string{held}},
		{"the next try was kept, and the session that held the mention's role has given it up", held, holds, lostThenKept, nil},
		{"the next holder was handed the next try and has not answered it", held, holds, lostThenToNext, nil},
		{"nobody held the mention's role", nobodyHeld, holds, lostThenAnswered, nil},
		{"who held the mention's role is not known", "", holds, lostThenAnswered, []string{holds}},
		{"who held the mention's role is not known, and the next try was kept", "", holds, lostThenKept, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			reached := map[string]string{}
			seedDelivery(t, database, comment, other, "", "pending")
			if row.then != lostThenKept {
				reached["s-next"] = ""
			}
			seedIntents(t, database, event, comment)
			if _, err := database.Pool.Exec(t.Context(), row.then, comment); err != nil {
				t.Fatalf("record the lost answer: %v", err)
			}
			recordHolderAtSend(t, database, comment, row.heldAtSend, new(int64(1)))
			holders := standInRoles{Windows: roleresolution.Windows{Now: roleRigNow}, listener: newStandInListener(t, nil, map[string]string{"other": "s-next"})}
			skip, keys, err := decideRoleIntentCopy(t.Context(), Deps{Store: database, RoleSender: &toldRoles{}, RoleClaims: holders, Sessions: holders},
				comment, event.ID, "legion-t-t-1-planner", row.holder, []string{other}, nil)
			if err != nil || skip {
				t.Fatalf("the copy is skipped: %t (%v), want it to go", skip, err)
			}
			key := contracts.RoleForwardDedupeKey(contracts.Envelope{DedupeKey: "publish." + comment + ":" + other + ":steer"}, "")
			for _, session := range row.want {
				reached[session] = ""
			}
			for session := range reached {
				reached[session] = key
			}
			if !maps.Equal(keys, reached) {
				t.Errorf("the copy carries the keys %q, want %q", keys, reached)
			}
		})
	}
}

// recordedSessions are standInRoles' sessions with takes as their modes, where it is not nil, or with no
// record but err.
type recordedSessions struct {
	standInRoles
	takes []string
	err   error
}

func (s recordedSessions) Holder(ctx context.Context, session string) (roleresolution.SessionEntry, error) {
	entry, err := s.standInRoles.Holder(ctx, session)
	if s.takes != nil {
		entry.Capabilities = s.takes
	}
	return entry, cmp.Or(s.err, err)
}

// toldRoles stands in for the role service. It answers each send with what the test told it, in turn,
// then with rest, and names the sent event as the stored one where the answer names none.
type toldRoles struct {
	// stores is where a stored answer keeps its copy, on the role's kept lane, or nil for nowhere.
	stores *envoybustest.Client

	mu    sync.Mutex
	next  []rolesend.Answer
	rest  rolesend.Answer
	asked []rolesend.Request
}

func (s *toldRoles) Send(ctx context.Context, request rolesend.Request) rolesend.Answer {
	answer := s.answer(request)
	if s.stores == nil || answer.Outcome != rolesend.Stored {
		return answer
	}
	id := request.PublicationID
	if id == request.Envelope.DedupeKey {
		id = envoybustest.KeptMsgID(id, request.Role)
	}
	stored := s.stores.WindowUntil(nil).PublishStoredAsync(envoybustest.KeptRoleSubject(request.Role), request.Envelope, id, nil)
	if err := awaitAnswer(ctx, stored); err != nil {
		return rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}
	}
	return answer
}

func (s *toldRoles) answer(request rolesend.Request) rolesend.Answer {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, request)
	answer := s.rest
	if len(s.next) > 0 {
		answer, s.next = s.next[0], s.next[1:]
	}
	if answer.Holder != "" && answer.HolderEpoch == 0 {
		answer.HolderEpoch = 1
	}
	if answer.EventID == "" && (answer.Outcome == rolesend.Delivered || answer.Outcome == rolesend.Stored) {
		answer.EventID = request.Envelope.EventID
	}
	return answer
}

func (s *toldRoles) tell(rest rolesend.Answer, next ...rolesend.Answer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rest, s.next, s.asked = rest, next, nil
}

func (s *toldRoles) requests() []rolesend.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked)
}

// A copy of a comment bound for a session that holds none of the comment's role mentions goes out
// in the batch that relays those mentions, rather than waiting for them (dispatch://INFRA-7343,
// D4, and the simplify pass's efficiency finding 1). D4 holds a copy back for the mention that
// is on its way to that very session; a role mention whose attempt names no session yet is on its
// way to the role's holder alone, which the batch resolves, so every other session's copy has
// nothing to wait for. Holding them all back costs one extra batch for each comment that mentions
// a role, and, while the relay's role lookup keeps failing, holds every session's copy of the
// comment - and the owner's later events to those sessions - for as long as the intent retries
// (model.DeliveryIntent.RetryDeadline).
//
// The role's lookup at the listener answers 503 here, so the mention's attempt stays pending and
// named by no session for the whole test, which is the shape the finding is about. The outbox
// reads the role's claim from the claim store, not the listener (standInRoles), so the batch
// names the holder while the relay cannot.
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

// A role mention whose attempt names no session yet is on its way to the role's holder, so the
// holder's copy waits for it.
func TestTheRoleHoldersCopyWaitsForAMentionThatNamesNoSessionYet(t *testing.T) {
	t.Parallel()
	const role, holder = "d4-reviewer", "s-d4-role-holder"
	const target = "role:" + role
	rig := newRelayRig(t, newStandInListener(t, map[string]string{holder: answersStored}, map[string]string{role: holder}))
	comment := rig.mention(t, "the reviewer, please read the order.", nil, target)
	created := eventOfPost(t, rig.database, "comment.created", comment)
	if skip, key, err := decidePostIntentCopy(t.Context(), rig.deps(t), comment, created, holder, []string{target}, nil); skip || key != "" || !errors.Is(err, errIntentCopyWaits) {
		t.Fatalf("the holder's copy is decided skip=%v key=%q err=%v, want it to wait for the mention", skip, key, err)
	}
}

// A role changes hands while a batch sends the copies of a comment that mentions it. At listener the relay reads
// the holder by itself right before its send, so the copy of the session that holds the role by then waits.
func TestEachCopyReadsTheMentionedRolesHolderAnew(t *testing.T) {
	t.Parallel()
	const role, first, next, other = "d4-reviewer", "s-d4-first", "s-d4-next", "s-d4-other"
	const target = "role:" + role
	for _, row := range []struct {
		name   string
		sender rolesend.Sender
	}{
		{"at listener", nil},
		{"at service", &toldRoles{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRelayRig(t, newStandInListener(t, map[string]string{first: answersStored, next: answersStored, other: answersStored}, map[string]string{role: first}))
			comment := rig.mention(t, "the reviewer, please read the order.", nil, target)
			created := eventOfPost(t, rig.database, "comment.created", comment)
			rig.published.setRefuse(func(contracts.Envelope) error {
				rig.listener.moveRole(role, next)
				return nil
			})
			copyFor := func(session string) destination {
				return destination{subject: contracts.LegacyAgentSubject(session), postIntentComment: comment, postIntentTargets: []string{target}}
			}
			copies := laneStateChainOf("T-1", copyFor(other), copyFor(next))
			for _, send := range copies.sends {
				send.event.event.ID = created
			}
			deps := rig.deps(t)
			deps.RoleSender = row.sender
			sendChains(t.Context(), deps, unfenced{}, uuid.Nil, rig.published, []*chain{copies}, func([]string) {})

			if send := copies.sends[0]; send.state != reached {
				t.Fatalf("the copy for a session without the role ends %d (%v), want it out", send.state, send.err)
			}
			if send := copies.sends[1]; send.state != waiting {
				t.Errorf("the copy for the session that took the role meanwhile ends %d (%v), want it to wait for the mention", send.state, send.err)
			}
		})
	}
}

func TestTheRoleHoldersCopyDoesNotWaitForAnAbandonedUnpinnedMention(t *testing.T) {
	t.Parallel()
	const comment = "00000000-0000-0000-0009-000000000005"
	const role, holder = "d4-abandoned-reviewer", "s-d4-abandoned-holder"
	const target = "role:" + role
	const eventID = int64(9105)
	for _, row := range []struct {
		name        string
		retryFailed bool
	}{
		{name: "the abandoned attempt is newest"},
		{name: "a failed Retry follows the abandoned attempt", retryFailed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			seedDelivery(t, database, comment, target, "", "pending")
			if _, err := database.Pool.Exec(ctx, `
				update comment_deliveries set created_at = now() - interval '80 hours', claimed_at = null
				where comment_id = $1 and target = $2 and attempt = 1
			`, comment, target); err != nil {
				t.Fatalf("abandon the unpinned role attempt: %v", err)
			}
			wantKey := ""
			if row.retryFailed {
				seedDelivery(t, database, comment, target, holder, "failed")
				wantKey = "agent." + holder + "." + comment + ":" + target + ":steer:2"
			}
			var state string
			var session *string
			var abandoned, pastWindow, hasIntent bool
			if err := database.Pool.QueryRow(ctx, `
				select d.state, d.session_id, `+model.MentionAbandonedSQL("d")+`,
				       d.created_at < now() - interval '72 hours',
				       exists (select 1 from delivery_intents i
				               where i.post_kind = 'comment' and i.post_id = d.comment_id
				                 and i.target = d.target and i.attempt = d.attempt)
				from comment_deliveries d
				where d.comment_id = $1 and d.target = $2 and d.attempt = 1
			`, comment, target).Scan(&state, &session, &abandoned, &pastWindow, &hasIntent); err != nil {
				t.Fatalf("read the old role attempt: %v", err)
			}
			if state != model.DeliveryStatePending || session != nil || !abandoned || !pastWindow || hasIntent {
				t.Fatalf("the old role attempt reads state=%q session=%v abandoned=%v past72h=%v hasIntent=%v, want pending, unpinned, abandoned, past72h, and no intent",
					state, session, abandoned, pastWindow, hasIntent)
			}
			listener := newStandInListener(t, map[string]string{holder: answersStored}, map[string]string{role: holder})
			holders := standInRoles{Windows: roleresolution.Windows{Now: roleRigNow}, listener: listener}
			deps := Deps{Store: database, RoleClaims: holders, Sessions: holders}
			resolved, err := resolveRole(ctx, deps, role)
			if err != nil || resolved.Holder != holder {
				t.Fatalf("the role resolves to %+v (%v), want holder %q", resolved, err, holder)
			}
			if skip, key, err := decidePostIntentCopy(ctx, deps, comment, eventID, holder, []string{target}, nil); err != nil || skip || key != wantKey {
				t.Errorf("the holder's copy is decided skip=%v key=%q err=%v, want skip=false key=%q and no error", skip, key, err, wantKey)
			}
		})
	}
}

func TestACopyWaitsForAMentionForAsLongAsTheRelaySendsIt(t *testing.T) {
	t.Parallel()
	const role, holder = "d4-tried-reviewer", "s-d4-tried-holder"
	for _, row := range []struct {
		name, target string
		carried      bool
		written      time.Duration
		firstTried   *time.Duration
		waits        bool
	}{
		{"a role's mention, first tried ten hours after its write", "role:" + role, false, 75 * time.Hour, new(65 * time.Hour), true},
		{"a carried message for a role, first tried ten hours after its write", "role:" + role, true, 75 * time.Hour, new(65 * time.Hour), true},
		{"a role's mention, a minute before the end of its window", "role:" + role, false, 73 * time.Hour, new(72*time.Hour - time.Minute), true},
		{"a role's mention, when a send could last past its window", "role:" + role, false, 73 * time.Hour, new(72*time.Hour - model.RoleSendMargin/3), false},
		{"a role's mention that was never tried", "role:" + role, false, 75 * time.Hour, nil, false},
		{"a session's mention inside its window", "session:" + holder, false, 71 * time.Hour, new(40 * time.Hour), true},
		{"a session's mention past its window", "session:" + holder, false, 75 * time.Hour, new(65 * time.Hour), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newRelayRig(t, newStandInListener(t, map[string]string{holder: answersStored}, map[string]string{role: holder}))
			comment := rig.mention(t, "Review this.", nil, row.target)
			requireCommittedIntents(t, rig.database, comment, 1)
			if _, err := rig.database.Pool.Exec(ctx, `
				with attempt as (update comment_deliveries set created_at = now() - $2::interval, claimed_at = null where comment_id = $1)
				update delivery_intents set created_at = now() - $2::interval, first_tried_at = now() - $3::interval where post_id = $1
			`, comment, row.written, row.firstTried); err != nil {
				t.Fatalf("move the mention and its first try back: %v", err)
			}
			if row.carried {
				if _, err := rig.database.Pool.Exec(ctx, ofAMessage+` where post_id = $1`, comment); err != nil {
					t.Fatalf("have a message's intent carry the post: %v", err)
				}
			}
			intent := intentsOfPost(t, rig.database, comment)[0]
			if sends := intent.RetryDeadline(intent.CreatedAt, time.Now()).After(time.Now()); sends != row.waits {
				t.Fatalf("the relay still sends the mention: %t, want %t", sends, row.waits)
			}
			event := eventOfPost(t, rig.database, "comment.created", comment)
			skip, _, err := decidePostIntentCopy(ctx, rig.deps(t), comment, event, holder, []string{row.target}, nil)
			if waits := errors.Is(err, errIntentCopyWaits); waits != row.waits || skip || err != nil && !waits {
				t.Errorf("the holder's copy waits: %t, skipped: %t (%v), want it to wait: %t", waits, skip, err, row.waits)
			}
		})
	}
}

// A session that a rule leaves out of a comment's edit gets it where no attempt of the comment's
// mentions reached it. The first attempt of a role's mention named the session and failed, and its
// Retry names none before the relay sends it. The edit waits for the Retry only where that can still
// reach the session: while the session holds the role, or the holder cannot be read. At service a claim
// that names another holder is enough, though that one's record does not answer. The role service
// takes a Retry to the role's present holder, also one that names another session, and a mention that it
// keeps comes to that holder, whose edit is skipped where it has held the role since the send. An edit that goes out does so under the key of its own
// mention, which the session may have: of one whose answer was lost, or else of the first attempt here. The
// outbox reads the attempts with a query of its own as it sends, and loads them for the comments of a whole
// page as it counts what it still owes.
func TestAnUndecidedCopyWaitsForTheRetryOfARoleItsSessionMayHold(t *testing.T) {
	t.Parallel()
	const comment = "00000000-0000-0000-0009-000000000006"
	const role, session, other = "undecided-reviewer", "s-undecided-holder", "s-undecided-other"
	const target = "role:" + role
	const atListenerKey = "agent." + session + "." + comment + ":" + target + ":steer"
	const atServiceKey = "envoy.role.forward.publish." + comment + ":" + target + ":steer"
	const eventID = int64(9106)
	const kept = `with kept as (update comment_deliveries set state = 'queued' where comment_id = $1 and attempt = 2)
		update delivery_intents set holder_at_send = '` + session + `', holder_epoch_at_send = 1 where post_id = $1 and attempt = 2`
	const namesAnother = `update comment_deliveries set session_id = '` + other + `' where comment_id = $1 and attempt = 2`
	const failedWithLostAnswer = `with failed as (update comment_deliveries set state = 'failed' where comment_id = $1 and attempt = 2)
		update delivery_intents set state = 'failed', last_error = '` + rolesend.UnconfirmedCause + `'`
	for _, row := range []struct {
		name       string
		atService  bool
		holder     string
		unreadable bool
		// unrecorded is whether the holder's session record does not answer, though the claim names the holder.
		unrecorded bool
		arrange    string
		wait       bool
		skip       bool
		key        string
	}{
		{name: "the session holds the role", holder: session, wait: true},
		{name: "the role's holder cannot be read", holder: session, unreadable: true, wait: true},
		{name: "another session holds the role", holder: other, key: atListenerKey},
		{name: "another session holds the role, and its record does not answer", holder: other, unrecorded: true, wait: true},
		{name: "at service, another session holds the role, and its record does not answer", atService: true, holder: other, unrecorded: true, key: atServiceKey},
		{name: "no session holds the role", key: atListenerKey},
		{name: "the Retry is abandoned", holder: session, key: atListenerKey,
			arrange: `update comment_deliveries set created_at = now() - interval '80 hours', claimed_at = null where comment_id = $1 and attempt = 2`},
		{name: "the Retry was kept for the role's next holder", holder: session, arrange: kept, key: atListenerKey},
		{name: "the attempt is of a later event", holder: session, key: atListenerKey,
			arrange: `update delivery_intents set event_id = event_id + 1 where post_id = $1 and attempt = 2`},
		{name: "the Retry names another session, and the session holds the role", holder: session, arrange: namesAnother, key: atListenerKey},
		{name: "at service, the Retry names another session, and the session holds the role", atService: true, holder: session, arrange: namesAnother, wait: true},
		{name: "at service, the Retry names another session, which holds the role", atService: true, holder: other, arrange: namesAnother, key: atServiceKey},
		{name: "at service, the Retry is kept for the role, which the session holds", atService: true, holder: session, arrange: kept, skip: true},
		{name: "at service, the Retry is kept for the role, which another session holds", atService: true, holder: other, arrange: kept, key: atServiceKey},
		{name: "at service, the Retry is kept for the role, whose holder cannot be read", atService: true, holder: session, unreadable: true, arrange: kept, wait: true},
		{name: "at service, the answer of the event's own Retry was lost", atService: true, holder: session,
			arrange: failedWithLostAnswer + ` where post_id = $1 and attempt = 2`, key: atServiceKey + ":2"},
		{name: "at service, the answer of an earlier event's Retry was lost", atService: true, holder: session, key: atServiceKey,
			arrange: failedWithLostAnswer + `, event_id = event_id - 1 where post_id = $1 and attempt = 2`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			seedDelivery(t, database, comment, target, session, "failed")
			seedDelivery(t, database, comment, target, "", "pending")
			seedIntents(t, database, model.Event{ID: eventID, IssueKey: new("T-1"), Seq: 1}, comment)
			if row.arrange != "" {
				if _, err := database.Pool.Exec(t.Context(), row.arrange, comment); err != nil {
					t.Fatalf("arrange that %s: %v", row.name, err)
				}
			}
			holders := map[string]string{}
			if row.holder != "" {
				holders[role] = row.holder
			}
			claims := standInRoles{Windows: roleresolution.Windows{Now: roleRigNow}, listener: newStandInListener(t, nil, holders)}
			deps := Deps{Store: database, RoleClaims: claims, Sessions: claims}
			if row.atService {
				deps.RoleSender = &toldRoles{}
			}
			if row.unreadable {
				deps.RoleClaims = unreadableRoleClaims{}
			}
			if row.unrecorded {
				deps.Sessions = recordedSessions{standInRoles: claims, err: errors.New("the session's record does not answer")}
			}
			var want error
			if row.wait {
				want = errIntentCopyWaits
			}
			loaded, err := loadMentionAttempts(t.Context(), database.Pool, row.atService, []string{comment}, nil)
			if err != nil {
				t.Fatalf("load the comment's attempts: %v", err)
			}
			for _, read := range []struct {
				name     string
				attempts mentionAttempts
			}{{name: "read by a query"}, {name: "loaded for a page", attempts: loaded}} {
				deps.mentionAttempts = read.attempts
				skip, key, err := decideUndecidedCopy(t.Context(), deps, comment, eventID, session, nil)
				if !errors.Is(err, want) || skip != row.skip || key != row.key {
					t.Errorf("with the attempts %s, the copy is decided skip=%v key=%q err=%v, want skip=%v key=%q err=%v",
						read.name, skip, key, err, row.skip, row.key, want)
				}
			}
		})
	}
}

// The host of a session that a rule leaves out of an edit may hold the mention that the edit added, which has
// the edit's text. The edit then goes under that mention's key, and the host drops it. A mention of an earlier
// event has another text, so beside that one the edit keeps its own key.
func TestAnUndecidedCopyGoesUnderTheKeyOfItsOwnEventsFailedMention(t *testing.T) {
	t.Parallel()
	const comment = "00000000-0000-0000-0009-000000000007"
	const role, session, other = "own-failed-reviewer", "s-own-failed", "s-own-failed-other"
	const ofRole, ofSession, ofAnotherRole = "role:" + role, "session:" + session, "role:a-failed"
	const eventID = int64(9107)
	const abandoned = `update comment_deliveries set created_at = now() - interval '80 hours', claimed_at = null where comment_id = $1`
	agentKey := func(target string) string { return "agent." + session + "." + comment + ":" + target + ":steer" }
	roleKey := func(target string) string { return "envoy.role.forward.publish." + comment + ":" + target + ":steer" }
	for _, row := range []struct {
		name                  string
		mentions              []mention
		arrange               string
		atListener, atService string
	}{
		{name: "a role's mention that names the session", mentions: []mention{{ofRole, session, "failed"}},
			atListener: agentKey(ofRole), atService: roleKey(ofRole)},
		{name: "the session's own mention", mentions: []mention{{ofSession, session, "failed"}},
			atListener: agentKey(ofSession), atService: agentKey(ofSession)},
		{name: "a role's mention that names nobody", mentions: []mention{{ofRole, "", "failed"}},
			atListener: agentKey(ofRole), atService: roleKey(ofRole)},
		{name: "none: a role's mention that names another session", mentions: []mention{{ofRole, other, "failed"}}},
		{name: "none: a mention of an earlier event", mentions: []mention{{ofRole, session, "failed"}},
			arrange: `update delivery_intents set event_id = event_id - 1 where post_id = $1`},
		{name: "none: an attempt that records no event", mentions: []mention{{ofRole, session, "failed"}},
			arrange: `delete from delivery_intents where post_id = $1`},
		{name: "the newest attempt of a mention", mentions: []mention{{ofRole, session, "failed"}, {ofRole, session, "failed"}},
			atListener: agentKey(ofRole) + ":2", atService: roleKey(ofRole) + ":2"},
		{name: "the first attempt, beside a Retry of an earlier event", mentions: []mention{{ofRole, session, "failed"}, {ofRole, session, "failed"}},
			arrange:    `update delivery_intents set event_id = event_id - 1 where post_id = $1 and attempt = 2`,
			atListener: agentKey(ofRole), atService: roleKey(ofRole)},
		{name: "at service, a mention whose answer was lost before one that failed", mentions: []mention{{ofAnotherRole, session, "failed"}, {ofRole, other, "failed"}},
			arrange:    `update delivery_intents set last_error = '` + rolesend.UnconfirmedCause + `' where post_id = $1 and target = '` + ofRole + `'`,
			atListener: agentKey(ofAnotherRole), atService: roleKey(ofRole)},
		{name: "an abandoned attempt that names the session", mentions: []mention{{ofRole, session, "pending"}}, arrange: abandoned,
			atListener: agentKey(ofRole), atService: roleKey(ofRole)},
		{name: "none: an abandoned attempt that names nobody", mentions: []mention{{ofRole, "", "pending"}}, arrange: abandoned},
		{name: "none: an attempt that goes out again where the Retry to another session that replaced it fails", mentions: []mention{{ofRole, session, "pending"}, {ofRole, other, "pending"}},
			arrange: `update delivery_intents set event_id = event_id - 1 where post_id = $1 and attempt = 2`},
		{name: "none: an attempt whose answer was lost, and which goes out again where the Retry that replaced it fails", mentions: []mention{{ofRole, "", "pending"}, {ofRole, other, "pending"}},
			arrange: lostAnswerOfFirst},
		{name: "at listener alone, an attempt whose Retry reached another session, since at service it goes out again where that one ends unread", mentions: []mention{{ofRole, session, "pending"}, {ofRole, other, "sent"}},
			atListener: agentKey(ofRole)},
		{name: "a carried message's failed attempt", mentions: []mention{{ofSession, session, "failed"}},
			arrange:    ofAMessage + ` where post_id = $1`,
			atListener: agentKey(ofSession), atService: agentKey(ofSession)},
		{name: "none: a carried message's attempt of a later event, which reached the session", mentions: []mention{{ofSession, session, "sent"}},
			arrange: ofAMessage + `, event_id = event_id + 1 where post_id = $1`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			for _, mentioned := range row.mentions {
				seedDelivery(t, database, comment, mentioned.target, mentioned.session, mentioned.outcome)
			}
			seedIntents(t, database, model.Event{ID: eventID, IssueKey: new("T-1"), Seq: 1}, comment)
			if row.arrange != "" {
				if _, err := database.Pool.Exec(t.Context(), row.arrange, comment); err != nil {
					t.Fatalf("arrange %s: %v", row.name, err)
				}
			}
			claims := standInRoles{Windows: roleresolution.Windows{Now: roleRigNow}, listener: newStandInListener(t, nil, map[string]string{role: other})}
			for _, way := range []struct {
				name   string
				sender rolesend.Sender
				key    string
			}{{name: "at listener", key: row.atListener}, {name: "at service", sender: &toldRoles{}, key: row.atService}} {
				loaded, err := loadMentionAttempts(t.Context(), database.Pool, way.sender != nil, []string{comment}, nil)
				if err != nil {
					t.Fatalf("load the comment's attempts: %v", err)
				}
				for _, read := range []struct {
					name     string
					attempts mentionAttempts
				}{{name: "read by a query"}, {name: "loaded for a page", attempts: loaded}} {
					deps := Deps{Store: database, RoleClaims: claims, Sessions: claims, RoleSender: way.sender, mentionAttempts: read.attempts}
					skip, key, err := decideUndecidedCopy(t.Context(), deps, comment, eventID, session, nil)
					if err != nil || skip || key != way.key {
						t.Errorf("%s, with the attempts %s, the copy is decided skip=%v key=%q err=%v, want it sent under %q",
							way.name, read.name, skip, key, err, way.key)
					}
				}
			}
		})
	}
}

// A mention of a role of the comment's own issue, while nobody holds it, is kept for the role's
// next holder, and its attempt settles queued and names no session. That gave the comment to nobody
// yet, so a copy decided after the keep still goes to the issue's claimant and to an ask's
// follower. Beside an older attempt for the same role, that older attempt decides: whether it failed
// or is still pending, when the relay ends it with no send, the copy for the role's holder goes
// out under that attempt's key.
//
// The first try of an event can decide these copies while the mention is pending. The test's
// publisher refuses that try here, and the outbox rests on it with the mention kept before a second
// try is let go, so no copy decided before the keep is still on its way.
func TestAMentionKeptForAnUnheldRoleTakesNoSessionsCopy(t *testing.T) {
	t.Parallel()
	const claimant = "s-unheld-claimant"
	const follower = "s-unheld-follower"
	const holder = "s-unheld-holder"
	role := legionclaim.RoleToken("t", relayIssue, "reviewer")
	target := "role:" + role
	oneAttempt := func(t *testing.T, options ...func(*api.DepsInput)) {
		t.Helper()
		listener := newStandInListener(t, map[string]string{claimant: answersStored, follower: answersStored}, nil)
		rig := newRelayRig(t, listener, options...)
		claimIssue(t, rig.database, relayIssue, model.Actor{Kind: "session", ID: claimant})
		ask := seedAsk(t, rig.database, relayIssue, model.Actor{Kind: "user", ID: "alice"}, "Who reads the order?")
		seedFollower(t, rig.database, ask, follower)
		comment := rig.mention(t, "the reviewer, please read the order.", map[string]any{"ask_id": ask}, target)
		intent := requireCommittedIntents(t, rig.database, comment, 1)[0]
		created := eventOfPost(t, rig.database, "comment.created", comment)

		rig.published.setRefuse(func(item contracts.Envelope) error {
			if strings.HasPrefix(item.Topic, contracts.AgentTopicPrefix) {
				return envoybustest.ErrNotAcknowledged
			}
			return nil
		})
		timers := clocktest.New(time.Time{})
		_, atRest := rig.runRelay(t, timers)
		awaitIntentSettled(t, rig.database, intent.ID)
		atRest("the outbox resting after the refused first try, with the mention kept")
		attempt := commentAttempt(t, rig.database, comment, target, 1)
		if attempt.state != model.DeliveryStateQueued || attempt.sessionID != nil {
			t.Fatalf("the role mention's attempt reads %+v, want %s with no session: it was kept",
				attempt, model.DeliveryStateQueued)
		}
		if at := publishedAt(t, rig.database, created); at != nil {
			t.Fatalf("the comment's event was published at %v by the try that was refused", at)
		}
		rig.published.setRefuse(nil)
		awaitFiring(t, timers, "the comment's event published by a later try", func() bool {
			return publishedAt(t, rig.database, created) != nil
		})

		for _, session := range []string{claimant, follower} {
			if copies := countOfCopies(listener.lanes.of(session), envelopeKey(created)); copies != 1 {
				t.Errorf("%s's subject holds %d copies of the comment's event, want 1 (%+v)",
					session, copies, listener.lanes.of(session))
			}
		}
	}
	t.Run("the mention has one attempt", func(t *testing.T) {
		t.Parallel()
		oneAttempt(t)
	})
	t.Run("the role service kept the mention's one attempt", func(t *testing.T) {
		t.Parallel()
		sender := &keepingRoleSender{}
		oneAttempt(t, func(input *api.DepsInput) { input.RoleSender = sender })
		if sends := sender.sends.Load(); sends != 1 {
			t.Errorf("the role service got %d sends of the mention, want 1", sends)
		}
	})

	keptBesideAnOlder := func(t *testing.T, older string) (*relayRig, string) {
		t.Helper()
		listener := newStandInListener(t, map[string]string{holder: answersStored}, nil)
		rig := newRelayRig(t, listener)
		comment := rig.mention(t, "the reviewer, please read the order.", nil, target)
		listener.moveRole(role, holder)
		if _, err := rig.database.Pool.Exec(t.Context(), `update comment_deliveries set state = $2 where comment_id = $1`, comment, older); err != nil {
			t.Fatalf("leave the first attempt %s: %v", older, err)
		}
		if _, err := rig.database.Pool.Exec(t.Context(), `
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
			values ($1, $2, 2, 'steer', null, 'queued')
		`, comment, target); err != nil {
			t.Fatalf("keep a second attempt beside the first: %v", err)
		}
		return rig, comment
	}
	decide := func(t *testing.T, rig *relayRig, comment string) (bool, string, error) {
		t.Helper()
		return decidePostIntentCopy(t.Context(), rig.deps(t), comment, eventOfPost(t, rig.database, "comment.created", comment), holder, []string{target}, nil)
	}
	for _, older := range []string{model.DeliveryStatePending, model.DeliveryStateFailed} {
		t.Run("an older attempt reads "+older, func(t *testing.T) {
			t.Parallel()
			rig, comment := keptBesideAnOlder(t, older)
			want := contracts.AgentSendDedupeKey(holder, model.CommentMentionIdempotencyKey(comment, target, "steer", 1))
			if skip, key, err := decide(t, rig, comment); err != nil || skip || key != want {
				t.Errorf("the holder's copy is decided skip %t under %q (%v), want it sent under %q", skip, key, err, want)
			}
		})
	}
}

// A copy that stands in for a failed mention goes under the key of the attempt that failed last. Once
// a Retry opened a second attempt and failed too, that is the second attempt's key, whether the copy
// is bound for the session or kept for a role's next holder.
func TestACopyThatStandsInForAFailedRetryCarriesTheRetrysKey(t *testing.T) {
	t.Parallel()
	const session = "s-retry-failed"
	const target = "session:" + session
	const comment = "00000000-0000-0000-0009-000000000002"
	const event = 9102
	for _, row := range []struct {
		name    string
		intents bool
	}{
		{"each attempt has its intent", true},
		{"no attempt has an intent", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			seedMentionDelivery(t, database, comment, session, "failed")
			seedMentionDelivery(t, database, comment, session, "failed")
			if row.intents {
				seedIntents(t, database, model.Event{ID: event, Seq: 1}, comment)
			}
			deps := Deps{Store: database}
			want := contracts.AgentSendDedupeKey(session, model.CommentMentionIdempotencyKey(comment, target, "steer", 2))

			if skip, key, err := decidePostIntentCopy(t.Context(), deps, comment, event, session, []string{target}, nil); err != nil || skip || key != want {
				t.Errorf("the session's copy is decided skip %t under %q (%v), want it sent under %q", skip, key, err, want)
			}
			skip, keys, err := decideRoleIntentCopy(t.Context(), deps, comment, event, "reviewer", "", []string{target}, nil)
			if wantKeys := map[string]string{session: want}; err != nil || skip || !maps.Equal(keys, wantKeys) {
				t.Errorf("the kept copy is decided skip %t with the mention keys %v (%v), want it kept with %v", skip, keys, err, wantKeys)
			}
		})
	}
}

// Where one mention of a session was delivered and another of it failed, the delivered one decides
// the comment's copies, though the failed one's target comes first: the session's own copy is
// skipped, and a copy kept for a role carries the key of the delivered mention, the one that the
// session's host claimed.
func TestADeliveredMentionDecidesACopyBeforeAFailedOneOfALowerTarget(t *testing.T) {
	t.Parallel()
	const session = "s-delivered-and-failed"
	const delivered, failed = "session:" + session, "role:a-role-it-holds"
	const comment = "00000000-0000-0000-0009-000000000003"
	const event = 9103
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	seedDelivery(t, database, comment, failed, session, "failed")
	seedDelivery(t, database, comment, delivered, session, "sent")
	seedIntents(t, database, model.Event{ID: event, Seq: 1}, comment)
	deps := Deps{Store: database}
	targets := []string{failed, delivered}

	if skip, key, err := decidePostIntentCopy(t.Context(), deps, comment, event, session, targets, nil); err != nil || !skip || key != "" {
		t.Errorf("the session's copy is decided skip %t under %q (%v), want it skipped: a mention delivered the comment", skip, key, err)
	}
	want := map[string]string{
		session: contracts.AgentSendDedupeKey(session, model.CommentMentionIdempotencyKey(comment, delivered, "steer", 1)),
	}
	if skip, keys, err := decideRoleIntentCopy(t.Context(), deps, comment, event, "another-role", "", targets, nil); err != nil || skip || !maps.Equal(keys, want) {
		t.Errorf("the kept copy is decided skip %t with the mention keys %v (%v), want it kept with %v", skip, keys, err, want)
	}
}

func TestASessionsCopyWaitsForAnOlderPendingAttemptAfterItsRetryFailed(t *testing.T) {
	t.Parallel()
	const comment = "00000000-0000-0000-0009-000000000004"
	const session = "s-copy-after-retry"
	const target = "session:" + session
	for _, row := range []struct {
		name      string
		state     string
		abandoned bool
		other     bool
		wait      bool
		skip      bool
	}{
		{name: "pending, of this event", state: "pending", wait: true},
		{name: "pending, and abandoned", state: "pending", abandoned: true},
		{name: "pending, of another event", state: "pending", other: true},
		{name: "then delivered", state: "sent", skip: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			seedDelivery(t, database, comment, target, session, row.state)
			seedDelivery(t, database, comment, target, session, "failed")
			event := model.Event{ID: 9104, IssueKey: new("T-1"), Seq: 1}
			seedIntents(t, database, event, comment)
			if row.abandoned {
				if _, err := database.Pool.Exec(t.Context(), `
					update comment_deliveries set created_at = now() - interval '80 hours', claimed_at = null
					where comment_id = $1 and attempt = 1
				`, comment); err != nil {
					t.Fatalf("abandon the older attempt: %v", err)
				}
			}
			if row.other {
				if _, err := database.Pool.Exec(t.Context(), `
					update delivery_intents set event_id = event_id + 1 where post_id = $1 and attempt = 1
				`, comment); err != nil {
					t.Fatalf("put the older attempt on another event: %v", err)
				}
			}
			skip, key, err := decidePostIntentCopy(t.Context(), Deps{Store: database}, comment, event.ID, session, []string{target}, nil)
			if row.wait {
				if skip || key != "" || !errors.Is(err, errIntentCopyWaits) {
					t.Fatalf("the copy is decided skip=%v key=%q err=%v, want it waiting for attempt 1", skip, key, err)
				}
				return
			}
			want := ""
			if !row.skip {
				want = contracts.AgentSendDedupeKey(session, comment+":"+target+":steer:2")
			}
			if err != nil || skip != row.skip || key != want {
				t.Errorf("the copy is decided skip=%v key=%q err=%v, want skip=%v key=%q", skip, key, err, row.skip, want)
			}
		})
	}
}

// commentAttemptSession is the session the comment mention attempt names, nil while it names none.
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

// The copy decision asks the comment's attempts only for a session one of the event's mentions can
// name. Its read takes the outbox pool's one-statement-at-a-time lock, which holds up every other
// send of the batch and the statements of the other batches running beside it, and an attempt of
// session:<Y> only ever names Y, so a read for any other follower can match no row.
//
// The issue's route is the session that the comment mentions, and another session claims the issue,
// so the event owes each of them a copy and a mention can decide only the first.
func TestACopyBoundForASessionNoMentionCanNameAsksTheAttemptsNothing(t *testing.T) {
	t.Parallel()
	const mentioned = "s-decide-mentioned"
	const claimant = "s-decide-claimant"
	listener := newStandInListener(t, map[string]string{mentioned: answersStored, claimant: answersStored}, nil)
	rig := newRelayRig(t, listener)
	if _, err := rig.database.Pool.Exec(t.Context(),
		`update issues set route = $2 where key = $1`, relayIssue, "session:"+mentioned); err != nil {
		t.Fatalf("route the issue to %s: %v", mentioned, err)
	}
	claimIssue(t, rig.database, relayIssue, model.Actor{Kind: "session", ID: claimant})
	comment := rig.mention(t, "s-decide-mentioned, the order holds.", nil, "session:"+mentioned)
	intent := requireCommittedIntents(t, rig.database, comment, 1)[0]
	created := eventOfPost(t, rig.database, "comment.created", comment)

	deps := rig.deps(t)
	rig.runRelayOn(t, deps, nil)
	awaitIntentSettled(t, rig.database, intent.ID)
	waitFor(t, "the comment's event published", func() bool {
		return publishedAt(t, rig.database, created) != nil
	})

	if copies := countOfCopies(listener.lanes.of(claimant), envelopeKey(created)); copies != 1 {
		t.Fatalf("%s's subject holds %d copies of the comment's event, want the one it is owed", claimant, copies)
	}
	for session, want := range map[string]int{mentioned: 1, claimant: 0} {
		tracer := &storetest.StatementArgsRecorder{}
		deps.Store = tracedStore(t, rig.database, tracer)
		if _, _, err := decidePostIntentCopy(t.Context(), deps, comment, created, session, []string{"session:" + mentioned}, nil); err != nil {
			t.Fatalf("decide the copy for %s: %v", session, err)
		}
		if reads := len(tracer.Matching("from comment_deliveries d")); reads != want {
			t.Errorf("the decision for %s read the comment's attempts %d times, want %d: they can name %s alone", session, reads, want, mentioned)
		}
	}
}

// The relay's settle transaction locks the publisher hold as its last statement before the commit,
// the order lockPublisherHold documents and inHolderTransaction keeps (the simplify pass's reuse
// note). A share lock taken before the writes is held while they wait - an attempt row another
// sender holds, an owner row - and the hold's own renewal, which writes that same row, waits
// behind it; past the hold's TTL less its margin the process loses the hold it is still working
// under.
//
// The fence the outbox hands the relay reads the attempt row inside the settle's own transaction
// here, so what it reads says where in that transaction it ran: the settled state once the writes
// are made, and `pending` where it ran before them. The relay also asks for the hold right before
// its send, where the attempt is still pending.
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
	if want := []string{model.DeliveryStatePending, model.DeliveryStateSent}; !slices.Equal(fenced, want) {
		t.Fatalf("the fences before the send and of the settle read the attempt as %v, want %v: the hold's lock is the "+
			"last statement before the settle's commit, so the attempt row is written by the time its fence runs",
			fenced, want)
	}
}

// The relay stamps first_tried_at right before the send that first reaches the listener, after the
// claims that try makes, and never again: the listener take-over window is counted from it
// (intentShouldRetry).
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
		t.Fatalf("the settled intent %+v names no first try, want the moment right before the relay's send: "+
			"the listener take-over window is counted from it", settled)
	}
	if settled.ClaimedAt == nil || !settled.FirstTriedAt.After(*settled.ClaimedAt) {
		t.Fatalf("the settled intent's first try %v is not after its claim %v, want it stamped once the try that sent it had claimed it",
			settled.FirstTriedAt, settled.ClaimedAt)
	}
}

type keepingRoleSender struct{ sends atomic.Int32 }

func (s *keepingRoleSender) Send(_ context.Context, request rolesend.Request) rolesend.Answer {
	s.sends.Add(1)
	return rolesend.Answer{Outcome: rolesend.Stored, EventID: request.Envelope.EventID}
}

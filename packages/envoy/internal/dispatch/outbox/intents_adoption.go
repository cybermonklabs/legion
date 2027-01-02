package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// owedAttempt is one pending attempt a build before the delivery intents left with no intent of
// its own, as readOwedAttempts reads it: everything the intent it owes is written from. mode is
// the mention's own mode, which keys every send of a mention (empty for a message), and
// eventOwner is the ordering owner key of the post's event, "" where that event names no owner
// or was not found (an ownerless event's intents are ordered under agent:<addressee>, as the
// writers order them).
type owedAttempt struct {
	postKind      string
	postID        string
	target        string
	attempt       int
	delivery      string
	mode          string
	connectedOnly bool
	eventID       *int64
	eventSeq      *int64
	eventOwner    *string
}

// intent is the delivery_intents row the attempt owes: its post, target and attempt, the
// addressee and reason its target and kind name, and the dedupe id every send of it goes under
// - the attempt's key of a mention (model.CommentMentionIdempotencyKey) or the message's id and
// the attempt's mode - so a send an older build already made of a mention's first attempt or of a
// message is a repeat the recipient's host drops. That build keyed a later attempt of a mention as
// its first, so such an attempt can reach the recipient twice.
func (a owedAttempt) intent() (model.DeliveryIntent, error) {
	route, err := model.ParseRoute(a.target)
	if err != nil {
		return model.DeliveryIntent{}, fmt.Errorf("the attempt's target %q is no route: %w", a.target, err)
	}
	owner := ""
	if a.eventOwner != nil {
		owner = *a.eventOwner
	} else if a.eventID != nil {
		// The post's event names no owner of its own - a direct message's, a broadcast copy's -
		// and its intents are ordered under their addressee, as a writer of one orders them
		// (commentEventOwnerKey in internal/dispatch/api).
		owner = "agent:" + route.ID
	}
	intent := model.DeliveryIntent{
		PostKind: a.postKind, PostID: a.postID, Target: a.target, Attempt: a.attempt,
		EventID: a.eventID, EventOwner: owner, Addressee: route.ID,
		Delivery: a.delivery, ConnectedOnly: a.connectedOnly,
		DedupeID: model.MessageIdempotencyKey(a.postID, a.delivery),
	}
	if a.eventSeq != nil {
		intent.EventSeq = *a.eventSeq
	}
	switch a.postKind {
	case model.IntentPostComment:
		intent.Reason, intent.DedupeID = model.IntentReasonMention,
			model.CommentMentionIdempotencyKey(a.postID, a.target, a.mode, a.attempt)
	case model.IntentPostBroadcast:
		intent.Reason = model.IntentReasonBroadcast
	default:
		intent.Reason = model.IntentReasonDirect
	}
	return intent, nil
}

// adoptOldBuildAttempts gives an intent to each pending attempt a build before the delivery
// intents left behind, so that the relay finishes it (dispatch://INFRA-7343, R3; plan v9, W6).
// It is the first step of the passes that run it (intentPasses), and the attempts it adopts are
// read as due by that same pass.
//
// An attempt is adopted when the sweep of the build before this one would have sent it - owed
// (model.OwedMentionAttemptSQL for a mention, owedCarriedAttemptOf for a carried post, which the
// bridge made from a message or a broadcast copy: pending, its claim lapsed, opened more than a
// lease and less than the duplicate window ago, with no later attempt standing in its place) - and
// no delivery_intents row of any kind names it. An attempt that sweep would settle rather than send
// is left to the settle passes that stayed with it (settleOwedDeliveries in internal/dispatch/api):
// a mention its comment no longer holds, one whose document is gone, and one a later attempt
// superseded, which is no longer the attempt that stands.
//
// Each adoption is one statement, fenced by the publisher hold as every write of this pass is:
// it claims the attempt row and writes the intent under that same claim, so an older build's
// sweep, Retry and keyed repeat read the attempt as held from the moment it is adopted
// (Decision 1), and does neither where the hold is no longer this process's. It reports
// lost = true then, and the pass gives the hold up.
//
// It answers how many attempts it took.
func (o *Outbox) adoptOldBuildAttempts(ctx context.Context, hold fence) (took int, lost bool, err error) {
	owed, err := o.readOwedAttempts(ctx)
	if err != nil || len(owed) == 0 {
		return took, false, err
	}
	for _, attempt := range owed {
		if ctx.Err() != nil {
			return took, false, nil
		}
		if o.pastDeadline(hold) {
			return took, true, nil
		}
		intent, err := attempt.intent()
		if err != nil {
			// A target no route parses is no attempt the relay could send either; it is left to
			// the settle passes rather than failing the pass for every other attempt.
			slog.Error("dispatch outbox: adopt an old build's delivery attempt",
				"instance", o.instance, "post", attempt.postID, "attempt", attempt.attempt, "error", err)
			continue
		}
		mine, adopted, err := o.adoptAttempt(ctx, intent)
		if err != nil {
			return took, false, err
		}
		if !mine {
			return took, true, nil
		}
		if adopted {
			took++
		}
	}
	return took, false, nil
}

// readOwedAttempts reads, oldest first, up to batchSize of the pending attempts an older build
// left with no delivery intent, from the comment side alone: the owed mention attempts of the
// comments of an issue or a document, and the owed attempts of carried posts, which it adopts as
// the message's or the broadcast copy's, under the message's key (owedAttempt.intent), each with
// the post's own event where there is one (events_comment_created_id and events_message_state
// serve those two reads). In the common case - every attempt of this build carrying the intent its
// write committed - it reads nothing, and it is the one statement the adoption costs, which the
// passes that adopt pay and no other.
func (o *Outbox) readOwedAttempts(ctx context.Context) ([]owedAttempt, error) {
	rows, err := o.deps.intentStore().Pool.Query(ctx, `
		(
			select 'comment', d.comment_id::text, d.target, d.attempt, d.delivery, m.delivery,
			       false, ev.id, ev.seq, ev.owner, d.created_at
			from comment_deliveries d
			join comment_mentions m on m.comment_id = d.comment_id and m.target = d.target
			join comments c on c.id = d.comment_id
			left join lateral (
				select e.id, e.seq::bigint as seq, `+intentEventOwnerSQL+`
				from events e
				where e.type = 'comment.created' and e.payload ->> 'id' = d.comment_id::text
				order by e.id
				limit 1
			) ev on true
			where d.state = 'pending' and not c.moved
			  and `+model.OwedMentionAttemptSQL("d")+`
			  and (
			      c.issue_key is not null
			      or exists (select 1 from artifacts a where a.id = c.artifact_id and a.issue_key is null)
			  )
			  and not `+attemptHasIntentSQL+`
			order by d.created_at
			limit $2
		)
		union all
		(
			select case when c.broadcast_id is null then 'message' else 'broadcast' end,
			       c.id::text, d.target, d.attempt, d.delivery, '',
			       d.connected_only is not null, ev.id, ev.seq, ev.owner, d.created_at
			from comment_deliveries d
			join comments c on c.id = d.comment_id
			left join lateral (
				select e.id, e.seq::bigint as seq, `+intentEventOwnerSQL+`
				from events e
				where e.type in ('message.created', 'message.answered') and e.payload ->> 'id' = c.id::text
				order by e.id
				limit 1
			) ev on true
			where c.moved
			  and `+owedCarriedAttemptOf("d", "$1")+`
			  and not `+attemptHasIntentSQL+`
			order by d.created_at
			limit $2
		)
		order by 11
		limit $2
	`, contracts.DeliveryDuplicateWindow.Seconds(), batchSize)
	if err != nil {
		return nil, fmt.Errorf("read the delivery attempts an older build left: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (owedAttempt, error) {
		var owed owedAttempt
		var created time.Time
		err := row.Scan(&owed.postKind, &owed.postID, &owed.target, &owed.attempt, &owed.delivery, &owed.mode,
			&owed.connectedOnly, &owed.eventID, &owed.eventSeq, &owed.eventOwner, &created)
		return owed, err
	})
}

var attemptHasIntentSQL = `exists (
			      select 1 from delivery_intents i
			      where ` + model.IntentAttemptSQL("i", "d") + `
			  )`

// intentEventOwnerSQL is the ordering owner key of the event read as e, as the delivery writers
// write it on an intent (commentEventOwnerKey in internal/dispatch/api):
// issue:<key> for an issue's posts and artifact:<id> for a project document's comments. An event
// with neither - a direct message's, a broadcast copy's - answers null, and its intent is
// ordered under its addressee instead (owedAttempt.intent).
const intentEventOwnerSQL = `case
			when e.issue_key is not null then 'issue:' || e.issue_key
			when e.artifact_id is not null then 'artifact:' || e.artifact_id::text
		end as owner`

func owedCarriedAttemptOf(row, windowSeconds string) string {
	return `(` + row + `.state = 'pending' and ` + model.DeliveryClaimFreeRowSQL(row) + `
			  and ` + row + `.created_at < now() - ` + model.DeliveryClaimLapseInterval + `
			  and ` + row + `.created_at > now() - make_interval(secs => ` + windowSeconds + `)
			  and ` + row + `.attempt = (select max(attempt) from comment_deliveries l
			      where l.comment_id = ` + row + `.comment_id and l.target = ` + row + `.target))`
}

// adoptAttempt writes one adopted intent and the claim it is held under, in one statement fenced
// by the publisher hold: the attempt row's claim is moved to this process's now() and the intent
// is inserted carrying that same claim, so the attempt and its intent never differ (Decision 1)
// and every sender of an older build reads the attempt as held. It writes nothing when the
// attempt is no longer owed, when another pass adopted it first, or when the hold is no longer
// this process's, which mine = false reports; took says whether this call wrote the intent. The
// adopted intent copies the ControllerBound of its post's earlier intent to the same target, and is
// bound where none exists, since no write recorded whether its session held a controller role.
func (o *Outbox) adoptAttempt(ctx context.Context, intent model.DeliveryIntent) (mine, took bool, err error) {
<<<<<<< HEAD
	where, claimed := `d.comment_id = $4 and d.target = $5 and d.attempt = $6`, `comment_deliveries`
	laterRelease := model.LaterReleaseCommentAttemptSQL("d")
	if intent.PostKind != model.IntentPostComment {
		where, claimed = `d.message_id = $4 and d.attempt = $6`, `message_deliveries`
		laterRelease = model.LaterReleaseMessageAttemptSQL("d")
	}
	var adoptedID *string
	var bound bool
=======
	var adopted bool
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
	err = o.deps.intentStore().Pool.QueryRow(ctx, `
		with hold as (
			select exists (
				select 1 from duty_holds where name = $1 and holder = $2 and expires_at > now()
			) as mine
		),
		claim as (
			update comment_deliveries d
			set claimed_at = now()
			where d.comment_id = $4 and d.target = $5 and d.attempt = $6
			  and d.state = 'pending'
			  and `+model.DeliveryClaimFreeRowSQL("d")+`
<<<<<<< HEAD
			  and not `+laterRelease+`
			  and not `+intentPastWindowOf("d")+`
=======
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
			  and (select mine from hold)
			  and not `+attemptHasIntentSQL+`
			returning d.claimed_at
		),
		adopted as (
			insert into delivery_intents (`+model.DeliveryIntentInsertColumns+`)
			select $3, $4, $5, $6, $7, nullif($8::text, ''), $9, $10, $11, $12, $13, $14, claim.claimed_at,
			       coalesce(`+model.EarlierControllerBoundSQL("$3", "$4::uuid", "$5", "$6")+`, true)
			from claim
			on conflict (post_kind, post_id, target, attempt) do nothing
			returning id::text, controller_bound
		)
		select (select mine from hold), (select id from adopted), coalesce((select controller_bound from adopted), false)
	`,
		publisherHold, o.instance,
		intent.PostKind, intent.PostID, intent.Target, intent.Attempt,
		intent.EventID, intent.EventOwner, intent.EventSeq,
		intent.Addressee, intent.Reason, intent.Delivery, intent.ConnectedOnly, intent.DedupeID,
	).Scan(&mine, &adoptedID, &bound)
	if err != nil {
		return false, false, fmt.Errorf("adopt the delivery attempt %s %s/%d an older build left: %w",
			intent.PostKind, intent.PostID, intent.Attempt, err)
	}
	adopted := adoptedID != nil
	if adopted {
		slog.Info("dispatch outbox: adopted a delivery attempt an older build left",
			"instance", o.instance, "intent", *adoptedID, "post_kind", intent.PostKind, "post", intent.PostID,
			"target", intent.Target, "attempt", intent.Attempt, "controller_bound", bound)
	}
	return mine, adopted, nil
}

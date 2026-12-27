package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
		// (messageEventOwnerKey in internal/dispatch/api).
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
// It is the first step of the passes that run it - the hold's first pass, and the pass the
// adoption's own timer starts once an attempt has become one it can take (intentPasses,
// nextAdoptableAttemptSQL) - and the attempts it adopts are read as due by that same pass. An
// ordinary pass, one a notice or a batch woke, does not run it: it would find nothing, and its
// read goes over the pending rows of both attempt tables.
//
// An attempt is adopted when the sweep of the build before this one would have sent it - owed
// (model.OwedMentionAttemptSQL for a mention, owedCarriedAttemptOf for a carried post, which the
// copy or the mirror made from a message or a broadcast copy: pending, its claim lapsed, opened
// more than a lease and less than the duplicate window ago, with no later attempt standing in its
// place) - and no delivery_intents row of any kind names it. An attempt that sweep would settle
// rather than send is left to the settle passes that stayed with it (settleOwedDeliveries in
// internal/dispatch/api): a mention its comment no longer holds, one whose document is gone, and
// one a later attempt superseded, which is no longer the attempt that stands. A carried post's
// attempt is left to the message senders of a build before release 1 while a live process of
// one still writes messages (Deps.EarlierCommentPosts), for earlierBuildHold from its creation.
//
// Each adoption is one statement, fenced by the publisher hold as every write of this pass is:
// it claims the attempt row and writes the intent under that same claim, so an older build's
// sweep, Retry and keyed repeat read the attempt as held from the moment it is adopted
// (Decision 1), and does neither where the hold is no longer this process's. It reports
// lost = true then, and the pass gives the hold up.
func (o *Outbox) adoptOldBuildAttempts(ctx context.Context, hold fence, earlier bool) (done intentPassState, lost bool, err error) {
	done.earlier = earlier
	if err := o.deps.intentStore().Pool.QueryRow(ctx, `select now()`).Scan(&done.at); err != nil {
		return done, false, fmt.Errorf("read the database's clock for the adoption: %w", err)
	}
	owed, err := o.readOwedAttempts(ctx, earlier)
	if err != nil || len(owed) == 0 {
		return done, false, err
	}
	for _, attempt := range owed {
		if ctx.Err() != nil {
			return done, false, nil
		}
		if o.pastDeadline(hold) {
			return done, true, nil
		}
		intent, err := attempt.intent()
		if err != nil {
			// A target no route parses is no attempt the relay could send either; it is left to
			// the settle passes rather than failing the pass for every other attempt.
			slog.Error("dispatch outbox: adopt an old build's delivery attempt",
				"instance", o.instance, "post", attempt.postID, "attempt", attempt.attempt, "error", err)
			continue
		}
		mine, took, err := o.adoptAttempt(ctx, intent)
		if err != nil {
			return done, false, err
		}
		if !mine {
			return done, true, nil
		}
		if took {
			done.took++
		}
	}
	return done, false, nil
}

type intentPassState struct {
	at      time.Time
	took    int
	earlier bool
}

// readOwedAttempts reads, oldest first, up to batchSize of the pending attempts an older build
// left with no delivery intent, from the comment side alone: the owed mention attempts of the
// comments of an issue or a document, and the owed attempts of carried posts, which it adopts as
// the message's or the broadcast copy's, under the message's key (owedAttempt.intent), each with
// the post's own event where there is one (events_comment_created_id and events_message_state
// serve those two reads). earlier leaves a carried attempt younger than earlierBuildHold to a live
// process of a build before release 1. In the common case - every attempt of this build carrying
// the intent its write committed - it reads nothing, and it is the one statement the adoption
// costs, which the passes that adopt pay and no other.
func (o *Outbox) readOwedAttempts(ctx context.Context, earlier bool) ([]owedAttempt, error) {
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
			       c.id::text, d.target, d.post_attempt, d.delivery, '',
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
			where c.moved and d.post_attempt is not null
			  and `+owedCarriedAttemptOf("d", "$1")+`
			  and not ($3::boolean and d.created_at > now() - make_interval(secs => $4))
			  and not `+attemptHasIntentSQL+`
			order by d.created_at
			limit $2
		)
		order by 11
		limit $2
	`, contracts.DeliveryDuplicateWindow.Seconds(), batchSize, earlier, earlierBuildHold.Seconds())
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

// attemptHasIntentSQL is whether a delivery_intents row of any kind names the comment_deliveries
// row named d: a comment's (comment, target, attempt), or a carried post's message or broadcast
// intent, whose target is the attempt's too.
var attemptHasIntentSQL = `exists (
			      select 1 from delivery_intents i
			      where ` + model.IntentAttemptSQL("i", "d") + `
			  )`

// intentEventOwnerSQL is the ordering owner key of the event read as e, as the delivery writers
// write it on an intent (commentEventOwnerKey and messageEventOwnerKey in internal/dispatch/api):
// issue:<key> for an issue's posts and artifact:<id> for a project document's comments. An event
// with neither - a direct message's, a broadcast copy's - answers null, and its intent is
// ordered under its addressee instead (owedAttempt.intent).
const intentEventOwnerSQL = `case
			when e.issue_key is not null then 'issue:' || e.issue_key
			when e.artifact_id is not null then 'artifact:' || e.artifact_id::text
		end as owner`

// owedCarriedAttemptOf is what an owed attempt of a carried post is, read as the comment_deliveries
// row named row, with windowSeconds the statement's parameter holding
// contracts.DeliveryDuplicateWindow in seconds: as the base's sweep owes a message's attempt, its
// latest attempt to the target, pending, no sender holding it, opened more than
// model.DeliveryClaimLapse ago and less than the duplicate window ago.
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
// this process's, which mine = false reports; took says whether this call wrote the intent.
func (o *Outbox) adoptAttempt(ctx context.Context, intent model.DeliveryIntent) (mine, took bool, err error) {
	tx, err := o.deps.intentStore().Pool.Begin(ctx)
	if err != nil {
		return false, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := store.EnterPostAttemptWrite(ctx, tx, nil); err != nil {
		return false, false, err
	}
	if err := lockAdoptableAttempt(ctx, tx, intent, o.instance); err != nil {
		return false, false, err
	}
	var adopted bool
	err = tx.QueryRow(ctx, `
		with hold as (
			select exists (
				select 1 from duty_holds where name = $1 and holder = $2 and expires_at > now()
			) as mine
		),
		claim as (
			update comment_deliveries d
			set claimed_at = now()
			where d.comment_id = $4 and d.target = $5
			  and (($3::text = 'comment' and d.attempt = $6)
			       or ($3::text in ('message', 'broadcast') and d.post_attempt = $6))
			  and d.state = 'pending'
			  and `+model.DeliveryClaimFreeRowSQL("d")+`
			  and (select mine from hold)
			  and not `+attemptHasIntentSQL+`
			returning d.claimed_at
		),
		adopted as (
			insert into delivery_intents (`+model.DeliveryIntentInsertColumns+`)
			select $3, $4, $5, $6, $7, nullif($8::text, ''), $9, $10, $11, $12, $13, $14, claim.claimed_at
			from claim
			on conflict (post_kind, post_id, target, attempt) do nothing
			returning 1
		)
		select (select mine from hold), exists (select 1 from adopted)
	`,
		publisherHold, o.instance,
		intent.PostKind, intent.PostID, intent.Target, intent.Attempt,
		intent.EventID, intent.EventOwner, intent.EventSeq,
		intent.Addressee, intent.Reason, intent.Delivery, intent.ConnectedOnly, intent.DedupeID,
	).Scan(&mine, &adopted)
	if err != nil {
		return false, false, fmt.Errorf("adopt the delivery attempt %s %s/%d an older build left: %w",
			intent.PostKind, intent.PostID, intent.Attempt, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, false, err
	}
	if adopted {
		slog.Info("dispatch outbox: adopted a delivery attempt an older build left",
			"instance", o.instance, "post_kind", intent.PostKind, "post", intent.PostID,
			"target", intent.Target, "attempt", intent.Attempt)
	}
	return mine, adopted, nil
}

func lockAdoptableAttempt(ctx context.Context, tx pgx.Tx, intent model.DeliveryIntent, holder uuid.UUID) error {
	return store.ExecLockWait(ctx, tx, `
		select 1 from comment_deliveries d
		where d.comment_id = $1 and d.target = $2
		  and (($4::text = 'comment' and d.attempt = $3)
		       or ($4::text in ('message', 'broadcast') and d.post_attempt = $3))
		  and exists (select 1 from duty_holds where name = $5 and holder = $6 and expires_at > now())
		for update`, intent.PostID, intent.Target, intent.Attempt, intent.PostKind, publisherHold, holder)
}

// adoptableAtSQL is when a pending attempt named d stops being its opener's and becomes one the
// adoption can take: a lease after the later of its creation and its sender's claim, the moment
// model.OwedMentionAttemptSQL and owedCarriedAttemptOf first hold of it, and for a carried post
// while a live process of a build before release 1 writes messages ($2), earlierBuildHold after
// its creation, when release 1 takes it from that build's senders.
var adoptableAtSQL = `greatest(d.created_at, coalesce(d.claimed_at, d.created_at)) + ` +
	model.DeliveryClaimLapseInterval

// nextAdoptableAttemptSQL reads the earliest moment a pending attempt that holds no delivery
// intent of its own becomes one the adoption can take (adoptableAtSQL). An attempt with no
// intent is the one shape a build before the delivery intents leaves, since every writer of this
// build commits an attempt and its intent in the one transaction (Decision 1), so this is a read
// of what an older build left and of nothing else.
//
// It is the pass's own timer and no part of what the adoption judges: the adoption reads the
// full rule when it runs (readOwedAttempts), so an attempt this read names that the rule passes
// over - a mention its comment no longer holds, a message a later attempt stands for - costs
// one pass of the adoption and no more.
//
// Its moment may be in the past, and $1 is what tells a moment worth arming for from one that is
// not: the database's clock as the asking pass's own adoption began, or null where that pass ran
// no adoption. An attempt owed before that clock is one the adoption has read and passed over
// under its full rule, and arming for it would run the adoption again over a row it will never
// take; one owed after it - an ordinary pass's find, or an attempt whose claim lapsed while the
// adoption of this very pass was reading - is still waiting to be taken. The comment side holds
// every attempt, a carried post's by the mirror, and is read through its partial index of the
// pending rows (comment_deliveries_pending), so the read is over the deliveries in flight rather
// than over the table, and each row is answered by one probe of delivery_intents_attempt.
var nextAdoptableAttemptSQL = `
			select min(owed) from (
				select case when $2::boolean and c.moved
				            then greatest(` + adoptableAtSQL + `, d.created_at + make_interval(secs => $3))
				            else ` + adoptableAtSQL + ` end as owed
				from comment_deliveries d
				join comments c on c.id = d.comment_id
				where d.state = 'pending'
				  and (not c.moved or d.post_attempt is not null)
				  and not ` + attemptHasIntentSQL + `
			) adoptable
			where $1::timestamptz is null or owed > $1`

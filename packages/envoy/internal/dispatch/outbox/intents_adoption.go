package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"time"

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
// writers order them). listIssue and listDocument name a mention's comment list, the comment's
// issue or document, and neither for a message.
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
	listIssue     *string
	listDocument  *string
}

// intent is the delivery_intents row the attempt owes: its post, target and attempt, the
// addressee and reason its target and kind name, and the dedupe id every send of it goes under
// at the base - the mention's one key (model.CommentMentionIdempotencyKey) or the message's id
// and the attempt's mode - so a send an older build already made is a repeat the recipient's
// host drops (plan v9, D2).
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
			model.CommentMentionIdempotencyKey(a.postID, a.target, a.mode)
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
// (model.OwedMentionAttemptSQL for a mention, owedMessageAttemptSQL for a message or a broadcast
// copy: pending, its claim lapsed, opened more than a lease and less than the duplicate window
// ago, with no later attempt standing in its place) - and it has no delivery_intents row of its
// own. An attempt that sweep would settle rather than send is left to the settle passes that
// stayed with it (settleOwedDeliveries in internal/dispatch/api): a mention its comment no
// longer holds, one whose document is gone, and one a later attempt superseded, which is no
// longer the attempt that stands.
//
// Each adoption is one statement, fenced by the publisher hold as every write of this pass is:
// it claims the attempt row and writes the intent under that same claim, so an older build's
// sweep, Retry and keyed repeat read the attempt as held from the moment it is adopted
// (Decision 1), and does neither where the hold is no longer this process's. It reports
// lost = true then, and the pass gives the hold up.
//
// It answers what it did (adoptionPass): the database's clock as it began, which the pass's own
// timer counts from, and how many attempts it took.
func (o *Outbox) adoptOldBuildAttempts(ctx context.Context, hold fence) (done adoptionPass, lost bool, err error) {
	if err := o.deps.intentStore().Pool.QueryRow(ctx, `select now()`).Scan(&done.at); err != nil {
		return done, false, fmt.Errorf("read the database's clock for the adoption: %w", err)
	}
	owed, err := o.readOwedAttempts(ctx)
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
		mine, took, err := o.adoptAttempt(ctx, intent, store.OwnerOf(attempt.listIssue, attempt.listDocument))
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

// adoptionPass is what one pass's adoption did: at, the database's clock as it began, before it
// read what an older build left, and took, how many attempts it adopted. A pass that did not run
// the adoption leaves at zero, which nextIntentPass reads as "every attempt waiting for it is
// still waiting".
type adoptionPass struct {
	at   time.Time
	took int
}

// readOwedAttempts reads, oldest first, up to batchSize of the pending attempts an older build
// left with no delivery intent: the owed mention attempts and the owed message and broadcast
// copy attempts in one statement, each with the post's own event where there is one
// (events_comment_created_id and events_message_state serve those two reads). In the common
// case - every attempt of this build carrying the intent its write committed - it reads nothing,
// and it is the one statement the adoption costs, which the passes that adopt pay and no other.
func (o *Outbox) readOwedAttempts(ctx context.Context) ([]owedAttempt, error) {
	rows, err := o.deps.intentStore().Pool.Query(ctx, `
		(
			select 'comment', d.comment_id::text, d.target, d.attempt, d.delivery, m.delivery,
			       false, ev.id, ev.seq, ev.owner, c.issue_key, c.artifact_id::text, d.created_at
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
			where d.state = 'pending'
			  and `+model.OwedMentionAttemptSQL("d")+`
			  and (
			      c.issue_key is not null
			      or exists (select 1 from artifacts a where a.id = c.artifact_id and a.issue_key is null)
			  )
			  and not exists (
			      select 1 from delivery_intents i
			      where i.post_kind = 'comment' and i.post_id = d.comment_id
			        and i.target = d.target and i.attempt = d.attempt
			  )
			order by d.created_at
			limit $2
		)
		union all
		(
			select case when m.broadcast_id is null then 'message' else 'broadcast' end,
			       m.id::text, m.target, d.attempt, d.delivery, '',
			       `+model.ConnectedOnlySQL+`, ev.id, ev.seq, ev.owner, null::text, null::text, d.created_at
			from message_deliveries d
			join messages m on m.id = d.message_id
			left join lateral (
				select e.id, e.seq::bigint as seq, `+intentEventOwnerSQL+`
				from events e
				where e.type in ('message.created', 'message.answered') and e.payload ->> 'id' = m.id::text
				order by e.id
				limit 1
			) ev on true
			where m.target is not null
			  and `+owedMessageAttemptSQL+`
			  and not exists (
			      select 1 from delivery_intents i
			      where i.post_kind in ('message', 'broadcast') and i.post_id = m.id and i.attempt = d.attempt
			  )
			order by d.created_at
			limit $2
		)
		order by 13
		limit $2
	`, contracts.DeliveryDuplicateWindow.Seconds(), batchSize)
	if err != nil {
		return nil, fmt.Errorf("read the delivery attempts an older build left: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (owedAttempt, error) {
		var owed owedAttempt
		var created time.Time
		err := row.Scan(&owed.postKind, &owed.postID, &owed.target, &owed.attempt, &owed.delivery, &owed.mode,
			&owed.connectedOnly, &owed.eventID, &owed.eventSeq, &owed.eventOwner, &owed.listIssue, &owed.listDocument, &created)
		return owed, err
	})
}

// intentEventOwnerSQL is the ordering owner key of the event read as e, as the delivery writers
// write it on an intent (commentEventOwnerKey and messageEventOwnerKey in internal/dispatch/api):
// issue:<key> for an issue's posts and artifact:<id> for a project document's comments. An event
// with neither - a direct message's, a broadcast copy's - answers null, and its intent is
// ordered under its addressee instead (owedAttempt.intent).
const intentEventOwnerSQL = `case
			when e.issue_key is not null then 'issue:' || e.issue_key
			when e.artifact_id is not null then 'artifact:' || e.artifact_id::text
		end as owner`

// owedMessageAttemptSQL is what an owed attempt of a targeted message is, read as d, with $1
// contracts.DeliveryDuplicateWindow in seconds: model.OwedMessageAttemptSQL, the one spelling
// the delivery sweep of the build before this one reads it by too - its message's latest
// attempt, pending, no sender holding it, opened more than model.DeliveryClaimLapse ago and
// less than the duplicate window ago.
var owedMessageAttemptSQL = model.OwedMessageAttemptSQL("d", "$1")

// adoptAttempt writes one adopted intent and the claim it is held under, in one statement fenced
// by the publisher hold: the attempt row's claim is moved to this process's now() and the intent
// is inserted carrying that same claim, so the attempt and its intent never differ (Decision 1)
// and every sender of an older build reads the attempt as held. It writes nothing when the
// attempt is no longer owed, when another pass adopted it first, or when the hold is no longer
// this process's, which mine = false reports; took says whether this call wrote the intent.
//
// It waits for no row inside its transaction. It takes the attempt row skip locked, so a row
// another sender holds now is adopted by a later pass. A mention's claim raises its list's
// watermark row at the commit (comment_list_mark), so a mention of list is adopted in a
// transaction that holds the list's owner and watermark row from before it begins, as the relay's
// writers of a list's attempts hold them (renewHeldCommentList); a message's attempt fires no such
// trigger, and its statement runs alone. list is nil for a message.
func (o *Outbox) adoptAttempt(ctx context.Context, intent model.DeliveryIntent, list *store.Owner) (mine, took bool, err error) {
	where, claimed := `d.comment_id = $4 and d.target = $5 and d.attempt = $6`, `comment_deliveries`
	if intent.PostKind != model.IntentPostComment {
		where, claimed = `d.message_id = $4 and d.attempt = $6`, `message_deliveries`
	}
	var adopted bool
	adopt := func(q store.Queryer) error {
		return q.QueryRow(ctx, `
		with hold as (
			select exists (
				select 1 from duty_holds where name = $1 and holder = $2 and expires_at > now()
			) as mine
		),
		free as (
			select 1 from `+claimed+` d
			where `+where+` and d.state = 'pending'
			for no key update of d skip locked
		),
		claim as (
			update `+claimed+` d
			set claimed_at = now()
			where `+where+`
			  and d.state = 'pending'
			  and `+model.DeliveryClaimFreeRowSQL("d")+`
			  and (select mine from hold)
			  and exists (select 1 from free)
			  and not exists (
			      select 1 from delivery_intents i
			      where i.post_kind = $3 and i.post_id = $4 and i.target = $5 and i.attempt = $6
			  )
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
	}
	pool := o.deps.intentStore().Pool
	if list == nil {
		err = adopt(pool)
	} else {
		named, name := o.testHookNamed(ctx, AdoptionApplicationName)
		err = pool.RunHolding(named, pgx.TxOptions{}, []store.HoldStep{store.HoldOwners(*list).AwaitingCommentWatermarks(*list)},
			func(tx pgx.Tx) error {
				if err := nameTransaction(ctx, tx, name); err != nil {
					return err
				}
				if err := store.LockOwners(ctx, tx, *list); err != nil {
					return err
				}
				return adopt(tx)
			})
	}
	if err != nil {
		return false, false, fmt.Errorf("adopt the delivery attempt %s %s/%d an older build left: %w",
			intent.PostKind, intent.PostID, intent.Attempt, err)
	}
	if adopted {
		slog.Info("dispatch outbox: adopted a delivery attempt an older build left",
			"instance", o.instance, "post_kind", intent.PostKind, "post", intent.PostID,
			"target", intent.Target, "attempt", intent.Attempt)
	}
	return mine, adopted, nil
}

// adoptableAtSQL is when a pending attempt named d stops being its opener's and becomes one the
// adoption can take: a lease after the later of its creation and its sender's claim, the moment
// model.OwedMentionAttemptSQL and owedMessageAttemptSQL first hold of it.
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
// adoption of this very pass was reading - is still waiting to be taken. Each table is read
// through its partial index of the pending rows (comment_deliveries_pending and
// message_deliveries_pending, migration 0138), so the read is over the deliveries in flight
// rather than over either table, and each row is answered by one probe of
// delivery_intents_attempt.
var nextAdoptableAttemptSQL = `
			select min(owed) from (
				(
					select ` + adoptableAtSQL + ` as owed
					from comment_deliveries d
					where d.state = 'pending'
					  and not exists (
					      select 1 from delivery_intents i
					      where i.post_kind = 'comment' and i.post_id = d.comment_id
					        and i.target = d.target and i.attempt = d.attempt
					  )
				)
				union all
				(
					select ` + adoptableAtSQL + ` as owed
					from message_deliveries d
					where d.state = 'pending'
					  and not exists (
					      select 1 from delivery_intents i
					      where i.post_kind in ('message', 'broadcast') and i.post_id = d.message_id
					        and i.attempt = d.attempt
					  )
				)
			) adoptable
			where $1::timestamptz is null or owed > $1`

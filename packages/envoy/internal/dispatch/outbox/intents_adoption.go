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

type owedAttempt struct {
	postKind      string
	postID        string
	target        string
	attempt       int
	delivery      string
	mode          string
	keyForm       string
	connectedOnly bool
	eventID       *int64
	eventSeq      *int64
	eventOwner    *string
}

func (a owedAttempt) intent() (model.DeliveryIntent, error) {
	route, err := model.ParseRoute(a.target)
	if err != nil {
		return model.DeliveryIntent{}, fmt.Errorf("the attempt's target %q is no route: %w", a.target, err)
	}
	owner := ""
	if a.eventOwner != nil {
		owner = *a.eventOwner
	} else if a.eventID != nil {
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
			model.PostSendKey(a.postID, a.target, a.delivery, a.mode, a.keyForm)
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
// (model.OwedMentionAttemptSQL for a mention, model.OwedMessageAttemptSQL for a message or a broadcast
// copy: pending, its claim lapsed, opened more than a lease and less than the duplicate window
// ago, with no later attempt standing in its place) - and it has no delivery_intents row of its
// own. An attempt that sweep would settle rather than send is left to the settle passes that
// stayed with it (settleOwedDeliveries in internal/dispatch/api): a mention its comment no
// longer holds, one whose document is gone, and one a later attempt superseded, which is no
// longer the attempt that stands.
//
// Each adoption is one transaction, fenced by the publisher hold as every write of this pass is:
// it claims the attempt row and writes the intent under that same claim, so an older build's
// sweep, Retry and keyed repeat read the attempt as held from the moment it is adopted
// (Decision 1), and does neither where the hold is no longer this process's. It reports
// lost = true then, and the pass gives the hold up.
//
// It answers what it did (adoptionPass): the database's clock as it began, which the pass's own
// timer counts from, and how many attempts it took.
func (o *Outbox) adoptOldBuildAttempts(ctx context.Context, hold fence) (done adoptionPass, lost bool, err error) {
	pool := o.deps.intentStore().Pool
	if err := pool.QueryRow(ctx, `select now()`).Scan(&done.at); err != nil {
		return done, false, fmt.Errorf("read the database's clock for the adoption: %w", err)
	}
	schema, err := readPostSchema(ctx, o.deps.intentStore(), pool)
	if err != nil {
		return done, false, err
	}
	owed, err := o.readOwedAttempts(ctx, schema)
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

// adoptionPass is what one pass's adoption did: at, the database's clock as it began, before it
// read what an older build left, and took, how many attempts it adopted. A pass that did not run
// the adoption leaves at zero, which nextIntentPass reads as "every attempt waiting for it is
// still waiting".
type adoptionPass struct {
	at   time.Time
	took int
}

func (o *Outbox) readOwedAttempts(ctx context.Context, schema postSchema) ([]owedAttempt, error) {
	w := schema.witness
	messageTarget := model.MessageAttemptTargetSQL(w, "d")
	rows, err := o.deps.intentStore().Pool.Query(ctx, `
		(
			select 'comment', d.comment_id::text, d.target, d.attempt, d.delivery, m.delivery,
			       false, ev.id, ev.seq, ev.owner, d.created_at, `+schema.keyFormSQL("c")+`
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
			  and not `+model.CommentAttemptLeftSQL(w, "d")+`
			  and (
			      c.issue_key is not null
			      or exists (select 1 from artifacts a where a.id = c.artifact_id and a.issue_key is null)
			  )
			  and not `+model.CommentAttemptHasIntentSQL(w, "d")+`
			order by d.created_at
			limit $2
		)
		union all
		(
			select case when m.broadcast_id is null then 'message' else 'broadcast' end,
			       m.id::text, `+messageTarget+`, d.attempt, d.delivery, '',
			       `+model.ConnectedOnlySQL+`, ev.id, ev.seq, ev.owner, d.created_at, ''
			from message_deliveries d
			join messages m on m.id = d.message_id
			left join lateral (
				select e.id, e.seq::bigint as seq, `+intentEventOwnerSQL+`
				from events e
				where e.type in ('message.created', 'message.answered') and e.payload ->> 'id' = m.id::text
				order by e.id
				limit 1
			) ev on true
			where `+messageTarget+` is not null
			  and `+model.OwedMessageAttemptSQL(w, "d", "$1")+`
			  and not `+model.LaterReleaseMessageAttemptSQL(w, "d")+`
			  and not `+model.MessageAttemptHasIntentSQL(w, "d")+`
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
			&owed.connectedOnly, &owed.eventID, &owed.eventSeq, &owed.eventOwner, &created, &owed.keyForm)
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

func (o *Outbox) adoptAttempt(ctx context.Context, intent model.DeliveryIntent) (mine, took bool, err error) {
	var adopted bool
	err = writeAttempts(ctx, o.deps.intentStore(), func(tx pgx.Tx, w model.AttemptWitness) error {
		where, claimed := `d.comment_id = $4 and d.target = $5 and d.attempt = $6`, `comment_deliveries`
		left, named := model.CommentAttemptLeftSQL(w, "d"), model.CommentAttemptHasIntentSQL(w, "d")
		if intent.PostKind != model.IntentPostComment {
			where, claimed = `d.message_id = $4 and `+model.MessageAttemptTargetSQL(w, "d")+` = $5 and d.attempt = $6`, `message_deliveries`
			left, named = model.LaterReleaseMessageAttemptSQL(w, "d"), model.MessageAttemptHasIntentSQL(w, "d")
		}
		return tx.QueryRow(ctx, `
			with hold as (
				select exists (
					select 1 from duty_holds where name = $1 and holder = $2 and expires_at > now()
				) as mine
			),
			claim as (
				update `+claimed+` d
				set claimed_at = now()
				where `+where+`
				  and d.state = 'pending'
				  and `+model.DeliveryClaimFreeRowSQL("d")+`
				  and not `+left+`
				  and (select mine from hold)
				  and not `+named+`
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
	})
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
// model.OwedMentionAttemptSQL and model.OwedMessageAttemptSQL first hold of it.
var adoptableAtSQL = `greatest(d.created_at, coalesce(d.claimed_at, d.created_at)) + ` +
	model.DeliveryClaimLapseInterval

func nextAdoptableAttemptSQL(w model.AttemptWitness) string {
	return `
			select min(owed) from (
				(
					select ` + adoptableAtSQL + ` as owed
					from comment_deliveries d
					where d.state = 'pending'
					  and not ` + model.CommentAttemptHasIntentSQL(w, "d") + `
					  and not ` + model.CommentAttemptLeftSQL(w, "d") + `
				)
				union all
				(
					select ` + adoptableAtSQL + ` as owed
					from message_deliveries d
					where d.state = 'pending'
					  and not ` + model.MessageAttemptHasIntentSQL(w, "d") + `
					  and not ` + model.LaterReleaseMessageAttemptSQL(w, "d") + `
				)
			) adoptable
			where $1::timestamptz is null or owed > $1`
}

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
			model.CommentMentionIdempotencyKey(a.postID, a.target, a.mode)
	case model.IntentPostBroadcast:
		intent.Reason = model.IntentReasonBroadcast
	default:
		intent.Reason = model.IntentReasonDirect
	}
	return intent, nil
}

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

type adoptionPass struct {
	at   time.Time
	took int
}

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
			       `+model.ConnectedOnlySQL+`, ev.id, ev.seq, ev.owner, d.created_at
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

const intentEventOwnerSQL = `case
			when e.issue_key is not null then 'issue:' || e.issue_key
			when e.artifact_id is not null then 'artifact:' || e.artifact_id::text
		end as owner`

var owedMessageAttemptSQL = model.OwedMessageAttemptSQL("d", "$1")

func (o *Outbox) adoptAttempt(ctx context.Context, intent model.DeliveryIntent) (mine, took bool, err error) {
	where, claimed := `d.comment_id = $4 and d.target = $5 and d.attempt = $6`, `comment_deliveries`
	if intent.PostKind != model.IntentPostComment {
		where, claimed = `d.message_id = $4 and d.attempt = $6`, `message_deliveries`
	}
	var adopted bool
	err = o.deps.intentStore().Pool.QueryRow(ctx, `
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
			  and (select mine from hold)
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

var adoptableAtSQL = `greatest(d.created_at, coalesce(d.claimed_at, d.created_at)) + ` +
	model.DeliveryClaimLapseInterval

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

package api

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/listenerwire"
)

const undeliveredCommentQuery = `
	select c.issue_key, c.artifact_id::text, coalesce(ar.project_key, ''), coalesce(ar.slug, ''), now(),
	       c.deleted_at is null
	       and exists (select 1 from comment_mentions m where m.comment_id = c.id and m.target = $2)
	       and not exists (
	           select 1 from comment_deliveries d
	           where d.comment_id = c.id and d.target = $2 and d.attempt <> all($3::int[]) and d.state <> 'failed'
	       )
	from comments c left join artifacts ar on ar.id = c.artifact_id
	where c.id = $1`

const undeliveredMessageQuery = `
	select m.issue_key, null, '', '', now(),
	       m.deleted_at is null
	       and not exists (
	           select 1 from message_deliveries d
	           where d.message_id = m.id and d.attempt <> all($3::int[]) and d.state <> 'failed'
	       )
	from messages m
	where m.id = $1 and m.target = $2`

const firstTryQuery = `
	select min(first_tried_at), coalesce(bool_and(attempt_count = 0 and last_error is null), false)
	from delivery_intents
	where post_kind = $1 and post_id = $2 and target = $3 and attempt = any($4::int[])`

func readUndeliveredPost(ctx context.Context, tx pgx.Tx, end rolesend.End) (sent undeliveredSend, owed bool, err error) {
	query, target := undeliveredCommentQuery, "role:"+end.Role
	if end.Post.Kind == listenerwire.DispatchPostMessage {
		query = undeliveredMessageQuery
	}
	var slug string
	if err := tx.QueryRow(ctx, query, end.Post.ID, target, end.Attempts).
		Scan(&sent.owner.IssueKey, &sent.owner.ArtifactID, &sent.project, &slug, &sent.stopped, &owed); err != nil || !owed {
		return sent, false, err
	}
	about := "dispatch://" + sent.project + "/artifact/" + slug
	if sent.owner.IssueKey != nil {
		sent.project, about = legionProjectOf(*sent.owner.IssueKey), "dispatch://"+*sent.owner.IssueKey
	}
	sent.what = "the " + end.Post.Kind + " " + about + "/" + end.Post.Kind + "/" + end.Post.ID

	var firstTried *time.Time
	var neverTried bool
	if err := tx.QueryRow(ctx, firstTryQuery, end.Post.Kind, end.Post.ID, target, end.Attempts).Scan(&firstTried, &neverTried); err != nil {
		return sent, false, err
	}
	switch {
	case firstTried != nil:
		sent.began = rolesend.FirstTriedAt(*firstTried)
	case neverTried:
		sent.began = rolesend.NeverTried
	default:
		sent.began = rolesend.FirstTryUnknown
	}
	return sent, true, nil
}

// intentFailure is the failure text to keep with intent once a try had outcome: a role's post keeps the
// text of an earlier try that may have arrived.
func intentFailure(intent model.DeliveryIntent, outcome sendOutcome) string {
	if outcome.failure == "" || routeRole(intent.Target) == "" {
		return outcome.failure
	}
	return outcome.told(earlierCause(intent)).Failure
}

// earlierCause is what intent's earlier tries came to. A process that stopped between a send and its
// record leaves a first try with no outcome, and that send may have arrived, unless the try had stored
// that it found nobody.
func earlierCause(intent model.DeliveryIntent) string {
	if intent.FirstTriedAt != nil && deref(intent.LastError) == "" && !intent.FoundNobody {
		return rolesend.UnconfirmedCause
	}
	return deref(intent.LastError)
}

func undeliveredOnAnswer(intent model.DeliveryIntent, outcome sendOutcome) *rolesend.Account {
	if outcome.failure == "" || outcome.answer == nil && !waitsForItsLimit(outcome) {
		return nil
	}
	return undeliveredToRole(intent, outcome.told(earlierCause(intent)))
}

func undeliveredToRole(intent model.DeliveryIntent, known rolesend.Account) *rolesend.Account {
	if routeRole(intent.Target) == "" {
		return nil
	}
	return &known
}

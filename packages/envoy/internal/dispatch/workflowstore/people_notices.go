package workflowstore

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type workflowNotice struct {
	report.WorkflowNotice
	intentAddressee string
	keptForRole     bool
}

// ForRecipient keeps the notices the caller can receive for this issue.
func (p WorkflowPeople) ForRecipient(person, session, issueRoleRoute string, architect bool) WorkflowPeople {
	visible := make([]report.WorkflowNotice, 0)
	for _, notice := range p.owed {
		switch {
		case notice.Kind == "wait_answer":
			if architect {
				visible = append(visible, notice.WorkflowNotice)
			}
		case notice.Kind == "thread":
			if person != "" && notice.Recipient == "user:"+model.CanonicalLogin(person) {
				visible = append(visible, notice.WorkflowNotice)
			}
		case session != "" && notice.Session == session && !notice.keptForRole:
			// A kept receipt can still name the session resolved before the role moved.
			visible = append(visible, notice.WorkflowNotice)
		case session != "" && notice.Session == "" && notice.State == "pending" &&
			notice.Recipient == "session:"+session && notice.intentAddressee == session:
			visible = append(visible, notice.WorkflowNotice)
		case issueRoleRoute != "" && notice.Session == "" && notice.Recipient == issueRoleRoute:
			visible = append(visible, notice.WorkflowNotice)
		}
	}
	p.Notices, p.owed = visible, nil
	return p
}

var workflowNotices = `
	select id, kind, recipient, session, attempt, source_id, event_id, event_seq, owed_at, state, thread_version, addressee, kept_for_role
	from (
		select c.id::text id, 'comment' kind, d.target recipient, coalesce(d.session_id, '') session, d.attempt,
		       c.id::text source_id, i.event_id, i.event_seq, d.created_at owed_at, d.state, null::bigint thread_version,
		       coalesce(i.addressee, '') addressee, i.state is not distinct from '` + model.IntentKept + `' kept_for_role
		from comments c
		cross join lateral (
			select distinct on (target) * from comment_deliveries d where d.comment_id = c.id order by target, attempt desc
		) d
		left join lateral (
			select intent.event_id, intent.event_seq, intent.addressee, intent.state
			from delivery_intents intent where ` + model.IntentAttemptSQL("intent", "d") + `
			order by intent.created_at, intent.id limit 1
		) i on true
		where c.issue_key = $1 and c.deleted_at is null
		  and d.withdrawn_at is null and d.accepted_at is null and d.reply_id is null
		  and (d.state in ('pending', 'queued') or (d.state = 'sent' and d.delivery = 'btw'))
		union all
		select u.thread_id::text, 'thread', 'user:' || u.login, '', 0, coalesce(u.last_reply_id, u.thread_id)::text,
		       null::bigint, null::bigint, u.replied_at, 'unread', u.version, '', false
		from user_threads u join issues i on i.key = u.issue_key and i.project_key = u.project_key
		where u.issue_key = $1 and u.unread and u.dismissed_at is null
	) owed
	order by owed_at, kind, id, recipient, attempt`

func workflowNoticesOf(ctx context.Context, q store.Queryer, issue string) ([]workflowNotice, error) {
	rows, err := q.Query(ctx, workflowNotices, issue)
	if err != nil {
		return nil, fmt.Errorf("read notices owed on %s: %w", issue, err)
	}
	defer rows.Close()
	notices := []workflowNotice{}
	for rows.Next() {
		var notice workflowNotice
		if err := rows.Scan(&notice.ID, &notice.Kind, &notice.Recipient, &notice.Session, &notice.Attempt,
			&notice.SourceID, &notice.SourceEvent, &notice.Sequence, &notice.OwedAt, &notice.State,
			&notice.ThreadVersion, &notice.intentAddressee, &notice.keptForRole); err != nil {
			return nil, fmt.Errorf("read notice owed on %s: %w", issue, err)
		}
		notices = append(notices, notice)
	}
	return notices, rows.Err()
}

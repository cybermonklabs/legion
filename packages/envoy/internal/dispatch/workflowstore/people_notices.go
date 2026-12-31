package workflowstore

import (
	"context"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// WorkflowNotice names an outstanding delivery attempt, Inbox thread or wait answer.
type WorkflowNotice struct {
	ID              string    `json:"id"`
	Kind            string    `json:"kind" enum:"message,comment,thread,wait_answer"`
	Recipient       string    `json:"recipient"`
	Session         string    `json:"session,omitempty"`
	OriginalSession string    `json:"original_session,omitempty"`
	Attempt         int       `json:"attempt,omitempty"`
	SourceID        string    `json:"source_id"`
	SourceEvent     *int64    `json:"source_event_id,omitempty"`
	Sequence        *int64    `json:"sequence,omitempty"`
	OwedAt          time.Time `json:"owed_at"`
	State           string    `json:"state" enum:"pending,queued,sent,unread"`
	ThreadVersion   *int64    `json:"thread_version,omitempty"`
	intentAddressee string
	keptForRole     bool
}

// ForRecipient keeps the notices the caller can receive for this issue.
func (p WorkflowPeople) ForRecipient(person, session, issueRoleRoute string, architect bool) WorkflowPeople {
	visible := make([]WorkflowNotice, 0)
	for _, notice := range p.Notices {
		switch {
		case notice.Kind == "wait_answer":
			if architect {
				visible = append(visible, notice)
			}
		case notice.Kind == "thread":
			if person != "" && notice.Recipient == "user:"+model.CanonicalLogin(person) {
				visible = append(visible, notice)
			}
		case session != "" && notice.Session == session && !notice.keptForRole:
			// A kept receipt can still name the session resolved before the role moved.
			visible = append(visible, notice)
		case session != "" && notice.Session == "" && notice.State == "pending" &&
			notice.Recipient == "session:"+session && notice.intentAddressee == session:
			visible = append(visible, notice)
		case issueRoleRoute != "" && notice.Session == "" && notice.Recipient == issueRoleRoute:
			visible = append(visible, notice)
		}
	}
	p.Notices = visible
	return p
}

const workflowNotices = `
	select id, kind, recipient, session, attempt, source_id, event_id, event_seq, owed_at, state, thread_version, addressee, kept_for_role
	from (
		select m.id::text id, 'message' kind, m.target recipient, d.session_id session, d.attempt,
		       m.id::text source_id, i.event_id, i.event_seq, d.created_at owed_at, d.state, null::bigint thread_version,
		       coalesce(i.addressee, '') addressee, i.state is not distinct from '` + model.IntentKept + `' kept_for_role
		from messages m
		cross join lateral (
			select * from message_deliveries d where d.message_id = m.id order by attempt desc limit 1
		) d
		left join delivery_intents i on i.post_kind = (case when m.broadcast_id is null then 'message' else 'broadcast' end)
		  and i.post_id = m.id and i.target = m.target and i.attempt = d.attempt
		where m.issue_key = $1 and m.target is not null and m.deleted_at is null
		  and d.withdrawn_at is null and d.accepted_at is null and d.reply_id is null
		  and (d.state in ('pending', 'queued') or (d.state = 'sent' and d.delivery = 'btw'))
		union all
		select c.id::text, 'comment', d.target, coalesce(d.session_id, ''), d.attempt,
		       c.id::text, i.event_id, i.event_seq, d.created_at, d.state, null::bigint, coalesce(i.addressee, ''),
		       i.state is not distinct from '` + model.IntentKept + `'
		from comments c
		cross join lateral (
			select distinct on (target) * from comment_deliveries d where d.comment_id = c.id order by target, attempt desc
		) d
		left join delivery_intents i on i.post_kind = 'comment' and i.post_id = c.id and i.target = d.target and i.attempt = d.attempt
		where c.issue_key = $1 and c.deleted_at is null
		  and d.reply_id is null
		  and (d.state in ('pending', 'queued') or (d.state = 'sent' and d.delivery = 'btw'))
		union all
		select u.thread_id::text, 'thread', 'user:' || u.login, '', 0, coalesce(u.last_reply_id, u.thread_id)::text,
		       null::bigint, null::bigint, u.replied_at, 'unread', u.version, '', false
		from user_threads u join issues i on i.key = u.issue_key and i.project_key = u.project_key
		where u.issue_key = $1 and u.unread and u.dismissed_at is null
	) owed
	order by owed_at, kind, id, recipient, attempt`

func workflowNoticesOf(ctx context.Context, q store.Queryer, issue string) ([]WorkflowNotice, error) {
	rows, err := q.Query(ctx, workflowNotices, issue)
	if err != nil {
		return nil, fmt.Errorf("read notices owed on %s: %w", issue, err)
	}
	defer rows.Close()
	notices := []WorkflowNotice{}
	for rows.Next() {
		var notice WorkflowNotice
		if err := rows.Scan(&notice.ID, &notice.Kind, &notice.Recipient, &notice.Session, &notice.Attempt,
			&notice.SourceID, &notice.SourceEvent, &notice.Sequence, &notice.OwedAt, &notice.State,
			&notice.ThreadVersion, &notice.intentAddressee, &notice.keptForRole); err != nil {
			return nil, fmt.Errorf("read notice owed on %s: %w", issue, err)
		}
		notices = append(notices, notice)
	}
	return notices, rows.Err()
}

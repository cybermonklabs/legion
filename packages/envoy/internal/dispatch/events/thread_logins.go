package events

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ThreadLogins(ctx context.Context, q store.Queryer, threadID string) ([]string, error) {
	logins := []string{}
	if err := q.QueryRow(ctx, threadLoginsQuery("$1"), threadID).Scan(&logins); err != nil {
		return nil, fmt.Errorf("read the logins of thread %s: %w", threadID, err)
	}
	return logins, nil
}

func threadLoginsQuery(param string) string {
	return `select coalesce(array_agg(login order by login), '{}')
		from user_threads where thread_id = ` + param + `::uuid and assignee_enrollment_private is not true`
}

func issueLoginsQuery(param string) string {
	return `
		select coalesce(array_agg(distinct u.login order by u.login), '{}')
		from user_threads u
		where u.thread_id in (select a.id from asks a where a.issue_key = ` + param + ` and a.state = 'open')
	`
}

type Logins struct {
	query func(param string) string
	key   string
	also  []string
}

func (l *Logins) SQL(first int) (string, []any) {
	query := l.query(fmt.Sprintf("$%d", first))
	args := []any{any(l.key)}
	if len(l.also) == 0 {
		return query, args
	}
	return fmt.Sprintf(`
		select coalesce(array_agg(distinct login order by login), '{}')
		from (select unnest((%s)) as login union all select unnest($%d::text[])) as named
	`, query, first+1), append(args, l.also)
}

func ThreadLoginsOf(threadID string) *Logins {
	return &Logins{query: threadLoginsQuery, key: threadID}
}

func IssueLoginsOf(issueKey string, also ...string) *Logins {
	return &Logins{query: issueLoginsQuery, key: issueKey, also: also}
}

func withThreadLogins(payload any, logins []string) (any, error) {
	switch typed := payload.(type) {
	case model.AskEventPayload:
		typed.ThreadLogins = logins
		return typed, nil
	case model.AskAnsweredEventPayload:
		typed.ThreadLogins = logins
		return typed, nil
	case model.CommentEventPayload:
		typed.ThreadLogins = logins
		return typed, nil
	case model.MessageEventPayload:
		typed.ThreadLogins = logins
		return typed, nil
	case model.IssueEventPayload:
		typed.ThreadLogins = logins
		return typed, nil
	}
	return nil, fmt.Errorf("event payload %T names no thread_logins", payload)
}

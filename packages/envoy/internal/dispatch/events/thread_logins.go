package events

import (
	"context"
	"fmt"
	"slices"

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
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	return `select coalesce(array_agg(login order by login), '{}') from user_threads where thread_id = ` + param + `::uuid and ` +
		store.ProjectThreadPartSQL("user_threads")
=======
	return `select coalesce(array_agg(login order by login), '{}')
		from user_threads where thread_id = ` + param + `::uuid and assignee_enrollment_private is not true`
}

func issueLoginsQuery(param string) string {
	return `
		select coalesce(array_agg(distinct u.login order by u.login), '{}')
		from user_threads u
		where u.thread_id in (select a.id from asks a where a.issue_key = ` + param + ` and a.state = 'open')
	`
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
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
		from (select unnest((%s)) as login union all select user_threads_login(added) from unnest($%d::text[]) as added) as named
	`, query, first+1), append(args, l.also)
}

// ThreadLoginsOf are the people in a thread, with those of also.
func ThreadLoginsOf(threadID string, also ...string) *Logins {
	return &Logins{query: threadLoginsQuery, key: threadID, also: also}
}

// IssueLoginsOf are the people in the threads of the open asks of an issue. openAsks is a select,
// to stand in a FROM, of the id and the issue_key of each open ask.
func IssueLoginsOf(openAsks, issueKey string, also ...string) *Logins {
	return &Logins{key: issueKey, also: also, query: func(param string) string {
		return `
		select coalesce(array_agg(distinct u.login order by u.login), '{}')
		from user_threads u
		where u.thread_id in (select a.id from ` + openAsks + ` a where a.issue_key = ` + param + `)
		  and ` + store.ProjectThreadPartSQL("u")
	}}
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

// MovedLogins adds to logins each person that a write moved something from or to, in the order of
// their logins.
func MovedLogins(logins []string, moved ...string) []string {
	if logins == nil {
		logins = []string{}
	}
	for _, person := range moved {
		login := model.CanonicalLogin(person)
		if login == "" || slices.Contains(logins, login) {
			continue
		}
		logins = append(logins, login)
	}
	slices.Sort(logins)
	return logins
}

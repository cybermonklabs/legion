package events

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ThreadLogins is the thread_logins an event names: every login with a Replies row
// (user_threads, migrations 0095-0097) on threadID, sorted. The rows are kept by triggers on the
// comment, message and ask writes, so a writer reads this in its own transaction after the write,
// and the list says whose Replies count the write can have moved. It is never nil, so a thread
// nobody has a row on is named as [] rather than left out. threadID is the thread as the
// triggers key it: an ask's id; a comment's ask, else the root it replies to, else itself; an
// issue message's root up in_reply_to. A writer whose write phase is one batch has the event's
// insert read them instead (ThreadLoginsOf). A direct (issue-less) message keeps no row here,
// and names its thread root's author instead (api/thread_logins.go, directThreadLogins).
func ThreadLogins(ctx context.Context, q store.Queryer, threadID string) ([]string, error) {
	logins := []string{}
	if err := q.QueryRow(ctx, threadLoginsQuery("$1"), threadID).Scan(&logins); err != nil {
		return nil, fmt.Errorf("read the logins of thread %s: %w", threadID, err)
	}
	return logins, nil
}

func threadLoginsQuery(param string) string {
	return `select coalesce(array_agg(login order by login), '{}') from user_threads where thread_id = ` + param + `::uuid`
}

func issueLoginsQuery(param string) string {
	return `
		select coalesce(array_agg(distinct u.login order by u.login), '{}')
		from user_threads u
		where u.thread_id in (select a.id from asks a where a.issue_key = ` + param + ` and a.state = 'open')
	`
}

// Logins is the thread_logins an event's payload carries, read by the event's own insert
// (QueueAppendWithLogins) from user_threads as the transaction's earlier statements, and the
// triggers they fired, left it: the read ThreadLogins makes after the write, for a writer whose
// write phase is one batch, which reads nothing in Go between its statements. also is the logins
// the writer already knows, unioned into what the query reads.
type Logins struct {
	query func(param string) string
	key   string
	also  []string
}

// SQL is the expression reading the logins, its first parameter $first, with the arguments those
// parameters take. The logins the writer already knows are unioned in and the whole is sorted and
// deduplicated, so the event names each login once however it was found.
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

// ThreadLoginsOf is ThreadLogins of threadID, read by the event's insert.
func ThreadLoginsOf(threadID string) *Logins {
	return &Logins{query: threadLoginsQuery, key: threadID}
}

// IssueLoginsOf is the logins of issueKey's open asks (issueLoginsQuery), read by the event's
// insert: after the asks a close withdrew or a reopen restored earlier in the same batch. also is
// the logins the write already knows it moved, the person the issue's questions reached before
// its assignee move and the one they reach after it, the project's default on a side where the
// issue holds nobody (api/issue_patch.go, over api/thread_logins.go's movedLogins), unioned into
// them.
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

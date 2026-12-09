package events

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ThreadLogins is the thread_logins an event names: every login with a Replies row
// (user_threads, migrations 0095-0097) on threadID, sorted. The rows are kept by the one writer of
// a thread, inboxwrite.Record, which each comment, message, ask and answer write of this release
// runs after its event, and, for a write an older build makes, by the triggers of 0095-0097. So
// the list names the rows the thread held before the write, and the writer adds the one row its
// own write is about to keep (inboxwrite.Write.ThreadLogins): the list says whose Replies count
// the write can have moved. It is never nil, so a thread nobody has a row on is named as []
// rather than left out. threadID is the thread as Record and the triggers key it: an ask's id; a
// comment's ask, else the root it replies to, else itself; an issue message's root up
// in_reply_to. A writer whose write phase is one batch has the event's insert read them instead
// (ThreadLoginsOf), the writer's own row named beside them. A direct (issue-less) message keeps
// no row here, and names its thread root's author instead (api/thread_logins.go,
// directThreadLogins).
func ThreadLogins(ctx context.Context, q store.Queryer, threadID string) ([]string, error) {
	logins := []string{}
	if err := q.QueryRow(ctx, threadLoginsQuery("$1"), threadID).Scan(&logins); err != nil {
		return nil, fmt.Errorf("read the logins of thread %s: %w", threadID, err)
	}
	return logins, nil
}

// threadLoginsFrom is the user_threads rows of the thread the parameter param names, which
// threadLoginsQuery aggregates and threadLoginsRows answers.
func threadLoginsFrom(param string) string {
	return `from user_threads where thread_id = ` + param + `::uuid`
}

// threadLoginsQuery is ThreadLogins' query, its thread id the parameter param.
func threadLoginsQuery(param string) string {
	return `select coalesce(array_agg(login order by login), '{}') ` + threadLoginsFrom(param)
}

// threadLoginsRows is the rows threadLoginsQuery aggregates, one login each.
func threadLoginsRows(param string) string {
	return `select login ` + threadLoginsFrom(param)
}

// issueLoginsQuery is the status half of an issue event's thread_logins, for an event that
// closed or reopened the issue (IssueLoginsOf), its issue key the parameter param: every login
// with a Replies row on one of that issue's asks whose row reads open, sorted and never nil.
// The Replies list leaves out an open ask on an open issue that waits on that login
// (api/replies.go, myRepliesOwner), so a close or a reopen moves those rows and no other. That
// list also requires the ask's node to hold it open (api's askOpenOf), which the row's state
// agrees with outside a roll, so this reads those logins, or more of them inside a roll's
// window, and never fewer: a login it names whose row does not move reads its list again for
// nothing. It reads the asks through asks_open and their rows through user_threads_thread, so it
// never scans user_threads.
//
// An issue event carries logins on an assignee move too, the old and the new assignee, a side
// where the issue holds nobody being the project's default assignee, since the same rule moves
// the row of an open ask without an explicit recipient out of one Inbox and into the other; the two sets
// are joined by the `also` logins IssueLoginsOf unions into this query, which is the whole of
// what an issue event names. An ask with an explicit recipient waits on that person wherever
// its issue goes, so no assignee move touches its row; a hand-on itself names the two
// people instead (api/ask_asked_of.go, over api/thread_logins.go's movedLogins).
func issueLoginsQuery(param string) string {
	return `select coalesce(array_agg(distinct u.login order by u.login), '{}') ` + issueLoginsFrom(param)
}

// issueLoginsRows is the rows issueLoginsQuery aggregates, a login once for each of its rows.
func issueLoginsRows(param string) string {
	return `select u.login ` + issueLoginsFrom(param)
}

// issueLoginsFrom is the user_threads rows of the open asks of the issue the parameter param
// names, which issueLoginsQuery aggregates and issueLoginsRows answers.
func issueLoginsFrom(param string) string {
	return `from user_threads u
		where u.thread_id in (select a.id from asks a where a.issue_key = ` + param + ` and a.state = 'open')`
}

// Logins is the thread_logins an event's payload carries, read by the event's own insert
// (QueueAppendWithLogins) from user_threads as the transaction's earlier statements, and the
// triggers they fired, left it: the read ThreadLogins makes after the write, for a writer whose
// write phase is one batch, which reads nothing in Go between its statements. also is the logins
// the writer already knows, unioned into what the query reads.
type Logins struct {
	query func(param string) string
	rows  func(param string) string
	key   string
	also  []string
}

// SQL is the expression reading the logins, its first parameter $first, with the arguments those
// parameters take. The logins the writer already knows are unioned into the rows the query reads,
// and the whole is sorted once: the union drops a login both name, so the event names each login
// once however it was found. Aggregating the rows first and unnesting the array again cost a
// thousand-login thread three to five milliseconds on 2026-11-21.
func (l *Logins) SQL(first int) (string, []any) {
	args := []any{any(l.key)}
	if len(l.also) == 0 {
		return l.query(fmt.Sprintf("$%d", first)), args
	}
	return fmt.Sprintf(`
		select coalesce(array_agg(login order by login), '{}')
		from (%s union select unnest($%d::text[])) as named(login)
	`, l.rows(fmt.Sprintf("$%d", first)), first+1), append(args, l.also)
}

// ThreadLoginsOf is ThreadLogins of threadID, read by the event's insert. also is the logins the
// writer already knows its write keeps a row of, which no row holds yet when the event is
// inserted: the writer's own, for a write whose row inboxwrite.Record keeps after the event
// (inboxwrite.Write.KeptLogins), unioned into what the query reads.
func ThreadLoginsOf(threadID string, also ...string) *Logins {
	return &Logins{query: threadLoginsQuery, rows: threadLoginsRows, key: threadID, also: also}
}

// IssueLoginsOf is the logins of issueKey's open asks (issueLoginsQuery), read by the event's
// insert: after the asks a close withdrew or a reopen restored earlier in the same batch. also is
// the logins the write already knows it moved, the person the issue's questions reached before
// its assignee move and the one they reach after it, the project's default on a side where the
// issue holds nobody (api/issue_patch.go, over api/thread_logins.go's movedLogins), unioned into
// them.
func IssueLoginsOf(issueKey string, also ...string) *Logins {
	return &Logins{query: issueLoginsQuery, rows: issueLoginsRows, key: issueKey, also: also}
}

// withThreadLogins is payload, the payload of an event that names thread_logins, carrying logins.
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

package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
)

// OpenKind names one kind of what can still be open from before a moment.
type OpenKind string

const (
	// OpenAgentLinks is the links of an agent that changed its project, until their keys are repaired.
	OpenAgentLinks OpenKind = "agent links"
	// OpenPullRequestIssues is a pull request whose issues are being worked out.
	OpenPullRequestIssues OpenKind = "pull request issues"
	// OpenUndeliveredMessages is a message about undelivered events, until its keys are repaired.
	OpenUndeliveredMessages OpenKind = "undelivered messages"
	// OpenPullRequestWords is a pull request with words, or commits of a later push, that Dispatch has not read.
	OpenPullRequestWords OpenKind = "pull request words"
	// OpenRowRules is a row rule, a key check or a key fill that is not complete (CheckRowSecurityKeys).
	OpenRowRules OpenKind = "row rules and keys"
	// OpenNames is a name in the database that holds the project's key (MeaningVectorNamesHoldKey).
	OpenNames OpenKind = "names"
	// OpenTransactions is a transaction that has not ended.
	OpenTransactions OpenKind = "transaction"
	// OpenRequests is the requests that can still run.
	OpenRequests OpenKind = "requests"
)

// StillOpen is one kind of which something is open.
type StillOpen struct {
	Kind OpenKind
	// Count is how many are open. It is 0 for OpenRowRules, OpenNames and OpenRequests, which have no number.
	Count int64
	// Oldest is the earliest time among them, nil where none is known.
	Oldest *time.Time
	// Until is when the last request from before the moment has ended, for OpenRequests alone.
	Until *time.Time
	// Refusal is the ErrKeysNotHeld with which the change to private is refused, for OpenRowRules alone.
	Refusal error
}

// ErrOpenHidden refuses to say what is open to a login that row security hides marks from.
var ErrOpenHidden = errors.New("row security hides from this login what is still open")

// requestsFromBefore is the longest that a write runs once its body has arrived.
const requestsFromBefore = contracts.IdempotencyRunLimit + contracts.IdempotencyLease

// openTransactionMargin covers the time between the start of a transaction and PostgreSQL's report of it.
const openTransactionMargin = time.Second

// openTransactionsQuery counts the transactions of other sessions that began at or before $1. The time of the statement
// is earlier than its read of the sessions, so each transaction that began a margin before that time is reported.
//
// A transaction holds the lock of its virtual id from its start, also before it has a transaction id, so a session that
// holds one and shows no start is in a transaction whose start is hidden from this login. PostgreSQL hides the kind of
// such a session too, and shows its user, which an autovacuum has not.
//
// The dump login leaves no mark, and the owner may be a member of its role without its rights. CREATE INDEX CONCURRENTLY
// and REINDEX CONCURRENTLY run in no transaction block, so nothing else is written beside them.
const openTransactionsQuery = `
with in_transaction as materialized (select distinct pid from pg_locks where locktype = 'virtualxid')
select row_security_active('public.session_tuple_marks'), now() < $2::timestamptz, count(*), min(a.xact_start)
from pg_stat_activity a
left join pg_roles login on login.oid = a.usesysid
where a.datname = current_database() and a.pid <> pg_backend_pid()
	and (a.backend_type = 'client backend' or a.backend_type is null and a.usesysid is not null)
	and (a.xact_start <= $1::timestamptz
		or a.xact_start is null and a.state is distinct from 'idle' and a.pid in (select pid from in_transaction))
	and (login.rolsuper is not false or not coalesce(pg_has_role(login.oid, to_regrole('` + readDumpRole + `')::oid, 'USAGE'), false))
	and not exists (select from pg_stat_progress_create_index build where build.pid = a.pid and build.command like '% CONCURRENTLY')`

// datedOpenKinds are the kinds whose rows carry the start of the transaction that wrote them. A row without a time counts
// as from before.
var datedOpenKinds = []struct {
	kind         OpenKind
	times, until string
}{
	{OpenAgentLinks, `select made_at from public.session_tuple_marks`, lastRequest},
	{OpenPullRequestIssues, `select created_at from public.pull_request_item_claim_marks`, lastRequest},
	{OpenUndeliveredMessages, `select null::timestamptz from public.live_undelivered_marks_owed`, lastRequest},
	{OpenPullRequestWords, `select null::timestamptz from public.pull_request_items where item_claims_unread`, theMoment},
}

const (
	theMoment   = "$1::timestamptz"
	lastRequest = "$2::timestamptz"
)

func datedOpenQuery() string {
	var counts []string
	for _, dated := range datedOpenKinds {
		counts = append(counts, fmt.Sprintf(`select '%s', count(*), min(open.since) from (%s) open(since)
			where open.since is null or open.since <= %s having count(*) > 0`, dated.kind, dated.times, dated.until))
	}
	return strings.Join(counts, " union all ")
}

// OpenFromBefore names each kind of what is still open from a request or a transaction that began before moment, and
// answers nothing only where nothing is. The moment is a time of the database's clock, read after the write that hid a
// project from everybody, or limited a person, had committed.
//
// A request decides at its start whether anything is private, so one from before the moment can begin its transaction
// and leave a mark minutes later. So transactions and marks count up to 11 minutes after the moment, and OpenRequests is
// named until those have passed. A pull request with unread words counts up to the moment itself: one that becomes unread
// later is judged as every new one. Every kind counts for all projects, because a mark does not say to which its rows go,
// except OpenNames: that is asked for project, and left out where project is empty.
//
// It asks as the owner of the tables, also on a store whose pool serves requests. ErrOpenHidden refuses a login that would
// miss marks. A transaction whose start the login cannot read counts, and so does a prepared one. A transaction of the
// dump login, an autovacuum and a concurrent index build do not: none of them writes a row that a reader could see.
func (s *Store) OpenFromBefore(ctx context.Context, moment time.Time, project string) ([]StillOpen, error) {
	ctx = WithSystemWork(ctx)
	until := moment.Add(requestsFromBefore)

	var hidden, requests bool
	transactions := StillOpen{Kind: OpenTransactions}
	if err := s.Pool.QueryRow(ctx, openTransactionsQuery, until, until.Add(openTransactionMargin)).
		Scan(&hidden, &requests, &transactions.Count, &transactions.Oldest); err != nil {
		return nil, fmt.Errorf("read the open transactions: %w", err)
	}
	if hidden {
		return nil, ErrOpenHidden
	}
	// The order of these three statements lets nothing pass between them. A transaction that the first one misses is
	// prepared or has ended, and one that the second one misses has ended, so the snapshot of the third one has its marks.
	var prepared int64
	if err := s.Pool.QueryRow(ctx, `select count(*) from pg_prepared_xacts where database = current_database()`).Scan(&prepared); err != nil {
		return nil, fmt.Errorf("read the prepared transactions: %w", err)
	}
	transactions.Count += prepared
	rows, err := s.Pool.Query(ctx, datedOpenQuery(), moment, until)
	if err != nil {
		return nil, fmt.Errorf("read the open marks and the unread pull requests: %w", err)
	}
	open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (one StillOpen, err error) {
		return one, row.Scan(&one.Kind, &one.Count, &one.Oldest)
	})
	if err != nil {
		return nil, fmt.Errorf("read the open marks and the unread pull requests: %w", err)
	}

	if err := CheckRowSecurityKeys(ctx, s.Pool); errors.Is(err, ErrKeysNotHeld) {
		open = append(open, StillOpen{Kind: OpenRowRules, Refusal: err})
	} else if err != nil {
		return nil, err
	}
	if project != "" {
		if held, err := s.MeaningVectorNamesHoldKey(ctx, project); err != nil {
			return nil, err
		} else if held {
			open = append(open, StillOpen{Kind: OpenNames})
		}
	}
	if transactions.Count > 0 {
		open = append(open, transactions)
	}
	if requests {
		open = append(open, StillOpen{Kind: OpenRequests, Until: &until})
	}
	return open, nil
}

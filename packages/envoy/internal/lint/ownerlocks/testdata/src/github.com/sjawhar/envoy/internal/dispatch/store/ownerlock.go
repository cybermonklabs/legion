// Package store holds the owner lock's levels, which take the owner's advisory lock alone: a row
// lock in one is under the rule.
package store

const ownerRowsIssues = "select key from issues where key = any($1)"

type ownerLockLevel struct {
	rowLock string
}

var (
	ownerLockExclusive = &ownerLockLevel{rowLock: ownerRowsIssues + " for no key update"}             // want `^ownerlocks: the statement in ownerLockExclusive takes a row lock on`
	ownerLockShared    = &ownerLockLevel{rowLock: ownerRowsIssues + " for share"}                     // want `^ownerlocks: the statement in ownerLockShared takes a row lock on`
	ownerLockTry       = &ownerLockLevel{rowLock: ownerRowsIssues + " for no key update skip locked"} // want `^ownerlocks: the statement in ownerLockTry takes a row lock on`
	ownerLockStale     = &ownerLockLevel{rowLock: ownerRowsIssues + " for key share"}                 // want `^ownerlocks: the statement in ownerLockStale takes a row lock on`
)

// lockOwnerRows runs a level's row lock; a statement of its own would be under the rule.
func lockOwnerRows(query func(string, ...any), level *ownerLockLevel) {
	query(level.rowLock)                  // allowed: no statement the fold reads
	query(ownerRowsIssues + " for share") // want `^ownerlocks: the statement in lockOwnerRows takes a row lock on`
}

const fillIssueSessionsBatchTail = // want `^ownerlocks: the statement in fillIssueSessionsBatchTail takes a row lock on`
`pairs as (select issue_key, actor->>'id' as session_id, min(created_at) as first_at from batch group by issue_key, actor->>'id'),
parents as materialized (
  select issue.key from public.issues issue
  where issue.key in (select issue_key from pairs)
  order by issue.key for key share of issue nowait
), filled as (
  insert into issue_sessions (issue_key, session_id, first_at)
  select pairs.issue_key, pairs.session_id, pairs.first_at from pairs join parents on parents.key = pairs.issue_key
  on conflict (issue_key, session_id) do update set first_at = excluded.first_at returning 1
)
select count(*) from filled`

const fillIssueSessionsFirstBatchQuery = `with batch as materialized (select issue_key, seq, actor, created_at from events order by issue_key, seq limit $1), ` + fillIssueSessionsBatchTail // want `^ownerlocks: the statement in fillIssueSessionsFirstBatchQuery takes a row lock on`

const fillIssueSessionsNextBatchQuery = `with batch as materialized (select issue_key, seq, actor, created_at from events where (issue_key, seq) > ($1, $2) order by issue_key, seq limit $3), ` + fillIssueSessionsBatchTail // want `^ownerlocks: the statement in fillIssueSessionsNextBatchQuery takes a row lock on`

func tryFillIssueSessionsBatch(query func(string, ...any)) {
	query(fillIssueSessionsFirstBatchQuery) // want `^ownerlocks: the statement in tryFillIssueSessionsBatch takes a row lock on`
	query(fillIssueSessionsNextBatchQuery)  // want `^ownerlocks: the statement in tryFillIssueSessionsBatch takes a row lock on`
}

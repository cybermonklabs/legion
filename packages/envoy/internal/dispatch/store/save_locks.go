package store

import (
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
	"fmt"
	"time"
=======
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
>>>>>>> 7d74987e09d8
)

// SaveLockWait is how long one statement of a person's save waits for the locks on the values that it stores.
const SaveLockWait = 2 * time.Second

const valueLockLimit = "dispatch.value_lock_limit"

// LimitSaveLocks is the statement that holds each later statement of its transaction to SaveLockWait. A transaction that
// does not send it waits for those locks as it does for every other lock.
var LimitSaveLocks = fmt.Sprintf("select set_config('%s', '%d', true)", valueLockLimit, SaveLockWait.Milliseconds())
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
=======

// ValueLockNamespace is the first key of the advisory locks on the values by which rows find a parent.
const ValueLockNamespace = int(advisorystore.SourceValueNamespace)

// ValueLocks is how many locks all values of one parent share. A row can name any number of values, and PostgreSQL keeps
// the locks of every session of the server in one table of a fixed size.
const ValueLocks = 1024

// ValueLockKey renders the second key of the lock on value, by which rows find a row of parent. Whoever takes several
// takes them in the order of this key.
func ValueLockKey(parent, value string) string {
	return fmt.Sprintf("((hashtext('%s') & %d) | (hashtext(nullif(%s, '')) & %d))", parent, -ValueLocks, value, ValueLocks-1)
}

// NewNames are the names under which a write stores new rows of Parent: an issue's key, a document's address, or a
// component's project and ID joined by a slash.
type NewNames struct {
	Parent string
	Names  []string
}

// QueueNewNames queues the locks on names that the inserts of their rows take alone. A graph node's stamp takes the lock on
// the name of its row shared while that row is missing. So a write that stores the node first, or several rows of one
// parent, queues this ahead of them: otherwise it would hold one of these locks while it waits for another writer's.
func QueueNewNames(b *WriteBatch, names ...NewNames) {
	sql, args := newNameLocks(names)
	b.Queue("lock the names of the new rows", sql, args...)
}

// LockNewNames takes the locks that QueueNewNames queues.
func LockNewNames(ctx context.Context, tx pgx.Tx, names ...NewNames) error {
	sql, args := newNameLocks(names)
	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		return fmt.Errorf("lock the names of the new rows: %w", err)
	}
	return nil
}

func newNameLocks(names []NewNames) (string, []any) {
	keys, args := make([]string, len(names)), make([]any, len(names))
	for index, named := range names {
		keys[index] = fmt.Sprintf("select %s as key from unnest($%d::text[]) name", ValueLockKey(named.Parent, "name"), index+1)
		args[index] = named.Names
	}
	return fmt.Sprintf(`with bound as materialized (
		select nullif(current_setting('%[1]s', true), '')::integer as most, current_setting('lock_timeout') as before
	), locked as materialized (
		select pg_advisory_xact_lock(%[2]d, case when bound.most is null or set_config('lock_timeout',
			greatest(1, bound.most - 1000 * extract(epoch from clock_timestamp() - statement_timestamp()))::integer::text, true) is not null then named.key end)
		from bound cross join (select distinct key from (%[3]s) keys where key is not null order by key) named
	)
	select set_config('lock_timeout', bound.before, true) from (select count(*) from locked) waited cross join bound`,
		valueLockLimit, ValueLockNamespace, strings.Join(keys, " union all ")), args
}
>>>>>>> 7d74987e09d8

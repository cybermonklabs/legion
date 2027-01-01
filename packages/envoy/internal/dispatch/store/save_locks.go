package store

import (
	"fmt"
	"time"
)

// SaveLockWait is how long one statement of a person's save waits for the locks on the values that it stores.
const SaveLockWait = 2 * time.Second

const valueLockLimit = "dispatch.value_lock_limit"

// LimitSaveLocks is the statement that holds each later statement of its transaction to SaveLockWait. A transaction that
// does not send it waits for those locks as it does for every other lock.
var LimitSaveLocks = fmt.Sprintf("select set_config('%s', '%d', true)", valueLockLimit, SaveLockWait.Milliseconds())

// ValueLockNamespace is the first key of the advisory locks on the values by which rows find a parent.
const ValueLockNamespace = 1397052244

// ValueLocks is how many locks all values of one parent share. A row can name any number of values, and PostgreSQL keeps
// the locks of every session of the server in one table of a fixed size.
const ValueLocks = 1024

// ValueLockKey renders the second key of the lock on value, by which rows find a row of parent. Whoever takes several
// takes them in the order of this key.
func ValueLockKey(parent, value string) string {
	return fmt.Sprintf("((hashtext('%s') & %d) | (hashtext(nullif(%s, '')) & %d))", parent, -ValueLocks, value, ValueLocks-1)
}

// AgentRootLockNamespace is the first key of the advisory lock on the root of an Agent thread. A dismissal takes it alone, and
// the trigger user_agent_thread_dismissed_clear takes it shared for a session's reply.
const AgentRootLockNamespace int32 = 0x44534D53

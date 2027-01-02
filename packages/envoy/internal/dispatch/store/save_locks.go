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

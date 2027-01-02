package store

import "github.com/jackc/pgx/v5"

// Ending is how a transaction of a Pool ended.
type Ending int

const (
	// StillOpen is a transaction that has not ended, and one that no Pool opened.
	StillOpen Ending = iota
	// RolledBack is a transaction that stored nothing.
	RolledBack
	// Committed is a transaction whose COMMIT PostgreSQL answered.
	Committed
	// Unanswered is a transaction whose COMMIT was sent and got no answer that says how it ended.
	Unanswered
)

// EndingOf is how the transaction of tx ended, where tx can be a savepoint or a wrapper of it.
func EndingOf(tx pgx.Tx) Ending { return stateOf(tx).ending }

// SameTransaction is whether one and other are one transaction of a Pool, through a savepoint or a wrapper of it too.
func SameTransaction(one, other pgx.Tx) bool { return stateOf(one) == stateOf(other) }

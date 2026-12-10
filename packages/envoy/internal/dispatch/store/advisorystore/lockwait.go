package advisorystore

// A take that waits for its lock goes out between two statements of its own, in the take's round
// trip: one before it that lifts the session's default statement_timeout for it alone
// (LiftDefaultStatementTimeout), behind the one that keeps the statement_timeout in force
// (SaveStatementTimeout), and one after it that gives the statements after it that statement_timeout
// back (RestoreStatementTimeout). Postgres arms a statement's statement_timeout as the statement
// starts, from the setting then, so each setting is a statement of its own. The lock's holder may
// rightly hold it past the default every session of the server's role starts with
// (store.RoleStatementTimeout) - a block-index pass over a large document holds its owner's lock for
// tens of seconds - and a wait that default cut would fail a write that succeeds once the holder
// lets go. A wait spends no database time, and the holder's own statements keep their bounds. A
// transaction that set a bound of its own keeps it for the wait, which that bound ends with SQLSTATE
// 57014 as it ends any of the transaction's statements. The wait still ends with its context, whose
// end cancels the statement, and under any lock_timeout in force. Every setting is
// transaction-local (set_config(…, true)), so none outlives the transaction the statements run in:
// the caller's, or the implicit one of a batch sent on a connection that holds none, which ends with
// the batch.
//
// These statements are the one spelling of that policy: the store's waits for a row's or a table's
// lock (store.ExecLockWait, store.WriteBatch.QueueLockWait) send the same ones around their lock.
// A take's batch sends the lift as liftWithClock, which answers the server's clock too: the take's
// start, as the take's own statement answers its grant (Batch.Send).

// DefaultStatementTimeout is a setting of the session's own, a placeholder no server parameter
// holds, in which each connection Dispatch opens on its database keeps the statement_timeout its
// session started with (store's connect hook records it), for LiftDefaultStatementTimeout to read.
const DefaultStatementTimeout = "dispatch.default_statement_timeout"

// LiftDefaultStatementTimeout is the set_config, transaction-local, that a lock wait sends before
// its lock: where the statement_timeout in force is the session's default - on every session of the
// server's role, the role's (store.RoleStatementTimeout) - it lifts it, for a lock whose holder can
// rightly hold it longer than that default, where a cut wait fails what waited; where the
// transaction set a bound of its own, it sets that bound again, so the wait runs under it. It reads
// which in the same statement: the bound in force is the session's default where it equals the
// default the connection recorded as it opened (DefaultStatementTimeout), both as current_setting
// shows them, so a transaction that set its bound to the session's default reads as one that set
// none. Where the connection holds no recorded default - a `discard all` or `reset all` cleared it,
// and it reads empty, or nothing recorded it, and it reads NULL - it reads pg_settings for that
// statement alone, and compares the setting with its reset_val, both in the catalog's milliseconds.
// Postgres plans that read as an InitPlan, which runs only when the fallback reads it, so a lock
// wait on a connection that recorded its default reads no pg_settings.
const LiftDefaultStatementTimeout = `select set_config('statement_timeout', ` +
	`case when coalesce(current_setting('` + DefaultStatementTimeout + `', true), '') <> '' ` +
	`then case when current_setting('statement_timeout') = current_setting('` + DefaultStatementTimeout + `', true) ` +
	`then '0' else current_setting('statement_timeout') end ` +
	`else (select case when setting = reset_val then '0' else setting end ` +
	`from pg_catalog.pg_settings where name = 'statement_timeout') end, true)`

// statementTimeoutBefore is a setting of the transaction's own, a placeholder no server parameter
// holds, in which SaveStatementTimeout keeps the statement_timeout in force before the statement
// a bound of its own is set for, and from which RestoreStatementTimeout sets it again.
const statementTimeoutBefore = "dispatch.statement_timeout_before"

const (
	// SaveStatementTimeout keeps the statement_timeout in force in statementTimeoutBefore,
	// transaction-local, for RestoreStatementTimeout.
	SaveStatementTimeout = `select set_config('` + statementTimeoutBefore + `', current_setting('statement_timeout'), true)`
	// RestoreStatementTimeout sets the statement_timeout SaveStatementTimeout kept,
	// transaction-local.
	RestoreStatementTimeout = `select set_config('statement_timeout', current_setting('` + statementTimeoutBefore + `'), true)`
)

// waits reports whether t goes out between the statements around a lock wait: its statement waits
// for its lock, in every mode but a try, and is the registry's own, not a caller's statement that
// embeds it (Embed), whose bound is the caller's.
func (t Take) waits() bool { return t.statement.Mode != Tried && !t.embedded }

// liftWithClock is LiftDefaultStatementTimeout as a take's batch sends it, the statement just
// before the take's own: its second column is the server's clock as it ran, the start of the take's
// wait (Batch.Send). The lift itself is LiftDefaultStatementTimeout's, so the policy keeps one
// spelling, and the store's own lock waits send that constant as it is.
const liftWithClock = LiftDefaultStatementTimeout + `, clock_timestamp()`

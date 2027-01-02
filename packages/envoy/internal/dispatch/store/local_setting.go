package store

import "github.com/jackc/pgx/v5"

// PlanByKey keeps a statement that takes its rows by key from reading a whole table. PostgreSQL keeps
// one plan of a statement for each connection, and a plan made while a table was empty reads all of
// it, however large it grows, until the table is analyzed.
const PlanByKey = `set local enable_seqscan = off; set local enable_bitmapscan = off`

// LocalSettingSQL sets the setting $1 to $2 until the transaction ends. Unlike set local, it raises no
// warning in a batch that opens no transaction, where it holds for the batch.
const LocalSettingSQL = `select set_config($1, $2, true)`

// QueueLocalSetting queues LocalSettingSQL.
func QueueLocalSetting(batch *pgx.Batch, name, value string) {
	batch.Queue(LocalSettingSQL, name, value)
}

const planCacheModeBefore = "dispatch.plan_cache_mode_before"

const (
	// SavePlanCacheMode keeps the plan_cache_mode in force in a setting of the transaction's own.
	SavePlanCacheMode = `select pg_catalog.set_config('` + planCacheModeBefore + `', pg_catalog.current_setting('plan_cache_mode'), true)`
	// RestorePlanCacheMode sets the plan_cache_mode that SavePlanCacheMode kept.
	RestorePlanCacheMode = `select pg_catalog.set_config('plan_cache_mode', pg_catalog.current_setting('` + planCacheModeBefore + `'), true)`
)

// QueuePlanCacheMode queues what runs the statements batch queues next under plan_cache_mode = mode,
// and answers restore, which the caller calls once the last of them is queued: it gives the statements
// after them the plan_cache_mode in force before, which the caller's transaction or its connection may
// have set. Each setting ends with the transaction. Nothing queued between a save and its restore
// queues another save.
func QueuePlanCacheMode(batch *pgx.Batch, mode string) (restore func()) {
	batch.Queue(SavePlanCacheMode)
	QueueLocalSetting(batch, "plan_cache_mode", mode)
	return func() { batch.Queue(RestorePlanCacheMode) }
}

const longList = 100

// QueueListPlan gives the statement that batch queues next, which joins a list of entries entries
// with stored rows, a plan of its own where the list is long. The caller calls restore once the
// statement is queued. PostgreSQL can keep one plan of such a statement for lists of every length,
// which expects ten entries. On a table that was analyzed before its first rows were committed, that
// plan also expects one stored row, and comparing each entry with each row then costs it least. A
// plan made for a long list knows its length, and joins the two by a hash or a sort, which reads each
// once. A short list costs little in any plan, and its statement goes alone.
func QueueListPlan(batch *pgx.Batch, entries int) (restore func()) {
	if entries < longList {
		return func() {}
	}
	return QueuePlanCacheMode(batch, "force_custom_plan")
}

// QueueList is Queue for a statement that joins a list of entries entries with stored rows. It plans
// the statement as QueueListPlan does.
func (b *WriteBatch) QueueList(entries int, what, sql string, args ...any) Queued {
	if entries < longList {
		return b.Queue(what, sql, args...)
	}
	b.Queue("keep the plan_cache_mode", SavePlanCacheMode)
	b.Queue("plan the statement of a long list alone", LocalSettingSQL, "plan_cache_mode", "force_custom_plan")
	queued := b.Queue(what, sql, args...)
	b.Queue("set the plan_cache_mode kept", RestorePlanCacheMode)
	return queued
}

// EndListPlan ends the where clause of a QueueList statement that writes a column of a foreign key.
// PostgreSQL checks the key once for each written row, and under the plan_cache_mode of a long list it
// would plan each of those checks again, so the statement sets the one kept before it writes.
func EndListPlan(entries int) string {
	if entries < longList {
		return ""
	}
	return ` and (` + RestorePlanCacheMode + `) is not null`
}

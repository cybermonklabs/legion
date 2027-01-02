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

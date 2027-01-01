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

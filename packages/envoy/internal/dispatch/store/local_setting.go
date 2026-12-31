package store

import "github.com/jackc/pgx/v5"

// LocalSettingSQL sets the setting $1 to $2 until the transaction ends. Unlike set local, it raises no
// warning in a batch that opens no transaction, where it holds for the batch.
const LocalSettingSQL = `select set_config($1, $2, true)`

// QueueLocalSetting queues LocalSettingSQL.
func QueueLocalSetting(batch *pgx.Batch, name, value string) {
	batch.Queue(LocalSettingSQL, name, value)
}

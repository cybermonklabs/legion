//go:build testhooks

package inbox_test

const (
	frozenSetMessageCreated = `UPDATE messages SET created_at = $1::timestamptz WHERE id = $2::uuid`
)

package store

import "context"

// WALPosition reads where the server's write-ahead log stands now.
func WALPosition(ctx context.Context, q Queryer) (string, error) {
	var position string
	err := q.QueryRow(ctx, `select pg_current_wal_insert_lsn()::text`).Scan(&position)
	return position, err
}

// WALSince reads how many bytes every writer of the server has logged since a WALPosition.
func WALSince(ctx context.Context, q Queryer, position string) (int64, error) {
	var bytes int64
	err := q.QueryRow(ctx, `select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), $1::pg_lsn)::bigint`, position).Scan(&bytes)
	return bytes, err
}

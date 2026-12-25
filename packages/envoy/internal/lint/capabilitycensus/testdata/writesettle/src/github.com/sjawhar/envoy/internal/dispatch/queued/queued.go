// Package queued queues a read in a pgx batch, whose result a function of the module scans.
package queued

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Pool is the pool scanSteps writes through.
var Pool = &pgxpool.Pool{}

// QueueSteps queues a count of the steps in b, whose rows scanSteps reads once b is sent.
func QueueSteps(b *pgx.Batch) {
	b.Queue(`select count(*) from steps`).Query(scanSteps)
}

// scanSteps reads the count, and writes where it reads it.
func scanSteps(rows pgx.Rows) error {
	_, err := Pool.Exec(context.Background(), `insert into step_counts (seen_at) values (now())`)
	return err
}

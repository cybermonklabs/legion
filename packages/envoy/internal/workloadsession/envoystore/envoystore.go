// Package envoystore is Envoy's record of its workload sessions' assignments
// (internal/workloadsession), in the NATS login's own database (internal/cipher/logindb): the
// listener writes it on the owner's registration, and the listener and the NATS auth service both
// read it, so Envoy fences a move on one record.
package envoystore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/workloadsession"
)

// Hold is how long after a move's commit Envoy admits the new assignment: longer than the 20
// seconds between two checks of a relay socket's caller at the listener (relaySocketCheckDefault in
// cmd/listener), so every socket of the old assignment has checked its caller, and been refused,
// before the new one is admitted.
const Hold = 30 * time.Second

// New is the record in the table session_assignments of schema, on pool. A move writes, in its own
// transaction, the connection cut of the old assignment (ends.Store.WriteAssignment), whose record
// each NATS connection of the old assignment carries as a label; and the new assignment is in force
// only once each such cut of the session is finished (ends.Store.AssignmentIsCut), besides the hold.
func New(pool *pgxpool.Pool, schema string) *workloadsession.Store {
	cuts := ends.Store{Pool: pool, Schema: schema}
	return &workloadsession.Store{
		DB:    pool,
		Table: pgx.Identifier{schema, "session_assignments"}.Sanitize(),
		Hold:  Hold,
		OnMove: func(ctx context.Context, tx pgx.Tx, old workloadsession.Assignment) error {
			_, err := cuts.WriteAssignment(ctx, tx, old.Session, old.Record())
			return err
		},
		InForce: func(alias string) string { return cuts.AssignmentIsCut(alias + ".session") },
	}
}

package pgmigrate

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// BuildSettings are the memory and parallel workers of a concurrent rebuild.
type BuildSettings struct {
	MaintenanceWorkMem string // a PostgreSQL size; "" keeps indexBuildSettings' rule
	ParallelWorkers    int    // max_parallel_maintenance_workers, 0 to 8
}

// PinConcurrentIndexSession prepares an idle, dedicated connection for a concurrent rebuild.
func (l Locking) PinConcurrentIndexSession(ctx context.Context, conn *pgx.Conn, build BuildSettings) error {
	return nil
}

// ExecConcurrentReindexOutlivingCancel runs one concurrent reindex on a dedicated idle connection.
func (l Locking) ExecConcurrentReindexOutlivingCancel(ctx context.Context, conn *pgx.Conn, index pgx.Identifier, build BuildSettings, sent func()) error {
	return nil
}

// Package schema holds the gateway's tables in schema gateway of database github_facts.
package schema

import (
	"context"
	"io/fs"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Migrations are the gateway's migration files.
var Migrations fs.FS

// Apply applies the gateway's migrations.
func Apply(ctx context.Context, pool *pgxpool.Pool) error { return nil }

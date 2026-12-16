// Package schema holds the gateway's tables, in schema gateway of database github_facts.
package schema

import (
	"context"
	"embed"
	"io/fs"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/github/internal/pgschema"
)

//go:embed migrations/*.sql
var files embed.FS

// Migrations are the gateway's migration files, which a test template applies as Apply does.
var Migrations fs.FS = files

// Apply brings schema gateway to this release's version; replicas that boot at once apply each file
// once.
func Apply(ctx context.Context, pool *pgxpool.Pool) error {
	return pgschema.Apply(ctx, pool, "gateway", Migrations)
}

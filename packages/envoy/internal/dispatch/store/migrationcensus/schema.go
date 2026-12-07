// Package migrationcensus holds the pre-deploy migration census, the version check and the read of unapplied migrations.
package migrationcensus

import (
	"io/fs"

	"github.com/jackc/pgx/v5"
)

// Schema is the Dispatch database's migration set and connection, as a census reads them: the
// store's Migrations, VersionTable, DSNSetting and ConnConfig. This package cannot import the
// store, whose own tests take a census.
type Schema struct {
	Migrations   fs.FS // the set, its files under migrations/
	VersionTable string
	DSNSetting   string
	ConnConfig   func(databaseURL string) (*pgx.ConnConfig, error)
}

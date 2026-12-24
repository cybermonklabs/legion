package telemetry

import (
	"context"
	"embed"
	"fmt"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry/migrator"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

//go:embed schema/*.up.sql
var migrationFiles embed.FS

var loadMigrations = sync.OnceValues(func() ([]pgmigrate.Migration, error) {
	return pgmigrate.LoadBuilt(migrationFiles, "schema")
})

func LoadMigrations() ([]pgmigrate.Migration, error) {
	return loadMigrations()
}

type Lock func(ctx context.Context, fn func(context.Context) error) error

func Migrate(ctx context.Context, client *Client, lock Lock) ([]int, error) {
	migrations, err := LoadMigrations()
	if err != nil {
		return nil, fmt.Errorf("load the clickhouse migrations: %w", err)
	}
	return migrator.Apply(ctx, client, lock, migrations)
}

func Statements(text string) ([]string, error) {
	return migrator.Statements(text)
}

type Grant struct {
	Privileges  string
	On          string
	GrantOption bool
}

var SchemaGrants = []Grant{
	{Privileges: "SELECT, INSERT, CREATE TABLE, CREATE VIEW, ALTER TABLE, ALTER VIEW, DROP TABLE, DROP VIEW", On: "events.*", GrantOption: true},
	{Privileges: "CREATE ROLE, CLUSTER", On: "*.*"},
	{Privileges: "ALTER ROLE", On: RoleReader},
	{Privileges: "ALTER ROLE", On: RoleDispatchReader},
}

var BusWriterGrants = []Grant{
	{Privileges: "INSERT, SELECT", On: "events.bus_in"},
}

const (
	RoleReader         = "legion_reader"
	RoleDispatchReader = "legion_dispatch_reader"
	RoleBusWriter      = "legion_bus_writer"
)

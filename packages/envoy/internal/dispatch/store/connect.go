package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Connect opens one connection of its own to the database databaseURL names, outside any pool,
// configured as ConnConfig configures one (sessionSettings and the startup settings opts name),
// and named applicationName in pg_stat_activity, with the instance opts name (applicationName), so
// an operator reading the activity of a database sees which pass of which process holds it. It
// migrates nothing: an operator pass that holds one connection - the store census (graphcensus) -
// works on the schema the deployment's own server migrated.
func Connect(ctx context.Context, databaseURL, applicationName string, opts ...OpenOption) (*pgx.Conn, error) {
	config, err := ConnConfig(databaseURL, opts...)
	if err != nil {
		return nil, err
	}
	nameConnection(config, applicationName)
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	return conn, nil
}

// maxApplicationName is how many bytes of an application_name Postgres keeps (NAMEDATALEN - 1).
const maxApplicationName = 63

// nameConnection names config's connections name in pg_stat_activity, followed by a space and the
// instance config's startup settings carry (instanceSetting) where they carry one: pg_stat_activity
// shows every session's application_name and no other session's custom settings, so the name is
// where a reader of the database's sessions finds which process holds one. Where the two would pass
// the 63 bytes Postgres keeps, the name is cut, never the instance. Without an instance, the name is
// name alone. Every name Dispatch gives is printable ASCII, and an instance is a UUID.
func nameConnection(config *pgx.ConnConfig, name string) {
	if instance := config.RuntimeParams[instanceSetting]; instance != "" {
		name = name[:min(len(name), max(0, maxApplicationName-1-len(instance)))] + " " + instance
	}
	config.RuntimeParams["application_name"] = name
}

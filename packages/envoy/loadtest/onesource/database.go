package onesource

import (
	"context"
	"errors"
	"net/url"

	"github.com/jackc/pgx/v5"
)

var tables = []string{"comments", "asks", "ask_followers", runsTable, "going_events", queueTable, "graph_nodes", "graph_tuples"}

func connect(ctx context.Context, config *pgx.ConnConfig) (*pgx.Conn, error) {
	db, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, Fail("connecting to the clone", err)
	}
	if _, err := db.Exec(ctx, `set statement_timeout = 0`); err != nil {
		return nil, Fail("the program's own connection", errors.Join(err, db.Close(ctx)))
	}
	return db, nil
}

func onDatabase(ctx context.Context, config *pgx.ConnConfig, do func(*pgx.Conn) error) error {
	db, err := connect(ctx, config)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close(context.WithoutCancel(ctx)) }()
	return do(db)
}

func indexesOf(ctx context.Context, db *pgx.Conn) ([]string, error) {
	all, err := column(ctx, db, `select indexrelid::regclass::text from pg_index where indrelid::regclass::text = any($1) order by 1`, tables)
	if err != nil {
		return nil, Fail("the indexes", err)
	}
	return all, nil
}

func drop(ctx context.Context, db *pgx.Conn, indexes []string) error {
	for _, index := range indexes {
		if _, err := db.Exec(ctx, `drop index if exists `+pgx.Identifier{"public", index}.Sanitize()); err != nil {
			return Fail("dropping an index", err)
		}
	}
	return nil
}

func reach(host, user, password, database, sslmode string) (*pgx.ConnConfig, error) {
	at := url.URL{
		Scheme: "postgres", Host: host, Path: "/" + database, User: url.UserPassword(user, password),
		RawQuery: url.Values{"sslmode": {sslmode}, "connect_timeout": {"15"}}.Encode(),
	}
	config, err := pgx.ParseConfig(at.String())
	if err != nil {
		return nil, Refuse("the address of the clone is no address of a database")
	}
	return config, nil
}

package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// databaseFreeWait is how long a statement that needs a database with no other session waits for one.
// Cloud SQL's agent, a superuser whose sessions no login of ours may end, opens sessions on every
// database each 30 s, and Postgres waits only 5 s for them.
const databaseFreeWait = 10 * time.Minute

func databaseBusy(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	return pgErr.Code == "55006" || pgErr.Code == "42501" && strings.Contains(pgErr.Message, "terminate process")
}

// execWhenFree runs sql, which drops database or copies it, again and again while other sessions hold
// the database, for at most wait.
func execWhenFree(ctx context.Context, conn *pgx.Conn, database, sql string, wait time.Duration, logger *log.Logger) error {
	for start := time.Now(); ; {
		_, err := conn.Exec(ctx, sql)
		if err == nil || !databaseBusy(err) {
			return err
		}
		held, readErr := databaseSessions(ctx, conn, database)
		if readErr != nil {
			return errors.Join(err, readErr)
		}
		if time.Since(start) >= wait {
			return fmt.Errorf("other sessions held %s for %s (%s): %w", database, wait, held, err)
		}
		logger.Printf("%s is held by other sessions (%s): trying again", database, held)
		if !sleepUntil(ctx, time.Now().Add(time.Second)) {
			return errors.Join(ctx.Err(), err)
		}
	}
}

func databaseSessions(ctx context.Context, conn *pgx.Conn, database string) (string, error) {
	var held string
	err := conn.QueryRow(ctx, `select coalesce(string_agg(format('%s %s %s', usename, application_name, state), ', '), 'none now')
		from pg_stat_activity where datname = $1 and pid <> pg_backend_pid()`, database).Scan(&held)
	if err != nil {
		return "", fmt.Errorf("read the sessions on %s: %w", database, err)
	}
	return held, nil
}

//go:build unix

package testdb

import (
	"context"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	TeardownGrace     = 30 * time.Second
	teardownUnbounded = 5 * time.Minute
)

func TeardownDeadline(started time.Time) time.Time {
	if timeoutFlag := flag.Lookup("test.timeout"); timeoutFlag != nil {
		if timeout, ok := timeoutFlag.Value.(flag.Getter).Get().(time.Duration); ok && timeout > 0 {
			return started.Add(timeout + TeardownGrace)
		}
	}
	return time.Now().Add(teardownUnbounded)
}

func WaitingOn(adminURL string, statements ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), waitingOnBound)
	defer cancel()
	conn, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		if pgconn.Timeout(err) {
			return fmt.Sprintf("pg_stat_activity could not be read: a new connection to the server got no answer to its login within %s, so the server answers no new login and no backend can be listed (%v)", waitingOnBound, err)
		}
		return fmt.Sprintf("pg_stat_activity could not be read: a new connection to the server failed (%v)", err)
	}
	defer conn.Close(context.Background())
	unread := func(err error) string {
		if pgconn.Timeout(err) {
			return fmt.Sprintf("pg_stat_activity could not be read: the server answered this read's login but not its query within %s, so no backend can be listed (%v)", waitingOnBound, err)
		}
		return fmt.Sprintf("pg_stat_activity could not be read: %v", err)
	}
	rows, err := conn.Query(ctx, `select pid, coalesce(datname, ''), coalesce(state, ''), coalesce(wait_event_type, ''),
		coalesce(wait_event, ''), left(coalesce(query, ''), 60), coalesce(query, '') = any($1)
		from pg_stat_activity where backend_type = 'client backend' and pid <> pg_backend_pid() order by pid`, statements)
	if err != nil {
		return unread(err)
	}
	defer rows.Close()
	var drops, others []string
	for rows.Next() {
		var pid int
		var database, state, waitType, wait, query string
		var isDrop bool
		if err := rows.Scan(&pid, &database, &state, &waitType, &wait, &query, &isDrop); err != nil {
			return unread(err)
		}
		line := fmt.Sprintf("pid %d in %q, %s, waiting on %s/%s, %q", pid, database, state, waitType, wait, query)
		if isDrop {
			drops = append(drops, line)
		} else {
			others = append(others, line)
		}
	}
	if err := rows.Err(); err != nil {
		return unread(err)
	}
	return fmt.Sprintf("the drops: %s; the server's other client backends: %s", listOrNone(drops), listOrNone(others))
}

const waitingOnBound = 10 * time.Second

func listOrNone(lines []string) string {
	if len(lines) == 0 {
		return "none"
	}
	return strings.Join(lines, "; ")
}

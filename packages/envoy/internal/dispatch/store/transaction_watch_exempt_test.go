package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/longtx"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// An exempt call sent with an argument leaves no record however long its statement runs. pgx
// prepares such a statement on its first run, in a candidate of its own that ends at the prepare's
// ReadyForQuery before the statement runs in a second; the exemption is the call's, so it covers
// both. The same statement sent unmarked beside it, on a store of its own, is logged open past 5 s
// and ended.
func TestAnExemptCallWithAnArgumentLogsNothingPast5s(t *testing.T) {
	t.Parallel()
	databaseURL := watchedDatabase(t)
	ctx := t.Context()
	exempt, exemptLog := openWatched(t, databaseURL, false)
	watched, watchedLog := openWatched(t, databaseURL, false)
	hold := longtx.After + time.Second
	statement, seconds := heldStatement(hold, false)
	answered := make(chan error, 2)
	go func() {
		_, err := exempt.Pool.Exec(withoutTransactionWatch(ctx), statement, seconds)
		answered <- err
	}()
	go func() {
		_, err := watched.Pool.Exec(ctx, statement, seconds)
		answered <- err
	}()
	for range 2 {
		if err := testwait.Receive(t, "a held statement to answer", answered); err != nil {
			t.Fatal(err)
		}
	}
	if lines := readLines(t, exemptLog.text.String(), time.Time{}, endOfTime); len(lines) > 0 {
		t.Errorf("the exempt call sent with an argument, held %v, logged %d lines:\n%s", hold, len(lines), exemptLog.text.String())
	}
	lines := readLines(t, watchedLog.text.String(), time.Time{}, endOfTime)
	kinds := map[longtx.Kind]bool{}
	for _, line := range lines {
		kinds[line.Kind] = true
	}
	if !kinds[longtx.OpenLine] || !kinds[longtx.EndLine] {
		t.Errorf("the same statement sent unmarked, held %v, has no open and end record:\n%s", hold, watchedLog.text.String())
	}
}

// The display tree retention's DROP of a detached partition table, sent alone on a connection named
// TextTreeRetentionApplicationName on a context the retention marked (withDetachedTextTreeDrop), is
// left out of the log however long it runs: here it waits past 5 s for a lock another session holds
// on the table, and its store logs nothing. The same identity's transaction that also takes a lock
// on another table before the same DROP, past 5 s, is logged open and ended on its own store: the
// log leaves out that DROP alone (textTreeRetentionMaintenance).
func TestTheRetentionsDropAloneIsLeftOutOfTheLogAndTheSameIdentityInATransactionIsNot(t *testing.T) {
	t.Parallel()
	databaseURL := watchedDatabase(t)
	ctx := t.Context()
	alone, aloneLog := openWatched(t, databaseURL, false)
	inTx, inTxLog := openWatched(t, databaseURL, false)
	for _, table := range []string{"text_trees_v77", "text_trees_v78", "retention_other"} {
		if _, err := alone.Pool.Exec(ctx, `create table public.`+table+` (id int)`); err != nil {
			t.Fatalf("make %s: %v", table, err)
		}
	}
	holder, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close(context.Background())
	held, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := held.Exec(ctx, `lock table public.text_trees_v77, public.text_trees_v78 in access share mode`); err != nil {
		t.Fatalf("hold the two tables: %v", err)
	}
	named := func(pool *Pool) *pgxpool.Conn {
		conn, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, `select set_config('application_name', '`+TextTreeRetentionApplicationName+`', false)`); err != nil {
			t.Fatal(err)
		}
		return conn
	}
	aloneConn, inTxConn := named(alone.Pool), named(inTx.Pool)
	defer aloneConn.Release()
	defer inTxConn.Release()
	answered := make(chan error, 2)
	go func() {
		_, err := aloneConn.Exec(withDetachedTextTreeDrop(ctx), `drop table "public"."text_trees_v77"`)
		answered <- err
	}()
	go func() {
		answered <- pgx.BeginFunc(ctx, inTxConn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `lock table public.retention_other in access exclusive mode`); err != nil {
				return err
			}
			_, err := tx.Exec(withDetachedTextTreeDrop(ctx), `drop table "public"."text_trees_v78"`)
			return err
		})
	}()
	observer, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close(context.Background())
	past := longtx.After + time.Second
	testwait.Until(t, "both drops waiting on the held tables in transactions open past "+past.String(), func() (int, bool) {
		var waiting int
		if err := observer.QueryRow(ctx, `select count(*)::int from pg_stat_activity
			where datname = current_database() and application_name = $1 and `+lockwaittest.Waiting+`
			  and clock_timestamp() - xact_start > make_interval(secs => $2)`, TextTreeRetentionApplicationName, past.Seconds()).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting == 2
	})
	if err := held.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := testwait.Receive(t, "a drop to answer", answered); err != nil {
			t.Fatal(err)
		}
	}
	if lines := readLines(t, aloneLog.text.String(), time.Time{}, endOfTime); len(lines) > 0 {
		t.Errorf("the retention's DROP alone, held past 5 s, logged %d lines:\n%s", len(lines), aloneLog.text.String())
	}
	kinds := map[longtx.Kind]bool{}
	for _, line := range readLines(t, inTxLog.text.String(), time.Time{}, endOfTime) {
		kinds[line.Kind] = true
	}
	if !kinds[longtx.OpenLine] || !kinds[longtx.EndLine] {
		t.Errorf("the same identity's transaction that also locks another table, held past 5 s, has no open and end record:\n%s", inTxLog.text.String())
	}
}

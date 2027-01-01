package startup

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type sessionRegistryPublisher struct {
	check func(context.Context) error
	items []contracts.Envelope
}

func (*sessionRegistryPublisher) Connected() bool { return true }

func (p *sessionRegistryPublisher) PublishReportingDuplicateWithin(ctx context.Context, item contracts.Envelope) (bool, error) {
	if err := p.check(ctx); err != nil {
		return false, err
	}
	p.items = append(p.items, item)
	return false, nil
}

func TestPublisherSessionExcludesAnnouncersWithoutATransactionAndMarksOnItsOwningConnection(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	other := storetest.SecondProcess(t, database)
	ctx := testwait.Context(t)
	register(t, database, c1)
	announcer := New(serving(database.Pool, nil, c1))
	read, err := announcer.announce(ctx)
	if err != nil || !read.decided || !read.unpublished {
		t.Fatalf("create the pending announcement: %+v, %v", read, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		create table session_registry_marks (seq bigint primary key, pid integer not null);
		create function record_session_registry_mark() returns trigger language plpgsql as $$
		begin
			insert into session_registry_marks values (new.seq, pg_backend_pid());
			return new;
		end $$;
		create trigger record_session_registry_mark after update of published_at on server_build_announcements
		for each row execute function record_session_registry_mark()`); err != nil {
		t.Fatal(err)
	}
	var owner uint32
	publisher := &sessionRegistryPublisher{check: func(ctx context.Context) error {
		var state string
		var noTransaction bool
		if err := other.Pool.QueryRow(ctx, `select a.pid, a.state, a.xact_start is null
			from pg_stat_activity a join pg_locks l using (pid)
			where a.datname = current_database() and l.locktype = 'advisory' and l.granted and l.objsubid = 1
			and l.classid::bigint = (($1::bigint >> 32) & 4294967295)
			and l.objid::bigint = ($1::bigint & 4294967295)`, advisorystore.BuildAnnounceKey).
			Scan(&owner, &state, &noTransaction); err != nil {
			return err
		}
		if state != "idle" || !noTransaction {
			return fmt.Errorf("publisher backend %d has state %q, no transaction %t", owner, state, noTransaction)
		}
		read, err := New(serving(other.Pool, nil, c1)).announce(ctx)
		if err != nil {
			return err
		}
		if read.decided {
			return fmt.Errorf("another process announced while the publisher held the same key")
		}
		return nil
	}}
	announcer.deps.Publisher = publisher
	if held, err := announcer.publish(ctx); err != nil || !held {
		t.Fatalf("publish under the session key: held %t, %v", held, err)
	}
	rows := announcements(t, database)
	if len(rows) != 1 || !rows[0].published || len(publisher.items) != 1 || owner == 0 {
		t.Fatalf("published announcements %+v, envelopes %+v, owner %d", rows, publisher.items, owner)
	}
	var marker uint32
	if err := other.Pool.QueryRow(ctx, `select pid from session_registry_marks where seq = $1`, rows[0].seq).Scan(&marker); err != nil {
		t.Fatal(err)
	}
	if marker != owner {
		t.Fatalf("the acknowledgement used backend %d, want publisher backend %d", marker, owner)
	}
	read, err = New(serving(other.Pool, nil, c1)).announce(ctx)
	if err != nil || !read.decided {
		t.Fatalf("the transaction announcer after publisher unlock: %+v, %v", read, err)
	}
	blocker, err := other.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback(context.Background()) }()
	var granted bool
	if err := blocker.QueryRow(ctx, `select pg_try_advisory_xact_lock($1)`, advisorystore.BuildAnnounceKey).Scan(&granted); err != nil || !granted {
		t.Fatalf("take the announcement transaction key: %t, %v", granted, err)
	}
	if held, err := announcer.publish(ctx); err != nil || held || len(publisher.items) != 1 {
		t.Fatalf("publish while another transaction holds the key: held %t, envelopes %d, %v", held, len(publisher.items), err)
	}
}

func TestPublisherGivesItsConnectionBackAsNew(t *testing.T) {
	t.Parallel()
	for name, elsewhere := range map[string]bool{"with its lock": false, "while another process holds its lock": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			if _, err := database.Pool.Exec(ctx, `insert into server_build_announcements (commit, tuple_kinds) values ($1, $2)`, c1, buildKinds[c1]); err != nil {
				t.Fatal(err)
			}
			if elsewhere {
				holder, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
				if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock($1)`, advisorystore.BuildAnnounceKey); err != nil {
					t.Fatal(err)
				}
			}
			pool := storetest.SingleConnection(t, database).Pool
			announcer := New(serving(pool, &recordingPublisher{}, c1))
			storetest.RequireSameConnections(t, pool, func() {
				if held, err := announcer.publish(ctx); err != nil || held == elsewhere {
					t.Fatalf("publish: held %t, %v; want held %t", held, err, !elsewhere)
				}
			})
		})
	}
}

//nolint:paralleltest // it installs the process's lock timers (advisorystore.Instrument), which every registry take of the test binary reaches.
func TestPublisherEndsItsLocksHoldOnTheConnectionItGivesBack(t *testing.T) {
	ctx := testwait.Context(t)
	pool := storetest.SingleConnection(t, storetest.Open(t)).Pool
	announcer := New(serving(pool, &recordingPublisher{}, c1))
	registry := metrics.New()
	advisorystore.Instrument(registry)
	storetest.RequireSameConnections(t, pool, func() {
		if held, err := announcer.publish(ctx); err != nil || !held {
			t.Fatalf("publish: held %t, %v", held, err)
		}
	})
	const metric = "envoy_dispatch_advisory_lock_hold_seconds"
	want := metric + `_count{lock="build-announce"} 1`
	if text := string(registry.Text(metric)); !strings.Contains(text, want+"\n") {
		t.Errorf("%s has no line %q after one pass; it reads:\n%s", metric, want, text)
	}
}

type publisherUnlockFailureTrace struct {
	failed bool
	pid    uint32
}

func (f *publisherUnlockFailureTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL != `select pg_advisory_unlock($1)` {
		return ctx
	}
	f.failed, f.pid = true, conn.PgConn().PID()
	failed, cancel := context.WithCancel(ctx)
	cancel()
	return failed
}

func (*publisherUnlockFailureTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
}

func TestPublisherFailedUnlockDestroysItsSessionInsteadOfReusingIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, `insert into server_build_announcements (commit, tuple_kinds) values ($1, $2)`, c1, buildKinds[c1]); err != nil {
		t.Fatal(err)
	}
	trace := &publisherUnlockFailureTrace{}
	publishing := storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = trace })
	publisher := &recordingPublisher{}
	announcer := New(serving(publishing.Pool, publisher, c1))
	if held, err := announcer.publish(ctx); err != nil || !held {
		t.Fatalf("publish before the failed unlock: held %t, %v", held, err)
	}
	if !trace.failed || trace.pid == 0 {
		t.Fatal("the publisher did not attempt the failed unlock")
	}
	rows := announcements(t, database)
	if len(rows) != 1 || !rows[0].published || len(publisher.envelopes()) != 1 {
		t.Fatalf("the failed unlock changed the acknowledged publication: %+v", rows)
	}
	testwait.Until(t, "the publisher's backend to close after its failed unlock", func() (bool, bool) {
		var alive bool
		if err := database.Pool.QueryRow(ctx, `select exists(select from pg_stat_activity where pid = $1)`, trace.pid).Scan(&alive); err != nil {
			t.Fatal(err)
		}
		return alive, !alive
	})
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var granted bool
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock($1)`, advisorystore.BuildAnnounceKey).Scan(&granted); err != nil || !granted {
		t.Fatalf("the announcement key after destruction: %t, %v", granted, err)
	}
}

type publisherTryFailureTrace struct{ pid uint32 }

func (f *publisherTryFailureTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == `select pg_try_advisory_lock($1)` {
		f.pid = conn.PgConn().PID()
	}
	return ctx
}

func (*publisherTryFailureTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestPublisherFailedTryDestroysTheSessionThatMayHoldItsLock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, `
		create schema failed_publisher_try;
		create function failed_publisher_try.pg_try_advisory_lock(bigint) returns boolean language plpgsql as $$
		begin
			perform pg_catalog.pg_try_advisory_lock($1);
			raise exception 'the publisher try failed after taking its session lock';
		end $$`); err != nil {
		t.Fatal(err)
	}
	trace := &publisherTryFailureTrace{}
	publishing := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.Tracer = trace
		config.ConnConfig.RuntimeParams["search_path"] = "failed_publisher_try,pg_catalog,public"
	})
	publisher := &recordingPublisher{}
	held, err := New(serving(publishing.Pool, publisher, c1)).publish(ctx)
	if held || err == nil || !strings.Contains(err.Error(), "the publisher try failed after taking its session lock") {
		t.Fatalf("the failed publisher try = held %t, %v; want its statement error", held, err)
	}
	if trace.pid == 0 || len(publisher.envelopes()) != 0 {
		t.Fatalf("the failed try used backend %d and published %d envelopes", trace.pid, len(publisher.envelopes()))
	}
	var reusable bool
	if err := publishing.Pool.QueryRow(ctx, `select pg_backend_pid() = $1`, trace.pid).Scan(&reusable); err != nil {
		t.Fatal(err)
	}
	if reusable {
		t.Fatal("the pool reused the publisher session after its lock try failed")
	}
	testwait.Until(t, "the failed publisher try's backend to close", func() (bool, bool) {
		var alive bool
		if err := database.Pool.QueryRow(ctx, `select exists(select from pg_stat_activity where pid = $1)`, trace.pid).Scan(&alive); err != nil {
			t.Fatal(err)
		}
		return alive, !alive
	})
	var granted bool
	if err := database.Pool.QueryRow(ctx, `select pg_try_advisory_xact_lock($1)`, advisorystore.BuildAnnounceKey).Scan(&granted); err != nil || !granted {
		t.Fatalf("the announcement key after the failed try's destruction: %t, %v", granted, err)
	}
}

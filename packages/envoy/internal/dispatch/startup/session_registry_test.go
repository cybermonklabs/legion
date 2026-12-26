package startup

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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
	granted, err := advisorystore.TryBuildAnnounce().Try(ctx, blocker)
	if err != nil || !granted {
		t.Fatalf("take the announcement transaction key: %t, %v", granted, err)
	}
	if held, err := announcer.publish(ctx); err != nil || held || len(publisher.items) != 1 {
		t.Fatalf("publish while another transaction holds the key: held %t, envelopes %d, %v", held, len(publisher.items), err)
	}
}

type publisherUnlockFailureTrace struct {
	sql    string
	failed bool
	pid    uint32
}

func (f *publisherUnlockFailureTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL != f.sql {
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
	if _, err := database.Pool.Exec(ctx, `insert into server_build_announcements (commit, tuple_kinds)
		values ($1, $2)`, c1, buildKinds[c1]); err != nil {
		t.Fatal(err)
	}
	unlockSQL, _ := advisorystore.TryBuildAnnounceSession().Unlock().SQL()
	trace := &publisherUnlockFailureTrace{sql: unlockSQL}
	publishing := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = trace
	})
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
	granted, err := advisorystore.TryBuildAnnounce().Try(ctx, tx)
	if err != nil || !granted {
		t.Fatalf("the announcement key after destruction: %t, %v", granted, err)
	}
}

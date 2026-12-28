package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAKeyFillTriesEveryFirstUseBeforeItsProgressLock(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	seedContentProjects(t, database)
	for _, session := range []string{"fill-first-a", "fill-first-z"} {
		plant(t, database, "events", map[string]any{
			"type": "issue.updated", "created_at": "2020-01-01T00:00:00Z",
			"actor": map[string]any{"kind": "session", "id": session, "project": "SEEDB"},
		})
	}
	changeRow(t, database, `insert into key_fills(table_name) values('agent_sessions')`)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if held, err := tryLockFirstUses(ctx, holder, []string{"fill-first-z"}); err != nil || !held {
		t.Fatalf("hold the later session's first use: held=%t err=%v", held, err)
	}
	var next int64
	fake := clocktest.New(time.Unix(0, 0).UTC())
	database.locking.Clock = fake
	fillCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	stopped := make(chan struct{})
	fill := rowSecurityKeyFills()[0]
	go func() {
		defer close(stopped)
		done <- database.fillTable(fillCtx, discardLog, RowSecurityClasses, fill)
	}()
	defer func() {
		cancel()
		<-stopped
	}()
	testwait.Until(t, "the fill to yield before locking its progress row", func() (bool, bool) {
		select {
		case err := <-done:
			t.Fatalf("fill returned while a needed first use was held: %v", err)
		default:
		}
		var waiting bool
		if err := holder.QueryRow(ctx, `select exists(select from pg_stat_activity
			where datname=current_database() and pid <> pg_backend_pid()
			and pg_backend_pid()=any(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			t.Fatal("fill queued behind the progress row or a held first use instead of yielding")
		}
		var paused bool
		fake.SetWhen(func(now time.Time, deadlines []time.Time) (time.Time, bool) {
			for _, deadline := range deadlines {
				if deadline.Equal(now.Add(keyFillXidPoll)) {
					return deadline, true
				}
				if deadline.Equal(now.Add(keyFillPause)) {
					paused = true
				}
			}
			return now, false
		})
		return paused, paused
	})
	if err := holder.QueryRow(ctx, `select next_block from key_fills where table_name='agent_sessions' for update`).Scan(&next); err != nil {
		t.Fatal(err)
	}
	fake.Set(fake.Armed()[0])
	testwait.Until(t, "the fill to yield again while its progress row is held", func() (bool, bool) {
		select {
		case err := <-done:
			t.Fatalf("fill returned while a needed first use and its progress were held: %v", err)
		default:
		}
		var waiting bool
		if err := holder.QueryRow(ctx, `select exists(select from pg_stat_activity
			where datname=current_database() and pid <> pg_backend_pid()
			and pg_backend_pid()=any(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			t.Fatal("fill queued behind its progress before trying every first use")
		}
		var paused bool
		fake.SetWhen(func(now time.Time, deadlines []time.Time) (time.Time, bool) {
			for _, deadline := range deadlines {
				if deadline.Equal(now.Add(keyFillPause)) {
					paused = true
				}
			}
			return now, false
		})
		return paused, paused
	})
	if _, err := holder.Exec(ctx, `set local lock_timeout='100ms'`); err != nil {
		t.Fatal(err)
	}
	for _, session := range []string{"fill-first-z", "fill-first-a"} {
		if _, err := RecordSessionUse(ctx, holder, SessionUse{Session: session, Person: "carol", Project: "SEEDA", Projects: []string{"SEEDA"}, Broker: true}); err != nil {
			t.Fatalf("reverse-order first use of %s waited for the fill: %v", session, err)
		}
	}
	if err := holder.QueryRow(ctx, `select next_block from key_fills where table_name='agent_sessions'`).Scan(&next); err != nil || next != 0 {
		t.Fatalf("yielded fill progress=%d err=%v, want unchanged zero", next, err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit reverse-order first uses beside the fill: %v", err)
	}
	testwait.Until(t, "the fill to resume after reverse-order first uses committed", func() (bool, bool) {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("resume session fill: %v", err)
			}
			return true, true
		default:
		}
		fake.SetWhen(func(now time.Time, deadlines []time.Time) (time.Time, bool) {
			for _, deadline := range deadlines {
				if deadline.Equal(now.Add(keyFillPause)) {
					return deadline, true
				}
			}
			return now, false
		})
		return false, false
	})
	var stored []string
	rows, err := database.Pool.Query(ctx, `select id || ' ' || coalesce(project_key, '-') || ' ' ||
		coalesce(person, '-') || ' ' || target_project_keys::text || ' ' || placed_by_broker::text
		from agent_sessions where id like 'fill-first-%' order by id`)
	if err == nil {
		stored, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	want := "fill-first-a SEEDA - {SEEDA,SEEDB} true,fill-first-z SEEDA - {SEEDA,SEEDB} true"
	if err != nil || strings.Join(stored, ",") != want {
		t.Fatalf("session fill rows=%v err=%v; want %s", stored, err, want)
	}
}

//go:build testhooks

package rest_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestARosterWriteRefusesAnIsolationAboveReadCommitted(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name      string
		statement string
		first     bool
		stores    bool
	}{
		{name: "the first answered roster", statement: apitest.FrozenStoreRoster, first: true, stores: true},
		{name: "a newer answered roster", statement: apitest.FrozenStoreRoster, stores: true},
		{name: "a delete of the roster row", statement: `delete from route_roster`},
		{name: "a truncate of the roster row", statement: `truncate route_roster cascade`},
	}
	for _, level := range []pgx.TxIsoLevel{pgx.ReadCommitted, pgx.RepeatableRead, pgx.Serializable} {
		t.Run(string(level), func(t *testing.T) {
			t.Parallel()
			for _, row := range rows {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					ctx := context.Background()
					database, corpus := apitest.RosterTemplate.Open(t)
					if row.first {
						apitest.DeleteStoredRoster(t, database)
					}
					before := apitest.ReadStoredRoster(t, database)
					newer := apitest.ChangedRoster(corpus.Sessions, "isolated")
					var arguments []any
					if row.stores {
						arguments = []any{true, []byte(apitest.ListenerAnswer(t, newer)), testserver.DatabaseNow(t, database.Pool),
							core.RouteRosterTTL.Seconds(), core.RouteRosterSilenceTTL.Seconds(), "", ""}
					}
					err := pgx.BeginTxFunc(ctx, database.Pool, pgx.TxOptions{IsoLevel: level}, func(tx pgx.Tx) error {
						_, err := tx.Exec(ctx, row.statement, arguments...)
						return err
					})
					what := row.name + " at " + string(level)
					if level == pgx.ReadCommitted {
						if err != nil {
							t.Fatalf("%s: %v", what, err)
						}
						if !row.stores {
							apitest.RequireRosterEmpty(t, database, what)
							return
						}
						apitest.RequireRosterKept(t, database, apitest.RequireStoredAnswer(t, database, newer, before.SentAt), what)
						return
					}
					if !store.ReadSQLState(err).Is("55000") {
						t.Fatalf("%s answered %v, want SQLSTATE 55000", what, err)
					}
					after := apitest.ReadStoredRoster(t, database)
					if after.Present != before.Present || !after.SentAt.Equal(before.SentAt) {
						t.Fatalf("the refused %s left the stored roster present=%t sent at %s, want present=%t sent at %s",
							what, after.Present, after.SentAt, before.Present, before.SentAt)
					}
					if !before.Present {
						apitest.RequireRosterEmpty(t, database, what)
						return
					}
					apitest.RequireRosterKept(t, database, before, what)
				})
			}
		})
	}
}

func writeWithAnEmptySearchPath(t *testing.T, database *store.Store, statement string, arguments ...any) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local search_path = ''`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, statement, arguments...)
		return err
	}); err != nil {
		t.Fatalf("%s with an empty search_path: %v", apitest.OneLine(statement), err)
	}
}

// pg_dump's data-only restore empties search_path, so a trigger on a restored table finds only the
// names it qualifies.
func TestTheKeptValuesFollowWritesWithAnEmptySearchPath(t *testing.T) {
	t.Parallel()
	t.Run("a newer answered roster", func(t *testing.T) {
		t.Parallel()
		database, corpus := apitest.RosterTemplate.Open(t)
		before := apitest.ReadStoredRoster(t, database)
		newer := apitest.ChangedRoster(corpus.Sessions, "unqualified")
		writeWithAnEmptySearchPath(t, database, `
			insert into public.route_roster (answered, sessions, sent_at, expires_at)
			values (true, $1::jsonb, now(), now() + interval '1 minute')
			on conflict (id) do update
			set answered = excluded.answered, sessions = excluded.sessions,
			    sent_at = excluded.sent_at, expires_at = excluded.expires_at`, []byte(apitest.ListenerAnswer(t, newer)))
		apitest.RequireRosterKept(t, database, apitest.RequireStoredAnswer(t, database, newer, before.SentAt), "a newer answered roster")
	})
	for _, row := range []struct{ name, statement string }{
		{"a delete of the roster row", `delete from public.route_roster`},
		{"a truncate of the roster row", `truncate public.route_roster cascade`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database, _ := apitest.RosterTemplate.Open(t)
			writeWithAnEmptySearchPath(t, database, row.statement)
			apitest.RequireRosterEmpty(t, database, row.name)
		})
	}

	const insertEvent = `
		insert into public.events (seq, type, actor, payload, notify)
		values (0, 'child.status', $1::jsonb, '{"seeded":true}', false)`
	for _, row := range []struct {
		name      string
		session   string
		statement string
		arguments []any
	}{
		{"a session's first event", apitest.ProjectionQuiet, insertEvent, []any{apitest.SessionActorJSON(apitest.ProjectionQuiet)}},
		{"a later event of a session", apitest.ProjectionActive, insertEvent, []any{apitest.SessionActorJSON(apitest.ProjectionActive)}},
		{"an earlier time for a session's event", apitest.ProjectionActive, `
			update public.events set created_at = created_at - interval '1 hour'
			where actor->>'kind' = 'session' and actor->>'id' = $1`, []any{apitest.ProjectionActive}},
		{"a delete of a session's event", apitest.ProjectionActive, `
			delete from public.events where actor->>'kind' = 'session' and actor->>'id' = $1`, []any{apitest.ProjectionActive}},
		{"a truncate of events", apitest.ProjectionActive, `truncate public.events cascade`, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database, _ := apitest.RosterTemplate.Open(t)
			before := apitest.LiveActivity(t, database)
			writeWithAnEmptySearchPath(t, database, row.statement, row.arguments...)
			apitest.RequireMoved(t, before, apitest.LiveActivity(t, database), apitest.SameActivity, []string{row.session})
			apitest.RequireActivityKept(t, database, row.name)
		})
	}

	for _, row := range []struct {
		name      string
		marked    bool
		statement string
		arguments []any
	}{
		{"a read mark", false, `
			insert into public.user_agent_read (login, session_id, read_through) values ('alice', $1, now())
			on conflict (login, session_id) do update set read_through = excluded.read_through`, []any{apitest.CounterSession}},
		{"a truncate of the read marks", true, `truncate public.user_agent_read`, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCounterRig(t)
			if row.marked {
				apitest.ExecNamed(t, rig.Database.Pool, "mark s1's reply read", apitest.FrozenReadMark, "alice", apitest.CounterSession, rig.Now(t))
			}
			before := testserver.LiveUnread(t, rig.Database)
			writeWithAnEmptySearchPath(t, rig.Database, row.statement, row.arguments...)
			apitest.RequireMoved(t, before, testserver.LiveUnread(t, rig.Database), apitest.SameCount, apitest.MovedPairs("alice", apitest.CounterSession))
			testserver.RequireUnreadKept(t, rig.Database, row.name)
		})
	}
}

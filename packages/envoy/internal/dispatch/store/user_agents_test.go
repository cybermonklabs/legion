package store_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const userAgentsVersion = 20270102043727

func agentMarksText(t *testing.T, database *store.Store, statement string, args ...any) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), statement, args...)
	if err != nil {
		t.Fatal(err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func writeAgentMark(t *testing.T, database *store.Store, statement string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func openWithAgentMarksOfTwoSpellings(t *testing.T) *store.Store {
	t.Helper()
	database := store.OpenMigratedTestStoreForTest(t, storetest.MigrationBefore(t, userAgentsVersion))
	for _, old := range []struct{ table, column string }{
		{"user_agent_read", "read_through"}, {"user_agent_state", "cleared_before"}, {"user_agent_pin", "pinned_at"},
	} {
		writeAgentMark(t, database, `insert into `+old.table+` (login, session_id, `+old.column+`) values
			('bob', 's1', '2026-12-02Z'), ('Bob', 's1', '2026-12-01Z'), ('bob', 's2', '2026-12-01Z'), ('Bob', 's2', '2026-12-02Z')`)
	}
	writeAgentMark(t, database, `insert into user_agent_pin (login, session_id, pinned_at) values ('Bob', 's3', '2026-12-03Z')`)
	return database
}

func TestAgentMarksOfTwoSpellingsBecomeOneRow(t *testing.T) {
	t.Parallel()
	database := openWithAgentMarksOfTwoSpellings(t)
	if err := database.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := []string{"bob s1 person:bob 2 2 2", "bob s2 person:bob 2 2 2", "bob s3 person:bob - - 3"}
	if held := agentMarksText(t, database, `select concat_ws(' ', login, session_id, owner,
			coalesce(extract(day from read_through at time zone 'UTC')::text, '-'), coalesce(extract(day from cleared_before at time zone 'UTC')::text, '-'),
			coalesce(extract(day from pinned_at at time zone 'UTC')::text, '-'))
		from user_agents order by 1`); !slices.Equal(held, want) {
		t.Errorf("user_agents holds %q, want %q", held, want)
	}
	if other := agentMarksText(t, database, `select login from (select login from user_agent_read union all select login from user_agent_state
			union all select login from user_agent_pin) older where login <> 'bob'`); len(other) != 0 {
		t.Errorf("the older tables still hold the spellings %q", other)
	}
	if apart := storetest.AgentMarksApart(t, database); len(apart) != 0 {
		t.Errorf("the older tables differ from user_agents for %q", apart)
	}
}

func TestAWrongCopyOfAgentMarksStopsTheMigration(t *testing.T) {
	t.Parallel()
	database := openWithAgentMarksOfTwoSpellings(t)
	writeAgentMark(t, database, `insert into user_agent_read (login, session_id, read_through) values ('bob', 's4', '2026-12-04Z')`)
	const older = `select concat_ws(' ', 'read', login, session_id, read_through) from user_agent_read
		union all select concat_ws(' ', 'cleared', login, session_id, cleared_before) from user_agent_state
		union all select concat_ws(' ', 'pinned', login, session_id, pinned_at) from user_agent_pin order by 1`
	before := agentMarksText(t, database, older)
	for _, copied := range []struct{ name, right, wrong string }{
		{"the earlier read time", `max(read_through), max(cleared_before)`, `min(read_through), max(cleared_before)`},
		{"the earlier clear", `max(read_through), max(cleared_before)`, `max(read_through), min(cleared_before)`},
		{"the earlier pin", `max(cleared_before), max(pinned_at)`, `max(cleared_before), min(pinned_at)`},
		{"no read time of one agent", `as pinned_at from public.user_agent_read`, `as pinned_at from public.user_agent_read where session_id <> 's4'`},
		{"no clear", `null, cleared_before, null from public.user_agent_state`, `null, cleared_before, null from public.user_agent_state where false`},
		{"no pin", `null, null, pinned_at from public.user_agent_pin`, `null, null, pinned_at from public.user_agent_pin where false`},
		{"a pin that nobody set", `null::timestamptz as pinned_at`, `read_through as pinned_at`},
	} {
		_, err := database.MigrateLoaded(t.Context(), func() ([]pgmigrate.Migration, error) {
			set, err := store.EmbeddedMigrations()
			for i := range set {
				if set[i].Version == userAgentsVersion {
					if found := strings.Count(set[i].SQL, copied.right); found != 1 {
						t.Fatalf("the migration holds %q %d times, want once", copied.right, found)
					}
					set[i].SQL = strings.Replace(set[i].SQL, copied.right, copied.wrong, 1)
				}
			}
			return set, err
		}, func(version int) bool { return version == userAgentsVersion })
		if err == nil || !strings.Contains(err.Error(), "user_agents does not hold the marks") {
			t.Fatalf("a copy with %s ends the migration with %v, want its comparison to stop it", copied.name, err)
		}
		if after := agentMarksText(t, database, older); !slices.Equal(after, before) {
			t.Errorf("a copy with %s leaves the older tables with %q, want %q", copied.name, after, before)
		}
	}
	if err := database.Migrate(t.Context()); err != nil {
		t.Errorf("the migration as it is: %v", err)
	}
}

const (
	olderRead = `insert into user_agent_read (login, session_id, read_through)
		values ('bob', $1, least($2::timestamptz, now()))
		on conflict (login, session_id) do update set
			read_through = greatest(user_agent_read.read_through, excluded.read_through)`
	olderClear = `insert into user_agent_state (login, session_id, cleared_before)
		values ('bob', $1, least($2::timestamptz, now()))
		on conflict (login, session_id) do update set cleared_before = excluded.cleared_before`
	olderPin = `insert into user_agent_pin (login, session_id, pinned_at)
		values ('bob', $1, now())
		on conflict (login, session_id) do update set pinned_at = excluded.pinned_at`
	olderUnpin = `delete from user_agent_pin where login = 'bob' and session_id = $1`

	newerRead = `insert into user_agents as held (login, session_id, read_through) values ('bob', $1, $2)
		on conflict (login, session_id) do update set read_through = greatest(held.read_through, excluded.read_through)`
	newerClear = `insert into user_agents (login, session_id, cleared_before) values ('bob', $1, $2)
		on conflict (login, session_id) do update set cleared_before = excluded.cleared_before`
	newerPin = `insert into user_agents (login, session_id, pinned_at) values ('bob', $1, now())
		on conflict (login, session_id) do update set pinned_at = excluded.pinned_at`
	newerUnpin  = `update user_agents set pinned_at = null where login = 'bob' and session_id = $1`
	newerDelete = `delete from user_agents where login = 'bob' and session_id = $1`
)

func TestEachWriteOfAgentMarksReachesTheOtherSide(t *testing.T) {
	t.Parallel()
	database := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
	for _, write := range []struct {
		name, statement, session, at, want string
	}{
		{"the older build reads", olderRead, "a", "2026-12-02Z", "2 - -"},
		{"the older build reads up to an earlier time", olderRead, "a", "2026-12-01Z", "2 - -"},
		{"the older build clears", olderClear, "b", "2026-12-02Z", "- 2 -"},
		{"the older build clears up to an earlier time", olderClear, "b", "2026-12-01Z", "- 1 -"},
		{"the older build pins an agent with no other mark", olderPin, "c", "", "- - pinned"},
		{"the older build pins it again", olderPin, "c", "", "- - pinned"},
		{"the older build takes that pin back", olderUnpin, "c", "", ""},
		{"the older build pins an agent that was read", olderPin, "a", "", "2 - pinned"},
		{"the older build takes that pin back too", olderUnpin, "a", "", "2 - -"},
		{"the newer build reads", newerRead, "d", "2026-12-02Z", "2 - -"},
		{"the newer build clears", newerClear, "d", "2026-12-03Z", "2 3 -"},
		{"the newer build clears up to an earlier time", newerClear, "d", "2026-12-01Z", "2 1 -"},
		{"the newer build pins", newerPin, "d", "", "2 1 pinned"},
		{"the newer build takes the pin back", newerUnpin, "d", "", "2 1 -"},
		{"the newer build pins an agent with no other mark", newerPin, "e", "", "- - pinned"},
		{"the newer build takes that pin back", newerDelete, "e", "", ""},
		{"the older build pins an agent", olderPin, "f", "", "- - pinned"},
		{"the newer build reads it", newerRead, "f", "2026-12-02Z", "2 - pinned"},
		{"the older build takes the pin of an agent back that the newer one read", olderUnpin, "f", "", "2 - -"},
		{"the older build reads it further", olderRead, "f", "2026-12-04Z", "4 - -"},
	} {
		args := []any{write.session}
		if write.at != "" {
			args = append(args, write.at)
		}
		writeAgentMark(t, database, write.statement, args...)
		held := agentMarksText(t, database, `select concat_ws(' ', coalesce(extract(day from read_through at time zone 'UTC')::text, '-'),
				coalesce(extract(day from cleared_before at time zone 'UTC')::text, '-'), case when pinned_at is null then '-' else 'pinned' end)
			from user_agents where login = 'bob' and session_id = $1`, write.session)
		if want := slices.DeleteFunc([]string{write.want}, func(row string) bool { return row == "" }); !slices.Equal(held, want) {
			t.Errorf("after %s, user_agents holds %q, want %q", write.name, held, want)
		}
		if apart := storetest.AgentMarksApart(t, database); len(apart) != 0 {
			t.Errorf("after %s, the older tables differ from user_agents for %q", write.name, apart)
		}
	}
	if owners := agentMarksText(t, database, `select distinct coalesce(owner, 'nobody') from user_agents`); !slices.Equal(owners, []string{"person:bob"}) {
		t.Errorf("the rows belong to %q, want the person who made the marks", owners)
	}

	for _, control := range []struct {
		table, trigger, statement string
		times                     []string
	}{
		{"user_agent_read", "user_agents_from_old_table", olderRead, []string{"2026-12-05Z", "2026-12-06Z"}},
		{"user_agent_state", "user_agents_from_old_table", olderClear, []string{"2026-12-05Z", "2026-12-06Z"}},
		{"user_agent_pin", "user_agents_from_old_table", olderPin, nil},
		{"user_agents", "user_agents_to_old_tables", newerRead, []string{"2026-12-05Z", "2026-12-06Z"}},
	} {
		session := "control of " + control.table
		args := func(turn int) []any {
			if control.times == nil {
				return []any{session}
			}
			return []any{session, control.times[turn]}
		}
		writeAgentMark(t, database, `alter table `+control.table+` disable trigger `+control.trigger)
		writeAgentMark(t, database, control.statement, args(0)...)
		if apart := storetest.AgentMarksApart(t, database); !slices.Equal(apart, []string{"bob " + session}) {
			t.Errorf("without the trigger of %s, a write leaves %q apart, want its session alone", control.table, apart)
		}
		writeAgentMark(t, database, `alter table `+control.table+` enable trigger `+control.trigger)
		writeAgentMark(t, database, control.statement, args(1)...)
	}
	if apart := storetest.AgentMarksApart(t, database); len(apart) != 0 {
		t.Errorf("with every trigger again, %q stay apart", apart)
	}
}

package pgmigrate

import (
	"context"
	"maps"
	"slices"
	"testing"
)

func TestTouchedTablesFindsEveryStatementFormTheMigrationsUse(t *testing.T) {
	t.Parallel()
	for sql, want := range map[string][]string{
		"alter table messages add column broadcast_position integer;":                                                               {"messages"},
		"ALTER TABLE IF EXISTS ONLY public.asks DROP CONSTRAINT x;":                                                                 {"asks"},
		"create unique index message_deliveries_one_acceptance on message_deliveries (message_id) where accepted_at is not null;":   {"message_deliveries"},
		"create index concurrently if not exists i on only \"events\" (id);":                                                        {"events"},
		"drop table if exists old_a, old_b;":                                                                                        {"old_a", "old_b"},
		"truncate table only t1, t2;":                                                                                               {"t1", "t2"},
		"create index on events (id);":                                                                                              {"events"},
		"create unique index on only events (id);":                                                                                  {"events"},
		"create trigger trg before insert on comments for each row execute function f();":                                           {"comments"},
		"create trigger snap after insert or update or delete or truncate on route_roster for each statement execute function f();": {"route_roster"},
		"create trigger snap after truncate on route_roster for each statement execute function f();":                               {"route_roster"},
		"create trigger people_not_truncated before truncate on people for each statement execute function f();":                    {"people"},
		"create trigger t after insert or truncate or update on comments for each statement execute function f();":                  {"comments"},
		"drop trigger comments_embeddings_enqueue on comments;":                                                                     {"comments"},
		"DROP TRIGGER IF EXISTS asks_embeddings_enqueue ON \"asks\";":                                                               {"asks"},
		"update events set payload = '{}' where type = 'x';":                                                                        {"events"},
		"delete from refs where kind is null;":                                                                                      {"refs"},
		"insert into user_agent_read (login) select login from users;":                                                              {"user_agent_read"},
		"lock table asks in access exclusive mode;":                                                                                 {"asks"},
		"-- alter table commented_out add column x integer;\ncreate table fresh (id integer);":                                      nil,
		"do $$ begin delete from artifacts where id is null; end $$;":                                                               {"artifacts"},
		"create table keys (id uuid not null references broadcasts(id), login text);":                                               {"broadcasts"},
		"alter table comments add constraint comments_ask foreign key (ask_id) references public.asks (id);":                        {"asks", "comments"},
		"update comments c set turn = 'human' from asks a where a.id = c.ask_id;":                                                   {"comments"},
		"UPDATE artifact_versions AS v SET markdown = '' WHERE false;":                                                              {"artifact_versions"},
		"insert into keys (k) values (1) on conflict (k) do update set k = excluded.k;":                                             {"keys"},
		"create function f() returns trigger language plpgsql as $$ begin insert into things (id) values (1); return new; end $$;":  nil,
		"create or replace function g() returns void language sql as $fn$ update things set kind = null $fn$;":                      nil,
		"create function h() returns void language sql as 'delete from things';":                                                    nil,
		"insert into notes (body) values ('update things set kind = null -- or /* */');":                                            {"notes"},
		"do language plpgsql $body$ begin update things set kind = 'x'; end $body$;":                                                {"things"},
		"truncate t; create trigger x after truncate on t for each statement execute function f();":                                 {"t"},
		"create trigger x after truncate on public.t for each statement execute function f();":                                      {"t"},
		"create trigger y after truncate or insert on t for each statement execute function f();":                                   {"t"},
		"truncate orders, o, on_hold;":                                                                                              {"o", "on_hold", "orders"},
		"alter table public . asks add column x integer;":                                                                           {"asks"},
		"truncate only (t1), only t2;":                                                                                              {"t1", "t2"},
		"create index on only (public . events) (id);":                                                                              {"events"},
		"lock table only(asks), onlyx in access exclusive mode;":                                                                    {"asks", "onlyx"},
	} {
		if got := TouchedTables(sql); !slices.Equal(got, want) {
			t.Errorf("TouchedTables(%q) = %v, want %v", sql, got, want)
		}
	}
}

func TestFirstLockNamesRestrictsOnlyToEnablingRowLevelSecurity(t *testing.T) {
	t.Parallel()
	const enable = `alter table only parent enable row level security;`
	const recursive = `alter table parent add column note text;`
	for _, row := range []struct {
		sql, name string
		only      bool
	}{
		{enable, "parent", true},
		{`ALTER TABLE IF EXISTS ONLY private.parent ENABLE /* RLS */ ROW LEVEL SECURITY`, "private.parent", true},
		{`alter table only( private.parent )enable row level security;`, "private.parent", true},
		{`alter table "only" enable row level security;`, "only", false},
		{`alter table private."only" enable row level security;`, "private.only", false},
		{`alter table only ("only") enable row level security;`, "only", true},
		{`alter table only"Mixed Case" enable row level security;`, `"Mixed Case"`, true},
		{`alter table only (private . "Mixed Case") enable row level security;`, `private."Mixed Case"`, true},
		{`alter table only_events enable row level security;`, "only_events", false},
		{`alter table parent * enable row level security;`, "parent", false},
		{`alter table only parent disable row level security;`, "parent", false},
		{`alter table only parent enable row level security, validate constraint fk;`, "parent", false},
		{`alter table only parent attach partition child for values in (1);`, "parent", false},
		{`alter table only (parent) detach partition child;`, "parent", false},
		{`alter table only parent validate constraint fk;`, "parent", false},
		{enable + recursive, "parent", false},
		{recursive + enable, "parent", false},
		{`DO $$ BEGIN IF true THEN ALTER TABLE parent ADD COLUMN note text; END IF; END $$;`, "parent", false},
	} {
		code, touches := matchedTouches(row.sql)
		got, err := firstLockNames(context.Background(), nil, code, touches, nil)
		if want := map[string]bool{row.name: row.only}; err != nil || !maps.Equal(got, want) {
			t.Errorf("firstLockNames(%q) = %v, %v; want %v", row.sql, got, err, want)
		}
	}
}

// RowWrittenTables names the tables whose rows a statement writes, by each form it reads (insert
// into, update, delete from, merge into, copy … from, create table … as, select … into) in the
// statements readMigration gives, and none a statement only locks or indexes, or names where
// readMigration reads no statement.
func TestRowWrittenTablesNamesOnlyTheTablesWhoseRowsAStatementWrites(t *testing.T) {
	t.Parallel()
	for sql, want := range map[string][]string{
		"insert into public.issues_history (id) select id from events;":                                                                         {"issues_history"},
		"update comments c set turn = 'human' from asks a where a.id = c.ask_id;":                                                               {"comments"},
		"delete from refs where kind is null; alter table refs add column x integer;":                                                           {"refs"},
		"do $$ begin delete from artifacts where id is null; end $$;":                                                                           {"artifacts"},
		"create index i on issues_history (id); alter table asks add column x integer; lock table t;":                                           nil,
		"create table if not exists issues_history (id uuid references events(id));":                                                            nil,
		"create function f() returns trigger language plpgsql as $$ begin insert into issues_history (id) values (new.id); return new; end $$;": nil,
		"merge into issues_history h using events e on h.event_id = e.id when not matched then insert (event_id) values (e.id);":                {"issues_history"},
		"copy issues_history (event_id) from stdin;":                                                                                            {"issues_history"},
		"create table if not exists issues_history as select id as event_id from events;":                                                       {"issues_history"},
		"create unlogged table public.issues_history (event_id) as select id from events;":                                                      {"issues_history"},
		"select id into issues_history from events;":                                                                                            {"issues_history"},
		"insert into public . issues_history (event_id) select id from events;":                                                                 {"issues_history"},
		"copy (select id from events) to stdout; select id from events;":                                                                        nil,
		"create function f() returns void language sql begin atomic insert into tester_history (event_id) values (1); end;":                     {"tester_history"},
		"create table tester_history with (fillfactor = 90) as table events;":                                                                   {"tester_history"},
		"create temp table tester_history on commit drop tablespace pg_default as select id from events;":                                       {"tester_history"},
		"create table tester_history as select id from events with no data;":                                                                    nil,
		"create table tester_history as select id from events with no data; insert into tester_history (id) values (1);":                        {"tester_history"},
		"update public.issues_history * set event_seq = 0;":                                                                                     {"issues_history"},
		"update public.issues_history *set event_seq = 0;":                                                                                      {"issues_history"},
		"create table public.snapshot_history using \"heap\" as table public.events;":                                                           {"snapshot_history"},
		"create table public.\"Snapshot_history\" as table public.events;":                                                                      {`"Snapshot_history"`},
		"update only (public.\"issues_history\") set event_seq = 0;":                                                                            {"issues_history"},
		"update only (public.\"issues_history\")set event_seq = 0;":                                                                             {"issues_history"},
		"update tset = 1; -- tset is a name, not a table t and its set clause":                                                                  nil,
		"delete from only (issues_history) where true;":                                                                                         {"issues_history"},
		"merge into only ( tester_history ) h using events e on false when not matched then do nothing;":                                        {"tester_history"},
	} {
		if got := RowWrittenTables(sql); !slices.Equal(got, want) {
			t.Errorf("RowWrittenTables(%q) = %v, want %v", sql, got, want)
		}
	}
}

func TestIndexMatchesJoinsOnlyTheDotsBetweenNameParts(t *testing.T) {
	t.Parallel()
	code, _ := matchedTouches(`drop index if exists "a . b"; drop index public . "a.b"; alter index private /* x */ . i rename to j; drop index "x, y"; select 1 as "drop index "; drop index things_kind; select 1 as "later"; drop index if; alter index if rename to k; drop index concurrently if; drop index public.one, private."two . three"; alter table things drop index; alter table things drop index, drop kind;`)
	got, err := indexMatches(code)
	if want := []string{`"a . b"`, `"a.b"`, "private.i", `"x, y"`, "things_kind", "if", "if", "if", "one", `private."two . three"`}; err != nil || !slices.Equal(got, want) {
		t.Errorf("indexMatches = %q, %v; want %q", got, err, want)
	}
	for _, sql := range []string{
		`drop index if exists U&"absent";`,
		`drop index concurrently U&"x";`,
		`alter index U&"th\0069ngs_kind" rename to other;`,
		`drop index public.U&"th\0069ngs_kind";`,
		`drop index U&"public".things_kind;`,
		`drop index things_kind, U&"other";`,
	} {
		code, _ := matchedTouches(sql)
		if names, err := indexMatches(code); err == nil {
			t.Errorf("indexMatches(%q) = %q without refusing an unreadable index name", sql, names)
		}
	}
}

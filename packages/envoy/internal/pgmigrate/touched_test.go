package pgmigrate

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
)

// Every statement form the repository's migrations take a lock with names its table, once, with
// a public. qualifier, quotes and case removed; a statement inside a comment or a string literal
// names nothing, and one inside a DO block is read like any other. A function's body is defined by
// the migration, not run, so a statement inside it names nothing. A foreign key locks the table it
// references (SHARE ROW EXCLUSIVE), so a table that is only referenced is touched too.
func TestTouchedTablesFindsEveryStatementFormTheMigrationsUse(t *testing.T) {
	t.Parallel()
	for sql, want := range map[string][]string{
		"alter table messages add column broadcast_position integer;":                                                             {"messages"},
		"ALTER TABLE IF EXISTS ONLY public.asks DROP CONSTRAINT x;":                                                               {"asks"},
		"create unique index message_deliveries_one_acceptance on message_deliveries (message_id) where accepted_at is not null;": {"message_deliveries"},
		"create index concurrently if not exists i on only \"events\" (id);":                                                      {"events"},
		"drop table if exists old_a, old_b;":                                                                                      {"old_a", "old_b"},
		"truncate table only t1, t2;":                                                                                             {"t1", "t2"},
		"create index on events (id);":                                                                                            {"events"},
		"create unique index on only events (id);":                                                                                {"events"},
		"create trigger trg before insert on comments for each row execute function f();":                                         {"comments"},
		// A trigger that fires on truncate names its event and then its table: `on` is a reserved
		// word, so no table is named by it unquoted.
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
		// An update may name its table under an alias; 0043 and 0044 rewrite comments that way.
		"update comments c set turn = 'human' from asks a where a.id = c.ask_id;":                                                  {"comments"},
		"UPDATE artifact_versions AS v SET markdown = '' WHERE false;":                                                             {"artifact_versions"},
		"insert into keys (k) values (1) on conflict (k) do update set k = excluded.k;":                                            {"keys"},
		"create function f() returns trigger language plpgsql as $$ begin insert into things (id) values (1); return new; end $$;": nil,
		"create or replace function g() returns void language sql as $fn$ update things set kind = null $fn$;":                     nil,
		"create function h() returns void language sql as 'delete from things';":                                                   nil,
		"insert into notes (body) values ('update things set kind = null -- or /* */');":                                           {"notes"},
		"do language plpgsql $body$ begin update things set kind = 'x'; end $body$;":                                               {"things"},
		// A truncate trigger's event is followed by on or by or, never a table: the create trigger
		// form reads its table, once, and the truncate form reads a truncate statement beside it.
		"truncate t; create trigger x after truncate on t for each statement execute function f();": {"t"},
		"create trigger x after truncate on public.t for each statement execute function f();":      {"t"},
		"create trigger y after truncate or insert on t for each statement execute function f();":   {"t"},
		"truncate orders, o, on_hold;": {"o", "on_hold", "orders"},
	} {
		if got := TouchedTables(sql); !slices.Equal(got, want) {
			t.Errorf("TouchedTables(%q) = %v, want %v", sql, got, want)
		}
	}
}

// Postgres 17+ reads a vertical tab as whitespace between words (scan.l's space), so a migration
// whose words a \v separates touches the same tables as the one written with spaces.
func TestTouchedTablesReadsVerticalTabAsSpace(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		"alter table messages add column y integer;",
		"create index i on events (id);",
		"insert into notes (body) values ('x');",
		"update comments c set turn = 'human' where true;",
		"lock table asks in access exclusive mode;",
	} {
		want := TouchedTables(sql)
		if len(want) == 0 {
			t.Fatalf("TouchedTables(%q) names nothing", sql)
		}
		vertical := strings.ReplaceAll(sql, " ", "\v")
		if got := TouchedTables(vertical); !slices.Equal(got, want) {
			t.Errorf("TouchedTables(%q) = %v, want %v", vertical, got, want)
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
		// None of these statements looks up indexes or foreign keys.
		got, err := firstLockNames(context.Background(), nil, code, touches, nil)
		if want := map[string]bool{row.name: row.only}; err != nil || !maps.Equal(got, want) {
			t.Errorf("firstLockNames(%q) = %v, %v; want %v", row.sql, got, err, want)
		}
	}
}

// A dropped table's own foreign keys go with it, and dropping each takes ACCESS EXCLUSIVE on the
// table it references, so the first lock takes that table beside the dropped one. A table that
// references the dropped one is not taken: drop table without cascade refuses while one does.
func TestADroppedTableReachesTheTablesItsForeignKeysReference(t *testing.T) {
	t.Parallel()
	code, touches := matchedTouches("drop table polls;")
	keys := []foreignKey{{from: "polls", to: "records"}, {from: "notes", to: "polls"}}
	// The migration drops or alters no index, so firstLockNames reads nothing through its Querier.
	got, err := firstLockNames(context.Background(), nil, code, touches, keys)
	if want := map[string]bool{"polls": false, "records": false}; err != nil || !maps.Equal(got, want) {
		t.Errorf("firstLockNames(drop polls) = %v, %v; want %v", got, err, want)
	}
}

// An index a migration drops or alters is named, so the runner can resolve it to its table.
func TestIndexMatchesFindsDropAndAlterIndex(t *testing.T) {
	t.Parallel()
	got := indexMatches("drop index asks_search;\nalter index messages_reply_to rename to messages_in_reply_to;")
	if want := []string{"asks_search", "messages_reply_to"}; !slices.Equal(got, want) {
		t.Errorf("indexMatches = %v, want %v", got, want)
	}
}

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
		"lock table only public.events, only \"public\".\"artifacts\", issues in share row exclusive mode nowait;":                  {"artifacts", "events", "issues"},
		"lock table public.events, public.artifacts, issues in share row exclusive mode nowait;":                                    {"artifacts", "events", "issues"},
		"create policy viewer on public.asks to app using (true);":                                                                  {"asks"},
		"alter policy \"viewer\" on \"asks\" using (false); DROP POLICY IF EXISTS viewer ON messages;":                              {"asks", "messages"},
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
		`update dml_only set id = 1;
			alter table only parent enable row level security;
			delete from old_child; drop table old_child;`: {"dml_only", "old_child", "parent"},
		"do $$ begin if true then execute $q$alter table only things enable row level security;$q$; end if; end $$;":              {"things"},
		"do $$ begin execute format($q$alter table only %I enable row level security;$q$, 'things'); end $$;":                     nil,
		"do $$ begin perform $q$drop table things$q$; end $$;":                                                                    nil,
		"do $$ begin execute $q$create function f() returns void language sql as $fn$ update things set id = 1 $fn$;$q$; end $$;": nil,
	} {
		if got := TouchedTables(sql); !slices.Equal(got, want) {
			t.Errorf("TouchedTables(%q) = %v, want %v", sql, got, want)
		}
	}
}

func TestFirstLockNamesRestrictsOnlyToRowSecurity(t *testing.T) {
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
		{enable + `create policy viewer on parent using (true);`, "parent", true},
		{recursive + `drop policy viewer on parent;`, "parent", false},
		{enable + recursive, "parent", false},
		{recursive + enable, "parent", false},
		{`update parent set id = 1; delete from dml_only; insert into dml_only values (1);` + enable, "parent", true},
		{enable + `DO $$ BEGIN UPDATE parent SET id = 1; DELETE FROM dml_only; END $$;`, "parent", true},
		{`DO $$ BEGIN IF true THEN ALTER TABLE parent ADD COLUMN note text; END IF; END $$;`, "parent", false},
		{`DO $$ BEGIN IF true THEN EXECUTE $q$ALTER TABLE ONLY parent ENABLE ROW LEVEL SECURITY;$q$; END IF; END $$;`, "parent", true},
	} {
		code, touches := matchedTouches(row.sql, false)
		got, err := firstLockNames(context.Background(), nil, code, touches, nil)
		if want := map[string]bool{row.name: row.only}; err != nil || !maps.Equal(got, want) {
			t.Errorf("firstLockNames(%q) = %v, %v; want %v", row.sql, got, err, want)
		}
	}
}

func TestFirstLockTablesSkipsDML(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		`update only public.events set payload = '{}';`,
		`delete from only public.refs where kind is null;`,
		`insert into public.user_agent_read (login) select login from users;`,
		`DO $$ BEGIN UPDATE events SET payload = '{}'; DELETE FROM refs; INSERT INTO user_agent_read (login) VALUES ('reader'); END $$;`,
	} {
		if got, err := FirstLockTables(context.Background(), nil, sql); err != nil || len(got) != 0 {
			t.Errorf("FirstLockTables(%q) = %v, %v; want no tables", sql, got, err)
		}
	}
}

func TestFirstLockNamesKeepsMixedDDLAndDropReferences(t *testing.T) {
	t.Parallel()
	const sql = `
		update dml_only set id = 1;
		delete from old_child;
		insert into parent (id) values (1);
		alter table only parent enable row level security;
		drop table old_child, old_other;
		create index on indexed (id);
		truncate truncated;
		create trigger trg after update on triggered for each row execute function f();
		drop trigger old_trg on untriggered;
		lock table locked in access exclusive mode;
		create table fresh (id integer references referenced);
		DO $$ BEGIN DELETE FROM do_dml; ALTER TABLE do_ddl ADD COLUMN note text; END $$;`
	code, touches := matchedTouches(sql, false)
	keys := []foreignKey{
		{from: "old_child", to: "parent"},
		{from: "old_other", to: "other_parent"},
		{from: "dml_only", to: "untouched_parent"},
	}
	got, err := firstLockNames(context.Background(), nil, code, touches, keys)
	want := map[string]bool{
		"parent":       false,
		"old_child":    false,
		"old_other":    false,
		"other_parent": false,
		"indexed":      false,
		"truncated":    false,
		"triggered":    false,
		"untriggered":  false,
		"locked":       false,
		"referenced":   false,
		"do_ddl":       false,
	}
	if err != nil || !maps.Equal(got, want) {
		t.Errorf("firstLockNames(%q) = %v, %v; want %v", sql, got, err, want)
	}
	if !dropsTables(touches) {
		t.Error("mixed DML and DDL lost its dropped tables")
	}
}

package pgmigrate

import (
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
	} {
		if got := TouchedTables(sql); !slices.Equal(got, want) {
			t.Errorf("TouchedTables(%q) = %v, want %v", sql, got, want)
		}
	}
}

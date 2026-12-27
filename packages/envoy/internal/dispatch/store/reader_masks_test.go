package store

import (
	"testing"
)

func TestReaderMasksActorsWithoutOwnerBypass(t *testing.T) {
	tx, classes := readerFixture(t)
	policies, err := readLoginSQL(classes, nil)
	if err != nil {
		t.Fatal(err)
	}
	readerExec(t, tx, policies)
	mask, err := readerMaskDefinition(classes)
	if err != nil {
		t.Fatal(err)
	}
	readerExec(t, tx, `do $role$ begin
			if to_regrole('dispatch_app') is null then create role dispatch_app nologin nobypassrls; end if;
		exception when duplicate_object or unique_violation then null; end $role$;
		grant dispatch_app to current_user with set true, inherit false;
		grant usage on schema public to dispatch_app;
		alter default privileges in schema public grant select, insert, update, delete on tables to dispatch_app`)
	readerExec(t, tx, mask)
	readerExec(t, tx, `set local search_path = pg_catalog, public`)
	readerExec(t, tx, `set local role dispatch_app`)
	for _, statement := range []string{
		`select id from public.events_reader`,
		`update public.events_reader set type = 'rewritten'`,
		`delete from public.events_reader`,
	} {
		readerDenied(t, tx, statement)
	}
	readerExec(t, tx, `reset role`)
	readerExec(t, tx, `grant usage on schema public to dispatch_reader;
		grant dispatch_row_limited to dispatch_reader;
		grant select(key,visibility) on public.projects to dispatch_reader;
		grant select(id) on public.events to dispatch_reader;
		grant select on public.events_reader to dispatch_reader;
		create view public.unapproved_actor_view as select actor,payload from public.events;
		set local role dispatch_reader`)
	readerWantStrings(t, tx, `select id::text from public.events_reader order by id`, []string{"1", "3"})
	readerWantStrings(t, tx, `select actor->>'id' from public.events_reader order by id`, []string{"", "public-session"})
	readerWantStrings(t, tx, `select (actor ? 'origin')::text from public.events_reader where id=1`, []string{"false"})
	for _, statement := range []string{
		`select actor from public.events`,
		`select payload from public.events`,
		`select payload from public.events_fixture_partition`,
		`select actor from public.events_fixture_partition`,
		`select * from public.unapproved_actor_view`,
	} {
		readerDenied(t, tx, statement)
	}
	readerExec(t, tx, `reset role; update public.projects set visibility='private' where key='PUB'; set local role dispatch_reader`)
	readerWantStrings(t, tx, `select id::text from public.events_reader`, nil)
	readerExec(t, tx, `reset role;
		insert into public.events (id,seq,type,actor,payload,notify,subject_project,owner,target_project_keys)
		values (7,1,'fixture','{"kind":"session","id":"missing-session"}','{}',false,'PUB',null,'{}'),
			(8,1,'fixture','{"kind":"session","id":"projectless-session"}','{}',false,'PUB',null,'{}');
		update public.projects set visibility='public' where key='PUB';
		set local role dispatch_reader`)
	readerWantStrings(t, tx, `select actor->>'id' from public.events_reader where id in (7,8) order by id`, []string{"", ""})
}

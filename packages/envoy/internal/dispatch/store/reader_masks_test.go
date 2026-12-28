package store

import (
	"fmt"
	"slices"
	"strings"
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

func TestTheEventsReaderJudgesTheAgentOfEachEvent(t *testing.T) {
	tx, classes := readerFixture(t)
	readerExec(t, tx, `do $role$ begin
			if to_regrole('dispatch_app') is null then create role dispatch_app nologin nobypassrls; end if;
		exception when duplicate_object or unique_violation then null; end $role$;
		grant usage on schema public to dispatch_reader;
		grant dispatch_row_limited to dispatch_reader`)
	events := []struct {
		what, actor, shown string
	}{
		{"an agent of a public project", `{"kind":"session","id":"public-session"}`, "public-session"},
		{"the same agent, with a private project on the actor", `{"kind":"session","id":"public-session","project":"PRIV"}`, ""},
		{"the same agent, with a project on the actor that does not exist", `{"kind":"session","id":"public-session","project":"GONE"}`, "public-session"},
		{"an agent of a private project, with a public one on the actor", `{"kind":"session","id":"private-session","project":"PUB"}`, ""},
		{"an unknown agent, with a public project on the actor", `{"kind":"session","id":"missing-session","project":"PUB"}`, "missing-session"},
		{"an unknown agent, with a project on the actor that does not exist", `{"kind":"session","id":"missing-session","project":"GONE"}`, ""},
		{"an unknown agent", `{"kind":"session","id":"missing-session"}`, ""},
		{"an agent of no project", `{"kind":"session","id":"projectless-session"}`, ""},
		{"the daemon of a public project, of which nothing is stored", `{"kind":"session","id":"legion-daemon:PUB"}`, "legion-daemon:PUB"},
		{"the daemon of a private project, of which nothing is stored", `{"kind":"session","id":"legion-daemon:PRIV"}`, ""},
		{"the daemon of a private project, with a public one on the actor", `{"kind":"session","id":"legion-daemon:PRIV","project":"PUB"}`, ""},
		{"the daemon of a project that does not exist", `{"kind":"session","id":"legion-daemon:GONE"}`, ""},
		{"the daemon of a private project under another kind", `{"kind":"system","id":"legion-daemon:PRIV"}`, ""},
		{"the daemon of a public project under another kind", `{"kind":"system","id":"legion-daemon:PUB"}`, "legion-daemon:PUB"},
		{"a person", `{"kind":"user","id":"owner","act":{"session":"private-session"}}`, "owner"},
		{"the server", `{"kind":"system","id":"merge-bot"}`, "merge-bot"},
	}
	var ids []string
	for index, event := range events {
		id := fmt.Sprint(20 + index)
		ids = append(ids, id)
		readerExec(t, tx, `insert into public.events (id, seq, type, actor, payload, notify, subject_project, owner, target_project_keys)
			values (`+id+`, 1, 'fixture', '`+event.actor+`', '{}', false, 'PUB', null, '{}')`)
	}
	mask, err := readerMaskDefinition(classes)
	if err != nil {
		t.Fatal(err)
	}
	named := func(mask string) []string {
		t.Helper()
		readerExec(t, tx, `savepoint mask`)
		defer readerExec(t, tx, `rollback to savepoint mask`)
		readerExec(t, tx, mask+`grant select on public.events_reader to dispatch_reader; set local role dispatch_reader`)
		return readerStrings(t, tx, `select actor->>'id' from public.events_reader where id in (`+strings.Join(ids, ",")+`) order by id`)
	}
	shown := named(mask)
	if len(shown) != len(events) {
		t.Fatalf("the view shows %d of the %d events", len(shown), len(events))
	}
	for index, event := range events {
		if shown[index] != event.shown {
			t.Errorf("%s is named %q, want %q", event.what, shown[index], event.shown)
		}
	}
	for _, control := range []struct {
		part, shows string
	}{
		{`e.actor->>'project', `, "the same agent, with a private project on the actor"},
		{`, substring(e.actor->>'id' from '^legion-daemon:(.*)$')`, "the daemon of a private project, with a public one on the actor"},
	} {
		without := strings.Replace(mask, control.part, "", 1)
		if without == mask {
			t.Fatalf("the view does not ask for %s", control.part)
		}
		shown := named(without)
		for index, event := range events {
			if event.what == control.shows && shown[index] == "" {
				t.Errorf("control: without %s, %s stays hidden", control.part, event.what)
			}
		}
	}
}

func TestTheReadLoginReadsNoEventOfAMergeBotsGroup(t *testing.T) {
	tx, classes := readerFixture(t)
	rules, err := readLoginSQL(classes, nil)
	if err != nil {
		t.Fatal(err)
	}
	mask, err := readerMaskDefinition(classes)
	if err != nil {
		t.Fatal(err)
	}
	readerExec(t, tx, `insert into public.events (id, seq, type, actor, payload, notify, subject_project, owner, target_project_keys) values
		(20, 1, 'merge_bot.group_recorded', '{"kind":"system","id":"merge-bot"}', '{}', false, 'PUB', null, '{}'),
		(21, 1, 'merge_bot.other', '{"kind":"system","id":"merge-bot"}', '{}', false, 'PUB', null, '{}');
		grant usage on schema public to dispatch_reader;
		grant select(key,visibility) on public.projects to dispatch_reader;
		grant dispatch_row_limited to dispatch_reader`)
	shown := func(ddl string) []string {
		t.Helper()
		readerExec(t, tx, `savepoint rules`)
		defer readerExec(t, tx, `rollback to savepoint rules`)
		readerExec(t, tx, ddl+`grant select on public.events, public.events_fixture_partition, public.events_reader to dispatch_reader; set local role dispatch_reader`)
		return readerStrings(t, tx, `select 'events ' || id from public.events where id in (20, 21)
			union all select 'events_fixture_partition ' || id from public.events_fixture_partition where id in (20, 21)
			union all select 'events_reader ' || id from public.events_reader where id in (20, 21) order by 1`)
	}
	if got, want := shown(rules+mask), []string{"events 21", "events_fixture_partition 21", "events_reader 21"}; !slices.Equal(got, want) {
		t.Errorf("the login reads %q, want %q", got, want)
	}
	without := strings.ReplaceAll(rules+mask, ` <> 'merge_bot.group_recorded'`, ` <> ''`)
	if got, want := shown(without), []string{"events 20", "events 21", "events_fixture_partition 20", "events_fixture_partition 21", "events_reader 20", "events_reader 21"}; !slices.Equal(got, want) {
		t.Errorf("control: without the condition the login reads %q, want %q", got, want)
	}
}

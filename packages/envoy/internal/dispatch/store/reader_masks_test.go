package store

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestReaderMasksActorsWithoutOwnerBypass(t *testing.T) {
	tx, classes := readerFixture(t)
	ctx := context.Background()
	policies, err := readLoginSQL(classes, nil)
	if err != nil {
		t.Fatal(err)
	}
	readerExec(t, tx, policies)
	mask, err := readerMaskSQL(ctx, tx, classes)
	if err != nil {
		t.Fatal(err)
	}
	readerExec(t, tx, mask)
	readerExec(t, tx, `set local search_path = pg_catalog, public`)
	expected := readerFixtureCatalog(t, tx).Relations["events_reader"]
	if err := checkReaderMask(ctx, tx, expected); err != nil {
		t.Fatal(err)
	}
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
	readerExec(t, tx, `reset role;
		update public.agent_sessions set owner='session:public-session' where id='public-session';
		set local role dispatch_reader`)
	readerWantStrings(t, tx, `select actor->>'id' from public.events_reader where id=3`, []string{""})
	readerExec(t, tx, `reset role;
		update public.agent_sessions set owner=null where id='public-session';
		set local role dispatch_reader`)
	readerWantStrings(t, tx, `select actor->>'id' from public.events_reader where id=3`, []string{"public-session"})
}

func TestReaderMetadataWithholdsPersistedActorsAndSnapshotMembers(t *testing.T) {
	tx, classes := readerFixture(t)
	ctx := context.Background()
	readerExec(t, tx, `create table public.merge_bot_groups (repo text, size integer, queue_entries integer, queue_cap integer, members jsonb, head_sha text, project_key text, owner text, parties text[]);
		create domain public.reader_actor_json as jsonb;
		create domain public.reader_actor_json_array as public.reader_actor_json[];
		create domain public.reader_actor_json_nested as public.reader_actor_json_array;
		create table public.actor_fixture (project_key text, author jsonb, made_by jsonb, who jsonb, actor_kind text, actor_id text, requested_by jsonb,
			details json, attributes jsonb, snapshots json[], history jsonb[], wrapped public.reader_actor_json,
			wrapped_array public.reader_actor_json[], wrapped_nested public.reader_actor_json_nested, title text, labels text[],
			writer_project text, writer_person text, recipient_project text, reader_person text, copied_reader_people text[],
			copied_parties text[], target_parties text[], previous_parties text[], target text, addressee text, destination text,
			writer text, dedupe_id text, event_owner text, published_destinations text[], owed_keys text[], publish_error text,
			person text, login text, kept_by text, author_login text, asked_of text, asked_of_by text, maker_key text, maker_project_key text,
			previous_project_key text, step_session text, card_person text);
		create table public.project_controllers (project_key text, session text, published_session text, status_session text, published_status_session text, publication_revision bigint);
		create table public.event_message_ids (event_id bigint, message_id_value uuid, message_id_form smallint, project_key text);
		alter table public.agent_sessions add column target_project_keys text[];
		update public.agent_sessions set target_project_keys = '{PUB,PRIV}' where id = 'public-session';
		insert into public.event_message_ids values (1, 'f66920ca-fd3c-4a19-bf7b-2dbdc54fdb21', 2, 'PUB');
		insert into public.actor_fixture (project_key, title, labels, writer_project, writer_person, recipient_project, target, card_person)
			values ('PUB', 'public title', '{public}', 'PRIV', 'hidden-person', 'PRIV', 'session:private-session', 'session:private-session')`)
	snapshot := RowSecurityClasses["merge_bot_groups"]
	snapshot.Unkeyed = false
	classes["merge_bot_groups"] = snapshot
	classes["actor_fixture"] = RowSecurityTable{Class: RowSecurityProject}
	classes["project_controllers"] = RowSecurityClasses["project_controllers"]
	classes["event_message_ids"] = RowSecurityTable{Class: RowSecurityProject}
	metadata, err := readerReadMetadata(ctx, tx, classes)
	if err != nil {
		t.Fatal(err)
	}
	for _, relation := range metadata {
		switch relation.Name {
		case "events", "events_fixture_partition":
			for _, column := range []string{"actor", "payload"} {
				if !slices.Contains(relation.WithheldColumns, column) {
					t.Errorf("%s exposes %s", relation.Name, column)
				}
			}
		case "actor_fixture":
			for _, column := range []string{"author", "made_by", "who", "actor_kind", "actor_id", "requested_by", "details", "attributes", "snapshots", "history", "wrapped", "wrapped_array", "wrapped_nested",
				"writer_project", "writer_person", "recipient_project", "reader_person", "copied_reader_people", "copied_parties", "target_parties", "previous_parties",
				"target", "addressee", "destination", "writer", "dedupe_id", "event_owner", "published_destinations", "owed_keys", "publish_error",
				"person", "login", "kept_by", "author_login", "asked_of", "asked_of_by", "maker_key", "maker_project_key", "previous_project_key", "step_session", "card_person"} {
				if !slices.Contains(relation.WithheldColumns, column) {
					t.Errorf("actor fixture exposes %s", column)
				}
			}
			if !slices.Equal(relation.Columns, []string{"project_key", "title", "labels"}) {
				t.Errorf("actor fixture readable columns = %v, want only project key, title and text labels", relation.Columns)
			}
		case "project_controllers":
			for _, column := range []string{"session", "published_session", "status_session", "published_status_session"} {
				if !slices.Contains(relation.WithheldColumns, column) {
					t.Errorf("controller exposes %s", column)
				}
			}
			if !slices.Equal(relation.Columns, []string{"project_key", "publication_revision"}) {
				t.Errorf("controller readable columns = %v, want only project key and revision", relation.Columns)
			}
		case "event_message_ids":
			if !slices.Equal(relation.Columns, []string{"event_id", "message_id_form", "project_key"}) {
				t.Errorf("message-ID companion readable columns = %v, want no private message-ID value", relation.Columns)
			}
		case "merge_bot_groups":
			if !slices.Equal(relation.Columns, []string{"repo", "size", "queue_entries", "queue_cap"}) {
				t.Errorf("snapshot readable columns = %v, want repository and approved counts only", relation.Columns)
			}
		}
		if relation.Name == "agent_sessions" && !slices.Contains(relation.WithheldColumns, "target_project_keys") {
			t.Error("a public session exposes its other private projects")
		}
		if relation.Name == "actor_fixture" || relation.Name == "event_message_ids" {
			readerExec(t, tx, "grant select ("+strings.Join(relation.Columns, ",")+") on public."+relation.Name+" to dispatch_reader")
		}
	}
	readerExec(t, tx, `grant usage on schema public to dispatch_reader; set local role dispatch_reader`)
	readerWantStrings(t, tx, `select title from public.actor_fixture`, []string{"public title"})
	readerWantStrings(t, tx, `select event_id::text from public.event_message_ids`, []string{"1"})
	readerDenied(t, tx, `select message_id_value from public.event_message_ids`)
	for _, column := range []string{"writer_project", "writer_person", "recipient_project", "target", "card_person"} {
		readerDenied(t, tx, "select "+column+" from public.actor_fixture")
	}
	readerExec(t, tx, `reset role; grant select (writer_project) on public.actor_fixture to dispatch_reader; set local role dispatch_reader`)
	readerWantStrings(t, tx, `select writer_project from public.actor_fixture`, []string{"PRIV"})
	readerExec(t, tx, `reset role; revoke select (writer_project) on public.actor_fixture from dispatch_reader`)
	readerExec(t, tx, `grant select (message_id_value) on public.event_message_ids to dispatch_reader; set local role dispatch_reader`)
	readerWantStrings(t, tx, `select message_id_value::text from public.event_message_ids`, []string{"f66920ca-fd3c-4a19-bf7b-2dbdc54fdb21"})
	readerExec(t, tx, `reset role; revoke select (message_id_value) on public.event_message_ids from dispatch_reader`)
	readerExec(t, tx, `grant select (card_person) on public.actor_fixture to dispatch_reader; set local role dispatch_reader`)
	readerWantStrings(t, tx, `select card_person from public.actor_fixture`, []string{"session:private-session"})
	readerExec(t, tx, `reset role; revoke select (card_person) on public.actor_fixture from dispatch_reader`)
	readerExec(t, tx, `alter table public.merge_bot_groups alter column repo type jsonb using to_jsonb(repo)`)
	metadata, err = readerReadMetadata(ctx, tx, classes)
	if err != nil {
		t.Fatal(err)
	}
	for _, relation := range metadata {
		if relation.Name == "merge_bot_groups" && !slices.Contains(relation.WithheldColumns, "repo") {
			t.Fatal("snapshot exposes a JSON column through its approved scalar name")
		}
	}
	readerExec(t, tx, `create view public.unknown_dependent_view as select author from public.actor_fixture`)
	if _, err := readerReadMetadata(ctx, tx, classes); err == nil {
		t.Fatal("metadata admitted an unclassified dependent view")
	}
}

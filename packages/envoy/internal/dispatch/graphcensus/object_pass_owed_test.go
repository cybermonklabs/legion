package graphcensus

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func TestAnEventOwesTheObjectPassOnlyWhileItLeavesARowAndItsNodeApart(t *testing.T) {
	database := storetest.Open(t)
	facts.LetRowsDiffer(t, database.Pool)
	executeStatements(t, database, `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
	`)
	writeEveryOwedNode(t, database)
	var removedRef string
	for _, event := range []struct {
		name  string
		write func(t *testing.T)
		cure  func(t *testing.T)
		owed  bool
	}{
		{name: "an issue", owed: true, write: func(t *testing.T) {
			executeStatements(t, database, `
				insert into issues (key, project_key, number, title, created_by, rank)
				values ('CORE-2', 'CORE', 2, 'Two', '{"kind":"user","id":"alice"}', 'V');
				insert into events (issue_key, seq, type, actor, payload, notify)
				values ('CORE-2', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"key":"CORE-2"}', false);
			`)
		}},
		{name: "the spec of an issue that holds its node", owed: true, write: func(t *testing.T) {
			executeStatements(t, database, `
				insert into issues (key, project_key, number, title, created_by, rank)
				values ('CORE-3', 'CORE', 3, 'Three', '{"kind":"user","id":"alice"}', 'W');
			`)
			writeEveryOwedNode(t, database)
			executeStatements(t, database, `
				insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
				values ('CORE-3', 'CORE', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}');
				insert into events (issue_key, seq, type, actor, payload, notify)
				values ('CORE-3', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"key":"CORE-3"}', false);
			`)
		}},
		{name: "a document", owed: true, write: func(t *testing.T) {
			executeStatements(t, database, `
				with document as (
					insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
					values ('CORE-1', 'CORE', 'notes', 'notes.md', 'doc', false, '{"kind":"user","id":"alice"}')
					returning id
				)
				insert into events (issue_key, seq, type, actor, payload, notify)
				select 'CORE-1', 1, 'artifact.created', '{"kind":"user","id":"alice"}',
				       jsonb_build_object('artifact', jsonb_build_object('id', document.id::text, 'issue_key', 'CORE-1')), false
				from document;
			`)
		}},
		{name: "an ask, whose node no pass writes from its row", owed: false, write: func(t *testing.T) {
			executeStatements(t, database, `
				with ask as (
					insert into asks (issue_key, author, question) values ('CORE-1', '{"kind":"user","id":"alice"}', 'Owed?')
					returning id
				)
				insert into events (issue_key, seq, type, actor, payload, notify)
				select 'CORE-1', 2, 'ask.opened', '{"kind":"user","id":"alice"}', jsonb_build_object('id', ask.id::text), false
				from ask;
			`)
		}},
		{name: "a message whose comment names no node", owed: true, write: func(t *testing.T) {
			executeStatements(t, database, `
				select set_config('dispatch.mirroring', 'on', true);
				with post as (
					insert into comments (author, body, direct_session_id, moved)
					values ('{"kind":"user","id":"alice"}', 'Owed.', 'ses_owed', true)
					returning id
				)
				insert into events (seq, type, actor, payload, notify)
				select 0, 'message.created', '{"kind":"user","id":"alice"}', jsonb_build_object('id', post.id::text), false
				from post;
			`)
		}},
		{name: "a reply to a message whose comment names no node", owed: true, write: func(t *testing.T) {
			executeStatements(t, database, `
				select set_config('dispatch.mirroring', 'on', true);
				with reply as (
					insert into comments (author, body, direct_session_id, moved, reply_to, answers)
					select '{"kind":"session","id":"ses_owed"}', 'Answered.', direct_session_id, true, id, id
					from comments where body = 'Owed.'
					returning id
				)
				insert into events (seq, type, actor, payload, notify)
				select 0, 'message.answered', '{"kind":"session","id":"ses_owed"}', jsonb_build_object('id', reply.id::text), false
				from reply;
			`)
		}},
		{name: "a removed document whose node stands", owed: true, write: func(t *testing.T) {
			if err := database.Pool.QueryRow(context.Background(), `
				with removed as (
					delete from artifacts where issue_key = 'CORE-1' and slug = 'notes' returning id, ref_key
				)
				insert into events (issue_key, seq, type, actor, payload, notify)
				select 'CORE-1', 3, 'artifact.removed', '{"kind":"user","id":"alice"}',
				       jsonb_build_object('artifact', jsonb_build_object('id', removed.id::text, 'issue_key', 'CORE-1', 'ref_key', removed.ref_key)), false
				from removed
				returning payload->'artifact'->>'ref_key'
			`).Scan(&removedRef); err != nil {
				t.Fatalf("remove document notes of CORE-1 as a build before this one does: %v", err)
			}
		}, cure: func(t *testing.T) {
			if err := StateOrphanedGone(context.Background(), database, removedRef); err != nil {
				t.Fatalf("state the orphaned node of %s gone: %v", removedRef, err)
			}
		}},
		{name: "an issue another event than its create names", owed: false, write: func(t *testing.T) {
			executeStatements(t, database, `
				insert into issues (key, project_key, number, title, created_by, rank)
				values ('CORE-4', 'CORE', 4, 'Four', '{"kind":"user","id":"alice"}', 'X');
				insert into events (issue_key, seq, type, actor, payload, notify)
				values ('CORE-4', 1, 'issue.updated', '{"kind":"user","id":"alice"}', '{"key":"CORE-4"}', false);
			`)
		}},
	} {
		t.Run(event.name, func(t *testing.T) {
			before := newestEventID(t, database)
			event.write(t)
			after := newestEventID(t, database)
			requireObjectPassOwed(t, database, before, after, event.owed, "with the row and its node apart")
			requireObjectPassOwed(t, database, after, after+1000, false, "past the event")
			if event.cure != nil {
				event.cure(t)
			}
			writeEveryOwedNode(t, database)
			requireObjectPassOwed(t, database, before, after, false, "once the object pass cured it")
		})
	}
}

func executeStatements(t *testing.T, database *store.Store, statements string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), statements); err != nil {
		t.Fatalf("%v:\n%s", err, statements)
	}
}

func writeEveryOwedNode(t *testing.T, database *store.Store) {
	t.Helper()
	if pass, err := WriteOwedObjectNodes(context.Background(), database, 0); err != nil || pass.More || pass.Moved != nil {
		t.Fatalf("write every owed node: %+v, %v", pass, err)
	}
}

func newestEventID(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var newest int64
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&newest); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	return newest
}

func requireObjectPassOwed(t *testing.T, database *store.Store, after, through int64, want bool, when string) {
	t.Helper()
	owed, err := EventsOweObjectPass(context.Background(), database.Pool, after, through)
	if err != nil || owed != want {
		t.Errorf("the events in (%d, %d] owe the object pass %t (%v) %s, want %t", after, through, owed, err, when, want)
	}
}

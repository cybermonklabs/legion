package store

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// eventKeySeeds are the rows of events, one of each kind of subject, and of the tables keyed from an
// event or its issue, that the key tests write after issueKeySeeds' rows, which they name.
var eventKeySeeds = []keySeed{
	{
		table: "events", keys: eventSubject, want: []string{"PUB", keyNull, keyNull},
		insert: `insert into events (issue_key, seq, type, actor, payload, notify)
			values ('PUB-1', 1, 'issue.updated', '{"kind":"user","id":"alice"}', '{"seed":"issue"}', true)`,
		where:  `payload->>'seed' = 'issue'`,
		update: outboxRecordOf(`payload->>'seed' = 'issue'`),
		// The expiry of a kept copy, as the outbox's recordExpiry writes one: the child whose key is
		// its event's subject.
		children: []keyChild{{
			statements: []string{
				`delete from outbox_role_copy_expiries where dedupe_key = 'child'`,
				`insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, settled_at, outcome)
				select id, 'planner', 1, 9, 'child', now(), now(), null, null from events where payload->>'seed' = 'issue'`,
			},
			table: "outbox_role_copy_expiries", where: `dedupe_key = 'child'`,
			keys: []string{"project_key", "owner", "parties"}, want: []string{"PUB", keyNull, keyNull},
		}},
	},
	{
		table: "events", keys: eventSubject, want: []string{"PRIV", keyNull, keyNull},
		insert: `insert into events (project_key, seq, type, actor, payload, notify)
			values ('PRIV', 1, 'project.access_changed', '{"kind":"user","id":"alice"}', '{"project":"PRIV","change":"visibility","seed":"project"}', true)`,
		where:  `payload->>'seed' = 'project'`,
		update: outboxRecordOf(`payload->>'seed' = 'project'`),
		// The server's record of the access change, as access.recordProjectChanges writes it in the
		// event's own transaction; its primary key is the event's, so it takes the seed's place.
		children: []keyChild{{
			statements: []string{
				`delete from project_access_changes where event_id = (select id from events where payload->>'seed' = 'project')`,
				`insert into project_access_changes (event_id, principal, owner, visibility)
				select e.id, 'child', coalesce(p.owner, ''), p.visibility from events e join projects p on p.key = e.project_key
				where e.payload->>'seed' = 'project'`,
			},
			table: "project_access_changes", where: `principal = 'child'`,
			keys: []string{"project_key"}, want: []string{"PRIV"},
		}},
	},
	eventSeed("project document", `insert into events (artifact_id, seq, type, actor, payload, notify)
		select id, 1, 'artifact.version', '{"kind":"user","id":"alice"}', '{"seed":"project document"}', false
		from artifacts where ref_key = 'PRIV/notes'`,
		"PRIV", keyNull, keyNull),
	// An event of PUB-1's document (keyDocuments): an issue's move cascades to the document, and the
	// document's move takes its events (artifacts_rekey_events).
	eventSeed("issue document", `insert into events (artifact_id, seq, type, actor, payload, notify)
		select id, 1, 'artifact.version', '{"kind":"user","id":"alice"}', '{"seed":"issue document"}', false
		from artifacts where ref_key = 'PUB-1/seed-key-issue'`,
		"PUB", keyNull, keyNull),
	eventSeed("conversation file", `insert into events (artifact_id, seq, type, actor, payload, notify)
		select id, 1, 'artifact.version', '{"kind":"session","id":"ses_free"}', '{"seed":"conversation file"}', false
		from artifacts where session_id = 'ses_free'`,
		keyNull, "session:ses_free", "{session:ses_free,person:bob}"),
	eventSeed("placed session", `insert into events (seq, type, actor, payload, notify)
		values (0, 'user_agent_state.updated', '{"kind":"user","id":"alice"}', '{"login":"alice","session_id":"ses_placed","seed":"placed session"}', false)`,
		"PRIV", keyNull, keyNull),
	eventSeed("free session", `insert into events (seq, type, actor, payload, notify)
		values (0, 'user_agent_state.updated', '{"kind":"user","id":"alice"}', '{"login":"alice","session_id":"ses_free","seed":"free session"}', false)`,
		keyNull, "session:ses_free", "{session:ses_free,person:bob}"),
	eventSeed("direct message", `insert into events (seq, type, actor, payload, notify)
		select 0, 'message.created', '{"kind":"user","id":"alice"}', jsonb_build_object('id', m.id, 'target', m.target, 'seed', 'direct message'), false
		from messages m where m.body = 'Seed direct message'`,
		keyNull, "person:alice", "{person:alice,person:bob,session:ses_free}"),
	eventSeed("delivery", `insert into events (seq, type, actor, payload, notify)
		select 0, 'message.delivery', '{"kind":"user","id":"alice"}',
			jsonb_build_object('message_id', m.id, 'attempt', 1, 'session_id', 'ses_free', 'target', m.target, 'state', 'sent', 'seed', 'delivery'), false
		from messages m where m.body = 'Seed direct message'`,
		keyNull, "person:alice", "{person:alice,person:bob,session:ses_free}"),
	// A direct thread of 66 messages: alice's root to ses_free, a first reply ses_free writes, and 64
	// replies of alice's after it, each answering the one before, as a reply may answer any message
	// (api.messageReplyParent). The last reply's event takes the root's subject, alice's, which a walk
	// that stopped short of the root would take from ses_free's first reply.
	eventSeed("deep thread", `do $$
		declare
			parent uuid;
		begin
			insert into messages (issue_key, author, body, target)
			values (null, '{"kind":"user","id":"alice"}', 'Seed deep thread', 'session:ses_free')
			returning id into parent;
			for reply in 1..65 loop
				insert into messages (issue_key, author, body, target, in_reply_to)
				values (null, case when reply = 1 then '{"kind":"session","id":"ses_free"}'::jsonb else '{"kind":"user","id":"alice"}'::jsonb end,
					'Seed deep reply', 'session:ses_free', parent)
				returning id into parent;
			end loop;
			insert into events (seq, type, actor, payload, notify)
			values (0, 'message.created', '{"kind":"user","id":"alice"}',
				jsonb_build_object('id', parent, 'target', 'session:ses_free', 'seed', 'deep thread'), false);
		end $$`,
		keyNull, "person:alice", "{person:alice,person:bob,session:ses_free}"),
	eventSeed("references", `insert into events (seq, type, actor, payload, notify)
		select 0, 'references.published', '{"kind":"user","id":"alice"}', jsonb_build_object('artifact_id', a.id, 'version', 1, 'seed', 'references'), false
		from artifacts a where a.ref_key = 'PRIV/notes'`,
		"PRIV", keyNull, keyNull),
	eventSeed("priority", `insert into events (seq, type, actor, payload, notify)
		values (0, 'priority.updated', '{"kind":"user","id":"alice"}', '{"id":"P1","change":"created","seed":"priority"}', false)`,
		keyNull, "deployment", "{}"),
	eventSeed("group", `insert into events (seq, type, actor, payload, notify)
		values (0, 'access_group.changed', '{"kind":"user","id":"alice"}', '{"name":"reviewers","change":"created","seed":"group"}', false)`,
		keyNull, "deployment", "{}"),
	eventSeed("repository", `insert into events (seq, type, actor, payload, notify)
		values (0, 'github_repository.invalidated', '{"kind":"system","id":"github"}', '{"repository_ids":["42"],"every_repository":false,"seed":"repository"}', false)`,
		keyNull, "deployment", "{}"),
	{
		// main has no update writer of event_write_ids: a marked status write inserts its row once.
		// The update stands for any update a release could make of a column that is no key.
		table: "event_write_ids", keys: []string{"project_key"}, want: []string{"PUB"},
		insert: `insert into event_write_ids (write_id, event_id, issue_key)
			select gen_random_uuid(), id, 'PUB-1' from events where payload->>'seed' = 'issue'`,
		where:  `issue_key = 'PUB-1'`,
		update: `update event_write_ids set created_at = now() where issue_key = 'PUB-1'`,
	},
	{
		table: "outbox_role_undelivered_notes", keys: []string{"project_key"}, want: []string{"PUB"},
		insert: `insert into outbox_role_undelivered_notes (event_id, role, issue_key, artifact_id, event_type, keeps, reason, item_ref, window_opened_at)
			select id, 'reviewer', 'PUB-1', null, 'issue.updated', 3, 'expired', null, now() from events where payload->>'seed' = 'issue'`,
		where:  `issue_key = 'PUB-1'`,
		update: `update outbox_role_undelivered_notes set posted_at = now(), message_id = gen_random_uuid(), next_attempt_at = null where issue_key = 'PUB-1'`,
	},
	{
		table: "outbox_role_copy_expiries", keys: []string{"project_key", "owner", "parties"}, want: []string{"PUB", keyNull, keyNull},
		insert: `insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, settled_at, outcome)
			select id, 'reviewer', 1, 7, 'seed', now(), now(), null, null from events where payload->>'seed' = 'issue'`,
		where:  `dedupe_key = 'seed'`,
		update: `update outbox_role_copy_expiries set settled_at = now(), outcome = 'undelivered' where dedupe_key = 'seed' and settled_at is null`,
	},
	{
		table: "outbox_role_copy_expiries", keys: []string{"project_key", "owner", "parties"},
		want: []string{keyNull, "person:alice", "{person:alice,person:bob,session:ses_free}"},
		insert: `insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, settled_at, outcome)
			select id, 'reviewer', 1, 8, 'seed message', now(), now(), null, null from events where payload->>'seed' = 'direct message'`,
		where:  `dedupe_key = 'seed message'`,
		update: `update outbox_role_copy_expiries set settled_at = now(), outcome = 'undelivered' where dedupe_key = 'seed message' and settled_at is null`,
	},
	{
		// main has no update writer of project_access_changes: an access change records its row
		// once. The update stands for any update a release could make of a column that is no key.
		table: "project_access_changes", keys: []string{"project_key"}, want: []string{"PRIV"},
		insert: `insert into project_access_changes (event_id, principal, owner, visibility)
			select e.id, 'bob', coalesce(p.owner, ''), p.visibility from events e join projects p on p.key = e.project_key
			where e.payload->>'seed' = 'project'`,
		where:  `principal = 'bob'`,
		update: `update project_access_changes set visibility = 'private' where principal = 'bob'`,
	},
}

// eventSubject are the key columns of events.
var eventSubject = []string{"subject_project", "subject_owner", "subject_parties"}

// eventSeed is the keySeed of the one event insert writes, its payload marked with the seed name,
// whose subject is want: the event as events.Broker's insert writes it, and the outbox's record of
// it as its update.
func eventSeed(name, insert string, want ...string) keySeed {
	where := fmt.Sprintf(`payload->>'seed' = '%s'`, name)
	return keySeed{table: "events", keys: eventSubject, want: want, insert: insert, where: where, update: outboxRecordOf(where)}
}

// outboxRecordOf is the outbox's record of the event where selects as published (recordBatch,
// outbox/publisher.go), each column it writes written as it writes it there. The store's tests
// cannot call recordBatch, since the outbox imports the store; TestTheOutboxRecordsAnUnfilledEvent
// (outbox) runs the statement itself.
func outboxRecordOf(where string) string {
	return `update events e set
			published_destinations = e.published_destinations || array['notifications.dispatch.seed'],
			refused_destinations = e.refused_destinations,
			published_at = now(), publish_error = null, attempt_count = e.attempt_count, next_attempt_at = null,
			owed_keys = '{}', owed_seq = e.seq
		where e.published_at is null and ` + where
}

// TestTheKeyCensusCountsAnEventKeyedAgainstItsParent: the key census (KeyCensus, which
// `envoy-dispatch key-census` prints) counts each row of events, and of a table keyed from an event,
// whose key is not its parent's or that holds neither key nor owner, written over the seeded world
// as the table owner with no trigger firing. Each wrong row meets one arm of eventSubjectMismatch:
// the direct message's event with neither key nor owner (the count arm), PRIV's project event keyed
// PUB (the project arm), PUB-1's event keyed PRIV and the expiry of its copy keyed PRIV (the issue
// arm), an expiry of a copy of PRIV's document's event keyed PUB (the document arm), and the
// priority event owned by person:alice (the deployment arm); and PRIV's access change keyed PUB.
// Before those writes it counts no row of any table, so each count is the rows written, and every
// other table's stays 0.
//
// Controls: eventSubjectMismatch without its issue arm counts 3 rows of events, not 4, and 1 of
// outbox_role_copy_expiries, not 2; without its document arm, 1 of outbox_role_copy_expiries; with
// neither, 3 of events and 0 of outbox_role_copy_expiries.
func TestTheKeyCensusCountsAnEventKeyedAgainstItsParent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	seedKeyWorld(t, ctx, database)
	want := map[string]int64{"events": 4, "outbox_role_copy_expiries": 2, "project_access_changes": 1}
	read := func(after string) map[string]int64 {
		census, err := KeyCensus(ctx, database.Pool)
		if err != nil {
			t.Fatalf("%s: read the key census: %v", after, err)
		}
		counts := map[string]int64{}
		for _, row := range census {
			counts[row.Table] = row.Rows
		}
		for table := range want {
			if _, listed := counts[table]; !listed {
				t.Fatalf("%s: the key census reads no row for %s", after, table)
			}
		}
		return counts
	}
	for table, rows := range read("after the seed") {
		if rows != 0 {
			t.Fatalf("after the seed, the key census counts %d rows of %s, so this test cannot tell the rows it writes", rows, table)
		}
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the wrong keys: %v", err)
	}
	defer tx.Rollback(ctx)
	keyExec(t, ctx, tx, "write keys that are not their parents'",
		`set local session_replication_role = replica`,
		`update events set subject_project = 'PRIV' where payload->>'seed' = 'issue'`,
		`update events set subject_owner = null, subject_parties = null where payload->>'seed' = 'direct message'`,
		`update events set subject_project = 'PUB' where payload->>'seed' = 'project'`,
		`update events set subject_owner = 'person:alice', subject_parties = '{person:alice}' where payload->>'seed' = 'priority'`,
		`update outbox_role_copy_expiries set project_key = 'PRIV' where dedupe_key = 'seed'`,
		`insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, settled_at, outcome, project_key)
			select id, 'reviewer', 1, 10, 'document', now(), now(), null, null, 'PUB' from events where payload->>'seed' = 'project document'`,
		`update project_access_changes set project_key = 'PUB' where principal = 'bob'`)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the wrong keys: %v", err)
	}
	for table, rows := range read("after the wrong keys") {
		if rows != want[table] {
			t.Errorf("the key census counts %d rows of %s, want %d", rows, table, want[table])
		}
	}
}

// TestTheEventsOfASessionFollowItsPlacementAndTies: the seeded conversation file's event
// (eventKeySeeds' "conversation file", of ses_free, which no project places and session_owners ties
// to bob), the session's own event ("free session", a user_agent_state.updated of ses_free) and an
// expiry of a copy of each, written under the session's key, take the session's new key, each case
// on a database of its own: when the session is placed in PRIV by its row's insert; when a row of no
// project, as an earlier token held to no project leaves one, is updated to PRIV, as
// api.recordSessionProject's upsert and the key fill's placement update one; and when the session is
// tied to carol too. The file's rows follow the file (dispatch_rekey_session_documents) and the
// session's own rows the session (dispatch_session_owner), and the census of events and of
// outbox_role_copy_expiries counts no row.
//
// Control: agent_sessions_rekey_events_placed, agent_sessions_rekey_events_moved and
// session_owners_rekey_events not made fail it at the events' keys in each case.
func TestTheEventsOfASessionFollowItsPlacementAndTies(t *testing.T) {
	t.Parallel()
	for _, write := range []struct {
		name       string
		statements []string
		want       []string
	}{
		{"placed", []string{`insert into agent_sessions (id, project_key) values ('ses_free', 'PRIV')`},
			[]string{"PRIV", keyNull, keyNull}},
		{"placed later", []string{
			`insert into agent_sessions (id, project_key) values ('ses_free', null)`,
			`update agent_sessions set project_key = 'PRIV' where id = 'ses_free'`,
		}, []string{"PRIV", keyNull, keyNull}},
		{"tied", []string{`insert into session_owners (session_id, login) values ('ses_free', 'carol')`},
			[]string{keyNull, "session:ses_free", "{session:ses_free,person:bob,person:carol}"}},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := openMigratedTestStore(t, latestVersion)
			seedKeyWorld(t, ctx, database)
			keyExec(t, ctx, database.Pool, "expire a copy of the file's event and of the session's, then write the session as "+write.name,
				append([]string{
					`insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, settled_at, outcome)
					select id, 'reviewer', 1, 11, 'file', now(), now(), null, null from events where payload->>'seed' = 'conversation file'`,
					`insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, settled_at, outcome)
					select id, 'reviewer', 1, 13, 'session', now(), now(), null, null from events where payload->>'seed' = 'free session'`,
				}, write.statements...)...)
			expiry := []string{"project_key", "owner", "parties"}
			for _, row := range []struct{ name, event, expiry string }{
				{"conversation file", `payload->>'seed' = 'conversation file'`, `dedupe_key = 'file'`},
				{"session's own", `payload->>'seed' = 'free session'`, `dedupe_key = 'session'`},
			} {
				if got := readKeys(t, ctx, database.Pool, "events", row.event, eventSubject); !slices.Equal(got, write.want) {
					t.Errorf("after ses_free was %s, the %s event keys %v are %v, want %v", write.name, row.name, eventSubject, got, write.want)
				}
				if got := readKeys(t, ctx, database.Pool, "outbox_role_copy_expiries", row.expiry, expiry); !slices.Equal(got, write.want) {
					t.Errorf("after ses_free was %s, the expiry of a copy of the %s event keys %v are %v, want %v", write.name, row.name, expiry, got, write.want)
				}
			}
			census, err := KeyCensus(ctx, database.Pool)
			if err != nil {
				t.Fatalf("read the key census: %v", err)
			}
			read := 0
			for _, row := range census {
				if row.Table != "events" && row.Table != "outbox_role_copy_expiries" {
					continue
				}
				read++
				if row.Rows != 0 {
					t.Errorf("after ses_free was %s, the key census counts %d rows of %s", write.name, row.Rows, row.Table)
				}
			}
			if read != 2 {
				t.Errorf("the key census read %d of events and outbox_role_copy_expiries, want both", read)
			}
		})
	}
}

// TestADocumentReKeyThatWaitsOnTheFillTakesTheFileEvent: the conversation file's event and an expiry
// of its copy, unkeyed as rows stored before their key migrations are, are keyed by a fill's
// transaction to ses_free's key of the moment (the session of no project, tied to bob); while that
// transaction is open, a second connection re-keys the file's events to PRIV with
// dispatch_rekey_document_events, as a placement's or a move's re-key does. The re-key waits on the
// rows the fill holds and, once the fill commits, writes PRIV over the fill's key, so both rows hold
// PRIV. A re-key that skipped a row holding no key would pass over both rows without waiting and
// leave the fill's old key for good. It calls the helper itself, so no trigger stands between them;
// TestTheEventsOfASessionFollowItsPlacementAndTies holds the triggers that call it.
//
// Control: dispatch_rekey_document_events skipping rows that hold no key fails it at the event's
// keys.
func TestADocumentReKeyThatWaitsOnTheFillTakesTheFileEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	seedKeyWorld(t, ctx, database)
	file := `payload->>'seed' = 'conversation file'`
	keyExec(t, ctx, database.Pool, "expire a copy of the file's event and leave both unkeyed",
		`insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, settled_at, outcome)
			select id, 'reviewer', 1, 12, 'race', now(), now(), null, null from events where `+file,
		`update events set subject_project = null, subject_owner = null, subject_parties = null where `+file,
		`update outbox_role_copy_expiries set project_key = null, owner = null, parties = null where dedupe_key = 'race'`)

	fill, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the fill's transaction: %v", err)
	}
	defer fill.Rollback(ctx)
	var fillPID int
	if err := fill.QueryRow(ctx, `select pg_backend_pid()`).Scan(&fillPID); err != nil {
		t.Fatalf("read the fill's backend: %v", err)
	}
	keyExec(t, ctx, fill, "key the file's event and expiry as the fill does, with the session's key of the moment",
		`update events set subject_owner = 'session:ses_free', subject_parties = '{session:ses_free,person:bob}'
			where subject_project is null and subject_owner is null and `+file,
		`update outbox_role_copy_expiries set owner = 'session:ses_free', parties = '{session:ses_free,person:bob}'
			where project_key is null and owner is null and dedupe_key = 'race'`)

	rekeyed := make(chan error, 1)
	go func() {
		_, err := database.Pool.Exec(ctx, `select public.dispatch_rekey_document_events(a.id, 'PRIV', null, null)
			from artifacts a where a.session_id = 'ses_free'`)
		rekeyed <- err
	}()
	// The fill commits only once the re-key has run while the fill's transaction is open: it waits on
	// a row the fill holds, or, where it passed over them, it has ended.
	var rekey error
	ended := testwait.Until(t, "the re-key waits on a row the fill holds, or has ended", func() (bool, bool) {
		select {
		case rekey = <-rekeyed:
			return true, true
		default:
		}
		var waiting int
		if err := database.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname = current_database() and $1 = any(pg_blocking_pids(pid))`, fillPID).Scan(&waiting); err != nil {
			t.Fatalf("read the backends the fill blocks: %v", err)
		}
		return false, waiting > 0
	})
	if err := fill.Commit(ctx); err != nil {
		t.Fatalf("commit the fill's transaction: %v", err)
	}
	if !ended {
		rekey = <-rekeyed
	}
	if rekey != nil {
		t.Fatalf("re-key the file's events to PRIV: %v", rekey)
	}

	want := []string{"PRIV", keyNull, keyNull}
	if got := readKeys(t, ctx, database.Pool, "events", file, eventSubject); !slices.Equal(got, want) {
		t.Errorf("after the re-key that waited on the fill, the conversation file's event keys %v are %v, want %v", eventSubject, got, want)
	}
	expiry := []string{"project_key", "owner", "parties"}
	if got := readKeys(t, ctx, database.Pool, "outbox_role_copy_expiries", `dedupe_key = 'race'`, expiry); !slices.Equal(got, want) {
		t.Errorf("after the re-key that waited on the fill, the expiry of a copy of the file's event keys %v are %v, want %v", expiry, got, want)
	}
}

// TestASessionsReKeyTakesItsOwnEvents: ses_free placed in PRIV with no trigger firing, so its own
// event ("free session", a user_agent_state.updated) and an expiry of its copy still hold the key
// the session had (session:ses_free, with bob), are re-keyed to PRIV by
// dispatch_rekey_session_subject_events('ses_free'), which the placement and tie triggers run; the
// direct message's event, whose subject is its message's, keeps the key it was written with. It
// calls the function itself, so no trigger stands between them;
// TestTheEventsOfASessionFollowItsPlacementAndTies holds the triggers that call it.
//
// Control: dispatch_rekey_session_subject_events writing no row fails it at the session's event's
// keys.
func TestASessionsReKeyTakesItsOwnEvents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	seedKeyWorld(t, ctx, database)
	keyExec(t, ctx, database.Pool, "expire a copy of the session's event",
		`insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, settled_at, outcome)
			select id, 'reviewer', 1, 14, 'own', now(), now(), null, null from events where payload->>'seed' = 'free session'`)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the placement: %v", err)
	}
	defer tx.Rollback(ctx)
	keyExec(t, ctx, tx, "place ses_free in PRIV with no trigger firing",
		`set local session_replication_role = replica`,
		`insert into agent_sessions (id, project_key) values ('ses_free', 'PRIV')`)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the placement: %v", err)
	}
	before := readKeys(t, ctx, database.Pool, "events", `payload->>'seed' = 'free session'`, eventSubject)
	if want := []string{keyNull, "session:ses_free", "{session:ses_free,person:bob}"}; !slices.Equal(before, want) {
		t.Fatalf("before the re-key, the session's event keys %v are %v, want %v, so this test reads no stale key", eventSubject, before, want)
	}
	keyExec(t, ctx, database.Pool, "re-key ses_free's own events", `select public.dispatch_rekey_session_subject_events('ses_free')`)

	want := []string{"PRIV", keyNull, keyNull}
	if got := readKeys(t, ctx, database.Pool, "events", `payload->>'seed' = 'free session'`, eventSubject); !slices.Equal(got, want) {
		t.Errorf("after the re-key, the session's event keys %v are %v, want %v", eventSubject, got, want)
	}
	expiry := []string{"project_key", "owner", "parties"}
	if got := readKeys(t, ctx, database.Pool, "outbox_role_copy_expiries", `dedupe_key = 'own'`, expiry); !slices.Equal(got, want) {
		t.Errorf("after the re-key, the expiry of a copy of the session's event keys %v are %v, want %v", expiry, got, want)
	}
	message := []string{keyNull, "person:alice", "{person:alice,person:bob,session:ses_free}"}
	if got := readKeys(t, ctx, database.Pool, "events", `payload->>'seed' = 'direct message'`, eventSubject); !slices.Equal(got, message) {
		t.Errorf("after the re-key, the direct message's event keys %v are %v, want %v, the key it was written with", eventSubject, got, message)
	}
}

// TestADirectReplyTakesItsThreadRootsSubjectAtAnyDepth: dispatch_subject_of_message, which gives an
// issue-less message's events their subject, walks a reply up to its thread's root however deep the
// thread is, as main's own thread walk does (api.messageThreadCTE): the last reply of the seeded
// 66-message thread (eventKeySeeds' "deep thread") is owned by person:alice, who wrote the root, not
// by session:ses_free, who wrote the first reply. It reads the function itself, so the message arm
// of dispatch_subject_of_event, which TestEveryKeyIsItsParents holds, does not stand in its way.
//
// Control: the walk stopped after 64 replies fails it, naming session:ses_free.
func TestADirectReplyTakesItsThreadRootsSubjectAtAnyDepth(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	seedKeyWorld(t, ctx, database)
	var owner string
	var parties []string
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(s.owner, '<null>'), coalesce(s.parties, '{}') from public.messages m
		cross join lateral public.dispatch_subject_of_message(m.issue_key, m.author, m.target, m.in_reply_to) s
		where m.body = 'Seed deep reply' and not exists (select 1 from public.messages c where c.in_reply_to = m.id)
	`).Scan(&owner, &parties); err != nil {
		t.Fatalf("read the subject of the deep thread's last reply: %v", err)
	}
	if want := []string{"person:alice", "person:bob", "session:ses_free"}; owner != "person:alice" || !slices.Equal(parties, want) {
		t.Errorf("the deep thread's last reply is owned by %s with parties %v, want person:alice with %v, its root's", owner, parties, want)
	}
}

// eventKindsOfTheDeployment are the kinds of an event of no owner that dispatch_subject_of_event
// gives to the deployment where its payload names nothing it can read: the writes of a priority, a
// group and a repository's authority, which name no project, and the kinds of no owner Dispatch
// writes whose payload names a document, a message or a session (events.eventOwnerKey).
var eventKindsOfTheDeployment = []string{
	"access_group.changed",
	"github_repository.invalidated",
	"message.accepted",
	"message.answered",
	"message.created",
	"message.deleted",
	"message.delivery",
	"message.edited",
	"message.withdrawn",
	"priority.updated",
	"references.published",
	"user_agent_state.updated",
}

// TestOnlyTheNamedKindsOfNoOwnerFallToTheDeployment: of every kind of event the contracts list
// (contracts.DispatchEventTypes), each kind eventKindsOfTheDeployment names (the list lacks
// access_group.changed, which access.Store writes), and one no release writes, an event of no owner
// whose payload names nothing is the deployment's for exactly the kinds of
// eventKindsOfTheDeployment, and holds neither key nor owner for every other kind, so a kind of no
// owner a later release adds is left unkeyed, where the key census names it, rather than readable to
// every full member unseen.
//
// Control: user_state.updated added to the function's list of kinds that fall to the deployment
// fails it at the comparison of the two lists.
func TestOnlyTheNamedKindsOfNoOwnerFallToTheDeployment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	var deployment []string
	kinds := slices.Concat(contracts.DispatchEventTypes, eventKindsOfTheDeployment, []string{"kind.no_release_writes"})
	slices.Sort(kinds)
	for _, kind := range slices.Compact(kinds) {
		var project, owner *string
		if err := database.Pool.QueryRow(ctx, `select s.subject_project, s.subject_owner
			from public.dispatch_subject_of_event(null, null, null, $1, '{}'::jsonb) s`, kind).Scan(&project, &owner); err != nil {
			t.Fatalf("read the subject of an event of no owner of kind %s: %v", kind, err)
		}
		switch {
		case project == nil && owner != nil && *owner == "deployment":
			deployment = append(deployment, kind)
		case project != nil || owner != nil:
			t.Errorf("an event of no owner of kind %s whose payload names nothing has the subject %v, %v, want the deployment or none", kind, project, owner)
		}
	}
	slices.Sort(deployment)
	if !slices.Equal(deployment, eventKindsOfTheDeployment) {
		t.Errorf("the kinds an event of no owner whose payload names nothing falls to the deployment as are %v, want %v: name a new kind in eventKindsOfTheDeployment and in dispatch_subject_of_event only where every full member may read it",
			deployment, eventKindsOfTheDeployment)
	}
}

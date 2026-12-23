package store

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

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
		keyNull, "session:ses_free", "{session:ses_free}"),
	eventSeed("placed session", `insert into events (seq, type, actor, payload, notify)
		values (0, 'user_agent_state.updated', '{"kind":"user","id":"alice"}', '{"login":"alice","session_id":"ses_placed","seed":"placed session"}', false)`,
		"PRIV", keyNull, keyNull),
	eventSeed("free session", `insert into events (seq, type, actor, payload, notify)
		values (0, 'user_agent_state.updated', '{"kind":"user","id":"alice"}', '{"login":"alice","session_id":"ses_free","seed":"free session"}', false)`,
		keyNull, "session:ses_free", "{session:ses_free}"),
	eventSeed("direct message", `insert into events (seq, type, actor, payload, notify)
		select 0, 'message.created', '{"kind":"user","id":"alice"}', jsonb_build_object('id', m.id, 'target', m.target, 'seed', 'direct message'), false
		from messages m where m.body = 'Seed direct message'`,
		keyNull, "person:alice", "{person:alice,session:ses_free}"),
	eventSeed("delivery", `insert into events (seq, type, actor, payload, notify)
		select 0, 'message.delivery', '{"kind":"user","id":"alice"}',
			jsonb_build_object('message_id', m.id, 'attempt', 1, 'session_id', 'ses_free', 'target', m.target, 'state', 'sent', 'seed', 'delivery'), false
		from messages m where m.body = 'Seed direct message'`,
		keyNull, "person:alice", "{person:alice,session:ses_free}"),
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
		keyNull, "person:alice", "{person:alice,session:ses_free}"),
	eventSeed("references", `insert into events (seq, type, actor, payload, notify)
		select 0, 'references.published', '{"kind":"user","id":"alice"}', jsonb_build_object('artifact_id', a.id, 'version', 1, 'seed', 'references'), false
		from artifacts a where a.ref_key = 'PRIV/notes'`,
		"PRIV", keyNull, keyNull),
	// A references.published of ses_free's conversation file, which names the file in its payload
	// alone: it takes the file's key and follows its session's placement.
	eventSeed("file references", `insert into events (seq, type, actor, payload, notify)
		select 0, 'references.published', '{"kind":"session","id":"ses_free"}', jsonb_build_object('artifact_id', a.id, 'version', 1, 'seed', 'file references'), false
		from artifacts a where a.session_id = 'ses_free'`,
		keyNull, "session:ses_free", "{session:ses_free}"),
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
		want: []string{keyNull, "person:alice", "{person:alice,session:ses_free}"},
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

func TestChildEventsAndCopyExpiriesTakeTheChildProject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, latestVersion)
	seedKeyWorld(t, ctx, database)
	rows := []struct{ child, project string }{
		{"PRIV-1", "PRIV"},
		{"PRIV-99", "PRIV"},
		{"PUB-2", "PUB"},
		{"NOPE-99", "PUB"},
	}
	kinds := []string{"child.added", "child.status", "child.removed"}
	for i, kind := range kinds {
		for j, row := range rows {
			seq := 100 + i*len(rows) + j
			var eventID int64
			if err := database.Pool.QueryRow(ctx, `
				insert into events (issue_key, seq, type, actor, payload, notify)
				values ('PUB-1', $1, $2, '{"kind":"user","id":"alice"}',
					jsonb_build_object('child_key', $3::text, 'seed', 'child-subject'), false)
				returning id`, seq, kind, row.child).Scan(&eventID); err != nil {
				t.Fatalf("write %s naming %s: %v", kind, row.child, err)
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into outbox_role_copy_expiries
					(event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at)
				values ($1, 'reviewer', 1, $2, $3, now(), now())`, eventID, seq, kind+":"+row.child); err != nil {
				t.Fatalf("write the copy expiry for %s naming %s: %v", kind, row.child, err)
			}
		}
	}

	check := func(phase string) {
		t.Helper()
		for _, kind := range kinds {
			for _, row := range rows {
				var eventProject, expiryProject string
				if err := database.Pool.QueryRow(ctx, `
					select coalesce(e.subject_project, ''), coalesce(x.project_key, '')
					from events e join outbox_role_copy_expiries x on x.event_id = e.id
					where e.payload->>'seed' = 'child-subject' and x.dedupe_key = $1`, kind+":"+row.child).
					Scan(&eventProject, &expiryProject); err != nil {
					t.Fatalf("%s: read %s naming %s and its expiry: %v", phase, kind, row.child, err)
				}
				if eventProject != row.project || expiryProject != row.project {
					t.Errorf("%s: %s naming %s: event project %q, copy expiry project %q, want both %q",
						phase, kind, row.child, eventProject, expiryProject, row.project)
				}
			}
		}
	}
	check("after insert")
	checkCensusOf(t, ctx, database, "after child event insert", "events", "outbox_role_copy_expiries")

	keyExec(t, ctx, database.Pool, "simulate child events and copies written before these keys",
		`update events set subject_project = null where payload->>'seed' = 'child-subject'`,
		`update outbox_role_copy_expiries x set project_key = null
		 from events e where e.id = x.event_id and e.payload->>'seed' = 'child-subject'`)
	if err := FillKeys(ctx, database, keyTestLog); err != nil {
		t.Fatalf("fill existing child events and copy expiries: %v", err)
	}
	check("after fill")
	checkCensusOf(t, ctx, database, "after child event fill", "events", "outbox_role_copy_expiries")

	keyExec(t, ctx, database.Pool, "move the parent while its children keep their projects",
		`insert into projects (key, name, default_assignee) values ('MOVE', 'Moved', 'alice')`,
		`update issues set project_key = 'MOVE' where key = 'PUB-1'`)
	rows[3].project = "MOVE"
	check("after parent move")
	checkCensusOf(t, ctx, database, "after parent move", "events", "outbox_role_copy_expiries")

	keyExec(t, ctx, database.Pool, "give one private child's event and copy the parent's project",
		`update events set subject_project = 'MOVE'
		 where payload->>'seed' = 'child-subject' and type = 'child.added' and payload->>'child_key' = 'PRIV-1'`,
		`update outbox_role_copy_expiries set project_key = 'MOVE' where dedupe_key = 'child.added:PRIV-1'`)
	census, err := KeyCensus(ctx, database.Pool)
	if err != nil {
		t.Fatalf("read the census after miskeying a child event and its copy: %v", err)
	}
	counts := make(map[string]int64)
	for _, row := range census {
		counts[row.Table] = row.Rows
	}
	for _, table := range []string{"events", "outbox_role_copy_expiries"} {
		if got := counts[table]; got != 1 {
			t.Errorf("census after miskeying one child event and its copy: %s has %d wrong keys, want 1", table, got)
		}
	}
}

// The child moves without changing its key or outer issue. Both insertion orders must leave the
// event and its copy keyed to the new project. A copy can also be inserted later, by the outbox.
func TestChildEventsAndCopyExpiriesFollowTheChildMove(t *testing.T) {
	t.Parallel()
	const move = `update issues set project_key = 'PRIV' where key = 'PUB-2'`
	const writeEvents = `insert into events (issue_key, seq, type, actor, payload, notify)
		select 'PUB-1', seq, kind, '{"kind":"user","id":"alice"}', '{"child_key":"PUB-2","seed":"child-move"}', false
		from (values (101, 'child.added'), (102, 'child.status'), (103, 'child.removed')) as kinds(seq, kind)`
	const writeCopies = `insert into outbox_role_copy_expiries
			(event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at)
		select id, 'reviewer', 1, seq, 'child-move:' || type, now(), now()
		from events where payload->>'seed' = 'child-move'`
	for _, race := range []struct {
		name, seed, first, second string
	}{
		{"event before move", "", writeEvents, move},
		{"move before event", "", move, writeEvents},
		{"copy before move", writeEvents, writeCopies, move},
		{"move before copy", writeEvents, move, writeCopies},
	} {
		t.Run(race.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := openMigratedTestStore(t, latestVersion)
			seedKeyWorld(t, ctx, database)
			if race.seed != "" {
				keyExec(t, ctx, database.Pool, "write the three events before moving the child", race.seed)
				checkCensusOf(t, ctx, database, "before the child move", "events")
			}
			first, firstPID := beginOpen(t, ctx, database, "the first write's transaction")
			keyExec(t, ctx, first, "write first", race.first)
			if err := whileOpenRuns(t, ctx, database, first, firstPID, "the second write", race.second); err != nil {
				t.Fatalf("write second: %v", err)
			}
			if race.seed == "" {
				keyExec(t, ctx, database.Pool, "write the expiries after both transactions commit", writeCopies)
			}
			for _, kind := range []string{"child.added", "child.status", "child.removed"} {
				var eventProject, expiryProject string
				err := database.Pool.QueryRow(ctx, `
					select coalesce(e.subject_project, ''), coalesce(x.project_key, '')
					from events e join outbox_role_copy_expiries x on x.event_id = e.id
					where e.issue_key = 'PUB-1' and x.dedupe_key = $1`, "child-move:"+kind).
					Scan(&eventProject, &expiryProject)
				if err != nil {
					t.Fatalf("after child move: read %s and its expiry: %v", kind, err)
				}
				if eventProject != "PRIV" || expiryProject != "PRIV" {
					t.Errorf("after child move: %s event project %q, copy expiry project %q, want both PRIV",
						kind, eventProject, expiryProject)
				}
			}
			checkCensusOf(t, ctx, database, "after the child move", "events", "outbox_role_copy_expiries")
		})
	}
}

// TestTheKeyCensusCountsAnEventKeyedAgainstItsParent: the key census (KeyCensus, which
// `envoy-dispatch key-census` prints) counts each row of events, and of a table keyed from an event,
// whose key is not its parent's or that holds neither key nor owner, written over the seeded world
// as the table owner with no trigger firing. Each wrong row meets one arm of eventSubjectMismatch:
// the direct message's event with neither key nor owner (the count arm), PRIV's project event keyed
// PUB (the project arm), PUB-1's event keyed PRIV and the expiry of its copy keyed PRIV (the issue
// arm), an expiry of a copy of PRIV's document's event keyed PUB (the document arm), the
// references.published events of PRIV's document keyed PUB and of ses_free's conversation file owned
// by person:alice (the references arm, two rows, so its count tells it from the issue arm's), and
// the priority event owned by person:alice (the deployment arm); and PRIV's access change keyed
// PUB. An expiry of the direct message also disagrees with its unkeyed event.
// Before those writes the census counts no row of any table, and every other table stays at 0.
// Dropping the event's issue, document, or references arm still misses their wrongly keyed events.
// Dropping the exact-source check on expiries misses the expiry of the unkeyed message event.
func TestTheKeyCensusCountsAnEventKeyedAgainstItsParent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	seedKeyWorld(t, ctx, database)
	want := map[string]int64{"events": 6, "outbox_role_copy_expiries": 3, "project_access_changes": 1}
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
		`update events set subject_project = 'PUB' where payload->>'seed' = 'references'`,
		`update events set subject_owner = 'person:alice', subject_parties = '{person:alice}' where payload->>'seed' = 'file references'`,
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

// TestTheEventsOfASessionFollowItsPlacement also checks the session's conversation-file event,
// its references.published event, and the copy of each event. Both a first placement and a
// project update must re-key the rows and leave a clear census.
func TestTheEventsOfASessionFollowItsPlacement(t *testing.T) {
	t.Parallel()
	for _, write := range []struct {
		name       string
		statements []string
	}{
		{"placed", []string{`insert into agent_sessions (id, project_key) values ('ses_free', 'PRIV')`}},
		{"placed later", []string{
			`insert into agent_sessions (id, project_key) values ('ses_free', null)`,
			`update agent_sessions set project_key = 'PRIV' where id = 'ses_free'`,
		}},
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
					`insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, settled_at, outcome)
					select id, 'reviewer', 1, 15, 'file references', now(), now(), null, null from events where payload->>'seed' = 'file references'`,
				}, write.statements...)...)
			expiry := []string{"project_key", "owner", "parties"}
			placed := []string{"PRIV", keyNull, keyNull}
			for _, row := range []struct {
				name, event, expiry string
				want                []string
			}{
				{"conversation file", `payload->>'seed' = 'conversation file'`, `dedupe_key = 'file'`, placed},
				{"session's own", `payload->>'seed' = 'free session'`, `dedupe_key = 'session'`, placed},
				{"file's references", `payload->>'seed' = 'file references'`, `dedupe_key = 'file references'`, placed},
			} {
				if got := readKeys(t, ctx, database.Pool, "events", row.event, eventSubject); !slices.Equal(got, row.want) {
					t.Errorf("after ses_free was %s, the %s event keys %v are %v, want %v", write.name, row.name, eventSubject, got, row.want)
				}
				if got := readKeys(t, ctx, database.Pool, "outbox_role_copy_expiries", row.expiry, expiry); !slices.Equal(got, row.want) {
					t.Errorf("after ses_free was %s, the expiry of a copy of the %s event keys %v are %v, want %v", write.name, row.name, expiry, got, row.want)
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

func TestAnUnstampedEventAndItsCopyDoNotFollowALaterPersonTie(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, latestVersion)
	seedKeyWorld(t, ctx, database)
	keyExec(t, ctx, database.Pool, "write bare session and explicit message events",
		`insert into people (email, member_kind) values ('carol@example.test', 'restricted')`,
		`insert into messages (author, body, target)
			values ('{"kind":"user","id":"alice"}', 'An explicit message', 'session:ses_late')`,
		`insert into events (seq, type, actor, payload, notify)
			values (0, 'user_agent_state.updated', '{"kind":"user","id":"alice"}',
				'{"login":"alice","session_id":"ses_late","seed":"before tie bare"}', false)`,
		`insert into events (seq, type, actor, payload, notify)
			select 0, 'message.created', author, jsonb_build_object('id', id, 'target', target, 'seed', 'before tie explicit'), false
			from messages where body = 'An explicit message'`,
		`insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at)
			select id, 'reviewer', 1, id, payload->>'seed', now(), now()
			from events where payload->>'seed' in ('before tie bare', 'before tie explicit')`)

	bare := []string{keyNull, "session:ses_late", "{session:ses_late}"}
	explicit := []string{keyNull, "person:alice", "{person:alice,session:ses_late}"}
	expiry := []string{"project_key", "owner", "parties"}
	check := func(phase, seed string, want []string) {
		t.Helper()
		if got := readKeys(t, ctx, database.Pool, "events", fmt.Sprintf(`payload->>'seed' = '%s'`, seed), eventSubject); !slices.Equal(got, want) {
			t.Errorf("%s: %s event subject = %v, want %v", phase, seed, got, want)
		}
		if got := readKeys(t, ctx, database.Pool, "outbox_role_copy_expiries", fmt.Sprintf(`dedupe_key = '%s'`, seed), expiry); !slices.Equal(got, want) {
			t.Errorf("%s: %s retained copy subject = %v, want %v", phase, seed, got, want)
		}
	}

	check("before late tie", "before tie bare", bare)
	check("before late tie", "before tie explicit", explicit)
	keyExec(t, ctx, database.Pool, "tie the session to someone not named on either row",
		`insert into session_owners (session_id, login) values ('ses_late', 'carol@example.test')`)
	check("after late tie", "before tie bare", bare)
	check("after late tie", "before tie explicit", explicit)
	keyExec(t, ctx, database.Pool, "write another message event and model rows the release before 3k stored",
		`insert into events (seq, type, actor, payload, notify)
			select 0, 'message.delivery', author, jsonb_build_object('message_id', id, 'target', target, 'seed', 'after tie explicit'), false
			from messages where body = 'An explicit message'`,
		`insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at)
			select id, 'reviewer', 1, id, payload->>'seed', now(), now()
			from events where payload->>'seed' = 'after tie explicit'`,
		`update events set subject_project = null, subject_owner = null, subject_parties = null
			where payload->>'seed' in ('before tie bare', 'before tie explicit')`,
		`update outbox_role_copy_expiries set project_key = null, owner = null, parties = null
			where dedupe_key in ('before tie bare', 'before tie explicit')`)
	check("after a new write with the late tie present", "after tie explicit", explicit)
	keyExec(t, ctx, database.Pool, "record a copy of an unfilled direct message before placement",
		`insert into messages (author, body, target)
			values ('{"kind":"user","id":"alice"}', 'Unfilled message copied before placement', 'session:ses_old_copy')`,
		`insert into events (seq, type, actor, payload, notify)
			select 0, 'message.created', author, jsonb_build_object('id', id, 'target', target, 'seed', 'unfilled event'), false
			from messages where body = 'Unfilled message copied before placement'`,
		`update events set subject_owner = null, subject_parties = null where payload->>'seed' = 'unfilled event'`,
		`insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at)
			select id, 'reviewer', 1, id, 'unfilled event', now(), now()
			from events where payload->>'seed' = 'unfilled event'`)
	if got := readKeys(t, ctx, database.Pool, "outbox_role_copy_expiries", `dedupe_key = 'unfilled event'`, expiry); !slices.Equal(got, []string{keyNull, "person:alice", "{person:alice,session:ses_old_copy}"}) {
		t.Errorf("before placement: legacy event copy fallback = %v, want the explicit message subject", got)
	}
	keyExec(t, ctx, database.Pool, "place the previously unfilled event's target",
		`insert into agent_sessions (id, project_key) values ('ses_old_copy', 'PRIV')`)
	if err := FillKeys(ctx, database, keyTestLog); err != nil {
		t.Fatalf("fill the pre-3k events and copies: %v", err)
	}
	check("after fill", "before tie bare", bare)
	check("after fill", "before tie explicit", explicit)
	check("after filling a message placed after its copy was written", "unfilled event", []string{"PRIV", keyNull, keyNull})
	checkCensusOf(t, ctx, database, "after fill", "events", "outbox_role_copy_expiries")

	keyExec(t, ctx, database.Pool, "place the session and record another retained copy of its earlier message",
		`insert into agent_sessions (id, project_key) values ('ses_late', 'PRIV')`,
		`insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at)
			select id, 'reviewer', 2, id, 'copy after placement', now(), now()
			from events where payload->>'seed' = 'before tie explicit'`)
	placed := []string{"PRIV", keyNull, keyNull}
	check("after placement re-key", "before tie bare", placed)
	check("after placement re-key", "before tie explicit", placed)
	if got := readKeys(t, ctx, database.Pool, "outbox_role_copy_expiries", `dedupe_key = 'copy after placement'`, expiry); !slices.Equal(got, placed) {
		t.Errorf("after placement: new copy of the earlier message event has subject %v, want exact source subject %v", got, placed)
	}
	checkCensusOf(t, ctx, database, "after placement re-key", "events", "outbox_role_copy_expiries")
}

func TestAFileEventAndItsCopyKeepTheFilesExplicitParties(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, latestVersion)
	seedKeyWorld(t, ctx, database)
	keyExec(t, ctx, database.Pool, "store explicit file parties and append an event of the file",
		`insert into artifacts (session_id, slug, name, kind, created_by, parties)
			values ('ses_file', 'proof', 'proof', 'doc', '{"kind":"session","id":"ses_file"}',
				'{person:alice,session:ses_placed}')`,
		`update artifacts set owner = null where session_id = 'ses_file'`,
		`insert into events (artifact_id, seq, type, actor, payload, notify)
			select id, 1, 'artifact.version', created_by, '{"seed":"explicit file"}', false
			from artifacts where session_id = 'ses_file'`,
		`insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at)
			select id, 'reviewer', 1, id, 'explicit file', now(), now()
			from events where payload->>'seed' = 'explicit file'`)
	check := func(phase string, want []string) {
		t.Helper()
		if got := readKeys(t, ctx, database.Pool, "events", `payload->>'seed' = 'explicit file'`, eventSubject); !slices.Equal(got, want) {
			t.Errorf("%s: file event subject = %v, want %v", phase, got, want)
		}
		if got := readKeys(t, ctx, database.Pool, "outbox_role_copy_expiries", `dedupe_key = 'explicit file'`, []string{"project_key", "owner", "parties"}); !slices.Equal(got, want) {
			t.Errorf("%s: file event's copy subject = %v, want %v", phase, got, want)
		}
	}
	unplaced := []string{keyNull, "session:ses_file", "{session:ses_file,person:alice,session:ses_placed}"}
	check("after insert", unplaced)
	keyExec(t, ctx, database.Pool, "tie the session to a different person and leave event and expiry unfilled",
		`insert into session_owners (session_id, login) values ('ses_file', 'carol')`,
		`update events set subject_owner = null, subject_parties = null where payload->>'seed' = 'explicit file'`,
		`update outbox_role_copy_expiries set owner = null, parties = null where dedupe_key = 'explicit file'`)
	if err := FillKeys(ctx, database, keyTestLog); err != nil {
		t.Fatalf("fill the file event and copy: %v", err)
	}
	check("after fill", unplaced)
	keyExec(t, ctx, database.Pool, "place the file's session",
		`insert into agent_sessions (id, project_key) values ('ses_file', 'PRIV')`)
	check("after placement re-key", []string{"PRIV", keyNull, "{person:alice,session:ses_placed}"})
	checkCensusOf(t, ctx, database, "after file placement", "events", "outbox_role_copy_expiries")
}

// whileOpenRuns runs statement on a connection of its own while open, a transaction of the backend
// openPID, is still open, and commits open once statement waits on it or has ended, so statement ran
// its part while open held its rows or locks. It returns statement's error. A statement that does
// not wait ends before open commits, which the caller's assertions then show.
func whileOpenRuns(t *testing.T, ctx context.Context, database *Store, open pgx.Tx, openPID int, what, statement string) error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := database.Pool.Exec(ctx, statement)
		done <- err
	}()
	var result error
	ended := testwait.Until(t, what+" waits on the open transaction, or has ended", func() (bool, bool) {
		select {
		case result = <-done:
			return true, true
		default:
		}
		var waiting int
		if err := database.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname = current_database() and $1 = any(pg_blocking_pids(pid))`, openPID).Scan(&waiting); err != nil {
			t.Fatalf("read the backends the open transaction blocks: %v", err)
		}
		return false, waiting > 0
	})
	if err := open.Commit(ctx); err != nil {
		t.Fatalf("commit the open transaction: %v", err)
	}
	if !ended {
		result = <-done
	}
	return result
}

// beginOpen begins a transaction on a connection of its own and reads its backend's pid.
func beginOpen(t *testing.T, ctx context.Context, database *Store, what string) (pgx.Tx, int) {
	t.Helper()
	open, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin %s: %v", what, err)
	}
	t.Cleanup(func() { open.Rollback(context.Background()) })
	var pid int
	if err := open.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the backend of %s: %v", what, err)
	}
	return open, pid
}

// reKeyWhileTheFillHolds leaves the seeded event seed and an expiry of its copy unkeyed, as rows
// stored before their key migrations are, keys both in an open fill transaction to ses_free's key of
// no project (session:ses_free, with bob), runs rekey while that transaction is open, and wants
// both rows at PRIV once both commit: the re-key must wait on the rows the fill holds and then write
// over the fill's key. A re-key that skipped a row holding no key would pass over both without
// waiting and leave the fill's old key for good.
func reKeyWhileTheFillHolds(t *testing.T, ctx context.Context, database *Store, seed, rekey string) {
	t.Helper()
	event := fmt.Sprintf(`payload->>'seed' = '%s'`, seed)
	keyExec(t, ctx, database.Pool, "expire a copy of the "+seed+" event and leave both unkeyed",
		`insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, settled_at, outcome)
			select id, 'reviewer', 1, 12, 'race', now(), now(), null, null from events where `+event,
		`update events set subject_project = null, subject_owner = null, subject_parties = null where `+event,
		`update outbox_role_copy_expiries set project_key = null, owner = null, parties = null where dedupe_key = 'race'`)
	fill, fillPID := beginOpen(t, ctx, database, "the fill's transaction")
	keyExec(t, ctx, fill, "key the "+seed+" event and its expiry as the fill does, with the session's key of the moment",
		`update events set subject_owner = 'session:ses_free', subject_parties = '{session:ses_free}'
			where subject_project is null and subject_owner is null and `+event,
		`update outbox_role_copy_expiries set owner = 'session:ses_free', parties = '{session:ses_free}'
			where project_key is null and owner is null and dedupe_key = 'race'`)
	if err := whileOpenRuns(t, ctx, database, fill, fillPID, "the re-key", rekey); err != nil {
		t.Fatalf("re-key the %s event to PRIV: %v", seed, err)
	}
	want := []string{"PRIV", keyNull, keyNull}
	if got := readKeys(t, ctx, database.Pool, "events", event, eventSubject); !slices.Equal(got, want) {
		t.Errorf("after the re-key that waited on the fill, the %s event keys %v are %v, want %v", seed, eventSubject, got, want)
	}
	expiry := []string{"project_key", "owner", "parties"}
	if got := readKeys(t, ctx, database.Pool, "outbox_role_copy_expiries", `dedupe_key = 'race'`, expiry); !slices.Equal(got, want) {
		t.Errorf("after the re-key that waited on the fill, the expiry of a copy of the %s event keys %v are %v, want %v", seed, expiry, got, want)
	}
}

// TestADocumentReKeyThatWaitsOnTheFillTakesTheFileEvent: the conversation file's event and an expiry
// of its copy, keyed by an open fill transaction (reKeyWhileTheFillHolds), take PRIV from
// dispatch_rekey_document_events run on a second connection, as a placement's or a move's re-key
// runs it. It calls the helper itself, so no trigger stands between them;
// TestTheEventsOfASessionFollowItsPlacement holds the triggers that call it.
//
// Control: dispatch_rekey_document_events skipping rows that hold no key fails it at the event's
// keys.
func TestADocumentReKeyThatWaitsOnTheFillTakesTheFileEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	seedKeyWorld(t, ctx, database)
	reKeyWhileTheFillHolds(t, ctx, database, "conversation file", `select public.dispatch_rekey_document_events(a.id, 'PRIV', null, null)
		from artifacts a where a.session_id = 'ses_free'`)
}

// TestASessionReKeyThatWaitsOnTheFillTakesTheSessionEvent: ses_free placed in PRIV with no trigger
// firing, its own event ("free session") and an expiry of its copy, keyed by an open fill
// transaction to the key the session had (reKeyWhileTheFillHolds), take PRIV from
// dispatch_rekey_session_subject_events('ses_free') run on a second connection, as placement does.
//
// Control: dispatch_rekey_session_subject_events skipping events that hold no key fails it at the
// event's keys.
func TestASessionReKeyThatWaitsOnTheFillTakesTheSessionEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	seedKeyWorld(t, ctx, database)
	placeWithNoTrigger(t, ctx, database)
	reKeyWhileTheFillHolds(t, ctx, database, "free session", `select public.dispatch_rekey_session_subject_events('ses_free')`)
}

// placeWithNoTrigger places ses_free in PRIV with no trigger firing, so the session's events keep the
// key it had until a test re-keys them itself.
func placeWithNoTrigger(t *testing.T, ctx context.Context, database *Store) {
	t.Helper()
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
}

// TestADocumentReKeyTakesItsReferencesEvents: dispatch_rekey_document_events, run for ses_free's
// conversation file with PRIV, re-keys the file's references.published event ("file references"),
// which names the file in its payload alone, and an expiry of its copy, and leaves PRIV's document's
// references.published event ("references") as it was. It calls the helper itself, so no trigger
// stands between them; TestTheEventsOfASessionFollowItsPlacement holds the triggers that call
// it.
//
// Control: dispatch_rekey_document_events without its re-key of references.published events fails
// it at the file's references event's keys.
func TestADocumentReKeyTakesItsReferencesEvents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	seedKeyWorld(t, ctx, database)
	keyExec(t, ctx, database.Pool, "expire a copy of the file's references event, then re-key the file to PRIV",
		`insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, settled_at, outcome)
			select id, 'reviewer', 1, 16, 'references', now(), now(), null, null from events where payload->>'seed' = 'file references'`,
		`select public.dispatch_rekey_document_events(a.id, 'PRIV', null, null) from artifacts a where a.session_id = 'ses_free'`)
	want := []string{"PRIV", keyNull, keyNull}
	if got := readKeys(t, ctx, database.Pool, "events", `payload->>'seed' = 'file references'`, eventSubject); !slices.Equal(got, want) {
		t.Errorf("after the file's re-key, its references event keys %v are %v, want %v", eventSubject, got, want)
	}
	expiry := []string{"project_key", "owner", "parties"}
	if got := readKeys(t, ctx, database.Pool, "outbox_role_copy_expiries", `dedupe_key = 'references'`, expiry); !slices.Equal(got, want) {
		t.Errorf("after the file's re-key, the expiry of a copy of its references event keys %v are %v, want %v", expiry, got, want)
	}
	if got := readKeys(t, ctx, database.Pool, "events", `payload->>'seed' = 'references'`, eventSubject); !slices.Equal(got, want) {
		t.Errorf("after the file's re-key, PRIV's document's references event keys %v are %v, want %v, as it was", eventSubject, got, want)
	}
}

// A placement and an event inserted beside it on separate connections must leave the event
// with the placement's project in either order. A person tie in either order changes neither
// a session event nor a file event, and the tie writer no longer locks the session.
func TestAnEventKeyedFromASessionSerializesWithPlacementButNotWithATie(t *testing.T) {
	t.Parallel()
	own := `insert into events (seq, type, actor, payload, notify)
		values (0, 'user_agent_state.updated', '{"kind":"user","id":"alice"}', '{"login":"alice","session_id":"ses_free","seed":"race"}', false)`
	file := `insert into events (artifact_id, seq, type, actor, payload, notify)
		select id, 2, 'artifact.version', '{"kind":"session","id":"ses_free"}', '{"seed":"race"}', false
		from artifacts where session_id = 'ses_free'`
	place := `insert into agent_sessions (id, project_key) values ('ses_free', 'PRIV')`
	tie := `insert into session_owners (session_id, login) values ('ses_free', 'carol')`
	placed := []string{"PRIV", keyNull, keyNull}
	unplaced := []string{keyNull, "session:ses_free", "{session:ses_free}"}
	for _, race := range []struct {
		name, first, second string
		want                []string
	}{
		{"own event before placement", own, place, placed},
		{"placement before own event", place, own, placed},
		{"file event before placement", file, place, placed},
		{"placement before file event", place, file, placed},
		{"own event before tie", own, tie, unplaced},
		{"tie before own event", tie, own, unplaced},
		{"file event before tie", file, tie, unplaced},
		{"tie before file event", tie, file, unplaced},
	} {
		t.Run(race.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := openMigratedTestStore(t, latestVersion)
			seedKeyWorld(t, ctx, database)
			first, firstPID := beginOpen(t, ctx, database, "the first write's transaction")
			keyExec(t, ctx, first, "write first", race.first)
			if race.first == tie {
				var unlocked bool
				if err := database.Pool.QueryRow(ctx, `
					select pg_try_advisory_xact_lock_shared(hashtext('dispatch-session-key'), hashtext('ses_free'))
				`).Scan(&unlocked); err != nil {
					t.Fatalf("check whether the open tie holds the session lock: %v", err)
				}
				if !unlocked {
					t.Errorf("writing a late tie locks ses_free against another transaction")
				}
			}
			if err := whileOpenRuns(t, ctx, database, first, firstPID, "the second write", race.second); err != nil {
				t.Fatalf("write second: %v", err)
			}
			if got := readKeys(t, ctx, database.Pool, "events", `payload->>'seed' = 'race'`, eventSubject); !slices.Equal(got, race.want) {
				t.Errorf("%s, the event keys %v are %v, want %v", race.name, eventSubject, got, race.want)
			}
		})
	}
}

// TestAnEventKeyedFromASessionHoldsItsSessionLock: each row whose key derives from ses_free holds
// the session's advisory lock shared in the transaction that writes it (dispatch_lock_event_session),
// read from pg_locks in that transaction: a session's own event, an event of its conversation file,
// a references.published event that names the file, and the expiry of a copy of the file's event.
//
// Control: dispatch_lock_event_session taking no lock for a document's event fails the file, the
// references and the expiry cases.
func TestAnEventKeyedFromASessionHoldsItsSessionLock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, insert string }{
		{"session's own event", `insert into events (seq, type, actor, payload, notify)
			values (0, 'user_agent_state.updated', '{"kind":"user","id":"alice"}', '{"login":"alice","session_id":"ses_free","seed":"lock"}', false)`},
		{"file event", `insert into events (artifact_id, seq, type, actor, payload, notify)
			select id, 2, 'artifact.version', '{"kind":"session","id":"ses_free"}', '{"seed":"lock"}', false
			from artifacts where session_id = 'ses_free'`},
		{"file references event", `insert into events (seq, type, actor, payload, notify)
			select 0, 'references.published', '{"kind":"session","id":"ses_free"}', jsonb_build_object('artifact_id', a.id, 'version', 2, 'seed', 'lock'), false
			from artifacts a where a.session_id = 'ses_free'`},
		{"expiry of a file event's copy", `insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, settled_at, outcome)
			select id, 'reviewer', 1, 17, 'lock', now(), now(), null, null from events where payload->>'seed' = 'conversation file'`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := openMigratedTestStore(t, latestVersion)
			seedKeyWorld(t, ctx, database)
			tx, _ := beginOpen(t, ctx, database, "the write's transaction")
			keyExec(t, ctx, tx, "write the "+row.name, row.insert)
			var held int
			if err := tx.QueryRow(ctx, `select count(*) from pg_locks
				where pid = pg_backend_pid() and locktype = 'advisory' and mode = 'ShareLock' and granted
					and classid::text::bigint = (hashtext('dispatch-session-key')::bigint & 4294967295)
					and objid::text::bigint = (hashtext('ses_free')::bigint & 4294967295)`).Scan(&held); err != nil {
				t.Fatalf("read the locks the write holds: %v", err)
			}
			if held != 1 {
				t.Errorf("writing the %s holds %d shared advisory locks on ses_free, want 1", row.name, held)
			}
		})
	}
}

// TestASessionsReKeyTakesItsOwnEvents: ses_free placed in PRIV with no trigger firing, so its own
// event ("free session", a user_agent_state.updated) and an expiry of its copy still hold the key
// the session had, are re-keyed to PRIV by dispatch_rekey_session_subject_events('ses_free').
// The direct message's event keeps the key it was written with. This calls the helper directly;
// TestTheEventsOfASessionFollowItsPlacement holds the triggers that call it.
//
// Control: dispatch_rekey_session_subject_events without its re-key of the copies' expiries fails it
// at the expiry's keys.
func TestASessionsReKeyTakesItsOwnEvents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	seedKeyWorld(t, ctx, database)
	keyExec(t, ctx, database.Pool, "expire a copy of the session's event",
		`insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, settled_at, outcome)
			select id, 'reviewer', 1, 14, 'own', now(), now(), null, null from events where payload->>'seed' = 'free session'`)
	placeWithNoTrigger(t, ctx, database)
	before := readKeys(t, ctx, database.Pool, "events", `payload->>'seed' = 'free session'`, eventSubject)
	if want := []string{keyNull, "session:ses_free", "{session:ses_free}"}; !slices.Equal(before, want) {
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
	message := []string{keyNull, "person:alice", "{person:alice,session:ses_free}"}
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
	if want := []string{"person:alice", "session:ses_free"}; owner != "person:alice" || !slices.Equal(parties, want) {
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

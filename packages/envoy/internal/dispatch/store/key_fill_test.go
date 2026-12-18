package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// keySeed is how the key tests write one row of a table of keyFills, as that table's writers on
// main write it, over the world seedKeyWorld makes: projects PUB and PRIV, issues PUB-1 and PUB-2
// of PUB and PRIV-1 of PRIV.
type keySeed struct {
	table string
	// keys are the columns the table's key migration adds, and want the value each holds for the
	// seeded row as its text (`keyNull` for null).
	keys []string
	want []string
	// insert writes the row; where selects it; update changes a column that is no key of it, as the
	// table's writers on main change one.
	insert, where, update string
	// children writes, for the row unkeyed, a child of it, as that child's writers on main write
	// one; childWhere selects the child and childWant is its true keys.
	children   []string
	childTable string
	childWhere string
	childWant  []string
}

// keyNull is how a keySeed writes a key it wants null.
const keyNull = "<null>"

// keyTablesWithoutRowKey are the tables of keyFills whose rows the key tests write no seed of, each
// with the reason: their fill places rows rather than keying rows from a parent.
var keyTablesWithoutRowKey = map[string]string{
	"agent_sessions": "a session's own row is placed from the proven project records, and a null project_key is a session of none",
}

// keySeeds are the rows the key tests write, one for each table of keyFills but those of
// keyTablesWithoutRowKey, in an order in which each row's parent is written first.
var keySeeds = []keySeed{
	{
		table: "check_results", keys: []string{"project_key", "target_project_key"}, want: []string{"PUB", "PRIV"},
		insert: `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
				role, commit_sha, verdict, actor)
			select 'PUB-1', 'PRIV-1', a.id, 'seed', 1, 'sha', 'tester', repeat('a', 40), 'pass', '{"kind":"session","id":"ses_tester"}'
			from artifacts a where a.ref_key = 'PRIV-1/verification'`,
		where:  `check_block_id = 'seed'`,
		update: `update check_results set event_seq = 7 where check_block_id = 'seed'`,
		children: []string{
			`delete from check_result_retractions where result_id = (select id from check_results where check_block_id = 'seed')`,
			`insert into check_result_retractions (result_id, reason, actor)
				select id, 'child', '{"kind":"user","id":"alice"}' from check_results where check_block_id = 'seed'`,
		},
		childTable: "check_result_retractions", childWhere: `reason = 'child'`, childWant: []string{"PUB", "PRIV"},
	},
	{
		table: "check_result_retractions", keys: []string{"project_key", "target_project_key"}, want: []string{"PUB", "PRIV"},
		insert: `insert into check_result_retractions (result_id, reason, actor)
			select id, 'seed', '{"kind":"user","id":"alice"}' from check_results where check_block_id = 'seed'`,
		where:  `reason = 'seed'`,
		update: `update check_result_retractions set event_seq = 7 where reason = 'seed'`,
	},
	{
		table: "check_state_serials", keys: []string{"project_key"}, want: []string{"PUB"},
		insert: `insert into check_state_serials (issue_key, serial) values ('PUB-1', 1)`,
		where:  `issue_key = 'PUB-1'`,
		update: `update check_state_serials set serial = serial + 1 where issue_key = 'PUB-1'`,
	},
	{
		table: "check_state_sets", keys: []string{"project_key"}, want: []string{"PUB"},
		insert: `insert into check_state_sets (issue_key, repo, head_sha, event_seq) values ('PUB-1', 'acme/widgets', repeat('a', 40), 1)`,
		where:  `issue_key = 'PUB-1'`,
		update: `update check_state_sets set event_seq = event_seq + 1 where issue_key = 'PUB-1'`,
	},
	{
		table: "check_states", keys: []string{"project_key"}, want: []string{"PUB"},
		insert: `insert into check_states (issue_key, repo, head_sha, check_block_id, check_artifact_id, check_version, state, event_seq)
			values ('PUB-1', 'acme/widgets', repeat('a', 40), 'b1', gen_random_uuid(), 1, 'yes', 1)`,
		where:  `issue_key = 'PUB-1'`,
		update: `update check_states set state = 'no', reason = 'seed' where issue_key = 'PUB-1'`,
	},
	{
		table: "design_gates", keys: []string{"project_key"}, want: []string{"PUB"},
		insert: `insert into design_gates (issue, step, artifact_id) values ('PUB-1', 'spec', 'seed')`,
		where:  `issue = 'PUB-1'`,
		update: `update design_gates set holds = true where issue = 'PUB-1'`,
	},
	{
		table: "embedding_issue_sources", keys: []string{"project_key"}, want: []string{"PUB"},
		insert: `insert into embedding_issue_sources (key, source) values ('PUB-1', 'seed')
			on conflict (key) do update set source = excluded.source`,
		where:  `key = 'PUB-1'`,
		update: `update embedding_issue_sources set source = 'seed again' where key = 'PUB-1'`,
	},
	{
		table: "handoffs", keys: []string{"project_key"}, want: []string{"PUB"},
		insert: `insert into handoffs (issue_key, phase, version, body, author) values ('PUB-1', 'planner', 1, 'seed', '{"kind":"session","id":"ses_planner"}')`,
		where:  `issue_key = 'PUB-1'`,
		update: `update handoffs set check_states_serial = 1 where issue_key = 'PUB-1'`,
	},
	{
		table: "issue_components", keys: []string{"project_key"}, want: []string{"PUB"},
		insert: `insert into issue_components (issue_key, mode, reason) values ('PUB-1', 'explicit', null)
			on conflict (issue_key) do update set mode = excluded.mode, reason = excluded.reason`,
		where:  `issue_key = 'PUB-1'`,
		update: `update issue_components set updated_at = now() where issue_key = 'PUB-1'`,
		// A member, as writeIssueComponents (api/issue_components.go) writes one, with its issue's
		// own project: the child a foreign key from issue_component_members to issue_components'
		// new key column would refuse under an unkeyed parent, which flip slice 2 alone may add.
		children: []string{
			`delete from issue_component_members where issue_key = 'PUB-1'`,
			`insert into issue_component_members (issue_key, project_key, component_id) values ('PUB-1', 'PUB', 'web')`,
		},
		childTable: "issue_component_members", childWhere: `issue_key = 'PUB-1' and component_id = 'web'`, childWant: []string{"PUB"},
	},
	{
		table: "issue_external_links", keys: []string{"project_key"}, want: []string{"PUB"},
		insert: `insert into issue_external_links (issue_key, url, kind) values ('PUB-1', 'https://example.test/seed', 'url')`,
		where:  `url = 'https://example.test/seed'`,
		update: `update issue_external_links set kind = 'url' where url = 'https://example.test/seed'`,
	},
	{
		// main has no update writer of issue_links: writeBlockedBy (api/issue_parent.go) deletes
		// an issue's links and inserts the new set, as the insert here does. The update stands for
		// any update a release could make of a column that is no key, so the test still shows an
		// unkeyed link takes one.
		table: "issue_links", keys: []string{"project_key", "target_project_key"}, want: []string{"PUB", "PRIV"},
		insert: `insert into issue_links (issue_key, kind, target_key) values ('PUB-1', 'blocked_by', 'PRIV-1')`,
		where:  `issue_key = 'PUB-1'`,
		update: `update issue_links set created_at = now() where issue_key = 'PUB-1'`,
	},
	{
		table: "issue_resolved", keys: []string{"project_key"}, want: []string{"PUB"},
		insert: `insert into issue_resolved (issue_key, repo_too_deep) values ('PUB-1', false)
			on conflict (issue_key) do update set repo_too_deep = excluded.repo_too_deep`,
		where:  `issue_key = 'PUB-1'`,
		update: `update issue_resolved set repo_too_deep = not repo_too_deep where issue_key = 'PUB-1'`,
	},
	{
		// daemon_proven true is a pair an older release stored when the daemon's own token wrote
		// it (20261125002856); the current route leaves it false (api/issue_role_holders.go:48-50).
		// The agent_sessions fill reads such stored pairs as a proven record of the session's
		// project, so the seed writes one to give that fill a row to place.
		table: "issue_role_holders", keys: []string{"project_key"}, want: []string{"PUB"},
		insert: `insert into issue_role_holders (issue_key, role, session, daemon_proven) values ('PUB-1', 'implementer', 'ses_holder', true)`,
		where:  `issue_key = 'PUB-1'`,
		update: `update issue_role_holders set recorded_at = now() where issue_key = 'PUB-1'`,
	},
	{
		table: "issue_role_session_holders", keys: []string{"project_key"}, want: []string{"PUB"},
		insert: `insert into issue_role_session_holders (issue_key, role, session) values ('PUB-1', 'reviewer', 'ses_reviewer')`,
		where:  `session = 'ses_reviewer'`,
		update: `update issue_role_session_holders set claim = 'seed' where session = 'ses_reviewer'`,
	},
	{
		table: "issue_sessions", keys: []string{"project_key"}, want: []string{"PUB"},
		insert: `insert into issue_sessions (issue_key, session_id, first_at) values ('PUB-1', 'ses_seed', now())`,
		where:  `session_id = 'ses_seed'`,
		update: `update issue_sessions set first_at = now() where session_id = 'ses_seed'`,
	},
	{
		table: "issue_task_progress_rules", keys: []string{"project_key"}, want: []string{"PUB"},
		insert: `insert into issue_task_progress_rules (issue_key, counted_version, rule) values ('PUB-1', 1, 'seed')
			on conflict (issue_key) do update set rule = excluded.rule`,
		where:  `issue_key = 'PUB-1'`,
		update: `update issue_task_progress_rules set counted_version = counted_version + 1 where issue_key = 'PUB-1'`,
	},
	{
		table: "search_coverage_issues", keys: []string{"project_key"}, want: []string{"PUB"},
		insert: `insert into search_coverage_issues (key, has_text, matched, model, dead, waited_since, inputs)
			values ('PUB-1', false, false, '', false, now(), 'seed') on conflict (key) do update set inputs = excluded.inputs`,
		where:  `key = 'PUB-1'`,
		update: `update search_coverage_issues set waited_since = now() where key = 'PUB-1'`,
	},
	{
		table: "search_text_versions_spec", keys: []string{"project_key"}, want: []string{"PUB"},
		insert: `insert into search_text_versions_spec (id, event_seq, spec_vector, fill_token) values ('PUB-1', 1, 'row', gen_random_uuid())`,
		where:  `id = 'PUB-1'`,
		update: `update search_text_versions_spec set spec_vector_bytes = 1 where id = 'PUB-1'`,
	},
	{
		table: "user_issue_state", keys: []string{"project_key"}, want: []string{"PUB"},
		insert: `insert into user_issue_state (login, issue_key) values ('alice', 'PUB-1')`,
		where:  `issue_key = 'PUB-1'`,
		update: `update user_issue_state set pinned = true where issue_key = 'PUB-1'`,
	},
	{
		table: "write_suggestions", keys: []string{"project_key", "target_project_key"}, want: []string{"PUB", "PRIV"},
		insert: `insert into write_suggestions (source_kind, source_issue_key, source_artifact_id, source_ask_id, actor_kind, actor_id,
				role, rank, suggested_kind, suggested_id, suggested_issue_key)
			values ('issue', 'PUB-1', null, null, 'user', 'alice', 'related', 0, 'issue', 'PRIV-1', 'PRIV-1')`,
		where:  `suggested_id = 'PRIV-1'`,
		update: `update write_suggestions set outcome = 'acted_on', outcome_at = now(), outcome_detail = 'seed' where suggested_id = 'PRIV-1'`,
	},
	{
		table: "word_questions", keys: []string{"owner", "parties"}, want: []string{"person:alice", "{person:alice}"},
		insert: `insert into word_questions (source, text_key, person, written_at, day) values ('define', 'seed-person', 'alice', now(), current_date)`,
		where:  `text_key = 'seed-person'`,
		update: `update word_questions set state = 'failed', attempts = attempts + 1, last_error = 'seed' where text_key = 'seed-person'`,
	},
	{
		table: "events", keys: eventSubject, want: []string{"PUB", keyNull, keyNull},
		insert: `insert into events (issue_key, seq, type, actor, payload, notify)
			values ('PUB-1', 1, 'issue.updated', '{"kind":"user","id":"alice"}', '{"seed":"issue"}', true)`,
		where:  `payload->>'seed' = 'issue'`,
		update: outboxRecordOf(`payload->>'seed' = 'issue'`),
		// The expiry of a kept copy, as the outbox's recordExpiry writes one: the child whose key is
		// its event's subject.
		children: []string{
			`delete from outbox_role_copy_expiries where dedupe_key = 'child'`,
			`insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, settled_at, outcome)
				select id, 'planner', 1, 9, 'child', now(), now(), null, null from events where payload->>'seed' = 'issue'`,
		},
		childTable: "outbox_role_copy_expiries", childWhere: `dedupe_key = 'child'`, childWant: []string{"PUB"},
	},
	{
		table: "events", keys: eventSubject, want: []string{"PRIV", keyNull, keyNull},
		insert: `insert into events (project_key, seq, type, actor, payload, notify)
			values ('PRIV', 1, 'project.access_changed', '{"kind":"user","id":"alice"}', '{"project":"PRIV","change":"visibility","seed":"project"}', true)`,
		where:  `payload->>'seed' = 'project'`,
		update: outboxRecordOf(`payload->>'seed' = 'project'`),
		// The server's record of the access change, as access.recordProjectChanges writes it in the
		// event's own transaction; its primary key is the event's, so it takes the seed's place.
		children: []string{
			`delete from project_access_changes where event_id = (select id from events where payload->>'seed' = 'project')`,
			`insert into project_access_changes (event_id, principal, owner, visibility)
				select e.id, 'child', coalesce(p.owner, ''), p.visibility from events e join projects p on p.key = e.project_key
				where e.payload->>'seed' = 'project'`,
		},
		childTable: "project_access_changes", childWhere: `principal = 'child'`, childWant: []string{"PRIV"},
	},
	eventSeed("project document", `insert into events (artifact_id, seq, type, actor, payload, notify)
		select id, 1, 'artifact.version', '{"kind":"user","id":"alice"}', '{"seed":"project document"}', false
		from artifacts where ref_key = 'PRIV/notes'`,
		"PRIV", keyNull, keyNull),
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

// keyTestLog is a logger that writes nowhere, for the fills these tests run.
var keyTestLog = slog.New(slog.NewTextHandler(io.Discard, nil))

// keyExec runs each of statements on q, failing t with what and the statement on an error.
func keyExec(t *testing.T, ctx context.Context, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, what string, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := q.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v\n%s", what, err, statement)
		}
	}
}

// seedKeyWorld writes the world every key test reads: the projects, the issues and the documents
// the seeds name, a project controller's published session, a session placed in PRIV (ses_placed)
// and one of no project tied to bob (ses_free) with a file of its conversation, alice's direct
// message to ses_free, and each seed's row, through its table's triggers.
func seedKeyWorld(t *testing.T, ctx context.Context, database *Store) {
	t.Helper()
	keyExec(t, ctx, database.Pool, "seed the projects and issues",
		`insert into projects (key, name, default_assignee) values ('PUB', 'Public', 'alice'), ('PRIV', 'Private', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values
			('PUB-1', 'PUB', 1, 'One', '{"kind":"user","id":"alice"}', 'U0001'),
			('PUB-2', 'PUB', 2, 'Two', '{"kind":"user","id":"alice"}', 'U0002'),
			('PRIV-1', 'PRIV', 1, 'Hidden', '{"kind":"user","id":"alice"}', 'U0003')`,
		`insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('PRIV-1', 'PRIV', 'verification', 'verification', 'doc', '{"kind":"user","id":"alice"}')`,
		`insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values (null, 'PRIV', 'notes', 'notes', 'doc', '{"kind":"user","id":"alice"}')`,
		`insert into project_controllers (project_key, session) values ('PRIV', 'ses_controller')`,
		`insert into agent_sessions (id, project_key) values ('ses_placed', 'PRIV')`,
		`insert into session_owners (session_id, login) values ('ses_free', 'bob')`,
		`insert into artifacts (session_id, slug, name, kind, created_by)
			values ('ses_free', 'shot', 'shot.png', 'image', '{"kind":"session","id":"ses_free"}')`,
		`insert into messages (issue_key, author, body, target)
			values (null, '{"kind":"user","id":"alice"}', 'Seed direct message', 'session:ses_free')`)
	for _, seed := range keySeeds {
		keyExec(t, ctx, database.Pool, "seed "+seed.table, seed.insert)
	}
}

// readKeys answers the text of each of keys in the one row of table that where selects, keyNull
// for a null one.
func readKeys(t *testing.T, ctx context.Context, q Queryer, table, where string, keys []string) []string {
	t.Helper()
	columns := make([]string, len(keys))
	for index, key := range keys {
		columns[index] = fmt.Sprintf("coalesce(%s::text, '%s')", key, keyNull)
	}
	values := make([]string, len(keys))
	targets := make([]any, len(keys))
	for index := range values {
		targets[index] = &values[index]
	}
	if err := q.QueryRow(ctx, "select "+strings.Join(columns, ", ")+" from "+table+" where "+where).Scan(targets...); err != nil {
		t.Fatalf("read the keys of the %s row where %s: %v", table, where, err)
	}
	return values
}

// checkSeededKeys fails t for each seed whose row's keys are not the keys it wants, naming the
// table and the row, since a table can have a seed of each kind of its rows (events).
func checkSeededKeys(t *testing.T, ctx context.Context, database *Store, after string) {
	t.Helper()
	for _, seed := range keySeeds {
		if got := readKeys(t, ctx, database.Pool, seed.table, seed.where, seed.keys); !slices.Equal(got, seed.want) {
			t.Errorf("%s: %s's row where %s keys %v are %v, want %v", after, seed.table, seed.where, seed.keys, got, seed.want)
		}
	}
}

// checkCensus fails t for each table of keyFills whose census counts a row, or that holds no row,
// so a census that counts nothing over an empty table is not read as a pass.
func checkCensus(t *testing.T, ctx context.Context, database *Store, after string) {
	t.Helper()
	census, err := KeyCensus(ctx, database.Pool)
	if err != nil {
		t.Fatalf("%s: read the key census: %v", after, err)
	}
	counts, err := TableRowCounts(ctx, database.Pool, KeyFillTables())
	if err != nil {
		t.Fatalf("%s: count the rows of the key fills' tables: %v", after, err)
	}
	for _, row := range census {
		switch {
		case counts[row.Table] == 0 && keyTablesWithoutRowKey[row.Table] == "":
			t.Errorf("%s: %s holds no row, so its census reads nothing", after, row.Table)
		case row.Checked && row.Rows != 0:
			t.Errorf("%s: %s holds %d rows whose key and owner are both null or whose key is not its parent's", after, row.Table, row.Rows)
		}
	}
}

// checkEveryFillHasASeed fails t for each table of keyFills these tests write no row of.
func checkEveryFillHasASeed(t *testing.T) {
	t.Helper()
	seeded := map[string]bool{}
	for _, seed := range keySeeds {
		seeded[seed.table] = true
	}
	for _, table := range KeyFillTables() {
		if _, placed := keyTablesWithoutRowKey[table]; !placed && !seeded[table] {
			t.Errorf("keyFills keys %s, of which the key tests write no row (keySeeds): add its seed", table)
		}
	}
}

// TestEveryKeyIsItsParents: over a world the writers' own statements seed (keySeeds: issues of PUB
// and of PRIV, a row of every table of keyFills, and an event of each kind of subject), every keyed
// row's key is its parent's, each row of no project of word_questions is owned by its person, or by
// the deployment where it has none, each event of no project by its session, its direct message's
// root author or the deployment, and the census of every table of keyFills counts no row. An insert
// naming a wrong project_key is overwritten by the trigger, and an update of the parent column
// derives the key again.
//
// Controls: issue_links' key trigger dropped fails it naming issue_links; dispatch_subject_of_event's
// message.* arm removed fails it naming the direct message's event and its delivery's.
func TestEveryKeyIsItsParents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	checkEveryFillHasASeed(t)
	seedKeyWorld(t, ctx, database)
	checkSeededKeys(t, ctx, database, "after the seed")
	checkCensus(t, ctx, database, "after the seed")

	keyExec(t, ctx, database.Pool, "write rows of word_questions with a project and with neither",
		`insert into word_questions (source, text_key, project, written_at, day) values ('define', 'seed-project', 'PUB', now(), current_date)`,
		`insert into word_questions (source, text_key, written_at, day) values ('define', 'seed-nobody', now(), current_date)`)
	if got, want := readKeys(t, ctx, database.Pool, "word_questions", `text_key = 'seed-project'`, []string{"owner", "parties"}), []string{keyNull, keyNull}; !slices.Equal(got, want) {
		t.Errorf("a word question of project PUB is owned by %v, want no owner %v: its project keys it", got, want)
	}
	if got, want := readKeys(t, ctx, database.Pool, "word_questions", `text_key = 'seed-nobody'`, []string{"owner", "parties"}), []string{"deployment", "{}"}; !slices.Equal(got, want) {
		t.Errorf("a word question of no project and no person is owned by %v, want %v", got, want)
	}

	keyExec(t, ctx, database.Pool, "insert a link naming another project",
		`insert into issue_external_links (issue_key, url, kind, project_key) values ('PUB-1', 'https://example.test/wrong', 'url', 'PRIV')`)
	if got := readKeys(t, ctx, database.Pool, "issue_external_links", `url = 'https://example.test/wrong'`, []string{"project_key"}); !slices.Equal(got, []string{"PUB"}) {
		t.Errorf("an insert of issue_external_links naming project_key PRIV for PUB-1 stored %v, want PUB: the key trigger overwrites what a writer names", got)
	}

	keyExec(t, ctx, database.Pool, "move a serial to PRIV-1", `update check_state_serials set issue_key = 'PRIV-1' where issue_key = 'PUB-1'`)
	if got := readKeys(t, ctx, database.Pool, "check_state_serials", `issue_key = 'PRIV-1'`, []string{"project_key"}); !slices.Equal(got, []string{"PRIV"}) {
		t.Errorf("check_state_serials moved to PRIV-1 holds project_key %v, want PRIV: an update of the parent column derives the key again", got)
	}
}

// unkeySeededRows writes every seeded table's key columns null as the owner with
// session_replication_role = replica, so no trigger fires, as the rows a release before the key
// migrations stored hold no key. Each table's write runs under a savepoint of its own: a table
// whose row cannot be left unkeyed (a check a key migration added would refuse it) fails t naming
// that table, and the other tables are unkeyed still, so the test that called it goes on to read
// them. It answers the tables it unkeyed.
func unkeySeededRows(t *testing.T, ctx context.Context, database *Store) map[string]bool {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the unkeying: %v", err)
	}
	defer tx.Rollback(ctx)
	keyExec(t, ctx, tx, "turn the triggers off", `set local session_replication_role = replica`)
	unkeyed := map[string]bool{}
	for _, seed := range keySeeds {
		assignments := make([]string, len(seed.keys))
		for index, key := range seed.keys {
			assignments[index] = key + " = null"
		}
		keyExec(t, ctx, tx, "take a savepoint", `savepoint unkey`)
		if _, err := tx.Exec(ctx, "update "+seed.table+" set "+strings.Join(assignments, ", ")); err != nil {
			t.Errorf("%s: a row could not be left unkeyed, as a row stored before its key migration is: a check or foreign key a key migration adds refuses it, and would refuse the release before's writes of such a row: %v", seed.table, err)
			keyExec(t, ctx, tx, "roll back to the savepoint", `rollback to savepoint unkey`)
			continue
		}
		keyExec(t, ctx, tx, "release the savepoint", `release savepoint unkey`)
		unkeyed[seed.table] = true
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the unkeying: %v", err)
	}
	return unkeyed
}

// TestTheKeyFillFillsEveryStoredRow: rows the seed wrote, their keys then written null as the
// owner with no trigger firing (unkeySeededRows), are keyed again by FillKeys: every seeded row
// holds the keys its parent gives, the census of every table of keyFills counts no row, every
// fill reads done, and each session the proven project records place in one project holds it. It
// reads every table of keyFills, and fails on one it wrote no row to.
//
// Control: issue_sessions' entry removed from keyFills fails it naming issue_sessions.
func TestTheKeyFillFillsEveryStoredRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	checkEveryFillHasASeed(t)
	seedKeyWorld(t, ctx, database)
	unkeyed := unkeySeededRows(t, ctx, database)
	for _, seed := range keySeeds {
		if !unkeyed[seed.table] {
			continue
		}
		if got := readKeys(t, ctx, database.Pool, seed.table, seed.where, seed.keys); slices.ContainsFunc(got, func(value string) bool { return value != keyNull }) {
			t.Fatalf("%s's seeded row still holds the keys %v after they were written null, so this test would read a key its fill did not write", seed.table, got)
		}
	}
	if len(unkeyed) == 0 {
		t.Fatal("no seeded row could be left unkeyed, so this test reads no fill")
	}

	if err := FillKeys(ctx, database, keyTestLog); err != nil {
		t.Fatalf("FillKeys: %v", err)
	}
	checkSeededKeys(t, ctx, database, "after FillKeys")
	checkCensus(t, ctx, database, "after FillKeys")
	done, err := database.KeyFillsDone(ctx)
	if err != nil {
		t.Fatalf("read whether the key fills are done: %v", err)
	}
	if !done {
		t.Errorf("FillKeys returned, but key_fills does not read every fill done")
	}
	for session, want := range map[string]string{"ses_controller": "PRIV", "ses_holder": "PUB"} {
		if got := readKeys(t, ctx, database.Pool, "agent_sessions", "id = '"+session+"'", []string{"project_key"}); !slices.Equal(got, []string{want}) {
			t.Errorf("agent_sessions holds %s with project %v, want %s, the one project the proven records place it in", session, got, want)
		}
	}
}

// TestTheKeyCensusCountsAnEventKeyedAgainstItsParent: the key census (KeyCensus, which
// `envoy-dispatch key-census` prints) counts each row of events, and of a table keyed from an event,
// whose key is not its parent's or that holds neither key nor owner, written over the seeded world
// as the table owner with no trigger firing: PUB-1's event keyed PRIV, the direct message's event
// with neither, the expiry of PUB-1's event's copy keyed PRIV, and PRIV's access change keyed PUB.
// Before those writes it counts no row of any table, so each count is the rows written, and every
// other table's stays 0.
//
// Control: eventsCensus without its issue arm counts 1 row of events, not 2.
func TestTheKeyCensusCountsAnEventKeyedAgainstItsParent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	seedKeyWorld(t, ctx, database)
	want := map[string]int64{"events": 2, "outbox_role_copy_expiries": 1, "project_access_changes": 1}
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
		`update outbox_role_copy_expiries set project_key = 'PRIV' where dedupe_key = 'seed'`,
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

// TestAnUnfilledRowTakesTheOldWritersUpdates: for each table of keyFills, a row written as the
// release before writes it (keySeeds, triggers fired) whose keys are then written null as the
// owner, as a row stored before the key migration holds them, takes an update of a column that is
// no key, as the table's writers on main run it; and a child of that unkeyed row, written as its
// writers on main write one, is admitted and holds its true keys. The children are a check result's
// retraction and an event's copy expiry and access change, whose keys their key triggers compute
// from the parent's own columns, and an issue's component attachment's member, whose project its
// writer sets. An event's update is the outbox's record of it
// (outboxRecordOf). It fails on any error.
//
// Controls, each on its own fixture: a check added in a key migration fails it naming the table; a
// key trigger that reads the parent's new key columns fails the retraction's, or the expiry's, key
// comparison; and a foreign key from issue_component_members to issue_components' new key column,
// which only a flip slice may add, refuses the member's insert under its unkeyed attachment.
func TestAnUnfilledRowTakesTheOldWritersUpdates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	checkEveryFillHasASeed(t)
	seedKeyWorld(t, ctx, database)
	// Children first: a parent's child step replaces the child row a child table's own step reads.
	for index := len(keySeeds) - 1; index >= 0; index-- {
		seed := keySeeds[index]
		assignments := make([]string, len(seed.keys))
		for column, key := range seed.keys {
			assignments[column] = key + " = null"
		}
		if _, err := database.Pool.Exec(ctx, "update "+seed.table+" set "+strings.Join(assignments, ", ")+" where "+seed.where); err != nil {
			t.Errorf("%s: a row could not be left unkeyed, as a row stored before its key migration is: a check or foreign key a key migration adds refuses it, and would refuse the release before's writes of such a row: %v", seed.table, err)
			continue
		}
		if _, err := database.Pool.Exec(ctx, seed.update); err != nil {
			t.Errorf("%s: the old writers' update of an unkeyed row was refused: %v\n%s", seed.table, err, seed.update)
			continue
		}
		if len(seed.children) == 0 {
			continue
		}
		failed := false
		for _, statement := range seed.children {
			if _, err := database.Pool.Exec(ctx, statement); err != nil {
				t.Errorf("%s: writing a %s child of an unkeyed row was refused: %v\n%s", seed.table, seed.childTable, err, statement)
				failed = true
				break
			}
		}
		if failed {
			continue
		}
		keys := make([]string, len(seed.childWant))
		copy(keys, []string{"project_key", "target_project_key"}[:len(seed.childWant)])
		if got := readKeys(t, ctx, database.Pool, seed.childTable, seed.childWhere, keys); !slices.Equal(got, seed.childWant) {
			t.Errorf("%s: a %s child of an unkeyed row holds the keys %v, want its parent's true keys %v: a key trigger computes a key from the parent's own columns, never from its new key columns",
				seed.table, seed.childTable, got, seed.childWant)
		}
	}
}

// TestASuggestionStoresItsTarget: a suggestion stores its target's project, whatever the source's:
// one on PUB's issue whose target is PRIV's project-level document (role other_project) stores
// target_project_key PRIV, one whose target is an issue of PUB stores PUB, and one whose target
// holds no project (a person) stores null; each stores PUB, its source's project, as its key.
//
// Control: the target arm removed from dispatch_keys_of_write_suggestion fails it on the first row
// (a null where PRIV is due).
func TestASuggestionStoresItsTarget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	seedKeyWorld(t, ctx, database)
	var notes string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where ref_key = 'PRIV/notes'`).Scan(&notes); err != nil {
		t.Fatalf("read PRIV's project document: %v", err)
	}
	for _, row := range []struct {
		name, role, kind, id string
		want                 []string
	}{
		{"PRIV's project document", "other_project", "document", notes, []string{"PUB", "PRIV"}},
		{"an issue of PUB", "related", "issue", "PUB-2", []string{"PUB", "PUB"}},
		{"a person", "related", "person", "alice", []string{"PUB", keyNull}},
	} {
		if _, err := database.Pool.Exec(ctx, `
			insert into write_suggestions (source_kind, source_issue_key, source_artifact_id, source_ask_id, actor_kind, actor_id,
				role, rank, suggested_kind, suggested_id, suggested_issue_key)
			values ('issue', 'PUB-1', null, null, 'user', 'alice', $1, 0, $2, $3, null)`, row.role, row.kind, row.id); err != nil {
			t.Fatalf("suggest %s: %v", row.name, err)
		}
		got := readKeys(t, ctx, database.Pool, "write_suggestions", fmt.Sprintf("suggested_kind = '%s' and suggested_id = '%s'", row.kind, row.id),
			[]string{"project_key", "target_project_key"})
		if !slices.Equal(got, row.want) {
			t.Errorf("a suggestion on PUB-1 whose target is %s stores the keys %v, want %v", row.name, got, row.want)
		}
	}
}

// keyUnmoved are the tables of keySeeds whose key no issue gives, so an issue's move leaves it.
var keyUnmoved = map[string]bool{"word_questions": true}

// TestAnIssueMoveTakesEveryRowItOwns: an issue moved to another project, by an update of
// issues.project_key, takes every row it owns to the new project, in the move's own statement:
// each seeded row of keySeeds keyed PUB, each one PUB-1's, holds MOVE where it held PUB (word_questions,
// which keys by its own project, is keyUnmoved), whether its key a foreign key's `on update cascade`
// holds or its trigger alone (issues_rekey_children, issues_rekey_events); a key of PRIV, which
// did not move, stays PRIV, and an owner stays; and the census of every table of keyFills counts
// no row.
//
// Control: issues_rekey_children dropped fails it naming the tables whose key only their trigger
// holds (issue_sessions among them), and the census counts their rows.
func TestAnIssueMoveTakesEveryRowItOwns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	checkEveryFillHasASeed(t)
	seedKeyWorld(t, ctx, database)
	keyExec(t, ctx, database.Pool, "move PUB-1 to MOVE",
		`insert into projects (key, name, default_assignee) values ('MOVE', 'Moved', 'alice')`,
		`update issues set project_key = 'MOVE' where key = 'PUB-1'`)
	moved := 0
	for _, seed := range keySeeds {
		want := slices.Clone(seed.want)
		if !keyUnmoved[seed.table] {
			for index, value := range want {
				if value == "PUB" {
					want[index] = "MOVE"
				}
			}
		}
		got := readKeys(t, ctx, database.Pool, seed.table, seed.where, seed.keys)
		if !slices.Equal(got, want) {
			t.Errorf("after PUB-1 moved to MOVE, %s's row where %s keys %v are %v, want %v", seed.table, seed.where, seed.keys, got, want)
		}
		if slices.Contains(want, "MOVE") {
			moved++
		}
	}
	if moved == 0 {
		t.Fatal("no seeded row is PUB-1's, so this test reads no move")
	}
	checkCensus(t, ctx, database, "after PUB-1 moved to MOVE")
}

// TestAnIssueMoveLocksEveryTableAKeyTriggerLocksItsIssueFrom: a move takes, before it locks any
// issue row, the ROW EXCLUSIVE lock of every table whose key trigger reads its issue `for key
// share` (issues_move_lock_order, issues_move_lock_order_events), so a writer that holds such a
// table and waits on an issue never meets a move that holds the issue and waits on the table. The
// tables are read from the installed triggers: each `<table>_keys` trigger whose function is a
// dispatch_keys_* function but the unlocked one (search_coverage_issues', which a move must not
// wait on) and word_questions' (which keys by its own column and reads no issue). A zero-row
// update of issues.project_key fires the statement triggers, which take the locks, and the test
// reads them from pg_locks in that transaction. A key trigger added to a table no statement
// trigger locks fails it, naming the table.
//
// Control: issues_move_lock_order dropped, and every table of slice 2k is named.
func TestAnIssueMoveLocksEveryTableAKeyTriggerLocksItsIssueFrom(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	rows, err := database.Pool.Query(ctx, `
		select c.relname::text from pg_catalog.pg_trigger g
		join pg_catalog.pg_class c on c.oid = g.tgrelid
		join pg_catalog.pg_proc p on p.oid = g.tgfoid
		where not g.tgisinternal and c.relnamespace = 'public'::regnamespace
			and g.tgname::text = c.relname::text || '_keys'
			and p.proname like 'dispatch\_keys\_%'
			and p.proname not in ('dispatch_keys_from_issue_unlocked', 'dispatch_keys_of_word_question')
		order by 1`)
	if err != nil {
		t.Fatalf("read the tables whose key trigger locks an issue: %v", err)
	}
	locking, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the tables whose key trigger locks an issue: %v", err)
	}
	if len(locking) == 0 {
		t.Fatal("no key trigger of schema public locks an issue, so this test reads no lock")
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the move: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	keyExec(t, ctx, tx, "move no issue", `update issues set project_key = project_key where false`)
	rows, err = tx.Query(ctx, `
		select c.relname::text from pg_catalog.pg_locks l join pg_catalog.pg_class c on c.oid = l.relation
		where l.pid = pg_backend_pid() and l.mode = 'RowExclusiveLock' and l.granted`)
	if err != nil {
		t.Fatalf("read the move's locks: %v", err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the move's locks: %v", err)
	}
	var missing []string
	for _, table := range locking {
		if !slices.Contains(held, table) {
			missing = append(missing, table)
		}
	}
	if len(missing) > 0 {
		t.Errorf("a move took no ROW EXCLUSIVE lock on %s, whose key trigger locks its issue, before it locked an issue row: lock each in a statement trigger on issues before update of project_key (issues_move_lock_order, issues_move_lock_order_events)",
			strings.Join(missing, ", "))
	}
}

// TestTheIssueSessionsFillAndAnIssueMoveDoNotDeadlock: the release before this one fills
// issue_sessions by taking EXCLUSIVE on the table and then inserting a batch of rows, whose key
// trigger locks each row's issue (`for key share`); a move holds its issue's row and re-keys the
// same table. Taken in that order the two would deadlock, so a move takes the ROW EXCLUSIVE lock of
// every table its re-key writes before it locks any issue row (issues_move_lock_order,
// 20261217063012). This holds the fill's two table locks in one transaction, starts a move in
// another, waits until the move is blocked on the table lock rather than holding an issue row, runs
// the fill's own multi-row batch statement (fillIssueSessionsFirstBatchQuery), commits, and reads
// both ends: no deadlock, and the fill's rows keyed by the issue's new project.
//
// Control: the statement trigger dropped. The move takes the issue row first, the batch's insert
// waits for that row, and Postgres aborts one of the two with 40P01.
func TestTheIssueSessionsFillAndAnIssueMoveDoNotDeadlock(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, latestVersion)
	keyExec(t, ctx, database.Pool, "seed the projects, the issue and its events",
		`insert into projects (key, name, default_assignee) values ('LOCK', 'Locked', 'alice'), ('MOVE', 'Moved', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('LOCK-1', 'LOCK', 1, 'Locked', '{"kind":"user","id":"alice"}', 'U0001')`,
		`insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
			('LOCK-1', 1, 'comment.created', '{"kind":"session","id":"ses_one"}'::jsonb, '{}', false, '2026-10-01T09:00:00Z'),
			('LOCK-1', 2, 'comment.created', '{"kind":"session","id":"ses_two"}'::jsonb, '{}', false, '2026-10-01T09:05:00Z')`,
		`delete from issue_sessions where issue_key = 'LOCK-1'`)

	fill, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the fill's batch: %v", err)
	}
	defer func() { _ = fill.Rollback(context.Background()) }()
	var fillPID int
	if err := fill.QueryRow(ctx, `select pg_backend_pid()`).Scan(&fillPID); err != nil {
		t.Fatalf("read the fill's backend: %v", err)
	}
	// The locks the release before's batch takes, in its own order
	// (store/issue_sessions_fill.go, tryFillIssueSessionsBatch).
	keyExec(t, ctx, fill, "take the fill's table locks",
		`lock table events in access share mode`, `lock table issue_sessions in exclusive mode`)

	moved := make(chan error, 1)
	go func() {
		_, err := database.Pool.Exec(ctx, `update issues set project_key = 'MOVE' where key = 'LOCK-1'`)
		moved <- err
	}()
	received := false
	waitErr := testwait.Until(t, "the move to wait for the fill's table lock, or to finish", func() (error, bool) {
		select {
		case err := <-moved:
			received = true
			return err, true
		default:
		}
		var waiting bool
		err := database.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity a where $1 = any(pg_blocking_pids(a.pid)))`, fillPID).Scan(&waiting)
		return err, err != nil || waiting
	})
	if waitErr != nil {
		t.Fatalf("the move, or the read of what it waits on: %v", waitErr)
	}
	if received {
		t.Fatal("the move finished while the fill held EXCLUSIVE on issue_sessions, so this test read no lock order")
	}

	var written int64
	var lastIssue *string
	var lastSeq *int32
	if err := fill.QueryRow(ctx, fillIssueSessionsFirstBatchQuery, 10).Scan(&written, &lastIssue, &lastSeq); err != nil {
		t.Fatalf("the fill's batch, with a move waiting for its table: %v", err)
	}
	if err := fill.Commit(ctx); err != nil {
		t.Fatalf("commit the fill's batch: %v", err)
	}
	if err := testwait.Receive(t, "the move to finish once the fill commits", moved); err != nil {
		t.Fatalf("the move: %v", err)
	}
	if written != 2 {
		t.Errorf("the fill's batch wrote %d rows, want 2", written)
	}
	for _, session := range []string{"ses_one", "ses_two"} {
		if got := readKeys(t, ctx, database.Pool, "issue_sessions", `issue_key = 'LOCK-1' and session_id = '`+session+`'`, []string{"project_key"}); !slices.Equal(got, []string{"MOVE"}) {
			t.Errorf("the fill's row for %s holds the keys %v, want [MOVE], the project its issue moved to", session, got)
		}
	}
}

// TestAFirstInsertRacingAnIssueMoveTakesTheNewProject: the first row of a table whose key only its
// trigger holds, inserted and held open while another transaction moves its issue to another
// project, commits keyed by the new project. The key trigger reads the issue `for key share`, and
// the move, which updates a column of the unique index issues (key, project_key), takes the issue's
// FOR UPDATE lock, so the move waits for the open insert; once the insert commits, the move's
// re-key (issues_rekey_children) sees the row and re-keys it. It reads embedding_issue_sources,
// whose first insert is the coverage pass's (embedqueue's recordIssueSources), and
// search_text_versions_spec, whose first insert is the keyword fill's (textversions) and which a
// request's past-time search reads (store/text_versions.go).
//
// Control: dispatch_keys_from_issue without `for key share` lets the move run past the open
// insert, which then commits keyed by the old project.
func TestAFirstInsertRacingAnIssueMoveTakesTheNewProject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ table, insert, where string }{
		{"embedding_issue_sources", `insert into embedding_issue_sources (key, source) values ('RACE-1', 'seed')`, `key = 'RACE-1'`},
		{"search_text_versions_spec", `insert into search_text_versions_spec (id, event_seq, spec_vector, fill_token) values ('RACE-1', 1, 'row', gen_random_uuid())`, `id = 'RACE-1'`},
	} {
		t.Run(row.table, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openMigratedTestStore(t, latestVersion)
			keyExec(t, ctx, database.Pool, "seed the projects and the issue",
				`insert into projects (key, name, default_assignee) values ('RACE', 'Raced', 'alice'), ('MOVE', 'Moved', 'alice')`,
				`insert into issues (key, project_key, number, title, created_by, rank) values ('RACE-1', 'RACE', 1, 'Raced', '{"kind":"user","id":"alice"}', 'U0001')`)

			writer, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the writer: %v", err)
			}
			defer func() { _ = writer.Rollback(context.Background()) }()
			var writerPID int
			if err := writer.QueryRow(ctx, `select pg_backend_pid()`).Scan(&writerPID); err != nil {
				t.Fatalf("read the writer's backend: %v", err)
			}
			if _, err := writer.Exec(ctx, row.insert); err != nil {
				t.Fatalf("the writer's first insert: %v", err)
			}

			moved := make(chan error, 1)
			go func() {
				_, err := database.Pool.Exec(ctx, `update issues set project_key = 'MOVE' where key = 'RACE-1'`)
				moved <- err
			}()
			received := false
			moveErr := testwait.Until(t, "the move to finish or to wait on the open insert", func() (error, bool) {
				select {
				case err := <-moved:
					received = true
					return err, true
				default:
				}
				var waiting bool
				err := database.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity a where $1 = any(pg_blocking_pids(a.pid)))`, writerPID).Scan(&waiting)
				return err, err != nil || waiting
			})
			if moveErr != nil {
				t.Fatalf("the move, or the read of what it waits on: %v", moveErr)
			}
			if err := writer.Commit(ctx); err != nil {
				t.Fatalf("commit the writer: %v", err)
			}
			if !received {
				if err := testwait.Receive(t, "the move to finish once the insert commits", moved); err != nil {
					t.Fatalf("the move: %v", err)
				}
			}
			if got := readKeys(t, ctx, database.Pool, row.table, row.where, []string{"project_key"}); !slices.Equal(got, []string{"MOVE"}) {
				t.Errorf("%s's first row, inserted while its issue moved from RACE to MOVE, committed keyed %v, want [MOVE]: the move ran past the open insert", row.table, got)
			}
		})
	}
}

// keyNotifyChannel finds each channel a migration's SQL sends a notification on, by pg_notify of a
// literal or by NOTIFY.
var keyNotifyChannel = regexp.MustCompile(`(?i)pg_notify\(\s*'([a-z0-9_]+)'|\bnotify\s+([a-z0-9_]+)`)

// keyFillTestMarker is the channel TestTheKeyFillChangesNothingElse sends its own marker on after
// the fill, so every notification the fill's commits sent has arrived before it.
const keyFillTestMarker = "key_fill_test_marker"

// TestTheKeyFillChangesNothingElse: FillKeys over a seeded world whose keys are written null
// (unkeySeededRows) leaves every row of every other table, and every column of a filled table but
// its key columns, as it found them, and sends no notification on any channel a migration's SQL
// notifies on. The session holder the seed's role holder mirrors holds a claim, so a mirror that
// fired on the fill's update would reset it.
//
// Control: role_holders_mirror_update's WHEN removed fails it naming issue_role_session_holders and
// the update triggers of the filled tables.
func TestTheKeyFillChangesNothingElse(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	seedKeyWorld(t, ctx, database)
	keyExec(t, ctx, database.Pool, "give the mirrored session holder a claim",
		`update issue_role_session_holders set claim = 'held', works_step = true where session = 'ses_holder'`)
	unkeySeededRows(t, ctx, database)

	keyed := map[string][]string{}
	for _, seed := range keySeeds {
		keyed[seed.table] = seed.keys
	}
	before := snapshotTables(t, ctx, database, keyed)

	channels := map[string]bool{}
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, entry := range entries {
		sql, err := migrationFiles.ReadFile("migrations/" + entry.Name())
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		for _, match := range keyNotifyChannel.FindAllStringSubmatch(string(sql), -1) {
			channels[strings.ToLower(match[1]+match[2])] = true
		}
	}
	if len(channels) == 0 {
		t.Fatal("the migrations name no channel they notify on, so this test listens to nothing")
	}
	listener, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	defer listener.Close(context.Background())
	for _, channel := range append(slices.Sorted(maps.Keys(channels)), keyFillTestMarker) {
		if _, err := listener.Exec(ctx, "listen "+pgx.Identifier{channel}.Sanitize()); err != nil {
			t.Fatalf("listen on %s: %v", channel, err)
		}
	}

	if err := FillKeys(ctx, database, keyTestLog); err != nil {
		t.Fatalf("FillKeys: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, "select pg_notify($1, '')", keyFillTestMarker); err != nil {
		t.Fatalf("send the marker: %v", err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		notification, err := listener.WaitForNotification(waitCtx)
		if err != nil {
			t.Fatalf("wait for the marker after the fill (listening on %d channels): %v", len(channels), err)
		}
		if notification.Channel == keyFillTestMarker {
			break
		}
		t.Errorf("the key fill sent a notification on %s (payload %q)", notification.Channel, notification.Payload)
	}

	after := snapshotTables(t, ctx, database, keyed)
	var changed []string
	for _, table := range slices.Sorted(maps.Keys(before)) {
		if after[table] != before[table] {
			changed = append(changed, table)
		}
	}
	if len(changed) > 0 {
		t.Errorf("the key fill changed rows or non-key columns of %s; the row triggers that fire on an update of the filled tables are %s",
			strings.Join(changed, ", "), strings.Join(updateTriggersOf(t, ctx, database, slices.Sorted(maps.Keys(keyed))), ", "))
	}
}

// snapshotTables answers, for each base table of schema public but key_fills and agent_sessions,
// which the fill writes, a digest of every row with the columns keyed names for it left out.
func snapshotTables(t *testing.T, ctx context.Context, database *Store, keyed map[string][]string) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select c.relname::text from pg_catalog.pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relkind = 'r'
			and c.relname not in ('key_fills', 'agent_sessions')
		order by 1`)
	if err != nil {
		t.Fatalf("list the tables: %v", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the tables: %v", err)
	}
	if len(tables) == 0 {
		t.Fatal("schema public holds no table, so this test compares nothing")
	}
	digests := make(map[string]string, len(tables))
	for _, table := range tables {
		dropped := keyed[table]
		if dropped == nil {
			dropped = []string{}
		}
		var digest string
		if err := database.Pool.QueryRow(ctx, `select coalesce(md5(string_agg(r, E'\n' order by r)), '') from (
				select (to_jsonb(t) - $1::text[])::text as r from `+pgx.Identifier{"public", table}.Sanitize()+` t) s`, dropped).Scan(&digest); err != nil {
			t.Fatalf("digest %s: %v", table, err)
		}
		digests[table] = digest
	}
	return digests
}

// updateTriggersOf answers each row trigger, by table and name, that fires on an update of any of
// tables.
func updateTriggersOf(t *testing.T, ctx context.Context, database *Store, tables []string) []string {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select c.relname || '.' || g.tgname from pg_catalog.pg_trigger g join pg_catalog.pg_class c on c.oid = g.tgrelid
		where not g.tgisinternal and c.relnamespace = 'public'::regnamespace and c.relname = any($1)
			and (g.tgtype & 16) <> 0 and (g.tgtype & 1) <> 0
		order by 1`, tables)
	if err != nil {
		t.Fatalf("read the update triggers: %v", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read the update triggers: %v", err)
	}
	return names
}

package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/poolguard"
)

// keyFill is one table's key fill: the pass that keys the rows stored before the table's key
// migration (`*_rls_key_<table>.up.sql`), whose trigger keys every row written after it.
//
// Fill is one statement that keys the next batch past the cursor from the same parent read the
// table's key trigger makes. It takes $1, the cursor as a JSON array of the keyset's columns (SQL
// null before the first batch), and $2, the batch size; walks the next $2 rows past the cursor by
// the table's primary key, never by offset; updates only stored keys that need filling or repair;
// and answers one row: how many rows it keyed, the last row it took as the next cursor (null where
// it took none, which is the fill done), and notes, each a row it took and could not key.
//
// Census is one statement that counts the rows the census reports for the table (KeyCensus): those
// whose key and owner are both null, or whose key is not its parent's where the table names one
// parent. It is empty for a table whose rows may rightly hold no key, which the census reads for
// its fill's done_at alone.
type keyFill struct {
	Table  string
	Batch  int
	Fill   string
	Census string
	// Lock, if set, takes the child-table lock before the parent-read snapshot of Fill.
	Lock string
}

// keyFillBatch is the batch a fill of a narrow table starts at.
const keyFillBatch = 2000

// eventKeyFillBatch is the batch events' fill starts at, below keyFillBatch: an event's row is
// wider than those of slice 2k's tables and is keyed through dispatch_subject_of_event, and a batch
// holds its rows from the outbox's record of them until it commits. A batch that runs out of time
// halves (keyFill.run).
const eventKeyFillBatch = 500

// keyFillWideBatch is the batch artifact_versions' fill starts at. A version's row carries its
// markdown and its search vector, so a batch of them rewrites more of the heap than a batch of a
// narrow table's rows; an update rewrites the row's main tuple and leaves its TOAST values.
const keyFillWideBatch = 500

// keyFillFloor is the smallest batch a fill halves to after a batch that ran out of time.
const keyFillFloor = 100

// keyFillPause is how long a fill waits before it tries a batch that ran out of time again.
const keyFillPause = time.Second

// keyFillProgressEvery is how often a running fill logs where it has got to.
const keyFillProgressEvery = time.Minute

// keyFillSettings are each batch's own. A writer of a row the batch holds waits at most one batch;
// a batch that waits past lock_timeout for a lock or runs past statement_timeout is tried again at
// half its size; and each fill statement is planned for the values it is given, so the first
// batch's null cursor folds away and a later batch reads the primary key's index from its cursor
// on, which a generic plan could not do for both.
const keyFillSettings = `set local lock_timeout = '500ms'; set local statement_timeout = '5s'; set local plan_cache_mode = force_custom_plan`

// ErrKeyFillsGone is key_fills not being there to read. A database without it is one somebody
// repaired by hand or restored from a dump taken before 20261217062940, which waiting does not
// mend, so the loop that runs FillKeys (api.RunKeyFill) stops on it.
var ErrKeyFillsGone = errors.New("the key fills have no key_fills table to record their places in")

// keyFills is every table a key fill keys, in the order FillKeys fills them. A later key slice
// registers each of its tables here, and the tests over keyFills (TestTheKeyFillFillsEveryStoredRow,
// TestAnUnfilledRowTakesTheOldWritersUpdates, TestTheKeyFillChangesNothingElse) take it in with
// them. A keyset column whose type is not text is written `name::type`, the type its cursor's text
// is read back as.
var keyFills = append([]keyFill{
	keyedFromIssue("check_results", []string{"id::uuid"}, "issue_key", "check_issue_key"),
	{
		Table: "check_result_retractions",
		Batch: keyFillBatch,
		Fill: keysetFill("check_result_retractions", []string{"result_id::uuid"}, nil,
			`project_key = i.project_key, target_project_key = j.project_key`,
			`join public.check_results r on r.id = b.result_id
			join public.issues i on i.key = r.issue_key
			join public.issues j on j.key = r.check_issue_key`,
			`t.project_key is null and t.target_project_key is null`),
		Census: `select count(*) from public.check_result_retractions t
			left join public.check_results r on r.id = t.result_id
			left join public.issues i on i.key = r.issue_key
			left join public.issues j on j.key = r.check_issue_key
			where t.project_key is null or t.target_project_key is null
				or t.project_key is distinct from i.project_key or t.target_project_key is distinct from j.project_key`,
	},
	keyedFromIssue("check_state_serials", []string{"issue_key"}, "issue_key", ""),
	keyedFromIssue("check_state_sets", []string{"issue_key", "repo", "head_sha"}, "issue_key", ""),
	keyedFromIssue("check_states", []string{"issue_key", "repo", "head_sha", "check_block_id"}, "issue_key", ""),
	keyedFromIssue("design_gate_changes", []string{"id::bigint"}, "issue", ""),
	keyedFromIssue("design_gate_publications", []string{"issue"}, "issue", ""),
	keyedFromIssue("design_gates", []string{"issue", "step"}, "issue", ""),
	keyedFromIssue("embedding_issue_sources", []string{"key"}, "key", ""),
	keyedFromIssue("handoffs", []string{"id::uuid"}, "issue_key", ""),
	keyedFromIssue("issue_components", []string{"issue_key"}, "issue_key", ""),
	keyedFromIssue("issue_external_links", []string{"issue_key", "url"}, "issue_key", ""),
	keyedFromIssue("issue_links", []string{"issue_key", "kind", "target_key"}, "issue_key", "target_key"),
	keyedFromIssue("issue_resolved", []string{"issue_key"}, "issue_key", ""),
	keyedFromIssue("issue_role_holders", []string{"issue_key", "role"}, "issue_key", ""),
	keyedFromIssue("issue_role_session_holders", []string{"issue_key", "session"}, "issue_key", ""),
	keyedFromIssue("issue_sessions", []string{"issue_key", "session_id"}, "issue_key", ""),
	keyedFromIssue("issue_task_progress_rules", []string{"issue_key"}, "issue_key", ""),
	stackLendingKeyFill(),
	keyedFromIssue("search_coverage_issues", []string{"key"}, "key", ""),
	keyedFromIssue("search_text_versions_spec", []string{"id", "event_seq::integer"}, "id", ""),
	keyedFromIssue("user_issue_state", []string{"login", "issue_key"}, "issue_key", ""),
	{
		Table: "write_suggestions",
		Batch: keyFillBatch,
		Fill: keysetFill("write_suggestions", []string{"id::uuid"},
			[]string{"source_issue_key", "source_artifact_id", "source_ask_id", "suggested_kind", "suggested_id"},
			`project_key = keys.project_key, target_project_key = keys.target_project_key`,
			`cross join lateral (select public.dispatch_project_of_suggestion_source(
					b.source_issue_key, b.source_artifact_id, b.source_ask_id) as project_key,
				public.dispatch_project_of_item(b.suggested_kind, b.suggested_id) as target_project_key) keys`,
			`t.project_key is null and t.target_project_key is null
				and (keys.project_key is not null or keys.target_project_key is not null)`),
		Census: `select count(*) from public.write_suggestions t
			where t.project_key is null
				or t.project_key is distinct from public.dispatch_project_of_suggestion_source(
					t.source_issue_key, t.source_artifact_id, t.source_ask_id)
				or t.target_project_key is distinct from public.dispatch_project_of_item(t.suggested_kind, t.suggested_id)`,
	},
	{
		Table: "word_questions",
		Batch: keyFillBatch,
		Fill: keysetFill("word_questions", []string{"id::bigint"}, []string{"person"},
			`owner = case when b.person is null then 'deployment' else 'person:' || b.person end,
			parties = case when b.person is null then '{}'::text[] else array['person:' || b.person] end`,
			``,
			`t.project is null and t.owner is null`),
		Census: `select count(*) from public.word_questions t
			where t.project is null
				and t.owner is distinct from case when t.person is null then 'deployment' else 'person:' || t.person end`,
	},
	{
		Table: "agent_sessions",
		Batch: keyFillBatch,
		Fill:  agentSessionsFill,
	},
	{
		Table: "artifacts",
		Batch: keyFillBatch,
		Fill: keysetFill("artifacts", []string{"id::uuid"}, []string{"project_key", "session_id", "parties"},
			`subject_project = d.project_key, owner = d.owner, parties = d.parties`,
			`cross join lateral public.dispatch_document_owner(b.project_key, b.session_id, b.parties) d`,
			`t.subject_project is null and t.owner is null`),
		// A document whose key is not the one its own columns give, or an issue's document filed
		// under a project other than its issue's, which artifacts_issue_project_fkey, added not
		// valid, checks only on a later write.
		Census: `select count(*) from public.artifacts t
			cross join lateral public.dispatch_document_owner(t.project_key, t.session_id, t.parties) d
			where (t.subject_project, t.owner, t.parties) is distinct from (d.project_key, d.owner, d.parties)
				or (t.issue_key is not null
					and t.project_key is distinct from (select i.project_key from public.issues i where i.key = t.issue_key))`,
	},
	keyedFromDocument("artifact_deletions", []string{"artifact_id::uuid"}, keyFillBatch),
	keyedFromDocument("artifact_retirements", []string{"artifact_id::uuid"}, keyFillBatch),
	keyedFromDocument("artifact_reviews", []string{"id::uuid"}, keyFillBatch),
	keyedFromDocument("artifact_version_counts", []string{"artifact_id::uuid"}, keyFillBatch),
	keyedFromDocument("artifact_versions", []string{"id::uuid"}, keyFillWideBatch),
	{
		Table: "block_refs",
		Batch: keyFillBatch,
		Fill: keysetFill("block_refs", []string{"artifact_id::uuid", "block_id", "to_kind", "to_id", "kind"}, nil,
			documentKeySet+`, target_project_key = public.dispatch_project_of_item(b.to_kind, b.to_id)`,
			documentKeyJoin,
			`t.project_key is null and t.owner is null`),
		Census: documentKeyCensus("block_refs") + `
				or t.target_project_key is distinct from public.dispatch_project_of_item(t.to_kind, t.to_id)`,
	},
	keyedFromDocument("decision_keeps", []string{"artifact_id::uuid", "block_id"}, keyFillBatch),
	// doc_ask_block_authors has no primary key; its unique index doc_ask_block_authors_block on
	// (artifact_id, block_id_key(block_id)) makes (artifact_id, block_id) unique, since one block_id
	// has one block_id_key.
	keyedFromDocument("doc_ask_block_authors", []string{"artifact_id::uuid", "block_id"}, keyFillBatch),
	keyedFromDocument("doc_checkpoints", []string{"artifact_id::uuid"}, keyFillBatch),
	keyedFromDocument("doc_closed_edit_sources", []string{"artifact_id::uuid"}, keyFillBatch),
	keyedFromDocument("doc_conditional_edit_queue", []string{"artifact_id::uuid", "process_id::uuid"}, keyFillBatch),
	keyedFromDocument("doc_guarded_ranges", []string{"artifact_id::uuid", "version::bigint", "client::bigint", "clock::bigint"}, keyFillBatch),
	keyedFromDocument("doc_pending_authors", []string{"artifact_id::uuid", "actor_kind", "actor_id", "written_through::bigint"}, keyFillBatch),
	keyedFromDocument("doc_refused_clients", []string{"artifact_id::uuid", "client::bigint"}, keyFillBatch),
	keyedFromDocument("doc_retired_clients", []string{"artifact_id::uuid", "client::bigint"}, keyFillBatch),
	keyedFromDocument("doc_snapshots", []string{"artifact_id::uuid", "name"}, keyFillBatch),
	keyedFromDocument("doc_updates", []string{"artifact_id::uuid", "version::bigint"}, keyFillBatch),
	keyedFromDocument("document_block_texts", []string{"artifact_id::uuid", "block_id", "version::integer"}, keyFillBatch),
	keyedFromDocument("document_block_versions", []string{"artifact_id::uuid"}, keyFillBatch),
	keyedFromDocument("document_blocks", []string{"artifact_id::uuid", "block_id"}, keyFillBatch),
	keyedFromDocument("document_edit_notices", []string{"artifact_id::uuid"}, keyFillBatch),
	keyedFromDocument("document_indexed_versions", []string{"artifact_id::uuid", "version::integer"}, keyFillBatch),
	keyedFromDocument("document_search", []string{"artifact_id::uuid"}, keyFillBatch),
	// The two revision tables have no primary key. A bump (question_document_bump,
	// question_version_bump) writes at most one row of a key in a transaction, under that
	// transaction's xid, so the key and xid make a row unique, and each table's index on them
	// serves the walk.
	keyedFromDocument("question_document_revisions", []string{"artifact_id::uuid", "xid::xid8"}, keyFillBatch),
	keyedFromDocument("question_version_revisions", []string{"artifact_id::uuid", "number::integer", "xid::xid8"}, keyFillBatch),
	keyedFromDocument("reference_excerpt_freshness", []string{"artifact_id::uuid"}, keyFillBatch),
	keyedFromDocument("reference_excerpt_owed", []string{"artifact_id::uuid"}, keyFillBatch),
	keyedFromDocument("user_document_reads", []string{"login", "artifact_id::uuid"}, keyFillBatch),
	keyedFromIssue("event_write_ids", []string{"write_id::uuid"}, "issue_key", ""),
	keyedFromIssue("outbox_role_undelivered_notes", []string{"event_id::bigint", "role"}, "issue_key", ""),
	{
		Table:  "events",
		Batch:  eventKeyFillBatch,
		Fill:   eventsFill,
		Census: eventsCensus,
	},
	{
		Table: "outbox_role_copy_expiries",
		Batch: keyFillBatch,
		// A copy of an unfilled direct-message event can get its fallback key before
		// placement, while the event gets its key after placement. Reconcile that copy
		// now that events' fill is complete. 3k has no placement re-key for direct messages.
		Fill: keysetFill("outbox_role_copy_expiries", []string{"event_id::bigint", "role", "keep_attempt::integer"}, nil,
			`project_key = e.subject_project, owner = e.subject_owner, parties = e.subject_parties`,
			`join public.events e on e.id = b.event_id`,
			`((t.project_key is null and t.owner is null)
				or (e.type like 'message.%' and num_nonnulls(e.project_key, e.issue_key, e.artifact_id) = 0
					and num_nonnulls(e.subject_project, e.subject_owner) = 1
					and (t.project_key, t.owner, t.parties) is distinct from
						(e.subject_project, e.subject_owner, e.subject_parties)))`),
		Census: `select count(*) from public.outbox_role_copy_expiries t
			left join public.events e on e.id = t.event_id
			` + eventParents + `
			where ` + eventSubjectMismatch("t.project_key", "t.owner", "t.parties") + `
				or (t.project_key, t.owner, t.parties) is distinct from (e.subject_project, e.subject_owner, e.subject_parties)`,
	},
	{
		Table: "project_access_changes",
		Batch: keyFillBatch,
		Fill: keysetFill("project_access_changes", []string{"event_id::bigint"}, nil,
			`project_key = s.subject_project`,
			`join public.events e on e.id = b.event_id cross join lateral `+eventSubjectOf("e", eventSubjectPayload("e")),
			`t.project_key is null`),
		Census: `select count(*) from public.project_access_changes t
			left join public.events e on e.id = t.event_id
			where t.project_key is null or t.project_key is distinct from e.project_key`,
	},
	keyedFromItem("asks", []string{"id::uuid"}, "id", "dispatch_ask_owner", "", "project_key"),
	keyedFromItem("comments", []string{"id::uuid"}, "id", "dispatch_comment_owner", "", "project_key"),
	keyedFromItem("definitions", []string{"id::uuid"}, "ask_id, artifact_id", "dispatch_definition_owner", "",
		"project"),
	keyedFromItem("answer_agreements", []string{"login", "answer_event_id::bigint"}, "ask_id, answer_event_id, login", "dispatch_agreement_owner", "", "project_key"),
	keyedFromItem("ask_block_refs", []string{"ask_id::uuid", "block_id", "to_kind", "to_id", "kind"}, "ask_id", "dispatch_ask_owner", "target_project_key", "project_key"),
	keyedFromItem("ask_block_state", []string{"ask_id::uuid"}, "ask_id", "dispatch_ask_owner", "", "project_key"),
	keyedFromItem("ask_block_texts", []string{"ask_id::uuid", "block_id", "revision::integer"}, "ask_id", "dispatch_ask_owner", "", "project_key"),
	keyedFromItem("ask_blocks", []string{"ask_id::uuid", "block_id"}, "ask_id", "dispatch_ask_owner", "", "project_key"),
	keyedFromItem("ask_followers", []string{"ask_id::uuid", "session_id"}, "ask_id", "dispatch_ask_owner", "", "project_key"),
	keyedFromItem("ask_rewrites", []string{"ask_id::uuid"}, "ask_id", "dispatch_ask_owner", "", "project_key"),
	keyedFromItem("user_ask_snooze", []string{"login", "ask_id::uuid"}, "ask_id", "dispatch_ask_owner", "", "project_key"),
	keyedFromItem("comment_block_refs", []string{"comment_id::uuid", "block_id", "to_kind", "to_id", "kind"}, "comment_id", "dispatch_comment_owner", "target_project_key", "project_key"),
	keyedFromItem("comment_block_state", []string{"comment_id::uuid"}, "comment_id", "dispatch_comment_owner", "", "project_key"),
	keyedFromItem("comment_block_texts", []string{"comment_id::uuid", "block_id", "revision::integer"}, "comment_id", "dispatch_comment_owner", "", "project_key"),
	keyedFromItem("comment_blocks", []string{"comment_id::uuid", "block_id"}, "comment_id", "dispatch_comment_owner", "", "project_key"),
	keyedFromItem("comment_deliveries", []string{"comment_id::uuid", "target", "attempt::integer"}, "comment_id", "dispatch_comment_owner", "", "project_key"),
	keyedFromItem("comment_fallback_copies", []string{"comment_id::uuid", "destination"}, "comment_id", "dispatch_comment_owner", "", "project_key"),
	keyedFromItem("comment_mentions", []string{"comment_id::uuid", "target"}, "comment_id", "dispatch_comment_owner", "", "project_key"),
	keyedFromItem("comment_thread_follows", []string{"comment_id::uuid", "session_id"}, "comment_id", "dispatch_comment_owner", "", "project_key"),
	keyedFromEitherItemOwner("comment_watermarks", ""),
	keyedFromEitherItemOwner("comment_list_marks", "comment_id::uuid"),
	keyedFromEitherItemOwner("question_owner_revisions", "xid::xid8"),
	{
		Table: "search_term_queue",
		Batch: keyFillBatch,
		Fill: keysetFill("search_term_queue", []string{"id::bigint"}, []string{"kind", "issue_key", "artifact_id", "item_id"},
			`project_key = k.project_key, owner = k.owner, parties = k.parties`,
			`cross join lateral public.dispatch_search_term_queue_owner(b.kind, b.issue_key, b.artifact_id, b.item_id) k`,
			`t.project_key is null and t.owner is null and num_nonnulls(k.project_key, k.owner) = 1`),
		Census: `select count(*) from public.search_term_queue t
			cross join lateral public.dispatch_search_term_queue_owner(t.kind, t.issue_key, t.artifact_id, t.item_id) k
			where num_nonnulls(t.project_key, t.owner) <> 1
				or (t.project_key, t.owner, t.parties) is distinct from (k.project_key, k.owner, k.parties)`,
	},
}, messageFamilyFills()...)

// agentSessionsFill places each session the proven project records place in exactly one
// project: a project daemon's published sessions (project_controllers.session and
// published_session, which only the daemon's own proven token writes) and the role holders its
// proven token recorded (issue_role_holders with daemon_proven), through their issue's project. Its
// keyset is the session id over those records, not over agent_sessions, whose row a session's
// first proven request writes. A session they place in exactly one project takes it where its row
// holds no project yet, as recordSessionProject sets one once; a session they place in two or more
// keeps none and is named in the batch's notes. Census is empty for this table: a session of no
// project has a row with a null project_key, or none.
const agentSessionsFill = `
	with placed as (
		select c.session as session_id, c.project_key from public.project_controllers c where c.session is not null
		union all
		select c.published_session, c.project_key from public.project_controllers c where c.published_session is not null
		union all
		select h.session, i.project_key from public.issue_role_holders h join public.issues i on i.key = h.issue_key
		where h.daemon_proven
	), batch as materialized (
		select p.session_id as id, array_agg(distinct p.project_key order by p.project_key) as projects
		from placed p
		where $1::jsonb is null or p.session_id > $1::jsonb ->> 0
		group by p.session_id
		order by p.session_id
		limit $2
	), placed_rows as (
		insert into public.agent_sessions as a (id, project_key)
		select b.id, b.projects[1] from batch b where cardinality(b.projects) = 1
		on conflict (id) do update set project_key = excluded.project_key where a.project_key is null
		returning 1
	)
	select (select count(*) from placed_rows),
		(select jsonb_build_array(b.id)::text from batch b order by b.id desc limit 1),
		coalesce((select array_agg('session ' || b.id || ' is placed in ' || array_to_string(b.projects, ', ') order by b.id)
			from batch b where cardinality(b.projects) > 1), '{}'::text[])`

const childEventTypes = `('child.added', 'child.status', 'child.removed')`

// eventSubjectPayload avoids reading TOAST for events whose subject does not use the payload.
func eventSubjectPayload(row string) string {
	return `case when ` + row + `.type in ` + childEventTypes + `
			or num_nonnulls(` + row + `.project_key, ` + row + `.issue_key, ` + row + `.artifact_id) = 0
			then ` + row + `.payload end`
}

// eventSubjectOf computes the subject as the event insert trigger does.
func eventSubjectOf(row, payload string) string {
	return `public.dispatch_subject_of_event(` + row + `.project_key, ` + row + `.issue_key, ` + row + `.artifact_id, ` + row + `.type, ` + payload + `) s`
}

// eventsFill is events' Fill: keysetFill's walk by id, with a batch that carries an event's payload
// only where its subject reads it. The batch reads the owning issue's project once and passes it
// as the fallback project for child events and the subject of ordinary issue events.
// It writes no event whose subject no row gives: an event of an issue or a document that is gone, or of a kind of no owner
// dispatch_subject_of_event does not name, each of which the census counts.
var eventsFill = `
	with batch as materialized (
		select t.id, coalesce(t.project_key, i.project_key) as project_key, t.issue_key, t.artifact_id, t.type,
			` + eventSubjectPayload("t") + ` as payload
		from public.events t
		left join public.issues i on i.key = t.issue_key
		where $1::jsonb is null or t.id > ($1::jsonb ->> 0)::bigint
		order by t.id
		limit $2
	), keyed as (
		update public.events t
		set subject_project = s.subject_project, subject_owner = s.subject_owner,
			subject_parties = case when t.writer_generation is not null and t.writer_person is not null
				then public.dispatch_author_parties(s.subject_parties, t.writer_person) else s.subject_parties end
		from batch b cross join lateral ` + eventSubjectOf("b", "b.payload") + `
		where t.id = b.id and t.subject_project is null and t.subject_owner is null
			and num_nonnulls(s.subject_project, s.subject_owner) > 0
		returning 1
	)
	select (select count(*) from keyed),
		(select jsonb_build_array(b.id)::text from batch b order by b.id desc limit 1),
		'{}'::text[]`

// eventSubjectMismatch is the census's rule for a row keyed by the subject of an event e, its key in
// the column project and its owner and parties in owner and parties, over e's parents as
// eventParents joins them: the row is counted where it holds not exactly one of key and owner, or
// where its key does not match the child, issue, document, session, message, or deployment
// subject. Message events follow the exact stamped message, and each expiry follows its event.
func eventSubjectMismatch(project, owner, parties string) string {
	return `num_nonnulls(` + project + `, ` + owner + `) <> 1
				or case when e.type in ` + childEventTypes + `
					then (` + project + `, ` + owner + `, ` + parties + `) is distinct from (child.subject_project, child.subject_owner, child.subject_parties)
					else (e.project_key is not null and ` + project + ` is distinct from e.project_key)
						or (e.issue_key is not null and ` + project + ` is distinct from i.project_key)
					end
				or (a.id is not null and (` + project + `, ` + owner + `, ` + parties + `) is distinct from
					(a.subject_project, a.owner, ` + eventWriterParties("a.parties") + `))
				or (r.id is not null and (` + project + `, ` + owner + `, ` + parties + `) is distinct from
					(r.subject_project, r.owner, ` + eventWriterParties("r.parties") + `))
				or (s.found and (` + project + `, ` + owner + `, ` + parties + `) is distinct from
					(s.project_key, s.owner, ` + eventWriterParties("s.parties") + `))
				or (m.found and (` + project + `, ` + owner + `, ` + parties + `) is distinct from (m.subject_project, m.subject_owner, m.subject_parties))
				or (num_nonnulls(e.project_key, e.issue_key, e.artifact_id) = 0
					and e.type in ('priority.updated', 'access_group.changed', 'github_repository.invalidated')
					and ` + owner + ` is distinct from 'deployment')`
}

func eventWriterParties(base string) string {
	return `case when e.writer_generation is not null and e.writer_person is not null
		then public.dispatch_author_parties(` + base + `, e.writer_person) else ` + base + ` end`
}

// eventParents joins the event's issue i, document a, payload-named document r, and session key s.
const eventParents = `left join public.issues i on i.key = e.issue_key
			left join lateral (
				select k.subject_project, k.subject_owner, k.subject_parties
				from public.dispatch_subject_of_event(coalesce(e.project_key, i.project_key), e.issue_key,
					e.artifact_id, e.type, e.payload) k
				where e.type in ` + childEventTypes + `
			) child on true
			left join public.artifacts a on a.id = e.artifact_id
			left join public.artifacts r on r.id =
				public.dispatch_document_reference_of_event(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload)
			left join lateral (select true as found, k.project_key, k.owner, k.parties
				from public.dispatch_session_owner(public.dispatch_session_subject_of_event(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload)) k
				where public.dispatch_session_subject_of_event(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload) is not null) s on true
			left join lateral (select true as found, k.*
				from public.messages source cross join lateral
					public.dispatch_subject_of_event(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload) k
				where source.id = public.dispatch_message_event_id(e.type, e.payload)) m on true`

var eventsCensus = `select count(*) from public.events e
			` + eventParents + `
			where ` + eventSubjectMismatch("e.subject_project", "e.subject_owner", "e.subject_parties")

// keyPasses are the one-time passes FillKeys runs after every fill of keyFills, each over a table
// a fill already keys, in this order. A pass is a keyFill named for the pass, not a table: key_fills
// records its cursor and done_at under that name, so it runs once, and it has no census of its
// own, since its table's fill's census counts the rows it mends.
//
// write_suggestions_reread writes each write suggestion's project_key and target_project_key again
// where they differ from what dispatch_project_of_suggestion_source and dispatch_project_of_item
// answer now (plan ledger H94): a row that a document's removal or rename, or a session's
// placement, left stale between 2k's release and 4k's, whose re-reads no trigger before 4k's
// made. Each batch is dispatch_reread_write_suggestions (20261219002220), which takes the batch's
// targets' and sources' locks as a live write takes them and then writes by compare-and-set. Its
// batch, keyPassBatch, bounds the advisory locks one batch holds.
var keyPasses = []keyFill{
	{
		Table: "write_suggestions_reread",
		Batch: keyPassBatch,
		Fill: `select r.written,
			case when r.last_id is null then null else jsonb_build_array(r.last_id)::text end,
			'{}'::text[]
		from public.dispatch_reread_write_suggestions(($1::jsonb ->> 0)::uuid, $2) r`,
	},
	{
		Table: "item_block_refs_reread",
		Batch: keyPassBatch,
		Fill: `select r.written, r.last_key::text, '{}'::text[]
			from public.dispatch_reread_item_block_refs($1::jsonb, $2) r`,
	},
	{
		Table: "item_write_suggestions_reread",
		Batch: keyPassBatch,
		Fill: `select r.written, case when r.last_id is null then null else jsonb_build_array(r.last_id)::text end,
			'{}'::text[] from public.dispatch_reread_item_write_suggestions(($1::jsonb ->> 0)::uuid, $2) r`,
	},
	{
		Table: "message_dependents_reread",
		Batch: keyPassBatch,
		Fill: `select r.written, case when r.last_id is null then null else jsonb_build_array(r.last_id)::text end,
			'{}'::text[] from public.dispatch_fill_message_dependents(($1::jsonb ->> 0)::uuid, $2) r`,
	},
}

// keyPassBatch is the rows one batch of write_suggestions_reread reads. Each row's target and
// source take a shared name lock each and a session lock each for a conversation file, all held
// until the batch commits, so 200 rows hold at most about 800 advisory locks of Postgres's shared
// lock table (max_locks_per_transaction, 64 by default, times max_connections), where a batch of
// keyFillBatch could hold 8,000.
const keyPassBatch = 200

// keyedFromIssue is the fill and the census of a table whose project_key is the project of the
// issue its issueColumn names, and, where targetColumn is not empty, whose target_project_key is
// that of the issue targetColumn names: the parent read dispatch_keys_from_issue makes. keyset is
// the table's primary key as keyFills writes it.
//
// This census counts a missing issue as a fault even when its stored project key is null.
// It is for tables whose cutover expects a live issue. The stack-lending fill below has a
// different contract: the old pass may legitimately leave a row naming a missing issue.
func keyedFromIssue(table string, keyset []string, issueColumn, targetColumn string) keyFill {
	set := `project_key = i.project_key`
	join := `join public.issues i on i.key = b.` + issueColumn
	unfilled := `t.project_key is null`
	census := `select count(*) from public.` + table + ` t
			left join public.issues i on i.key = t.` + issueColumn + `
			where i.key is null or t.project_key is distinct from i.project_key`
	carried := []string{issueColumn}
	if targetColumn != "" {
		set += `, target_project_key = j.project_key`
		join += ` join public.issues j on j.key = b.` + targetColumn
		unfilled += ` and t.target_project_key is null`
		census = `select count(*) from public.` + table + ` t
			left join public.issues i on i.key = t.` + issueColumn + `
			left join public.issues j on j.key = t.` + targetColumn + `
			where i.key is null or j.key is null
				or t.project_key is distinct from i.project_key or t.target_project_key is distinct from j.project_key`
		carried = append(carried, targetColumn)
	}
	return keyFill{
		Table:  table,
		Batch:  keyFillBatch,
		Fill:   keysetFill(table, keyset, carried, set, join, unfilled),
		Census: census,
	}
}

const documentKeySet = `project_key = d.project_key, owner = d.owner, parties = d.parties`

// documentKeyJoin reads each document of a batch's rows once, using its original project and
// session for placement and its stored parties as the only source party evidence. A gone
// document has neither ownership column, so dispatch_document_owner answers deployment.
const documentKeyJoin = `join (select ids.id, k.project_key, k.owner, k.parties
			from (select distinct artifact_id as id from batch) ids
			left join public.artifacts a on a.id = ids.id
			cross join lateral public.dispatch_document_owner(a.project_key, a.session_id, a.parties) k) d on d.id = b.artifact_id`

// documentKeyCensus compares each row of table with its document's stored key, which the
// artifacts census compares with the key the document's own columns give, so the two together read
// every row against its true key. A row whose document is gone, which only the five tables main
// gives no foreign key to artifacts can hold, counts only where it holds no key: its fill and its
// key trigger key it owner deployment.
func documentKeyCensus(table string) string {
	return `select count(*) from public.` + table + ` t
			left join public.artifacts a on a.id = t.artifact_id
			where (t.project_key is null and t.owner is null)
				or (a.id is not null and (t.project_key, t.owner, t.parties) is distinct from (a.subject_project, a.owner, a.parties))`
}

// keyedFromDocument is the fill and the census of a table a document owns. keyset is the table's
// primary key as keyFills writes it, or the columns that make a row unique where it has none.
func keyedFromDocument(table string, keyset []string, batch int) keyFill {
	return keyFill{
		Table:  table,
		Batch:  batch,
		Fill:   keysetFill(table, keyset, []string{"artifact_id"}, documentKeySet, documentKeyJoin, `t.project_key is null and t.owner is null`),
		Census: documentKeyCensus(table),
	}
}

func stackLendingKeyFill() keyFill {
	// Each side is independent. A missing issue's expected key is null; a live issue's
	// expected key is not. Both the repair and census compare those expected values.
	const wrong = `(t.project_key is distinct from i.project_key
		or t.target_project_key is distinct from j.project_key)`
	return keyFill{
		Table: "merge_window_stack_lending",
		Batch: keyFillBatch,
		Fill: keysetFill("merge_window_stack_lending", []string{"repo", "lower_pr::integer", "lender_pr::integer"},
			[]string{"lower_issue", "lender_issue"},
			`project_key = i.project_key, target_project_key = j.project_key`,
			`left join public.issues i on i.key = b.lower_issue
			left join public.issues j on j.key = b.lender_issue`,
			// The pass may replace a row at the same primary key with different issues.
			`t.lower_issue = b.lower_issue and t.lender_issue = b.lender_issue and `+wrong),
		Census: `select count(*) from public.merge_window_stack_lending t
			left join public.issues i on i.key = t.lower_issue
			left join public.issues j on j.key = t.lender_issue
			where ` + wrong,
		// The issue lifecycle trigger takes a conflicting lock before modifying any issue
		// row. Take ours in a separate statement so a wait cannot leave Fill's snapshot old.
		Lock: `lock table public.merge_window_stack_lending in row exclusive mode`,
	}
}

func keyedFromItem(table string, keyset []string, locators, function, targetColumn, projectColumn string) keyFill {
	carried := strings.Split(locators, ", ")
	args := func(row string) string {
		return row + "." + strings.Join(carried, ", "+row+".")
	}
	set := projectColumn + ` = k.project_key, owner = k.owner, parties = k.parties`
	census := `select count(*) from public.` + table + ` t
		left join lateral public.` + function + `(` + args("t") + `) k on true
		where num_nonnulls(t.` + projectColumn + `, t.owner) <> 1
		   or (t.` + projectColumn + `, t.owner, t.parties) is distinct from (k.project_key, k.owner, k.parties)`
	var columns []string
	columns = append(columns, carried...)
	if targetColumn != "" {
		columns = append(columns, "to_kind", "to_id")
		set += `, target_project_key = public.dispatch_project_of_item(b.to_kind, b.to_id)`
		census += ` or t.target_project_key is distinct from public.dispatch_project_of_item(t.to_kind, t.to_id)`
	}
	pending := `t.` + projectColumn + ` is null and t.owner is null`
	if projectColumn == "project" {
		pending = `(t.project, t.owner, t.parties) is distinct from (k.project_key, k.owner, k.parties)
			and (t.project, t.owner, t.parties) is not distinct from (b.project, b.owner, b.parties)`
		columns = append(columns, "project", "owner", "parties")
	}
	return keyFill{
		Table: table, Batch: keyFillBatch,
		Fill: keysetFill(table, keyset, columns, set,
			`cross join lateral public.`+function+`(`+args("b")+`) k`, pending),
		Census: census,
	}
}

// Each owner arm has its own partial index. A tuple comparison across the two nullable
// owner columns would stop advancing as soon as it reached a NULL.
func keyedFromEitherItemOwner(table, suffix string) keyFill {
	batch := func(parent, parentType, arm, gate string) string {
		parentKey := "t." + parent
		parentCursor := "(case when $1::jsonb ->> 0 = '" + arm + "' then $1::jsonb ->> 1 end)::" + parentType
		columns, bounds, carry := parentKey, parentCursor, ""
		if col, typ, ok := strings.Cut(suffix, "::"); ok {
			columns += ", t." + col
			bounds += ", (case when $1::jsonb ->> 0 = '" + arm + "' then $1::jsonb ->> 2 end)::" + typ
			carry = ", t." + col
		}
		if suffix != "" {
			columns, bounds = "("+columns+")", "("+bounds+")"
		}
		return `select t.issue_key, t.artifact_id` + carry + `,
			jsonb_build_array('` + arm + `', ` + parentKey + carry + `)::text as next
			from public.` + table + ` t where ` + gate + ` and ` + parentKey + ` is not null
				and ($1::jsonb ->> 0 is distinct from '` + arm + `' or ` + columns + ` > ` + bounds + `)
			order by ` + parentKey + carry + ` limit $2`
	}
	descending, extraMatch := "", ""
	if col, _, ok := strings.Cut(suffix, "::"); ok {
		descending = ", " + col + " desc"
		extraMatch = ` and t.` + col + ` = b.` + col
	}
	return keyFill{
		Table: table, Batch: keyFillBatch,
		Fill: `with issue_batch as materialized (` +
			batch("issue_key", "text", "issue", `($1::jsonb is null or $1::jsonb ->> 0 = 'issue')`) + `),
			artifact_batch as materialized (` +
			batch("artifact_id", "uuid", "artifact", `not exists (select from issue_batch)`) + `),
			batch as materialized (select * from issue_batch union all select * from artifact_batch),
			keyed as (
				update public.` + table + ` t set project_key = k.project_key, owner = k.owner, parties = k.parties
				from batch b cross join lateral public.dispatch_item_owner(b.issue_key, b.artifact_id) k
				where (t.issue_key = b.issue_key or t.artifact_id = b.artifact_id)` + extraMatch + `
					and t.project_key is null and t.owner is null returning 1
			)
			select (select count(*) from keyed),
				(select next from batch order by issue_key desc, artifact_id desc` + descending + ` limit 1),
				'{}'::text[]`,
		Census: `select count(*) from public.` + table + ` t
			left join lateral public.dispatch_item_owner(t.issue_key, t.artifact_id) k on true
			where num_nonnulls(t.project_key, t.owner) <> 1
				or (t.project_key, t.owner, t.parties) is distinct from (k.project_key, k.owner, k.parties)`,
	}
}

// keysetFill is a Fill over table. Its batch is the next $2 rows past the cursor $1 by keyset,
// carrying the keyset's columns and those of carried (each once) as b.<column>; join reads the
// parent from them; and set keys each row of the batch that unfilled holds, naming the table's row
// as t. It answers no notes.
func keysetFill(table string, keyset, carried []string, set, join, unfilled string) string {
	columns := keysetColumns(keyset)
	keyList := make([]string, len(columns))
	bounds := make([]string, len(columns))
	matches := make([]string, len(columns))
	last := make([]string, len(columns))
	descending := make([]string, len(columns))
	for index, column := range columns {
		bound := fmt.Sprintf(`$1::jsonb ->> %d`, index)
		if _, kind, typed := strings.Cut(keyset[index], "::"); typed {
			bound = fmt.Sprintf(`(%s)::%s`, bound, kind)
		}
		keyList[index] = `t.` + column
		bounds[index] = bound
		matches[index] = `t.` + column + ` = b.` + column
		last[index] = `b.` + column
		descending[index] = `b.` + column + ` desc`
	}
	selected := slices.Clone(keyList)
	for _, column := range carried {
		if !slices.Contains(columns, column) && !slices.Contains(selected, `t.`+column) {
			selected = append(selected, `t.`+column)
		}
	}
	return `
	with batch as materialized (
		select ` + strings.Join(selected, ", ") + `
		from public.` + table + ` t
		where $1::jsonb is null or (` + strings.Join(keyList, ", ") + `) > (` + strings.Join(bounds, ", ") + `)
		order by ` + strings.Join(keyList, ", ") + `
		limit $2
	), keyed as (
		update public.` + table + ` t set ` + set + `
		from batch b ` + join + `
		where ` + strings.Join(matches, " and ") + ` and ` + unfilled + `
		returning 1
	)
	select (select count(*) from keyed),
		(select jsonb_build_array(` + strings.Join(last, ", ") + `)::text from batch b order by ` + strings.Join(descending, ", ") + ` limit 1),
		'{}'::text[]`
}

// keysetColumns is keyset's column names, each without its `::type`.
func keysetColumns(keyset []string) []string {
	columns := make([]string, len(keyset))
	for index, column := range keyset {
		columns[index], _, _ = strings.Cut(column, "::")
	}
	return columns
}

// KeyFillTables is every table a key fill keys, in the order FillKeys fills them.
func KeyFillTables() []string {
	tables := make([]string, len(keyFills))
	for index, fill := range keyFills {
		tables[index] = fill.Table
	}
	return tables
}

// keyFillNames is the name key_fills records each fill of keyFills and each pass of keyPasses
// under, in the order FillKeys runs them.
func keyFillNames() []string {
	names := KeyFillTables()
	for _, pass := range keyPasses {
		names = append(names, pass.Table)
	}
	return names
}

// FillKeys keys the rows each registered table stored before its key migration, table by table in
// the order of keyFills, then runs each one-time pass of keyPasses, and returns once every fill and
// pass reads done in key_fills, or with the first error. The boot runs it in the background under
// the lease key-fill (api.RunKeyFill), which tries again every five minutes until KeyFillsDone; a
// fill already done costs one read of its row and logs nothing.
//
// It first records a row in key_fills for each registered table and pass that has none, so one a
// later release registers starts from the beginning. Each batch is its own transaction
// (keyFill.batch); a batch that runs out of time is tried again at half its size after
// keyFillPause, down to keyFillFloor rows, and one that runs out of time at that size ends the
// pass with its error. Each fill this pass runs logs `dispatch: key fill <table>: <rows> rows,
// cursor <cursor>` every keyFillProgressEvery and `dispatch: key fill <table> done: <rows> rows in
// <duration>` when it finishes, the rows being what every process's batches keyed.
func FillKeys(ctx context.Context, db *Store, log *slog.Logger) error {
	if _, err := db.Pool.Exec(ctx, `insert into key_fills (table_name) select unnest($1::text[]) on conflict (table_name) do nothing`,
		keyFillNames()); err != nil {
		return fmt.Errorf("record the key fills: %w", progressRowGone(ErrKeyFillsGone, err))
	}
	for _, fill := range slices.Concat(keyFills, keyPasses) {
		if err := fill.run(ctx, db, log); err != nil {
			return err
		}
	}
	return nil
}

// keyFillBatchState is what one batch found: more rows past its cursor, the end of the table, or
// a fill another batch had already finished.
type keyFillBatchState int

const (
	keyFillMore keyFillBatchState = iota
	keyFillFinished
	keyFillAlreadyDone
)

// run makes one table's fill, from the cursor key_fills holds to the end of the table.
func (f keyFill) run(ctx context.Context, db *Store, log *slog.Logger) error {
	started := time.Now()
	said := started
	size := f.Batch
	for {
		filled, cursor, state, err := f.batch(ctx, db, size, log)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !keyFillTimedOut(err) || size <= keyFillFloor {
				return err
			}
			size = max(size/2, keyFillFloor)
			log.Warn(fmt.Sprintf("dispatch: key fill %s: a batch ran out of time; trying again at %d rows", f.Table, size),
				"table", f.Table, "batch", size, "error", err)
			if err := clock.Real().Sleep(ctx, keyFillPause); err != nil {
				return err
			}
			continue
		}
		switch state {
		case keyFillAlreadyDone:
			return nil
		case keyFillFinished:
			took := time.Since(started)
			log.Info(fmt.Sprintf("dispatch: key fill %s done: %d rows in %s", f.Table, filled, took.Round(time.Millisecond)),
				"table", f.Table, "rows", filled, "duration", took)
			return nil
		}
		if now := time.Now(); now.Sub(said) >= keyFillProgressEvery {
			said = now
			log.Info(fmt.Sprintf("dispatch: key fill %s: %d rows, cursor %s", f.Table, filled, cursor),
				"table", f.Table, "rows", filled, "cursor", cursor)
		}
	}
}

// batch runs one batch of size rows in a transaction of its own and commits it, answering the rows
// the table's fill has keyed so far, the cursor it moved to, and what it found. It reads the
// table's key_fills row for update, so a second process's batch waits for this one's commit and
// then starts from the cursor it moved.
func (f keyFill) batch(ctx context.Context, db *Store, size int, log *slog.Logger) (int64, string, keyFillBatchState, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return 0, "", keyFillMore, fmt.Errorf("begin a key fill batch of %s: %w", f.Table, err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, keyFillSettings); err != nil {
		return 0, "", keyFillMore, fmt.Errorf("set a key fill batch of %s: %w", f.Table, err)
	}
	var cursor string
	var filled int64
	var doneAt *time.Time
	if err := tx.QueryRow(ctx, `select cursor, filled, done_at from key_fills where table_name = $1 for update`, f.Table).
		Scan(&cursor, &filled, &doneAt); err != nil {
		return 0, "", keyFillMore, fmt.Errorf("take the key fill cursor of %s: %w", f.Table, progressRowGone(ErrKeyFillsGone, err))
	}
	if doneAt != nil {
		if err := tx.Commit(ctx); err != nil {
			return 0, "", keyFillMore, fmt.Errorf("commit a finished key fill of %s: %w", f.Table, err)
		}
		return filled, cursor, keyFillAlreadyDone, nil
	}
	if f.Lock != "" {
		if _, err := tx.Exec(ctx, f.Lock); err != nil {
			return 0, "", keyFillMore, fmt.Errorf("lock the table for a key fill batch of %s: %w", f.Table, err)
		}
	}
	var from any
	if cursor != "" {
		from = cursor
	}
	var keyed int64
	var next *string
	var notes []string
	if err := tx.QueryRow(ctx, f.Fill, from, size).Scan(&keyed, &next, &notes); err != nil {
		return 0, "", keyFillMore, fmt.Errorf("key a batch of %s: %w", f.Table, err)
	}
	if err := tx.QueryRow(ctx, `
		update key_fills set cursor = coalesce($2, cursor), filled = filled + $3,
			done_at = case when $2::text is null then now() end
		where table_name = $1
		returning cursor, filled`, f.Table, next, keyed).Scan(&cursor, &filled); err != nil {
		return 0, "", keyFillMore, fmt.Errorf("move the key fill cursor of %s: %w", f.Table, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, "", keyFillMore, fmt.Errorf("commit a key fill batch of %s: %w", f.Table, err)
	}
	for _, note := range notes {
		log.Warn(fmt.Sprintf("dispatch: key fill %s: %s, so the fill keys it to none", f.Table, note), "table", f.Table)
	}
	if next == nil {
		return filled, cursor, keyFillFinished, nil
	}
	return filled, cursor, keyFillMore, nil
}

// keyFillTimedOut says whether err is a batch that ran out of time: a statement past its
// statement_timeout (57014) or a lock wait past its lock_timeout (55P03).
func keyFillTimedOut(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "57014" || pgErr.Code == "55P03")
}

// KeyFillsDone answers whether every registered fill and pass reads done in key_fills. It reads
// their rows and takes no lock.
func (s *Store) KeyFillsDone(ctx context.Context) (bool, error) {
	var done bool
	if err := s.Pool.QueryRow(ctx, `select count(*) = cardinality($1::text[]) from key_fills where table_name = any($1) and done_at is not null`,
		keyFillNames()).Scan(&done); err != nil {
		return false, fmt.Errorf("read whether the key fills are done: %w", progressRowGone(ErrKeyFillsGone, err))
	}
	return done, nil
}

// KeyCensusRow is one registered table or pass as KeyCensus reads it: Rows, the rows whose key and
// owner are both null or whose key is not its parent's, where Checked says the table has such a
// check (a pass has none); and DoneAt, when its fill or pass finished, nil while it has not.
type KeyCensusRow struct {
	Table   string
	Checked bool
	Rows    int64
	DoneAt  *time.Time
}

// KeyCensus reads, for each table of keyFills, the rows its census counts and its fill's done_at,
// and for each pass of keyPasses its done_at.
// It reads as whichever role q's connection signs in as; `envoy-dispatch key-census` runs it as the
// server's login, which owns every table, so no policy filters what it counts.
func KeyCensus(ctx context.Context, q Queryer) ([]KeyCensusRow, error) {
	rows, err := q.Query(ctx, `select table_name, done_at from key_fills where done_at is not null`)
	if err != nil {
		return nil, fmt.Errorf("read the key fills: %w", progressRowGone(ErrKeyFillsGone, err))
	}
	finished := map[string]time.Time{}
	var table string
	var doneAt time.Time
	if _, err := pgx.ForEachRow(rows, []any{&table, &doneAt}, func() error {
		finished[table] = doneAt
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the key fills: %w", err)
	}
	census := make([]KeyCensusRow, 0, len(keyFills)+len(keyPasses))
	for _, fill := range slices.Concat(keyFills, keyPasses) {
		row := KeyCensusRow{Table: fill.Table, Checked: fill.Census != ""}
		if doneAt, ok := finished[fill.Table]; ok {
			row.DoneAt = &doneAt
		}
		if row.Checked {
			if err := q.QueryRow(ctx, fill.Census).Scan(&row.Rows); err != nil {
				return nil, fmt.Errorf("count the unkeyed rows of %s: %w", fill.Table, err)
			}
		}
		census = append(census, row)
	}
	return census, nil
}

// TableRowCounts answers the row count of each of tables, read in schema public. A name no table
// of schema public holds is an error that names it.
func TableRowCounts(ctx context.Context, q Queryer, tables []string) (map[string]int64, error) {
	counts := make(map[string]int64, len(tables))
	for _, table := range tables {
		var count int64
		if err := q.QueryRow(ctx, "select count(*) from "+pgx.Identifier{"public", table}.Sanitize()).Scan(&count); err != nil {
			return nil, fmt.Errorf("count the rows of %s: %w", table, err)
		}
		counts[table] = count
	}
	return counts, nil
}

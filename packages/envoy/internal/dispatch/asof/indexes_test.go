package asof_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestTheShadowsUseTheirIndexes(t *testing.T) {
	w := openIndexedReads(t)
	cut := mustCut(t, "2026-11-01T01:40:00Z")
	keys := explaintest.NewIndexKeys(w.database.Pool)

	for _, read := range []struct {
		name, statement string
		arguments       []any
		index           string
		whole           bool
	}{
		{
			name: "the issue listing",
			statement: `select i.key, i.status, i.rank from issues i
				where ($1 = '' or i.project_key = $1) and (not $2::boolean or i.closed_at is null)
				order by i.rank asc, i.created_at asc, i.key asc`,
			arguments: []any{"IDX", false},
			index:     "events_issue_state",
		},
		{
			name:      "the open asks",
			statement: `select a.id, a.issue_key, a.question from asks a where a.state = 'open' order by a.created_at, a.id`,
			index:     "events_ask_state",
		},
		{
			name:      "the claim of each issue",
			statement: `select i.key, i.claimed_by from issues i where ($1 = '' or i.project_key = $1) order by i.key`,
			arguments: []any{"IDX"},
			index:     "events_issue_claim",
		},
		{
			name:      "when each issue last changed",
			statement: `select i.key, i.updated_at from issues i where ($1 = '' or i.project_key = $1) order by i.key`,
			arguments: []any{"IDX"},
			index:     "events_issue_activity",
		},
		{
			name:      "the comments of an issue",
			statement: `select c.id, c.body, c.resolved from comments c where c.issue_key = $1 order by c.created_at`,
			arguments: []any{"IDX-7"},
			index:     "events_comment_state",
		},
		{
			name:      "the messages of an issue",
			statement: `select m.id, m.body, m.edited_at from messages m where m.issue_key = $1 order by m.created_at`,
			arguments: []any{"IDX-7"},
			index:     "events_message_state",
		},
		{
			name:      "the followers of an ask",
			statement: `select f.session_id, f.since from ask_followers f where f.ask_id = md5('ask-7')::uuid`,
			index:     "events_ask_follower",
		},
		{
			name:      "the names of an issue's documents",
			statement: `select a.id, a.name from artifacts a where a.issue_key = $1 order by a.slug`,
			arguments: []any{"IDX-7"},
			index:     "events_artifact_renamed",
		},
		{
			name:      "the deleted marks of an issue's documents",
			statement: `select a.id, d.deleted_at, d.deleted_by from artifacts a left join artifact_deletions d on d.artifact_id = a.id where a.issue_key = $1 order by a.slug`,
			arguments: []any{"IDX-7"},
			index:     "events_artifact_deleted",
		},
		{
			name:      "the default assignee of each project",
			statement: `select p.key, p.default_assignee, p.gated_steps from projects p order by p.key`,
			index:     "events_project_setting",
			whole:     true,
		},
		{
			name:      "the bound of an event log's page",
			statement: asof.NewestEventIDStatement,
			index:     "events_created_at",
		},
		{
			name:      "the asks whose wording no record gives, read alone",
			statement: asof.AsksWordingUnknownStatement,
			arguments: []any{[]string{"ask-7"}, cut.Time()},
			index:     "events_ask_state",
		},
		{
			name:      "the historical approval candidates",
			statement: asof.ApprovalAsksNamingDocuments("$1::text[]"),
			arguments: []any{[]string{"00000000-0000-4000-8000-000000000007"}},
			index:     "events_approval_documents",
		},
		{
			name:      "the comment anchors orphaned with no event",
			statement: asof.CommentAnchorsOrphanedNotGivenStatement,
			arguments: []any{[]string{"00000000-0000-4000-8000-000000000007"}, cut.Time()},
			index:     "events_comment_state",
		},
		{
			name:      "the comment anchor blocks pinned with no event",
			statement: asof.CommentAnchorBlocksNotGivenStatement,
			arguments: []any{[]string{"00000000-0000-4000-8000-000000000007"}, cut.Time()},
			index:     "events_comment_state",
		},
		{
			name:      "the ask anchor blocks pinned with no event",
			statement: asof.AskAnchorBlocksNotGivenStatement,
			arguments: []any{[]string{"00000000-0000-4000-8000-000000000007"}, cut.Time()},
			index:     "events_ask_state",
		},
		{
			name:      "the children of an issue",
			statement: `select c.key from issues c where c.parent_key = $1 and c.key in (` + asof.IssuesNamingParent("$1") + `)`,
			arguments: []any{"IDX-1"},
			index:     "events_issue_parent",
		},
		{
			name:      "the issues an issue blocks",
			statement: `select l.issue_key from issue_links l where l.target_key = $1 and l.kind = 'blocked_by' and l.issue_key in (` + asof.IssuesNamingBlocker("$1") + `)`,
			arguments: []any{"IDX-6"},
			index:     "events_issue_blocked_by",
		},
		{
			name:      "the role of an issue's document retired after the cut",
			statement: `select a.id, a.role from artifacts a where a.issue_key = $1`,
			arguments: []any{"IDX-10"},
			index:     explaintest.AnyIndex,
		},
		{
			name:      "the role of a project document retired after the cut",
			statement: `select a.id, a.role from artifacts a where a.id = md5('handbook-1')::uuid`,
			index:     explaintest.AnyIndex,
		},
	} {
		t.Run(read.name, func(t *testing.T) {
			bound, err := asof.Bind(read.statement, cut)
			if err != nil {
				t.Fatalf("Bind(%q): %v", read.statement, err)
			}
			if function, searches := eventKeyFunctions[read.index]; searches {
				plan := planAsRequest(t, w, bound, read.arguments...)
				if !slices.Contains(calledEventKeys(t, plan), function) {
					t.Errorf("%s at a cut does not find its events by %s, which searches %s:\n%s", read.name, function, read.index, plan)
				}
				keys.RequireIndexKeyed(t, plan, "events_pkey", read.name+" at a cut", explaintest.CondRequired)
				return
			}
			plan := planWithoutSequentialScans(t, w, bound, read.arguments...)
			rule := explaintest.CondRequired
			if read.whole {
				rule = explaintest.CondOptional
			}
			keys.RequireIndexKeyed(t, plan, read.index, read.name+" at a cut", rule)
			if read.index == explaintest.AnyIndex && explaintest.SeqScansRelation(t, plan, "events") {
				t.Errorf("%s at a cut scans events whole:\n%s", read.name, plan)
			}
		})
	}

	eventIndexes := indexesOf(t, w, "events")
	for _, retired := range []struct {
		name, document string
		first          time.Time
		owner          string
	}{
		{"an issue's document", "notes-20", when(t, "2026-11-01T00:40:01Z"), "issue_key"},
		{"a project document", "handbook-2", when(t, "2026-11-01T00:31:01Z"), "artifact_id"},
	} {
		name := "the retirement at the cut of " + retired.name + " retired again after it"
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			statement := `select r.last_retired_at, coalesce(r.versions_through::text, 'null') from artifact_retirements r where r.artifact_id = md5($1)::uuid`
			bound, err := asof.Bind(statement, cut)
			if err != nil {
				t.Fatalf("Bind(%q): %v", statement, err)
			}
			var last time.Time
			var mark string
			if err := w.database.Pool.QueryRow(ctx, bound, retired.document).Scan(&last, &mark); err != nil {
				t.Fatalf("read %s at the cut: %v", name, err)
			}
			if !last.Equal(retired.first) || mark != "1" {
				t.Errorf("%s answers last_retired_at %v and versions_through %s, want the first retirement's, %v and 1", name, last, mark, retired.first)
			}
			plan, text := explaintest.AnalyzedPlan(t, ctx, w.database.Pool, bound, retired.document)
			keys.RequireIndexKeyed(t, plan, explaintest.AnyIndex, name, explaintest.CondRequired)
			if _, probed := ownerEventsRead(t, keys, eventIndexes, plan, retired.owner); !probed {
				t.Errorf("%s runs no probe of an index of events keyed by %s:\n%s", name, retired.owner, text)
			}
		})
	}

	for _, long := range []struct{ name, document, owner string }{
		{"an issue's document", "long-notes", "issue_key"},
		{"a project document", "long-handbook", "artifact_id"},
	} {
		name := "the role at the cut of " + long.name + " whose owner holds 500 events after its retirement"
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			statement := `select coalesce(a.role, 'null') from artifacts a where a.id = md5($1)::uuid`
			bound, err := asof.Bind(statement, cut)
			if err != nil {
				t.Fatalf("Bind(%q): %v", statement, err)
			}
			var role string
			if err := w.database.Pool.QueryRow(ctx, bound, long.document).Scan(&role); err != nil {
				t.Fatalf("read %s: %v", name, err)
			}
			if role != "plan" {
				t.Errorf("%s answers %s, want plan, the role its retirement recorded", name, role)
			}
			plan, text := explaintest.AnalyzedPlan(t, ctx, w.database.Pool, bound, long.document)
			keys.RequireIndexKeyed(t, plan, explaintest.AnyIndex, name, explaintest.CondRequired)
			read, probed := ownerEventsRead(t, keys, eventIndexes, plan, long.owner)
			switch {
			case !probed:
				t.Errorf("%s runs no probe of an index of events keyed by %s:\n%s", name, long.owner, text)
			case read > roleReadBound:
				t.Errorf("%s reads %v rows of events through indexes keyed by %s, want at most %d: the read stops at the first retirement:\n%s",
					name, read, long.owner, roleReadBound, text)
			default:
				t.Logf("%s reads %v rows of events through indexes keyed by %s, at most %d", name, read, long.owner, roleReadBound)
			}
		})
	}
}

const roleReadBound = 2

func ownerEventsRead(t *testing.T, keys *explaintest.IndexKeys, eventIndexes map[string]bool, plan json.RawMessage, owner string) (read float64, probed bool) {
	t.Helper()
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Loops > 0 && eventIndexes[node.Index] && keys.FirstKey(t, node.Index) == owner &&
			explaintest.CondNamesFirstKey(node.IndexCond, owner) {
			probed = true
			read += (node.Rows + node.RowsRemovedByFilter) * node.Loops
		}
	}
	return read, probed
}

func TestAReadOfOneItemsEventsGoesThroughItsOwnIndex(t *testing.T) {
	w := openIndexedReads(t)
	for _, statement := range postEditStatistics {
		w.exec(statement)
	}
	const post = "00000000-0000-4000-8000-000000000007"
	const otherAsk = "00000000-0000-4000-8000-000000000008"

	for _, at := range []string{
		"2026-11-01T00:00:31Z", "2026-11-01T00:00:35Z", "2026-11-01T00:01:10Z",
		"2026-11-01T00:03:00Z", "2026-11-01T01:40:00Z", "2026-11-01T03:20:00Z",
	} {
		cut := mustCut(t, at)
		askEvents := asof.AskEventsAtCut("$1::text[]", cut.Literal())
		askEdits := `select e.payload->>'id', e.payload->'previous', e.payload->'edited_by', e.created_at
			from ` + askEvents + `
			where e.type = 'ask.edited' and true
			order by e.payload->>'id', e.id`
		t.Run("at "+at, func(t *testing.T) {
			for _, read := range []struct {
				name, statement string
				arguments       []any
				indexes         []string
			}{
				{
					name:      "the page's read of one comment hit",
					statement: `select coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid) from comments c where c.id = $1`,
					arguments: []any{post},
					indexes:   []string{"events_comment_state"},
				},
				{
					name:      "a comment's body",
					statement: `select c.body from comments c where c.id = $1`,
					arguments: []any{post},
					indexes:   []string{"events_comment_state"},
				},
				{
					name:      "a message's body",
					statement: `select m.body from messages m where m.id = $1`,
					arguments: []any{post},
					indexes:   []string{"events_message_state"},
				},
				{
					name:      "a comment's delivery attempts",
					statement: `select d.target, d.state from comment_deliveries d where d.comment_id = $1`,
					arguments: []any{post},
					indexes:   []string{"events_comment_receipts", "events_comment_state"},
				},
				{
					name:      "a message's delivery attempts",
					statement: `select d.attempt, d.state from message_deliveries d where d.message_id = $1`,
					arguments: []any{post},
					indexes:   []string{"events_message_copy"},
				},
				{
					name:      "the comment bodies no record holds",
					statement: asof.CommentBodiesNotGivenStatement,
					arguments: []any{[]string{post}, cut.Time()},
					indexes:   []string{"events_comment_state"},
				},
				{
					name:      "the comment anchors orphaned with no event",
					statement: asof.CommentAnchorsOrphanedNotGivenStatement,
					arguments: []any{[]string{post}, cut.Time()},
					indexes:   []string{"events_comment_state"},
				},
				{
					name:      "the comment anchor blocks pinned with no event",
					statement: asof.CommentAnchorBlocksNotGivenStatement,
					arguments: []any{[]string{post}, cut.Time()},
					indexes:   []string{"events_comment_state"},
				},
				{
					name:      "a comment's history rows",
					statement: `select ` + asof.CommentHistoryRowsAtCut(cut.Literal()) + ` from comments p where p.id = $1`,
					arguments: []any{post},
					indexes:   []string{"events_comment_state"},
				},
				{
					name:      "a message's history rows",
					statement: `select ` + asof.MessageHistoryRowsAtCut(cut.Literal()) + ` from messages p where p.id = $1`,
					arguments: []any{post},
					indexes:   []string{"events_message_state"},
				},
				{
					name:      "an ask",
					statement: `select a.question, a.state from asks a where a.id = $1`,
					arguments: []any{post},
					indexes:   []string{"events_ask_state"},
				},
				{
					name:      "an ask's hand-back reply",
					statement: `select a.handed_back_reply_id from asks a where a.id = $1`,
					arguments: []any{post},
					indexes:   []string{"events_ask_state", "events_comment_state"},
				},
				{
					name:      "the asks whose wording no record gives",
					statement: asof.AsksWordingUnknownStatement,
					arguments: []any{[]string{post}, cut.Time()},
					indexes:   []string{"events_ask_state"},
				},
				{
					name:      "the ask anchor blocks pinned with no event",
					statement: asof.AskAnchorBlocksNotGivenStatement,
					arguments: []any{[]string{post}, cut.Time()},
					indexes:   []string{"events_ask_state"},
				},
				{
					name:      "an ask's followers",
					statement: `select f.session_id, f.since from ask_followers f where f.ask_id = $1`,
					arguments: []any{post},
					indexes:   []string{"events_ask_state", "events_comment_state", "events_ask_follower"},
				},
				{
					name:      "an ask's edits",
					statement: askEdits,
					arguments: []any{[]string{post}},
					indexes:   []string{"events_ask_state"},
				},
				{
					name:      "the inbox's ask edits",
					statement: askEdits,
					arguments: []any{[]string{post, otherAsk}},
					indexes:   []string{"events_ask_state"},
				},
				{
					name: "an ask's answers",
					statement: `select distinct on (e.payload->>'id', e.payload->'answer'->>'at') e.payload->>'id', e.payload->'answer', e.id
						from ` + askEvents + `
						where e.type = 'ask.answered' and e.actor->>'kind' = 'user'
						  and e.actor->>'id' = e.payload->'answer'->>'user' and true
						order by e.payload->>'id', e.payload->'answer'->>'at', e.id asc`,
					arguments: []any{[]string{post}},
					indexes:   []string{"events_ask_state"},
				},
				{
					name: "the asks' opening events",
					statement: `select e.payload->>'id', min(e.id)
						from ` + askEvents + `
						where e.type in ('ask.opened', 'ask.answered', 'ask.resolved', 'ask.edited')
						group by e.payload->>'id'`,
					arguments: []any{[]string{post, otherAsk}},
					indexes:   []string{"events_ask_state"},
				},
				{
					name: "the copied asks' histories",
					statement: `select e.id, e.payload->>'id', e.type, e.payload
						from ` + askEvents + `
						where e.type in ('ask.opened', 'ask.edited', 'ask.answered', 'ask.resolved')`,
					arguments: []any{[]string{post, otherAsk}},
					indexes:   []string{"events_ask_state"},
				},
				{
					name: "a session's answers' events",
					statement: `with answer_ids as (
						select unnest($1::text[]) as id
					), answer_events as materialized (
						select e.payload->>'id' as id, e.actor, e.payload->'answer' as answer
						from ` + asof.AskEventsAtCut(`array(select id from answer_ids)`, `$2::timestamptz`) + `
						where e.type = 'ask.answered'
					)
					select id, actor, answer from answer_events`,
					arguments: []any{[]string{post, otherAsk}, cut.Time()},
					indexes:   []string{"events_ask_state"},
				},
			} {
				t.Run(read.name, func(t *testing.T) {
					bound, err := asof.Bind(read.statement, cut)
					if err != nil {
						t.Fatalf("Bind(%q): %v", read.statement, err)
					}
					plan := planAsRequest(t, w, bound, read.arguments...)
					requireEventsReadThrough(t, plan, read.name+" at "+at, read.indexes...)
				})
			}
		})
	}
}

var eventKeyFunctions = map[string]string{
	"events_ask_state":          "dispatch_ask_state_event_keys",
	"events_ask_follower":       "dispatch_ask_follower_event_keys",
	"events_approval_documents": "dispatch_approval_document_event_keys",
	"events_comment_state":      "dispatch_comment_state_event_keys",
	"events_comment_receipts":   "dispatch_comment_receipt_event_keys",
	"events_message_copy":       "dispatch_message_copy_event_keys",
	"events_message_state":      "dispatch_message_state_event_keys",
	"events_artifact_renamed":   "dispatch_artifact_renamed_event_keys",
	"events_artifact_deleted":   "dispatch_artifact_deleted_event_keys",
	"events_issue_parent":       "dispatch_issue_parent_event_keys",
	"events_issue_blocked_by":   "dispatch_issue_blocker_event_keys",
}

func calledEventKeys(t testing.TB, plan json.RawMessage) []string {
	t.Helper()
	var called []string
	for _, node := range explaintest.Nodes(t, plan) {
		if strings.HasSuffix(node.FunctionName, "_event_keys") && !slices.Contains(called, node.FunctionName) {
			called = append(called, node.FunctionName)
		}
	}
	return called
}

func requireEventsReadThrough(t testing.TB, plan json.RawMessage, subject string, indexes ...string) {
	t.Helper()
	want := make([]string, len(indexes))
	for index, name := range indexes {
		want[index] = eventKeyFunctions[name]
	}
	called := calledEventKeys(t, plan)
	slices.Sort(want)
	slices.Sort(called)
	if !slices.Equal(called, want) {
		t.Errorf("%s finds its events by %v, want %v:\n%s", subject, called, want, plan)
	}
	requireEventsReadByID(t, plan, subject)
}

func requireEventsReadByID(t testing.TB, plan json.RawMessage, subject string) {
	t.Helper()
	byID := func(scan explaintest.Node) bool {
		return scan.Index == "events_pkey" && explaintest.CondNamesFirstKey(scan.IndexCond, "id")
	}
	reads := 0
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation != "events" || node.Type == "Bitmap Heap Scan" {
			continue
		}
		reads++
		if !byID(node) {
			t.Errorf("%s reads events by %s on `%s`, not by the ids that the function gives:\n%s", subject, node, node.IndexCond, plan)
		}
	}
	for _, scan := range explaintest.BitmapHeapScans(t, plan, "events") {
		reads++
		if len(scan.BitmapIndexScans) == 0 || slices.ContainsFunc(scan.BitmapIndexScans, func(bitmap explaintest.Node) bool { return !byID(bitmap) }) {
			t.Errorf("%s reads events by a bitmap other than of the ids that the function gives:\n%s", subject, plan)
		}
	}
	if reads == 0 {
		t.Errorf("%s reads no events:\n%s", subject, plan)
	}
}

func TestAReadByThePayloadsIDAsARequestIsNotAReadThroughItsFunction(t *testing.T) {
	w := openIndexedReads(t)
	cut := mustCut(t, "2026-11-01T01:40:00Z")
	statement := `select e.id from events e where e.payload->>'id' = any($1::text[]) and e.type in ('ask.opened', 'ask.answered', 'ask.edited',
		'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed') and e.created_at > '-infinity' order by e.id desc limit 1`
	bound, err := asof.Bind(statement, cut)
	if err != nil {
		t.Fatalf("Bind(%q): %v", statement, err)
	}
	keys := explaintest.NewIndexKeys(w.database.Pool)
	ids := []string{"00000000-0000-4000-8000-000000000007"}
	plan := planAsRequest(t, w, bound, ids)
	explaintest.RequireControlFails(t, "the read of an ask's events by its own condition, as a request", "the control",
		"a search by the ask's id from a walk of the log", plan, func(t testing.TB) {
			keys.RequireIndexKeyed(t, plan, "events_ask_state", "the control", explaintest.CondRequired)
		})
	explaintest.RequireControlFails(t, "the same read", "the control", "a read by the function's ids from a walk of the log", plan,
		func(t testing.TB) { requireEventsReadThrough(t, plan, "the control", "events_ask_state") })
}

func TestBindEndsTheReadOfAFunctionAtTheCut(t *testing.T) {
	w := newWorld(t)
	w.exec(`insert into events (seq, type, actor, payload, notify, created_at)
		select 0, 'issue.updated', '{"kind":"user","id":"alice"}', '{"parent":"IDX-1"}', false, at
		from unnest(array['2026-11-01T00:00:00Z', '2026-11-03T00:00:00Z']::timestamptz[]) at`)
	statement := `select (select count(*) from events e where e.id = any(found.ids)), cardinality(found.ids)
		from (select array(select f.id from public.dispatch_issue_parent_event_keys(array['IDX-1'], ` + asof.Through + `) f) as ids) found`
	bound, err := asof.Bind(statement, mustCut(t, "2026-11-02T00:00:00Z"))
	if err != nil {
		t.Fatalf("Bind(%q): %v", statement, err)
	}
	for _, read := range []struct {
		name, statement string
		want            int
	}{
		{"at a cut between the two events", bound, 1},
		{"with no cut", statement, 2},
	} {
		var held, found int
		if err := w.database.Pool.QueryRow(context.Background(), read.statement).Scan(&held, &found); err != nil {
			t.Fatalf("%s: %v", read.name, err)
		}
		if held != read.want || found != read.want {
			t.Errorf("%s: the function finds %d events and the read holds %d, want %d of each", read.name, found, held, read.want)
		}
	}
}

var postEditStatistics = []string{`
	select pg_restore_relation_stats('schemaname', 'public', 'relname', 'events',
	       'relpages', greatest(pg_relation_size('public.events') / current_setting('block_size')::bigint, 1)::integer,
	       'reltuples', 1300000::real, 'relallvisible', 0::integer)`, `
	select pg_restore_relation_stats('schemaname', 'public', 'relname', 'events_post_text_changes',
	       'relpages', greatest(pg_relation_size('public.events_post_text_changes') / current_setting('block_size')::bigint, 2)::integer,
	       'reltuples', 3250::real, 'relallvisible', 0::integer)`, `
	select pg_restore_relation_stats('schemaname', 'public', 'relname', 'events_created_at',
	       'relpages', greatest(pg_relation_size('public.events_created_at') / current_setting('block_size')::bigint, 2)::integer,
	       'reltuples', 1300000::real, 'relallvisible', 0::integer)`, `
	select pg_restore_relation_stats('schemaname', 'public', 'relname', 'events_comment_state',
	       'relpages', greatest(pg_relation_size('public.events_comment_state') / current_setting('block_size')::bigint, 2)::integer,
	       'reltuples', 54730::real, 'relallvisible', 0::integer)`, `
	select pg_restore_relation_stats('schemaname', 'public', 'relname', 'events_message_state',
	       'relpages', greatest(pg_relation_size('public.events_message_state') / current_setting('block_size')::bigint, 2)::integer,
	       'reltuples', 39520::real, 'relallvisible', 0::integer)`, `
	select pg_restore_relation_stats('schemaname', 'public', 'relname', 'events_ask_state',
	       'relpages', greatest(pg_relation_size('public.events_ask_state') / current_setting('block_size')::bigint, 2)::integer,
	       'reltuples', 18200::real, 'relallvisible', 0::integer)`, `
	select pg_restore_relation_stats('schemaname', 'public', 'relname', 'events_ask_follower',
	       'relpages', greatest(pg_relation_size('public.events_ask_follower') / current_setting('block_size')::bigint, 2)::integer,
	       'reltuples', 13000::real, 'relallvisible', 0::integer)`, `
	select pg_restore_attribute_stats('schemaname', 'public', 'relname', 'events', 'attname', 'type', 'inherited', false,
	       'null_frac', 0::real, 'avg_width', 15::integer, 'n_distinct', 120::real,
	       'most_common_vals', '{issue.updated,comment.created,message.created,issue.claimed,issue.created,ask.follower_added,ask.opened,ask.answered,comment.edited,message.edited,comment.deleted}'::text,
	       'most_common_freqs', '{0.05,0.04,0.03,0.02,0.011,0.01,0.008,0.006,0.0018,0.0004,0.0003}'::real[])`,
}

func TestEachEventIndexNamesTheTypesItsShadowReads(t *testing.T) {
	for _, index := range []struct {
		name  string
		types []string
	}{
		{"events_issue_claim", asof.IssueClaimTypes()},
		{"events_issue_state", asof.IssueStateTypes()},
		{"events_issue_parent", asof.IssueStateTypes()},
		{"events_issue_blocked_by", asof.IssueStateTypes()},
		{"events_ask_state", asof.AskStateTypes()},
		{"events_approval_documents", asof.AskStateTypes()},
		{"events_issue_activity", asof.IssueStateTypes()},
		{"events_project_setting", asof.ProjectSettingTypes()},
		{"events_comment_state", asof.CommentStateTypes()},
		{"events_message_state", asof.MessageStateTypes()},
		{"events_comment_receipts", asof.CommentReceiptTypes()},
		{"events_ask_follower", asof.AskFollowerTypes()},
		{"events_artifact_deleted", asof.ArtifactDeletedTypes()},
	} {
		if types := indexedTypes(t, index.name); !slices.Equal(types, index.types) {
			t.Errorf("%s indexes the types %v, want its shadow's %v", index.name, types, index.types)
		}
	}
}

func indexedTypes(t *testing.T, index string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "store", "migrations", "*_"+index+".up.sql"))
	if err != nil || len(files) != 1 {
		t.Fatalf("the migrations of %s: %v, %v; want one file", index, files, err)
	}
	content, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var statement []string
	for _, line := range strings.Split(string(content), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			statement = append(statement, line)
		}
	}
	predicate := regexp.MustCompile(`(?s)\bwhere\s+type\s+(?:not\s+)?in\s+\(([^)]*)\)`).FindStringSubmatch(strings.Join(statement, "\n"))
	if predicate == nil {
		t.Fatalf("%s holds no `where type in (...)`:\n%s", files[0], content)
	}
	var types []string
	for _, literal := range regexp.MustCompile(`'([^']*)'`).FindAllStringSubmatch(predicate[1], -1) {
		types = append(types, literal[1])
	}
	return types
}

func openIndexedReads(t *testing.T) world {
	t.Helper()
	return world{t: t, database: storetest.OpenFilled(t, storetest.Filled{
		Key: "the indexed reads", Fill: func(_ context.Context, database *store.Store) error {
			seedIndexedReads(t, world{t: t, database: database})
			return nil
		},
	})}
}

func seedIndexedReads(t *testing.T, w world) {
	t.Helper()
	w.exec(`insert into projects (key, name, default_assignee, created_at) values ('IDX', 'IDX', 'carol', '2026-11-01T00:00:00Z')`)
	w.exec(`
		insert into issues (key, project_key, number, title, rank, created_by, created_at, updated_at)
		select 'IDX-' || n, 'IDX', n, 'Issue ' || n, lpad(n::text, 4, '0'), '{"kind":"user","id":"alice"}',
			timestamptz '2026-11-01T00:00:00Z' + make_interval(secs => n * 30),
			timestamptz '2026-11-01T00:00:00Z' + make_interval(secs => n * 30)
		from generate_series(1, 400) n`)
	w.exec(`
		insert into asks (id, issue_key, author, question, options, created_at)
		select md5('ask-' || n)::uuid, 'IDX-' || n, '{"kind":"user","id":"alice"}', 'Ship it?', '[]',
			timestamptz '2026-11-01T00:00:00Z' + make_interval(secs => n * 30 + 23)
		from generate_series(1, 400) n`)
	w.exec(`
		insert into messages (id, issue_key, author, body, created_at)
		select md5('message-' || n)::uuid, 'IDX-' || n, '{"kind":"user","id":"alice"}', 'Hello',
			timestamptz '2026-11-01T00:00:00Z' + make_interval(secs => n * 30 + 2)
		from generate_series(1, 400) n`)
	w.exec(`
		insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at)
		select md5('notes-' || n)::uuid, 'IDX-' || n, 'IDX', 'notes', 'notes.md', 'doc', '{"kind":"user","id":"alice"}',
			timestamptz '2026-11-01T00:00:00Z' + make_interval(secs => n * 30 + 1)
		from generate_series(1, 400) n`)
	w.exec(`
		insert into comments (id, issue_key, author, body, created_at)
		select md5('comment-' || n || '-3')::uuid, 'IDX-' || n, '{"kind":"user","id":"alice"}', 'Looks right',
			timestamptz '2026-11-01T00:00:00Z' + make_interval(secs => n * 30 + 3)
		from generate_series(1, 400) n`)
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, w.database.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{
			`alter table comments disable trigger comments_watermark, disable trigger comments_scope_marks`,
			`set local session_replication_role = replica`,
			`insert into comments select copied.*
			from generate_series(1, 400) n
			join comments stamped on stamped.id = md5('comment-' || n || '-3')::uuid
			cross join generate_series(4, 20) s
			cross join lateral jsonb_populate_record(stamped, jsonb_build_object(
				'id', md5('comment-' || n || '-' || s)::uuid,
				'created_at', timestamptz '2026-11-01T00:00:00Z' + make_interval(secs => n * 30 + s))) copied
			order by s, n`,
			`alter table comments enable always trigger comments_watermark, enable always trigger comments_scope_marks`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("copy the comments of each issue: %v", err)
	}
	for first := 1; first <= 25; first += 5 {
		w.exec(`
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select 'IDX-' || n, s,
				case s when 1 then 'issue.created' when 2 then 'message.created' when 21 then 'issue.claimed'
					when 22 then 'issue.updated' when 23 then 'ask.opened' when 24 then 'ask.answered'
					when 25 then 'ask.follower_added' else 'comment.created' end,
				'{"kind":"user","id":"alice"}',
				case when s = 2 then jsonb_build_object('id', md5('message-' || n)::uuid)
					when s between 3 and 20 then jsonb_build_object('id', md5('comment-' || n || '-' || s)::uuid)
					when s = 21 then jsonb_build_object('claim', jsonb_build_object('actor', '{"kind":"user","id":"alice"}'::jsonb, 'at', '2026-11-01T00:00:00Z'))
					when s in (23, 24) then jsonb_build_object('id', md5('ask-' || n)::uuid)
					when s = 25 then jsonb_build_object('ask_id', md5('ask-' || n)::uuid, 'session_id', 'session-' || n)
					when s = 22 and n % 10 = 0 then jsonb_build_object('parent', 'IDX-' || (n / 100 + 1),
						'blocked_by', jsonb_build_array('IDX-' || (n / 100 + 6)))
					else '{}'::jsonb end,
				false,
				timestamptz '2026-11-01T00:00:00Z' + make_interval(secs => n * 30 + s)
			from generate_series(1, 400) n, generate_series($1::int, $2::int) s
			order by s, n`, first, first+4)
	}
	for first := 26; first <= 33; first += 4 {
		w.exec(`
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select 'IDX-' || n, s,
				case when s <= 31 then 'comment.edited' when s = 32 then 'comment.deleted' else 'message.edited' end,
				'{"kind":"user","id":"alice"}',
				case when s <= 32 then jsonb_build_object('id', md5('comment-' || n || '-' || (s - 23))::uuid)
					else jsonb_build_object('id', md5('message-' || n)::uuid) end,
				false,
				timestamptz '2026-11-01T00:00:00Z' + make_interval(secs => n * 30 + s)
			from generate_series(1, 400) n, generate_series($1::int, $2::int) s
			order by s, n`, first, first+3)
	}
	w.exec(`
		insert into artifacts (id, project_key, slug, name, kind, created_by, created_at)
		select md5('handbook-' || n)::uuid, 'IDX', 'handbook-' || n, 'handbook-' || n || '.md', 'doc', '{"kind":"user","id":"alice"}',
			timestamptz '2026-11-01T00:00:00Z' + make_interval(secs => n * 30 + 1)
		from generate_series(1, 4) n`)
	w.exec(`
		with planned as (
			select a.id, a.issue_key, a.ref_key, a.name, t.twice,
				a.created_at + case when t.twice then interval '30 minutes' else interval '3 hours 30 minutes' end as retired_at,
				a.created_at + interval '3 hours 30 minutes' as last_retired_at,
				case when t.twice then 2 else 0 end as mark
			from artifacts a
			cross join lateral (select a.id in (md5('notes-20')::uuid, md5('handbook-2')::uuid) as twice) t
			where a.issue_key is null or split_part(a.issue_key, '-', 2)::int % 10 = 0),
		retired as (
			insert into artifact_retirements (artifact_id, retired_at, last_retired_at, versions_through)
			select id, retired_at, last_retired_at, mark from planned)
		insert into events (issue_key, artifact_id, seq, type, actor, payload, notify, created_at)
		select p.issue_key, case when p.issue_key is null then p.id end,
			case when p.issue_key is null then 0 else 33 end + retirement.n,
			'document.retired', '{"kind":"user","id":"alice"}',
			jsonb_build_object('artifact_id', p.id, 'ref_key', p.ref_key, 'name', p.name, 'role', '', 'reason', 'Folded into the spec.',
				'versions_through', retirement.mark),
			false, retirement.at
		from planned p
		cross join lateral (
			select 1 as n, p.retired_at as at, 1 as mark where p.twice
			union all
			select case when p.twice then 2 else 1 end, p.last_retired_at, p.mark
		) retirement`)
	seedLongHistory(t, w)
	w.exec(`update issues set last_seq = (select max(e.seq) from events e where e.issue_key = issues.key)`)
	w.exec(`update artifacts set last_seq = (select max(e.seq) from events e where e.artifact_id = artifacts.id) where issue_key is null`)
	if err := testdb.ExecSetupMaintenance(context.Background(), w.database.Pool, `vacuum analyze events, issues, asks, comments, messages, artifacts, artifact_retirements`); err != nil {
		t.Fatalf("seed (vacuum analyze events, issues, asks, comments, messages, artifacts, artifact_retirements): %v", err)
	}
}

func seedLongHistory(t *testing.T, w world) {
	t.Helper()
	w.exec(`
		insert into issues (key, project_key, number, title, rank, created_by, created_at, updated_at)
		values ('IDX-401', 'IDX', 401, 'A long history', '0401', '{"kind":"user","id":"alice"}',
			'2026-11-01T00:30:00Z', '2026-11-01T00:30:00Z')`)
	w.exec(`
		insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at)
		values (md5('long-notes')::uuid, 'IDX-401', 'IDX', 'plan', 'plan.md', 'doc', '{"kind":"user","id":"alice"}', '2026-11-01T00:30:00Z'),
			(md5('long-handbook')::uuid, null, 'IDX', 'long-handbook', 'long-handbook.md', 'doc', '{"kind":"user","id":"alice"}', '2026-11-01T00:30:00Z')`)
	w.exec(`
		insert into artifact_retirements (artifact_id, retired_at, last_retired_at)
		values (md5('long-notes')::uuid, '2026-11-01T02:00:00Z', '2026-11-01T02:00:00Z'),
			(md5('long-handbook')::uuid, '2026-11-01T02:00:00Z', '2026-11-01T02:00:00Z')`)
	w.exec(`
		insert into events (issue_key, artifact_id, seq, type, actor, payload, notify, created_at)
		select a.issue_key, case when a.issue_key is null then a.id end, s,
			case when s = 1 then (case when owned.issue then 'issue.created' else 'artifact.created' end)
				when s = 2 then 'document.retired'
				when owned.issue then 'comment.created' else 'artifact.version' end,
			'{"kind":"user","id":"alice"}',
			case when s = 2 then jsonb_build_object('artifact_id', a.id, 'ref_key', a.ref_key, 'name', a.name, 'role', 'plan',
					'reason', 'Folded into the spec.', 'versions_through', 0)
				else jsonb_build_object('artifact_id', a.id) end,
			false,
			timestamptz '2026-11-01T00:30:00Z' + case when s = 1 then interval '0' else interval '90 minutes' + make_interval(secs => s - 2) end
		from artifacts a
		cross join lateral (select a.issue_key is not null as issue) owned
		cross join generate_series(1, 502) s
		where a.id in (md5('long-notes')::uuid, md5('long-handbook')::uuid)`)
}

func planWithoutSequentialScans(t *testing.T, w world, statement string, arguments ...any) json.RawMessage {
	t.Helper()
	ctx := context.Background()
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the plan's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "set local enable_seqscan = off"); err != nil {
		t.Fatalf("disable sequential scans: %v", err)
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+statement, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain %q: %v", statement, err)
	}
	return explaintest.OnePlan(t, raw)
}

func planAsRequest(t *testing.T, w world, statement string, arguments ...any) json.RawMessage {
	t.Helper()
	return explainAsRequest(t, w, "format json", statement, arguments...)
}

func explainAsRequest(t *testing.T, w world, options, statement string, arguments ...any) json.RawMessage {
	t.Helper()
	ctx := context.Background()
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the plan's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := store.SetViewer(ctx, tx, store.Viewer{Sees: []string{"IDX"}, Person: "alice", Open: true}); err != nil {
		t.Fatalf("set the request's viewer: %v", err)
	}
	for _, setting := range []string{"set local enable_seqscan = off", "set local role " + store.RequestRole} {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain ("+options+") "+statement, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain %q as a request: %v", statement, err)
	}
	return explaintest.OnePlan(t, raw)
}

func indexesOf(t *testing.T, w world, table string) map[string]bool {
	t.Helper()
	rows, err := w.database.Pool.Query(context.Background(),
		`select indexname from pg_indexes where schemaname = 'public' and tablename = $1`, table)
	if err != nil {
		t.Fatalf("read the indexes of %s: %v", table, err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the indexes of %s: %v", table, err)
	}
	indexes := make(map[string]bool, len(names))
	for _, name := range names {
		indexes[name] = true
	}
	return indexes
}

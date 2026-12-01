package asof_test

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The reads at a cut each have an index of their own on events (decision 15 of the plan, each
// measured on a copy of production's event log): the issue listing reads each
// issue's newest state through events_issue_state, its claim through events_issue_claim and when
// it last changed through events_issue_activity; the asks read each ask's newest state through
// events_ask_state and its follows through events_ask_follower; the comments and the messages
// read their own events through events_comment_state and events_message_state; the documents read
// their renames through events_artifact_renamed; the projects read their settings through
// events_project_setting; the repository mappings read their events through events_repo_project;
// and the bound of an event log's page reads the ids at the cut through events_created_at. A
// partial index applies only when the planner can prove that the read's condition implies the
// index's predicate. So a shadow whose
// type list or expression drifts from its index still answers right, but reads each event of each
// issue or ask again: on the copy, the issue listing took 1,215 ms without events_issue_state and
// 33 ms with it, and an issue's asks with their threads 19 s without events_comment_state. A bound
// written as `order by id desc limit 1` reads each event after the cut. The plan of each read,
// bound to a cut amid the seeded events, is what this test holds.
//
// Each read runs as production runs it, on the request store under a viewer who sees IDX in a
// deployment that holds a private project, so no policy takes its fast path (plan D6). A shadow
// reads its rows' events through an owner-run function given a row it read under row security
// (form F2), whose body the statement's plan does not show: the plan under the request role must
// call that function (lookup), and the plan of its body, as the function runs it as its owner and
// bound to a row of the seed (lookupArguments), must search the index. The bound of an event log's
// page reads events itself, by created_at and id, which row security leaves to it.
func TestTheShadowsUseTheirIndexes(t *testing.T) {
	w := newWorld(t)
	seedIndexedReads(t, w)
	cut := mustCut(t, "2026-11-01T01:40:00Z")
	keys := explaintest.NewIndexKeys(w.database.Pool)
	request := storetest.Request(t, w.database)
	viewed := store.WithViewer(context.Background(), model.Viewer{Person: "carol@example.com", Open: true, Sees: []string{"IDX"}, AnyPrivate: true})
	ask, comment, message, document := md5UUID("ask-7"), md5UUID("comment-7-7"), md5UUID("message-7"), md5UUID("notes-7")

	for _, read := range []struct {
		name, statement string
		arguments       []any
		index           string
		// lookup is the owner-run function the shadow reads the index through, bound in its plan
		// to lookupArguments; empty for a read of events by the statement itself.
		lookup          string
		lookupArguments []any
		// whole is a read that may read all of its index: an index partial on the one type the
		// read names, of a few dozen events, which the read reads whole beside its keyed reads.
		whole bool
	}{
		{
			// The listing's own filters and order (api/issue_queries.go, issueListFilters and
			// issueListOrder), reduced to the ones this seed decides.
			name: "the issue listing",
			statement: `select i.key, i.status, i.rank from issues i
				where ($1 = '' or i.project_key = $1) and (not $2::boolean or i.closed_at is null)
				order by i.rank asc, i.created_at asc, i.key asc`,
			arguments: []any{"IDX", false},
			index:     "events_issue_state",
			lookup:    "dispatch_issue_state_at", lookupArguments: []any{"IDX-7", cut.Time()},
		},
		{
			// Every open ask of every project, as the inbox and the open asks read them.
			name:      "the open asks",
			statement: `select a.id, a.issue_key, a.question from asks a where a.state = 'open' order by a.created_at, a.id`,
			index:     "events_ask_state",
			lookup:    "dispatch_ask_state_at", lookupArguments: []any{ask, cut.Time()},
		},
		{
			name:      "the claim of each issue",
			statement: `select i.key, i.claimed_by from issues i where ($1 = '' or i.project_key = $1) order by i.key`,
			arguments: []any{"IDX"},
			index:     "events_issue_claim",
			lookup:    "dispatch_issue_claim_at", lookupArguments: []any{"IDX-7", cut.Time()},
		},
		{
			name:      "when each issue last changed",
			statement: `select i.key, i.updated_at from issues i where ($1 = '' or i.project_key = $1) order by i.key`,
			arguments: []any{"IDX"},
			index:     "events_issue_activity",
			lookup:    "dispatch_issue_changed_at", lookupArguments: []any{"IDX-7", cut.Time()},
		},
		{
			name:      "the comments of an issue",
			statement: `select c.id, c.body, c.resolved from comments c where c.issue_key = $1 order by c.created_at`,
			arguments: []any{"IDX-7"},
			index:     "events_comment_state",
			lookup:    "dispatch_comment_state_at", lookupArguments: []any{comment, cut.Time()},
		},
		{
			name:      "the creating event of each comment of an issue",
			statement: `select c.id from comments c where c.issue_key = $1 order by c.created_at`,
			arguments: []any{"IDX-7"},
			index:     "events_comment_state",
			lookup:    "dispatch_comment_created_at", lookupArguments: []any{comment, cut.Time()},
		},
		{
			name:      "the messages of an issue",
			statement: `select m.id, m.body, m.edited_at from messages m where m.issue_key = $1 order by m.created_at`,
			arguments: []any{"IDX-7"},
			index:     "events_message_state",
			lookup:    "dispatch_message_state_at", lookupArguments: []any{message, cut.Time()},
		},
		{
			name:      "the followers of an ask",
			statement: `select f.session_id, f.since from ask_followers f where f.ask_id = md5('ask-7')::uuid`,
			index:     "events_ask_follower",
			lookup:    "dispatch_ask_follows_at", lookupArguments: []any{ask, cut.Time()},
		},
		{
			name:      "the names of an issue's documents",
			statement: `select a.id, a.name from artifacts a where a.issue_key = $1 order by a.slug`,
			arguments: []any{"IDX-7"},
			index:     "events_artifact_renamed",
			lookup:    "dispatch_artifact_renamed_after", lookupArguments: []any{document, cut.Time()},
		},
		{
			name:      "the repository mappings",
			statement: `select r.repo, r.project from repo_projects r`,
			index:     "events_repo_project",
			lookup:    "dispatch_repo_project_mappings_at", lookupArguments: []any{cut.Time()},
			whole: true,
		},
		{
			name:      "the default assignee of each project",
			statement: `select p.key, p.default_assignee, p.gated_steps from projects p order by p.key`,
			index:     "events_project_setting",
			lookup:    "dispatch_project_default_assignee_at", lookupArguments: []any{"IDX", cut.Time()},
			whole: true,
		},
		{
			name:      "the gated steps of each project",
			statement: `select p.key, p.gated_steps from projects p order by p.key`,
			index:     "events_project_setting",
			lookup:    "dispatch_project_settings_at", lookupArguments: []any{"IDX", cut.Time(), cut.Time()},
			whole: true,
		},
		{
			name:      "the bound of an event log's page",
			statement: asof.NewestEventIDStatement,
			index:     "events_created_at",
		},
		{
			// Which asks hold a wording no record gives at the cut (api's askFieldsAtTheCut):
			// each ask's events through the index of its types.
			name:      "the asks whose wording no record gives, read alone",
			statement: asof.AsksWordingUnknownStatement,
			arguments: []any{[]string{ask}, cut.Time()},
			index:     "events_ask_state",
			lookup:    "dispatch_ask_state_after", lookupArguments: []any{ask, cut.Time()},
		},
		{
			// Which comments' anchors no record dates at the cut (api's commentsAtTheCut).
			name:      "the comment anchors orphaned with no event",
			statement: asof.CommentAnchorsOrphanedNotGivenStatement,
			arguments: []any{[]string{comment}, cut.Time()},
			index:     "events_comment_state",
			lookup:    "dispatch_comment_state_after", lookupArguments: []any{comment, cut.Time()},
		},
		{
			// Which comments' and asks' anchors name at the cut no block that the record after it
			// names (api's commentsAtTheCut and askFieldsAtTheCut): each item's events through
			// the index of its own types.
			name:      "the comment anchor blocks pinned with no event",
			statement: asof.CommentAnchorBlocksNotGivenStatement,
			arguments: []any{[]string{comment}, cut.Time()},
			index:     "events_comment_state",
			lookup:    "dispatch_comment_state_at", lookupArguments: []any{comment, cut.Time()},
		},
		{
			name:      "the ask anchor blocks pinned with no event",
			statement: asof.AskAnchorBlocksNotGivenStatement,
			arguments: []any{[]string{ask}, cut.Time()},
			index:     "events_ask_state",
			lookup:    "dispatch_ask_state_at", lookupArguments: []any{ask, cut.Time()},
		},
		{
			// Which comments' bodies at the cut no record holds (api's commentsAtTheCut).
			name:      "the comment bodies no record holds",
			statement: asof.CommentBodiesNotGivenStatement,
			arguments: []any{[]string{comment}, cut.Time()},
			index:     "events_comment_state",
			lookup:    "dispatch_comment_rewrite_after", lookupArguments: []any{comment, cut.Time()},
		},
	} {
		t.Run(read.name, func(t *testing.T) {
			bound, err := asof.Bind(read.statement, cut)
			if err != nil {
				t.Fatalf("Bind(%q): %v", read.statement, err)
			}
			plan := planWithoutSequentialScans(t, viewed, request.Pool, bound, read.arguments...)
			rule := explaintest.CondRequired
			if read.whole {
				rule = explaintest.CondOptional
			}
			if read.lookup == "" {
				keys.RequireIndexKeyed(t, plan, read.index, read.name+" at a cut, under the request role", rule)
				return
			}
			if !strings.Contains(string(plan), `"Function Name": "`+read.lookup+`"`) {
				t.Fatalf("%s at a cut, under the request role, calls no %s, the owner lookup that reads %s:\n%s", read.name, read.lookup, read.index, plan)
			}
			keys.RequireIndexKeyed(t, lookupBodyPlan(t, w, read.lookup, read.lookupArguments...), read.index, read.name+" at a cut, in "+read.lookup, rule)
		})
	}
}

// Each partial index that a shadow reads names, in its predicate, the event types that its shadow
// reads, in its order. A migration writes the list by hand, since a migration is SQL that never
// changes once applied: a type the shadow reads later would leave the index unused, and a type
// the shadow no longer reads would keep its events in the index for nothing. The activity index
// names the whole-issue types as `type not in`, which its read names the same way.
//
// A shadow reads those events through owner-run functions (plan D6, form F2), and so does each
// statement of an item's wording, anchor or body at a cut: each such function names, in its
// condition, the list of the index it reads, word for word and in its order, so that the planner
// proves the index's predicate for it.
func TestEachEventIndexNamesTheTypesItsShadowReads(t *testing.T) {
	for _, index := range []struct {
		name  string
		types []string
	}{
		{"events_issue_claim", asof.IssueClaimTypes()},
		{"events_issue_state", asof.IssueStateTypes()},
		{"events_ask_state", asof.AskStateTypes()},
		{"events_issue_activity", asof.IssueStateTypes()},
		{"events_project_setting", asof.ProjectSettingTypes()},
		{"events_comment_state", asof.CommentStateTypes()},
		{"events_message_state", asof.MessageStateTypes()},
		{"events_ask_follower", asof.AskFollowerTypes()},
	} {
		if types := indexedTypes(t, index.name); !slices.Equal(types, index.types) {
			t.Errorf("%s indexes the types %v, want its shadow's %v", index.name, types, index.types)
		}
	}
	// ProjectSettingTypes are a project's create and update, then its default assignee's change.
	settings := asof.ProjectSettingTypes()
	bodies := ownerLookupBodies(t)
	for _, lookup := range []struct {
		function, condition string
		types               []string
	}{
		{"dispatch_issue_state_at", "type in", asof.IssueStateTypes()},
		{"dispatch_issue_claim_at", "type in", asof.IssueClaimTypes()},
		{"dispatch_issue_changed_at", "type not in", asof.IssueStateTypes()},
		{"dispatch_issue_changed_at", "type in", asof.IssueStateTypes()},
		{"dispatch_issue_activity_seq_at", "type not in", asof.IssueStateTypes()},
		{"dispatch_project_settings_at", "type in", settings[:2]},
		{"dispatch_project_default_assignee_at", "type in", settings[2:]},
		{"dispatch_ask_state_at", "type in", asof.AskStateTypes()},
		{"dispatch_ask_state_after", "type in", asof.AskStateTypes()},
		{"dispatch_ask_follows_at", "type in", asof.AskFollowerTypes()},
		{"dispatch_comment_state_at", "type in", asof.CommentStateTypes()},
		{"dispatch_comment_state_after", "type in", asof.CommentStateTypes()},
		{"dispatch_message_state_at", "type in", asof.MessageStateTypes()},
	} {
		quoted := make([]string, len(lookup.types))
		for index, eventType := range lookup.types {
			quoted[index] = "'" + eventType + "'"
		}
		want := lookup.condition + " (" + strings.Join(quoted, ", ") + ")"
		if body, ok := bodies[lookup.function]; !ok || !strings.Contains(body, want) {
			t.Errorf("%s does not name `%s` in its condition, its index's list:\n%s", lookup.function, want, body)
		}
	}
}

// ownerLookupBodies are the body of each owner-run function the migration of the owner lookups
// makes (20261129182417_owner_lookups), by name, each run of white space one space.
func ownerLookupBodies(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "store", "migrations", "*_owner_lookups.up.sql"))
	if err != nil || len(files) != 1 {
		t.Fatalf("the migration of the owner lookups: %v, %v; want one file", files, err)
	}
	content, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	bodies := map[string]string{}
	space := regexp.MustCompile(`\s+`)
	for _, function := range regexp.MustCompile(`(?s)create function public\.([a-z_]+)\(.*?\$\$(.*?)\$\$`).FindAllStringSubmatch(string(content), -1) {
		bodies[function[1]] = space.ReplaceAllString(function[2], " ")
	}
	return bodies
}

// indexedTypes are the types that the predicate `where type in (...)`, or `where type not in
// (...)`, of the one migration that builds index names, in its order.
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

// seedIndexedReads writes 400 issues of project IDX, each with one ask, a message, 18 comments
// and a document, and the events their writers append: per issue an issue.created, a
// message.created, 18 comment.created, an issue.claimed, an issue.updated, an ask.opened, an
// ask.answered and an ask.follower_added, one a second from n × 30 seconds after
// 2026-11-01T00:00Z for issue n, then six comment.edited, a comment.deleted and a message.edited;
// and one mapping of a repository to IDX. So most of an issue's events are not the ones its state
// is read from, as in production, and the events run to 03:20, past the test's cut. The edits and
// deletes fill events_post_text_changes (20261121160853), the index of every post's text change,
// keyed by the event's id: empty, it reads cheapest of all, and the planner would scan it whole
// for the edits of a few posts, filtering each row by the post's id, where production holds every
// edit and delete of every post in it. It vacuums and analyzes the tables, so the planner reads
// these counts.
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
		select md5('comment-' || n || '-' || s)::uuid, 'IDX-' || n, '{"kind":"user","id":"alice"}', 'Looks right',
			timestamptz '2026-11-01T00:00:00Z' + make_interval(secs => n * 30 + s)
		from generate_series(1, 400) n, generate_series(3, 20) s`)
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
				else '{}'::jsonb end,
			false,
			timestamptz '2026-11-01T00:00:00Z' + make_interval(secs => n * 30 + s)
		from generate_series(1, 400) n, generate_series(1, 25) s`)
	w.exec(`
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select 'IDX-' || n, s,
			case when s <= 31 then 'comment.edited' when s = 32 then 'comment.deleted' else 'message.edited' end,
			'{"kind":"user","id":"alice"}',
			case when s <= 32 then jsonb_build_object('id', md5('comment-' || n || '-' || (s - 23))::uuid)
				else jsonb_build_object('id', md5('message-' || n)::uuid) end,
			false,
			timestamptz '2026-11-01T00:00:00Z' + make_interval(secs => n * 30 + s)
		from generate_series(1, 400) n, generate_series(26, 33) s`)
	w.exec(`
		insert into events (project_key, seq, type, actor, payload, notify, created_at)
		values ('IDX', 1, 'settings.repo_project.updated', '{"kind":"user","id":"alice"}',
			'{"mapping": {"repo": "example/repo", "project": "IDX"}}', false, '2026-11-01T00:00:30Z')`)
	w.exec(`update issues set last_seq = 33`)
	w.exec(`update projects set last_seq = 1`)
	w.exec(`vacuum analyze events, issues, asks, comments, messages, artifacts`)
}

// planWithoutSequentialScans is the plan PostgreSQL makes for statement in a transaction of its
// own on q, with sequential scans off: on the request store under a viewer, it is the plan the
// request role makes (plan D6). The seed is far smaller than production's event log, and a table
// this small is read fastest whole however a statement is written; with sequential scans off, the
// plan shows which index the statement's shape lets the planner read.
func planWithoutSequentialScans(t *testing.T, ctx context.Context, q interface {
	Begin(context.Context) (pgx.Tx, error)
}, statement string, arguments ...any) json.RawMessage {
	t.Helper()
	tx, err := q.Begin(ctx)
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

// lookupBodyPlan is the plan of the body of the owner-run function lookup, read from pg_proc and
// bound to arguments, as the function runs it: as its owner, with sequential scans off
// (planWithoutSequentialScans). The statement that calls it shows a Function Scan alone.
func lookupBodyPlan(t *testing.T, w world, lookup string, arguments ...any) json.RawMessage {
	t.Helper()
	var body string
	if err := w.database.Pool.QueryRow(context.Background(),
		`select p.prosrc from pg_proc p where p.pronamespace = 'public'::regnamespace and p.proname = $1`, lookup).Scan(&body); err != nil {
		t.Fatalf("read the body of %s: %v", lookup, err)
	}
	return planWithoutSequentialScans(t, context.Background(), w.database.Pool, body, arguments...)
}

// md5UUID is md5(text)::uuid as PostgreSQL casts it, the ids seedIndexedReads gives its rows.
func md5UUID(text string) string {
	sum := md5.Sum([]byte(text))
	digits := hex.EncodeToString(sum[:])
	return digits[0:8] + "-" + digits[8:12] + "-" + digits[12:16] + "-" + digits[16:20] + "-" + digits[20:32]
}

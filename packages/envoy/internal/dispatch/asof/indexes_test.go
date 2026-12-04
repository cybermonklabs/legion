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
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The reads at a cut each have an index of their own on events (decision 15 of the plan, each
// measured on a copy of production's event log): the issue listing reads each
// issue's newest state through events_issue_state, its claim through events_issue_claim and when
// it last changed through events_issue_activity; the asks read each ask's newest state through
// events_ask_state and its follows through events_ask_follower; the comments and the messages
// read their own events through events_comment_state and events_message_state; the documents read
// their renames through events_artifact_renamed, and the role of one retired after the cut and
// its retirement at the cut from its owner's events, by the owner's key; the projects read their
// settings through events_project_setting. The bound of an event log's page reads the ids at the
// cut through events_created_at. A partial index applies only when the planner can prove that the
// read's condition implies the index's predicate. If a shadow's type list or expression drifts
// from its index, the shadow still answers right, but reads each event of each issue or ask again.
// On the copy, the issue listing took 1,215 ms without events_issue_state and
// 33 ms with it, and an issue's asks with their threads 19 s without events_comment_state. A bound
// written as `order by id desc limit 1` reads each event after the cut. The plan of each read,
// bound to a cut amid the seeded events, is what this test holds.
func TestTheShadowsUseTheirIndexes(t *testing.T) {
	w := newWorld(t)
	seedIndexedReads(t, w)
	cut := mustCut(t, "2026-11-01T01:40:00Z")
	keys := explaintest.NewIndexKeys(w.database.Pool)

	for _, read := range []struct {
		name, statement string
		arguments       []any
		// index is the index the read must search. explaintest.AnyIndex names none: it holds each
		// index scan of the read to its own index's first key, so a scan of events_pkey under no
		// index condition, which walks the event log from its first event, fails, and the read
		// fails on a sequential scan of events as well.
		index string
		// whole allows a read to scan its index without an index condition. The project settings
		// index holds only three event types, none among the seeded events.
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
		},
		{
			// Every open ask of every project, as the inbox and the open asks read them.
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
			// Which asks hold a wording no record gives at the cut (api's askFieldsAtTheCut):
			// each ask's events through the index of its types.
			name:      "the asks whose wording no record gives, read alone",
			statement: asof.AsksWordingUnknownStatement,
			arguments: []any{[]string{"ask-7"}, cut.Time()},
			index:     "events_ask_state",
		},
		{
			// Which comments' anchors no record dates at the cut (api's commentsAtTheCut).
			name:      "the comment anchors orphaned with no event",
			statement: asof.CommentAnchorsOrphanedNotGivenStatement,
			arguments: []any{[]string{"00000000-0000-4000-8000-000000000007"}, cut.Time()},
			index:     "events_comment_state",
		},
		{
			// Which comments' and asks' anchors name at the cut no block that the record after it
			// names (api's commentsAtTheCut and askFieldsAtTheCut): each item's events through
			// the index of its own types.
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
			// The role at the cut of a document retired after it: the first document.retired event
			// its owner holds for it. An issue's document's is read through an index of the issue's
			// events the planner costs lowest (events_issue_key_seq_key, or events_issue_activity,
			// whose predicate the type implies), so the case names none.
			name:      "the role of an issue's document retired after the cut",
			statement: `select a.id, a.role from artifacts a where a.issue_key = $1`,
			arguments: []any{"IDX-10"},
			index:     explaintest.AnyIndex,
		},
		{
			// A project document's is read through events_artifact_id_seq_key.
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

	// The retirement at the cut of a document retired before the cut and again after it: the
	// shadow answers the first retirement's time and version mark, which it reads from that
	// retirement's document.retired event, and that read runs, keyed by the document's owner: an
	// issue's document's events by issue_key, a project document's by artifact_id.
	eventIndexes := indexesOf(t, w, "events")
	for _, retired := range []struct {
		name, document string
		// first is the first retirement's time, and owner the first key column of the events
		// index the read probes.
		first time.Time
		owner string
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

	// The role at the cut of a document retired after it, whose owner holds 500 events after the
	// retirement (seedLongHistory): the role read takes the owner's first document.retired event
	// by seq, and stops there, so it reads at most roleReadBound rows of the owner's events: the
	// owner's first event and the retirement, and none of the 500 after it.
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

// roleReadBound is the most rows the role read at a cut takes from the owner's events index for a
// document whose owner's first events are a creation and the document's retirement: the creation,
// which its filter removes, and the retirement, where it stops. A read whose order and limit stand
// above the owner's arms reads every keyed event of the owner instead.
const roleReadBound = 2

// ownerEventsRead is how many rows plan, an analyzed plan, read through its executed scans of an
// index of events (eventIndexes) keyed by owner: the rows they answered and the rows their filter
// removed, over every loop; probed is whether such a scan ran.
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

// Each partial index that a shadow reads names, in its predicate, the event types that its shadow
// reads, in its order. A migration writes the list by hand, since a migration is SQL that never
// changes once applied: a type the shadow reads later would leave the index unused, and a type
// the shadow no longer reads would keep its events in the index for nothing. The activity index
// names the whole-issue types as `type not in`, which its read names the same way.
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
// 2026-11-01T00:00Z for issue n, then six comment.edited, a comment.deleted and a message.edited.
// Most of an issue's events do not record its state, as in production. The project holds four
// documents of its own too. The document of every tenth issue and each of the project's own is
// retired 3 h 30 min after it was made, with version mark 0 and the document.retired event the
// retirement appends on its owner: the issue, else the document (docs.RetireDocument). The
// document of issue 20 and the project's second document were first retired 30 min after they
// were made, with version mark 1 and an event of their own, so a cut between the two retirements
// reads the first one's event; their latest retirement has version mark 2. The issues' events run
// to 03:20 and the retirements to 06:50, past the test's cut. The edits and deletes fill
// events_post_text_changes (20261121160853), the index of every post's text change, keyed by
// event id. If this index were empty, the planner would scan it whole for the edits of a few
// posts and filter by post id, but in production it holds every edit and delete of every post.
// It also writes seedLongHistory's two documents, whose owners hold 500 events after the
// retirement. The seed vacuums and analyzes the tables, so the planner uses these counts.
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
		insert into artifacts (id, project_key, slug, name, kind, created_by, created_at)
		select md5('handbook-' || n)::uuid, 'IDX', 'handbook-' || n, 'handbook-' || n || '.md', 'doc', '{"kind":"user","id":"alice"}',
			timestamptz '2026-11-01T00:00:00Z' + make_interval(secs => n * 30 + 1)
		from generate_series(1, 4) n`)
	w.exec(`
		with twice(id) as (values (md5('notes-20')::uuid), (md5('handbook-2')::uuid)),
		planned as (
			select id, issue_key, ref_key, name, twice,
				created_at + case when twice then interval '30 minutes' else interval '3 hours 30 minutes' end as retired_at,
				created_at + interval '3 hours 30 minutes' as last_retired_at,
				case when twice then 2 else 0 end as mark
			from (
				select a.id, a.issue_key, a.ref_key, a.name, a.created_at, twice.id is not null as twice
				from artifacts a left join twice on twice.id = a.id
				where a.issue_key is null or split_part(a.issue_key, '-', 2)::int % 10 = 0) a),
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
	w.exec(`vacuum analyze events, issues, asks, comments, messages, artifacts, artifact_retirements`)
}

// seedLongHistory writes two documents whose owner's first events are a creation and the
// document's one retirement, at 02:00, after the test's cut, followed by 500 events of the owner:
// the plan of issue IDX-401, made at 00:30 with its issue.created, and 500 comment.created on the
// issue; and the project's own long-handbook, made at 00:30 with its artifact.created, and 500
// artifact.version of it. Each retirement records the role the document played, plan.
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
		select case when owned.issue then 'IDX-401' end, case when owned.issue then null else a.id end, s,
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

// planWithoutSequentialScans is the plan PostgreSQL makes for statement in a transaction of its
// own with sequential scans off. The seed is far smaller than production's event log, and a
// table this small is read fastest whole however a statement is written; with sequential scans
// off, the plan shows which index the statement's shape lets the planner read.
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

// indexesOf is the set of the names of table's indexes, as the catalog holds them.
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

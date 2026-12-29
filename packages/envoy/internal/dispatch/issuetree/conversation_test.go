package issuetree

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const (
	conversationScaleIssue = "CONV-1"
	conversationScaleReads = 30
	conversationScaleAgent = `{"kind":"session","id":"scale-agent"}`
)

type conversationScale struct {
	name                 string
	personEvery, chain   int
	listed, agentThreads int
	firstBound           time.Duration
}

var (
	agentThreadsScale  = conversationScale{name: "agent threads", personEvery: 10, listed: 800, agentThreads: 900, firstBound: time.Second}
	personThreadsScale = conversationScale{name: "person threads with a thread of 100 levels", personEvery: 1, chain: 100,
		listed: 5400, agentThreads: 0, firstBound: 200 * time.Millisecond}
)

func seedConversationScale(t *testing.T, ctx context.Context, tx pgx.Tx, scale conversationScale) {
	t.Helper()
	exec := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec("turn jit off", `set local jit = off`)
	exec("the project", `insert into projects (key, name, default_assignee) values ('CONV', 'Conversation scale', 'alice')`)
	exec("the issues", `insert into issues (key, project_key, number, title, created_by, rank)
		select 'CONV-' || n, 'CONV', n, 'Issue ' || n, '{"kind":"user","id":"alice"}'::jsonb, lpad(n::text, 8, '0')
		from generate_series(1, 51) n`)
	exec("the roots", fmt.Sprintf(`create temp table conversation_roots on commit drop as
		select n, gen_random_uuid() as id, case when n %% 4 = 0 then 'message' else 'comment' end as kind,
			(case when n %% %d = 0 then '{"kind":"user","id":"alice"}' else '%s' end)::jsonb as author,
			timestamptz '2026-12-01 00:00:00+00' + n * interval '1 minute' as at
		from generate_series(1, 1000) n`, scale.personEvery, conversationScaleAgent))
	exec("the root comments", `insert into comments (id, issue_key, author, body, created_at)
		select id, $1, author, 'Root ' || n || repeat(' words', 24), at from conversation_roots where kind = 'comment'`, conversationScaleIssue)
	exec("the root messages", `insert into messages (id, issue_key, author, body, created_at)
		select id, $1, author, 'Root ' || n || repeat(' words', 24), at from conversation_roots where kind = 'message'`, conversationScaleIssue)
	exec("the comment replies", `insert into comments (issue_key, author, body, created_at, reply_to)
		select $1, $2::jsonb, 'Reply ' || k || repeat(' words', 24), r.at + k * interval '1 second', r.id
		from conversation_roots r cross join generate_series(1, 4) k where r.kind = 'comment'`, conversationScaleIssue, conversationScaleAgent)
	exec("the message replies", `insert into messages (issue_key, author, body, created_at, in_reply_to)
		select $1, $2::jsonb, 'Reply ' || k || repeat(' words', 24), r.at + k * interval '1 second', r.id
		from conversation_roots r cross join generate_series(1, 4) k where r.kind = 'message'`, conversationScaleIssue, conversationScaleAgent)
	exec("a thread of many levels", `with chain as (
			select n, gen_random_uuid() as id from generate_series(1, $2::int) n
		), root as (
			select id, at from conversation_roots where n = 1
		)
		insert into comments (id, issue_key, author, body, created_at, reply_to)
		select chain.id, $1, '{"kind":"user","id":"alice"}'::jsonb, 'Level ' || chain.n || repeat(' words', 24),
			root.at + interval '50 seconds' + chain.n * interval '10 milliseconds',
			coalesce((select above.id from chain above where above.n = chain.n - 1), root.id)
		from chain cross join root`, conversationScaleIssue, scale.chain)
	exec("the issue's requirements and checks", `create temp table conversation_nodes on commit drop as
		with requirements as (
			select gen_random_uuid()::text as id, p.kind as parent_kind, p.id::text as parent_id,
				p.at + interval '30 seconds' + k * interval '1 second' as at, row_number() over (order by p.n, k) as n
			from (select * from conversation_roots where author->>'kind' = 'user' order by n limit 100) p
			cross join generate_series(1, 2) k
		)
		select id, 'requirement'::text as kind, parent_kind, parent_id, at, null::text as serves from requirements
		union all
		select gen_random_uuid()::text, 'check', 'requirement', id, at + interval '10 seconds', id from requirements where n <= 100`)
	exec("the other issues' requirements and checks", `create temp table conversation_others on commit drop as
		select gen_random_uuid()::text as id, case when n % 3 = 0 then 'check' else 'requirement' end as kind,
			'CONV-' || (2 + n % 50) as issue, timestamptz '2026-12-01 00:00:00+00' + n * interval '1 second' as at
		from generate_series(1, 50000) n`)
	exec("the nodes' rows", `insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
		select kind, id, kind, 'project', 'proposed', '{}'::jsonb, at, $1::jsonb, 0, 'CONV' from conversation_nodes
		union all
		select kind, id, kind, 'project', 'proposed', '{}'::jsonb, at, $1::jsonb, 0, 'CONV' from conversation_others`, conversationScaleAgent)
	exec("the nodes' tuples", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select n.kind, n.id, v.kind, v.to_kind, v.to_id, n.at, $2::jsonb, 0, true
		from conversation_nodes n cross join lateral (values
			('of_issue', 'issue', $1::text), ('part_of', n.parent_kind, n.parent_id), ('text', 'value', 'A spec line of ' || n.id),
			('rank', 'value', 'a0'), ('state', 'value', 'proposed'), ('visibility', 'value', 'project'), ('project', 'value', 'CONV')
		) v(kind, to_kind, to_id)
		union all
		select n.kind, n.id, v.kind, v.to_kind, v.to_id, n.at, $2::jsonb, 0, true
		from conversation_nodes n cross join lateral (values
			('serves', 'requirement', n.serves), ('when', 'value', 'pre-merge'), ('run', 'value', 'go test ./...'),
			('negative_control', 'value', 'Break the export and see the check fail.')
		) v(kind, to_kind, to_id)
		where n.kind = 'check'
		union all
		select o.kind, o.id, v.kind, v.to_kind, v.to_id, o.at, $2::jsonb, 0, true
		from conversation_others o cross join lateral (values
			('of_issue', 'issue', o.issue), ('part_of', 'issue', o.issue), ('text', 'value', 'Another issue''s line ' || o.id),
			('state', 'value', 'proposed'), ('visibility', 'value', 'project'), ('project', 'value', 'CONV')
		) v(kind, to_kind, to_id)`, conversationScaleIssue, conversationScaleAgent)
	for _, table := range []string{"comments", "messages", "asks", "graph_nodes", "graph_tuples"} {
		exec("analyze "+table, "analyze "+table)
	}
}

func conversationScaleSource(tx pgx.Tx) *StoreSource {
	return NewStoreSource(tx, conversationScaleIssue, model.Actor{Kind: "user", ID: "alice"}, model.Viewer{Person: "alice", Open: true, Sees: []string{"CONV"}})
}

func percentile(sorted []time.Duration, percent int) time.Duration {
	return sorted[min(len(sorted)*percent/100, len(sorted)-1)]
}

//nolint:paralleltest // it times reads in wall-clock time, which parallel tests' load on the same server would stretch.
func TestConversationReadsAnIssueOfAgentThreadsInTime(t *testing.T) {
	readConversationScaleInTime(t, agentThreadsScale)
}

//nolint:paralleltest // it times reads in wall-clock time, which parallel tests' load on the same server would stretch.
func TestConversationReadsAnIssueOf5000PersonPostsInTime(t *testing.T) {
	readConversationScaleInTime(t, personThreadsScale)
}

func readConversationScaleInTime(t *testing.T, scale conversationScale) {
	t.Helper()
	db := storetest.Open(t)
	ctx := t.Context()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	seedConversationScale(t, ctx, tx, scale)
	source := conversationScaleSource(tx)
	read := func(after *displaymodel.IssueTreeEnd) (ConversationPage, time.Duration) {
		t.Helper()
		start := time.Now()
		page, err := source.Conversation(ctx, after, ConversationLimit, keepConversationText)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := json.Marshal(page.Nodes); err != nil {
			t.Fatal(err)
		}
		return page, time.Since(start)
	}
	first, _ := read(nil)
	if first.Listed != scale.listed || first.AgentThreads != scale.agentThreads || len(first.Nodes) != ConversationLimit {
		t.Fatalf("the first page lists %d nodes with %d agent threads and holds %d, want %d, %d and %d",
			first.Listed, first.AgentThreads, len(first.Nodes), scale.listed, scale.agentThreads, ConversationLimit)
	}
	var late *displaymodel.IssueTreeEnd
	seen := len(first.Nodes)
	for page := first; page.Listed > len(page.Nodes); {
		last := page.Nodes[len(page.Nodes)-1]
		late = &displaymodel.IssueTreeEnd{Kind: last.Kind, ID: last.ID}
		page, _ = read(late)
		seen += len(page.Nodes)
	}
	if seen != scale.listed {
		t.Fatalf("the pages hold %d nodes, want %d", seen, scale.listed)
	}
	var took [2][]time.Duration
	for range conversationScaleReads {
		for index, after := range []*displaymodel.IssueTreeEnd{nil, late} {
			_, elapsed := read(after)
			took[index] = append(took[index], elapsed)
		}
	}
	for index, name := range []string{"first page", "last page"} {
		slices.Sort(took[index])
		p50, p90 := percentile(took[index], 50), percentile(took[index], 90)
		bound := time.Second
		if index == 0 {
			bound = scale.firstBound
		}
		t.Logf("%s, %s: reads=%d p50=%s p90=%s", scale.name, name, len(took[index]), p50, p90)
		if p90 > bound {
			t.Errorf("%s, %s: p90 %s, past the bound of %s", scale.name, name, p90, bound)
		}
	}
}

func TestTheConversationWalkReadsTuplesByIndex(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx := t.Context()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	seedConversationScale(t, ctx, tx, personThreadsScale)
	source := conversationScaleSource(tx)
	statement := func(sql string) explaintest.Statement {
		return explaintest.Statement{SQL: sql, Args: []any{source.issue, source.actor, source.viewer, nil, nil, ConversationLimit}}
	}
	check := func(tb testing.TB, mode string, plan json.RawMessage) {
		tb.Helper()
		for _, relation := range []string{"graph_tuples", "graph_nodes"} {
			if explaintest.SeqScansRelation(tb, plan, relation) {
				tb.Errorf("under %s the walk scans all of %s:\n%s", mode, relation, explaintest.Outline(tb, plan))
			}
		}
		var issueTuples, rankTuples bool
		for _, scan := range explaintest.IndexScans(tb, plan) {
			if scan.Relation == "graph_tuples" && (scan.Index == "graph_tuples_current_in" || scan.Index == "graph_tuples_as_of_in") &&
				strings.Contains(scan.Cond, "'issue'") {
				issueTuples = true
			}
			if scan.Relation == "graph_tuples" && strings.Contains(scan.Cond, "from_id") && strings.Contains(scan.Cond, "'rank'") {
				rankTuples = true
			}
		}
		if !issueTuples {
			tb.Errorf("under %s the walk reads the tuples into the issue by no index of tuples into a node:\n%s", mode, explaintest.Outline(tb, plan))
		}
		if !rankTuples {
			tb.Errorf("under %s the walk reads the ranks by no index of a node's own tuples:\n%s", mode, explaintest.Outline(tb, plan))
		}
	}
	controls := map[string]string{
		"its issue read by an expression": strings.ReplaceAll(conversationWalk, `t.to_kind = 'issue' and t.to_id = $1`, `t.to_kind || '' = 'issue' and t.to_id = $1`),
		"its rank read by an expression":  strings.ReplaceAll(conversationWalk, `v.kind = 'rank'`, `v.kind || '' = 'rank'`),
	}
	for name, unindexed := range controls {
		if unindexed == conversationWalk {
			t.Fatalf("the control of %s found nothing to change", name)
		}
	}
	for _, mode := range explaintest.PlanCacheModes {
		plan := json.RawMessage(explaintest.ExplainBuffered(t, ctx, tx, statement(conversationWalk), mode, "json"))
		t.Logf("the walk's plan under %s:\n%s", mode, explaintest.ExplainBuffered(t, ctx, tx, statement(conversationWalk), mode, "text"))
		check(t, mode, plan)
		for name, unindexed := range controls {
			control := json.RawMessage(explaintest.ExplainBuffered(t, ctx, tx, statement(unindexed), mode, "json"))
			explaintest.RequireControlFails(t, "the walk with "+name+" under "+mode, "the control",
				"a read of the tuples by their index from one by another path", control,
				func(tb testing.TB) { check(tb, mode, control) })
		}
	}
}

type rankedNode struct {
	name, kind, id, parentKind, parentID, rank string
	at                                         time.Duration
}

func seedRankedConversation(t *testing.T, ctx context.Context, tx pgx.Tx) map[string]string {
	t.Helper()
	exec := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	start := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	exec("the project", `insert into projects (key, name, default_assignee) values ('CONV', 'Conversation ranks', 'alice')`)
	exec("the issue", `insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, 'CONV', 1, 'Ranked nodes', '{"kind":"user","id":"alice"}'::jsonb, '00000001')`, conversationScaleIssue)
	ids := map[string]string{
		"post": "c0000000-0000-4000-8000-000000000001", "other": "c0000000-0000-4000-8000-000000000002",
	}
	for name, at := range map[string]time.Duration{"post": 0, "other": time.Minute} {
		exec("a person's post", `insert into comments (id, issue_key, author, body, created_at) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, $3, $4)`,
			ids[name], conversationScaleIssue, "A post named "+name+".", start.Add(at))
	}
	tuple := func(kind, id, name, toKind, toID string, asserted bool) {
		t.Helper()
		exec("a tuple of "+kind+" "+id, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ($1, $2, $3, $4, $5, statement_timestamp(), $6::jsonb, 0, $7)`, kind, id, name, toKind, toID, conversationScaleAgent, asserted)
	}
	nodes := []rankedNode{
		{name: "r1", kind: "requirement", id: "ffffffff-0000-4000-8000-000000000001", parentKind: "comment", parentID: ids["post"], rank: "a", at: 10 * time.Minute},
		{name: "r2", kind: "requirement", id: "eeeeeeee-0000-4000-8000-000000000002", parentKind: "comment", parentID: ids["post"], rank: "a0", at: 10 * time.Minute},
		{name: "r3", kind: "requirement", id: "dddddddd-0000-4000-8000-000000000003", parentKind: "comment", parentID: ids["post"], rank: "a1", at: 10 * time.Minute},
		{name: "k1", kind: "check", id: "ffffffff-0000-4000-8000-000000000004", parentKind: "requirement", parentID: "ffffffff-0000-4000-8000-000000000001", rank: "a", at: 11 * time.Minute},
		{name: "k2", kind: "check", id: "eeeeeeee-0000-4000-8000-000000000005", parentKind: "requirement", parentID: "ffffffff-0000-4000-8000-000000000001", rank: "a0", at: 11 * time.Minute},
		{name: "k3", kind: "check", id: "dddddddd-0000-4000-8000-000000000006", parentKind: "requirement", parentID: "ffffffff-0000-4000-8000-000000000001", rank: "a1", at: 11 * time.Minute},
		{name: "moved", kind: "requirement", id: "aaaaaaaa-0000-4000-8000-000000000007", parentKind: "comment", parentID: ids["other"], rank: "a", at: 5 * time.Minute},
		{name: "tie-k", kind: "check", id: "bbbbbbbb-0000-4000-8000-000000000009", parentKind: "comment", parentID: ids["other"], rank: "a", at: 20 * time.Minute},
		{name: "tie-r", kind: "requirement", id: "aaaaaaaa-0000-4000-8000-000000000008", parentKind: "comment", parentID: ids["other"], rank: "a", at: 20 * time.Minute},
	}
	for _, n := range nodes {
		ids[n.name] = n.id
		exec("the node "+n.name, `insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
			values ($1, $2, $1, 'project', 'proposed', '{}'::jsonb, $3, $4::jsonb, 0, 'CONV')`, n.kind, n.id, start.Add(n.at), conversationScaleAgent)
		for _, value := range [][2]string{{"text", "The line " + n.name + "."}, {"rank", n.rank}, {"state", "proposed"}, {"visibility", "project"}, {"project", "CONV"}} {
			tuple(n.kind, n.id, value[0], "value", value[1], true)
		}
		tuple(n.kind, n.id, "of_issue", "issue", conversationScaleIssue, true)
		tuple(n.kind, n.id, "part_of", n.parentKind, n.parentID, true)
		if n.kind == "check" {
			tuple(n.kind, n.id, "serves", "requirement", ids["r1"], true)
		}
	}
	tuple("requirement", ids["moved"], "part_of", "comment", ids["other"], false)
	tuple("requirement", ids["moved"], "part_of", "comment", ids["post"], true)
	tuple("requirement", ids["moved"], "rank", "value", "b", true)
	return ids
}

func TestConversationOrdersNodesByRankOnEveryPage(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx := t.Context()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	ids := seedRankedConversation(t, ctx, tx)
	names := map[string]string{}
	for name, id := range ids {
		names[id] = name
	}
	order := []string{"post", "r1", "k1", "k2", "k3", "r2", "r3", "moved", "other", "tie-r", "tie-k"}
	source := conversationScaleSource(tx)
	named := func(nodes []displaymodel.IssueTreeNode) []string {
		got := make([]string, len(nodes))
		for index, node := range nodes {
			got[index] = names[node.ID]
		}
		return got
	}
	whole, err := source.Conversation(ctx, nil, ConversationLimit, keepConversationText)
	if err != nil {
		t.Fatal(err)
	}
	if got := named(whole.Nodes); !slices.Equal(got, order) {
		t.Fatalf("nodes = %v, want %v: a batch in the order of its ranks, the moved node last under its new post, "+
			"and of two nodes with one rank and one time the one with the lower id first", got, order)
	}
	for index, parent := range map[int]string{2: "r1", 3: "r1", 4: "r1", 7: "post"} {
		if node := whole.Nodes[index]; node.Parent == nil || node.Parent.ID != ids[parent] {
			t.Errorf("%s stands under %+v, want %s", order[index], node.Parent, parent)
		}
	}
	for limit := 1; limit <= len(order); limit++ {
		var got []string
		var after *displaymodel.IssueTreeEnd
		for range len(order) + 1 {
			page, err := source.Conversation(ctx, after, limit, keepConversationText)
			if err != nil {
				t.Fatal(err)
			}
			if page.Listed != len(order)-len(got) {
				t.Fatalf("pages of %d: after %v the walk lists %d nodes, want %d", limit, got, page.Listed, len(order)-len(got))
			}
			got = append(got, named(page.Nodes)...)
			if page.Listed <= len(page.Nodes) {
				break
			}
			last := page.Nodes[len(page.Nodes)-1]
			after = &displaymodel.IssueTreeEnd{Kind: last.Kind, ID: last.ID}
		}
		if !slices.Equal(got, order) {
			t.Fatalf("pages of %d read %v, want %v", limit, got, order)
		}
	}
}

func keepConversationText(_ model.Actor, text string) string { return text }

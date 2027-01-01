package issuetree

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const (
	conversationScaleIssue  = "CONV-1"
	conversationScaleReads  = 30
	conversationScaleAgent  = `{"kind":"session","id":"scale-agent"}`
	conversationScalePerson = `{"kind":"user","id":"alice"}`
	conversationScaleItems  = 5000
	conversationFirstBound  = 200 * time.Millisecond
	conversationLastBound   = time.Second
)

type conversationScale struct {
	name   string
	chain  int
	listed int
}

var (
	conversationTreeScale  = conversationScale{name: "a tree of 500 nodes in an issue of 5,000 items", listed: 500}
	conversationChainScale = conversationScale{name: "a chain of 1,000 levels in an issue of 5,000 items", chain: 1000, listed: 1002}
)

type conversationSeeder struct {
	t   *testing.T
	ctx context.Context
	tx  pgx.Tx
}

func (s conversationSeeder) exec(what, sql string, args ...any) {
	s.t.Helper()
	if _, err := s.tx.Exec(s.ctx, sql, args...); err != nil {
		s.t.Fatalf("%s: %v", what, err)
	}
}

func seedConversationScale(t *testing.T, ctx context.Context, tx pgx.Tx, scale conversationScale) {
	t.Helper()
	s := conversationSeeder{t: t, ctx: ctx, tx: tx}
	s.exec("turn jit off", `set local jit = off`)
	s.exec("the project", `insert into projects (key, name, default_assignee) values ('CONV', 'Conversation scale', 'alice')`)
	s.exec("the issues", `insert into issues (key, project_key, number, title, created_by, rank)
		select 'CONV-' || n, 'CONV', n, 'Issue ' || n, $1::jsonb, lpad(n::text, 8, '0')
		from generate_series(1, 51) n`, conversationScalePerson)
	s.exec("the nodes", `create temp table conversation_nodes (
		id text, kind text, parent_kind text, parent_id text, at timestamptz, serves text) on commit drop`)
	var tree int
	if scale.chain > 0 {
		tree = s.chain(scale.chain)
	} else {
		tree = s.wideTree()
	}
	s.background((conversationScaleItems - tree) / 5)
	s.otherIssues()
	s.nodes()
	var items int
	if err := tx.QueryRow(ctx, `select (select count(*) from comments where issue_key = $1) + (select count(*) from messages where issue_key = $1)
		+ (select count(*) from asks where issue_key = $1)`, conversationScaleIssue).Scan(&items); err != nil {
		t.Fatal(err)
	}
	if items != conversationScaleItems {
		t.Fatalf("the issue holds %d items, want %d", items, conversationScaleItems)
	}
	for _, table := range []string{"comments", "messages", "asks", "graph_nodes", "graph_tuples"} {
		s.exec("analyze "+table, "analyze "+table)
	}
}

func (s conversationSeeder) wideTree() int {
	s.t.Helper()
	s.exec("the placed roots", `create temp table conversation_placed on commit drop as
		select n, gen_random_uuid() as id, case when n % 2 = 1 then 'ask' else 'comment' end as kind,
			timestamptz '2026-12-01 00:00:00+00' + n * interval '7 minutes' as at
		from generate_series(1, 40) n`)
	s.exec("the placed asks", `insert into asks (id, issue_key, author, question, created_at)
		select id, $1, $2::jsonb, 'Question ' || n || repeat(' words', 24), at from conversation_placed where kind = 'ask'`,
		conversationScaleIssue, conversationScaleAgent)
	s.exec("the placed comments", `insert into comments (id, issue_key, author, body, created_at)
		select id, $1, $2::jsonb, 'Placed ' || n || repeat(' words', 24), at from conversation_placed where kind = 'comment'`,
		conversationScaleIssue, conversationScalePerson)
	s.exec("the places", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select kind, id::text, 'part_of', 'issue', $1, at, $2::jsonb, 0, true from conversation_placed`,
		conversationScaleIssue, conversationScaleAgent)
	s.exec("the replies to the placed roots", `create temp table conversation_replies on commit drop as
		select p.n, k, gen_random_uuid() as id, p.id as root, p.kind as root_kind, p.at + k * interval '10 seconds' as at
		from conversation_placed p cross join generate_series(1, 5) k`)
	s.exec("the replies' rows", `insert into comments (id, issue_key, author, body, created_at, reply_to, ask_id)
		select r.id, $1, (case when r.k % 2 = 0 then $2 else $3 end)::jsonb, 'Reply ' || r.k || repeat(' words', 24), r.at,
			case when r.root_kind = 'comment' then r.root end, case when r.root_kind = 'ask' then r.root end
		from conversation_replies r`, conversationScaleIssue, conversationScalePerson, conversationScaleAgent)
	s.exec("the threads a requirement brings in", `create temp table conversation_held on commit drop as
		select n, gen_random_uuid() as id, timestamptz '2026-12-02 00:00:00+00' + n * interval '7 minutes' as at
		from generate_series(1, 10) n`)
	s.exec("their roots", `insert into comments (id, issue_key, author, body, created_at)
		select id, $1, $2::jsonb, 'Held ' || n || repeat(' words', 24), at from conversation_held`,
		conversationScaleIssue, conversationScaleAgent)
	s.exec("their replies", `create temp table conversation_held_replies on commit drop as
		select h.n, k, gen_random_uuid() as id, h.id as root, h.at + k * interval '10 seconds' as at
		from conversation_held h cross join generate_series(1, 4) k`)
	s.exec("their replies' rows", `insert into comments (id, issue_key, author, body, created_at, reply_to)
		select r.id, $1, (case when r.k % 2 = 0 then $2 else $3 end)::jsonb, 'Held reply ' || r.k || repeat(' words', 24), r.at, r.root
		from conversation_held_replies r`, conversationScaleIssue, conversationScalePerson, conversationScaleAgent)
	s.exec("the requirements and checks", `with sources as (
			select r.id::text as parent_id, r.at, 2 as count from conversation_replies r where r.k = 1
			union all
			select r.id::text, r.at, 3 from conversation_held_replies r where r.k = 4
		), requirements as (
			select gen_random_uuid()::text as id, s.parent_id, s.at + interval '30 seconds' + k * interval '1 second' as at, k
			from sources s cross join lateral generate_series(1, s.count) k
		)
		insert into conversation_nodes (id, kind, parent_kind, parent_id, at, serves)
		select id, 'requirement', 'comment', parent_id, at, null from requirements
		union all
		select gen_random_uuid()::text, 'check', 'requirement', id, at + interval '10 seconds', id from requirements where k <= 2`)
	return 40 + 40*5 + 10 + 10*4
}

func (s conversationSeeder) chain(levels int) int {
	s.t.Helper()
	s.exec("the chain", `create temp table conversation_chain on commit drop as
		select n, gen_random_uuid() as id, case when n % 100 = 50 then 'ask' else 'comment' end as kind,
			timestamptz '2026-12-03 00:00:00+00' + n * interval '1 second' as at
		from generate_series(1, $1::int) n`, levels)
	s.exec("the chain's asks", `insert into asks (id, issue_key, author, question, created_at)
		select id, $1, $2::jsonb, 'Level ' || n || '?' || repeat(' words', 24), at from conversation_chain where kind = 'ask'`,
		conversationScaleIssue, conversationScaleAgent)
	s.exec("the chain's comments", `insert into comments (id, issue_key, author, body, created_at, reply_to, ask_id)
		select c.id, $1, (case when c.n % 2 = 0 then $2 else $3 end)::jsonb, 'Level ' || c.n || repeat(' words', 24), c.at,
			case when p.kind = 'comment' then p.id end, case when p.kind = 'ask' then p.id end
		from conversation_chain c left join conversation_chain p on p.n = c.n - 1
		where c.kind = 'comment'`, conversationScaleIssue, conversationScalePerson, conversationScaleAgent)
	s.exec("the chain's places", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'comment', id::text, 'part_of', 'issue', $1, at, $2::jsonb, 0, true from conversation_chain where n = 1
		union all
		select 'ask', c.id::text, 'part_of', 'comment', p.id::text, c.at, $2::jsonb, 0, true
		from conversation_chain c join conversation_chain p on p.n = c.n - 1 where c.kind = 'ask'`,
		conversationScaleIssue, conversationScaleAgent)
	s.exec("the requirement and check at its end", `with requirement as (
			select gen_random_uuid()::text as id, c.id::text as parent_id, c.at + interval '1 minute' as at
			from conversation_chain c where c.n = $1::int
		)
		insert into conversation_nodes (id, kind, parent_kind, parent_id, at, serves)
		select id, 'requirement', 'comment', parent_id, at, null from requirement
		union all
		select gen_random_uuid()::text, 'check', 'requirement', id, at + interval '10 seconds', id from requirement`, levels)
	return levels
}

func (s conversationSeeder) background(threads int) {
	s.t.Helper()
	s.exec("the threads outside the tree", `create temp table conversation_background on commit drop as
		select n, gen_random_uuid() as id, case n % 4 when 0 then 'message' when 1 then 'ask' else 'comment' end as kind,
			(case when n % 2 = 0 then $2 else $3 end)::jsonb as author,
			timestamptz '2026-11-01 00:00:00+00' + n * interval '1 minute' as at
		from generate_series(1, $1::int) n`, threads, conversationScalePerson, conversationScaleAgent)
	s.exec("their root comments", `insert into comments (id, issue_key, author, body, created_at)
		select id, $1, author, 'Root ' || n || repeat(' words', 24), at from conversation_background where kind = 'comment'`,
		conversationScaleIssue)
	s.exec("their asks", `insert into asks (id, issue_key, author, question, created_at)
		select id, $1, author, 'Question ' || n || repeat(' words', 24), at from conversation_background where kind = 'ask'`,
		conversationScaleIssue)
	s.exec("their root messages", `insert into messages (id, issue_key, author, body, created_at)
		select id, $1, author, 'Root ' || n || repeat(' words', 24), at from conversation_background where kind = 'message'`,
		conversationScaleIssue)
	s.exec("their comment replies", `insert into comments (issue_key, author, body, created_at, reply_to, ask_id)
		select $1, (case when k % 2 = 0 then $2 else $3 end)::jsonb, 'Reply ' || k || repeat(' words', 24), r.at + k * interval '1 second',
			case when r.kind = 'comment' then r.id end, case when r.kind = 'ask' then r.id end
		from conversation_background r cross join generate_series(1, 4) k where r.kind in ('comment', 'ask')`,
		conversationScaleIssue, conversationScalePerson, conversationScaleAgent)
	s.exec("their message replies", `insert into messages (issue_key, author, body, created_at, in_reply_to)
		select $1, (case when k % 2 = 0 then $2 else $3 end)::jsonb, 'Reply ' || k || repeat(' words', 24), r.at + k * interval '1 second', r.id
		from conversation_background r cross join generate_series(1, 4) k where r.kind = 'message'`,
		conversationScaleIssue, conversationScalePerson, conversationScaleAgent)
}

func (s conversationSeeder) otherIssues() {
	s.t.Helper()
	s.exec("the other issues' requirements and checks", `create temp table conversation_others on commit drop as
		select gen_random_uuid()::text as id, case when n % 3 = 0 then 'check' else 'requirement' end as kind,
			'CONV-' || (2 + n % 50) as issue, timestamptz '2026-12-01 00:00:00+00' + n * interval '1 second' as at
		from generate_series(1, 50000) n`)
	s.exec("their rows", `insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
		select kind, id, kind, 'project', 'proposed', '{}'::jsonb, at, $1::jsonb, 0, 'CONV' from conversation_others`, conversationScaleAgent)
	s.exec("their tuples", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select o.kind, o.id, v.kind, v.to_kind, v.to_id, o.at, $1::jsonb, 0, true
		from conversation_others o cross join lateral (values
			('of_issue', 'issue', o.issue), ('part_of', 'issue', o.issue), ('text', 'value', 'Another issue''s line ' || o.id),
			('state', 'value', 'proposed'), ('visibility', 'value', 'project'), ('project', 'value', 'CONV')
		) v(kind, to_kind, to_id)`, conversationScaleAgent)
}

func (s conversationSeeder) nodes() {
	s.t.Helper()
	s.exec("the nodes' rows", `insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
		select kind, id, kind, 'project', 'proposed', '{}'::jsonb, at, $1::jsonb, 0, 'CONV' from conversation_nodes`, conversationScaleAgent)
	s.exec("the nodes' tuples", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select n.kind, n.id, v.kind, v.to_kind, v.to_id, n.at, $2::jsonb, 0, true
		from conversation_nodes n cross join lateral (values
			('of_issue', 'issue', $1::text), ('part_of', n.parent_kind, n.parent_id), ('text', 'value', 'A spec line of ' || n.id),
			('place', 'value', 'a0'), ('state', 'value', 'proposed'), ('visibility', 'value', 'project'), ('project', 'value', 'CONV')
		) v(kind, to_kind, to_id)
		union all
		select n.kind, n.id, v.kind, v.to_kind, v.to_id, n.at, $2::jsonb, 0, true
		from conversation_nodes n cross join lateral (values
			('serves', 'requirement', n.serves), ('when', 'value', 'pre-merge'), ('run', 'value', 'go test ./...'),
			('negative_control', 'value', 'Break the export and see the check fail.')
		) v(kind, to_kind, to_id)
		where n.kind = 'check'`, conversationScaleIssue, conversationScaleAgent)
}

func conversationScaleSource(tx pgx.Tx) *StoreSource {
	return NewStoreSource(tx, conversationScaleIssue, model.Actor{Kind: "user", ID: "alice"}, model.Viewer{Person: "alice", Open: true, Sees: []string{"CONV"}})
}

func percentile(sorted []time.Duration, percent int) time.Duration {
	return sorted[min(len(sorted)*percent/100, len(sorted)-1)]
}

//nolint:paralleltest // it times reads in wall-clock time, which parallel tests' load on the same server would stretch.
func TestConversationReadsATreeOf500NodesInAnIssueOf5000ItemsInTime(t *testing.T) {
	readConversationScaleInTime(t, conversationTreeScale)
}

//nolint:paralleltest // it times reads in wall-clock time, which parallel tests' load on the same server would stretch.
func TestConversationReadsAChainOf1000LevelsInAnIssueOf5000ItemsInTime(t *testing.T) {
	readConversationScaleInTime(t, conversationChainScale)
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
	if first.Listed != scale.listed || len(first.Nodes) != ConversationLimit {
		t.Errorf("%s: the first page lists %d nodes and holds %d, want %d and %d", scale.name, first.Listed, len(first.Nodes), scale.listed, ConversationLimit)
	}
	var late *displaymodel.IssueTreeEnd
	seen := len(first.Nodes)
	for page := first; page.Listed > len(page.Nodes) && len(page.Nodes) > 0; {
		last := page.Nodes[len(page.Nodes)-1]
		late = &displaymodel.IssueTreeEnd{Kind: last.Kind, ID: last.ID}
		page, _ = read(late)
		seen += len(page.Nodes)
	}
	if seen != first.Listed {
		t.Errorf("%s: the pages hold %d nodes, want %d", scale.name, seen, first.Listed)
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
		bound := conversationLastBound
		if index == 0 {
			bound = conversationFirstBound
		}
		t.Logf("%s, %s: reads=%d p50=%s p90=%s", scale.name, name, len(took[index]), p50, p90)
		if p90 > bound {
			t.Errorf("%s, %s: p90 %s, past the bound of %s", scale.name, name, p90, bound)
		}
	}
}

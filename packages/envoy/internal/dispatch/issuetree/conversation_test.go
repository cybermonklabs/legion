package issuetree

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

const conversationPostRowsPerNode = 4

func TestTheConversationWalkReadsTheTreeByIndexAndNotTheIssue(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx := t.Context()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	seedConversationScale(t, ctx, tx, conversationTreeScale)
	source := conversationScaleSource(tx)
	statement := func(sql string) explaintest.Statement {
		return explaintest.Statement{SQL: sql, Args: []any{source.issue, source.actor, source.viewer}}
	}
	budget := float64(conversationPostRowsPerNode * conversationTreeScale.listed)
	check := func(tb testing.TB, mode string, plan json.RawMessage) {
		tb.Helper()
		for _, relation := range []string{"graph_tuples", "graph_nodes", "comments", "messages"} {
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
			if scan.Relation == "graph_tuples" && strings.Contains(scan.Cond, "from_id") && strings.Contains(scan.Cond, "'"+graphstore.AttributePlace+"'") {
				rankTuples = true
			}
		}
		if !issueTuples {
			tb.Errorf("under %s the walk reads the tuples into the issue by no index of tuples into a node:\n%s", mode, explaintest.Outline(tb, plan))
		}
		if !rankTuples {
			tb.Errorf("under %s the walk reads the places by no index of a node's own tuples:\n%s", mode, explaintest.Outline(tb, plan))
		}
		var posts float64
		for _, read := range explaintest.ScanReads(tb, plan) {
			if read.Relation == "comments" || read.Relation == "messages" || read.Relation == "asks" {
				posts += read.RowsRead
			}
		}
		if posts > budget {
			tb.Errorf("under %s the walk reads %.0f rows of posts for a tree of %d nodes in an issue of %d items, past %.0f:\n%s",
				mode, posts, conversationTreeScale.listed, conversationScaleItems, budget, explaintest.Outline(tb, plan))
		}
	}
	controls := map[string]string{
		"its issue read by an expression": strings.ReplaceAll(conversationWalk, `t.to_kind = 'issue' and t.to_id = $1`, `t.to_kind || '' = 'issue' and t.to_id = $1`),
		"its place read by an expression": strings.ReplaceAll(conversationWalk, `v.kind = 'place'`, `v.kind || '' = 'place'`),
		"its replies read by an expression": strings.ReplaceAll(conversationWalk, `from comments r where r.reply_to = `,
			`from comments r where coalesce(r.reply_to, r.answers) = `),
	}
	for _, mode := range explaintest.PlanCacheModes {
		plan := json.RawMessage(explaintest.ExplainBuffered(t, ctx, tx, statement(conversationWalk), mode, "json"))
		t.Logf("the walk's plan under %s:\n%s", mode, explaintest.ExplainBuffered(t, ctx, tx, statement(conversationWalk), mode, "text"))
		check(t, mode, plan)
	}
	for name, unindexed := range controls {
		if unindexed == conversationWalk {
			t.Fatalf("the control of %s found nothing to change", name)
		}
	}
	for _, mode := range explaintest.PlanCacheModes {
		for name, unindexed := range controls {
			control := json.RawMessage(explaintest.ExplainBuffered(t, ctx, tx, statement(unindexed), mode, "json"))
			explaintest.RequireControlFails(t, "the walk with "+name+" under "+mode, "the control",
				"a read of the tree by its indexes from one by another path", control,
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
		for _, value := range [][2]string{{"text", "The line " + n.name + "."}, {graphstore.AttributePlace, n.rank}, {"state", "proposed"}, {"visibility", "project"}, {"project", "CONV"}} {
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
	tuple("requirement", ids["moved"], graphstore.AttributePlace, "value", "b", true)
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

func TestTheConversationAsksForTheWriterOnlyOfAStateThatItsReaderSees(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx := t.Context()
	var ids map[string]string
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		ids = seedRankedConversation(t, ctx, tx)
		if _, err := tx.Exec(ctx, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('requirement', $1, 'state', 'value', 'gone', statement_timestamp(), $2::jsonb, 0)`, ids["r1"], conversationScaleAgent); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update graph_nodes set state = 'gone' where kind = 'requirement' and id = $1`, ids["r1"])
		return err
	}); err != nil {
		t.Fatalf("seed a requirement that its writer withdrew: %v", err)
	}
	storetest.LeaveWritersToEvents(t, db, graphstore.AttributeState)
	storetest.HideRowsWithoutWriters(t, db)
	alice := model.Actor{Kind: "user", ID: "alice"}
	viewer := model.Viewer{Person: "alice", Open: true, Sees: []string{"CONV"}}
	gone := []conversationRow{{kind: graphstore.KindRequirement, id: ids["r1"], aboveKind: graphstore.KindComment, aboveID: ids["post"]}}
	server := NewStoreSource(db.Pool, conversationScaleIssue, alice, viewer)
	if _, err := server.conversationNodes(ctx, gone, keepConversationText); err == nil || !strings.Contains(err.Error(), storetest.HiddenWriterAsked) {
		t.Errorf("the conversation read by the server, which sees the state: %v, want it to ask for the writer", err)
	}
	request := NewStoreSource(storetest.Request(t, db).Pool, conversationScaleIssue, alice, viewer)
	nodes, err := request.conversationNodes(store.WithViewer(ctx, store.Viewer{Person: "alice", Sees: []string{"CONV"}}), gone, keepConversationText)
	if err != nil {
		t.Fatalf("the conversation read by a reader who does not see the state: %v, want no question for its writer", err)
	}
	if nodes[0].State != stateRejected {
		t.Errorf("a gone requirement whose last state the reader does not see is %s, want %s", nodes[0].State, stateRejected)
	}
}

func keepConversationText(_ model.Actor, text string) string { return text }

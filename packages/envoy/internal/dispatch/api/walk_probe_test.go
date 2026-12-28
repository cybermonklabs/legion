package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A scratch measurement, never merged: the comment-ancestor walk that refs.ReplyBlockScopeColumn
// renders into scopedMessageReplyChainsQuery, on threads shaped as the press seed writes its agent
// and issue-message threads, and on replies that name a comment block at the end of a comment chain.

const (
	walkProbeRounds               = 60
	walkProbeWarmup               = 5
	walkProbeAgentReplies         = 91
	walkProbeEarlierConversations = 55
	walkProbeIssueReplies         = 857
)

type walkProbeVariant struct {
	name, sql string
}

type walkProbeRower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type walkProbeNode struct {
	depth, parent int
	fields        map[string]any
}

type walkProbeExplained struct {
	nodes               []walkProbeNode
	planning, execution float64
}

func walkProbeVariants(t *testing.T) []walkProbeVariant {
	t.Helper()
	full := scopedMessageReplyChainsQuery
	const probeID = "walk_probe.id"
	probe := refs.ScopeColumn("comment", probeID, "$2")
	prefix, suffix := "(select ", " as text_scope from (select "+probeID+" as id) scope_source)"
	if !strings.HasPrefix(probe, prefix) || !strings.HasSuffix(probe, suffix) {
		t.Fatalf("refs.ScopeColumn of a comment is not shaped as this probe reads it:\n%s", probe)
	}
	arm := " when 'comment' then " + strings.TrimSuffix(strings.TrimPrefix(probe, prefix), suffix)
	if count := strings.Count(full, arm); count != 1 {
		t.Fatalf("the statement holds the comment arm %d times, want once", count)
	}
	column := refs.ReplyBlockScopeColumn("listed.replies_to_block", "$2")
	if count := strings.Count(full, column); count != 1 {
		t.Fatalf("the statement holds the reply block scope column %d times, want once", count)
	}
	holder := store.CastableUUID(`split_part(split_part(listed.replies_to_block, '/', 2), '#', 1)`)
	messageOnly := `(case when split_part(listed.replies_to_block, '/', 1) = 'message' then ` +
		refs.ScopeColumn("message", holder, "$2") + ` end)`
	return []walkProbeVariant{
		{"the statement", full},
		{"the statement without the comment arm", strings.Replace(full, arm, "", 1)},
		{"the statement with a message-holder-only column", strings.Replace(full, column, messageOnly, 1)},
	}
}

func walkProbeFlatten(node map[string]any, depth, parent int, into *[]walkProbeNode) {
	at := len(*into)
	*into = append(*into, walkProbeNode{depth: depth, parent: parent, fields: node})
	children, _ := node["Plans"].([]any)
	for _, child := range children {
		if plan, ok := child.(map[string]any); ok {
			walkProbeFlatten(plan, depth+1, at, into)
		}
	}
}

func walkProbeExplain(t *testing.T, ctx context.Context, q walkProbeRower, options, statement string, args []any) walkProbeExplained {
	t.Helper()
	var raw []byte
	if err := q.QueryRow(ctx, "explain ("+options+", format json) "+statement, args...).Scan(&raw); err != nil {
		t.Fatalf("explain (%s) the statement: %v", options, err)
	}
	var plans []map[string]any
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("explain (%s) answered %d plans (%v):\n%s", options, len(plans), err, raw)
	}
	top, ok := plans[0]["Plan"].(map[string]any)
	if !ok {
		t.Fatalf("explain (%s) answered no plan:\n%s", options, raw)
	}
	explained := walkProbeExplained{}
	explained.planning, _ = plans[0]["Planning Time"].(float64)
	explained.execution, _ = plans[0]["Execution Time"].(float64)
	walkProbeFlatten(top, 0, -1, &explained.nodes)
	return explained
}

func (n walkProbeNode) text(key string) string {
	value, _ := n.fields[key].(string)
	return value
}

func (n walkProbeNode) number(key string) float64 {
	value, _ := n.fields[key].(float64)
	return value
}

func (n walkProbeNode) cond() string {
	if cond := n.text("Index Cond"); cond != "" {
		return cond
	}
	return n.text("Recheck Cond")
}

func (n walkProbeNode) String() string {
	var line strings.Builder
	line.WriteString(strings.Repeat("  ", n.depth) + n.text("Node Type"))
	for _, key := range []string{"Parent Relationship", "Subplan Name", "CTE Name", "Relation Name", "Alias", "Index Name"} {
		if value := n.text(key); value != "" {
			fmt.Fprintf(&line, " %s=%q", key, value)
		}
	}
	for _, key := range []string{"Index Cond", "Merge Cond", "Hash Cond", "Join Filter", "Recheck Cond", "Filter"} {
		if value := n.text(key); value != "" {
			if len(value) > 240 {
				value = value[:240] + "..."
			}
			fmt.Fprintf(&line, " [%s: %s]", key, value)
		}
	}
	loops := n.number("Actual Loops")
	fmt.Fprintf(&line, " rows/loop=%.2f loops=%.0f", n.number("Actual Rows"), loops)
	if _, timed := n.fields["Actual Total Time"]; timed {
		fmt.Fprintf(&line, " ms/loop=%.4f ms=%.4f", n.number("Actual Total Time"), n.number("Actual Total Time")*loops)
	}
	fmt.Fprintf(&line, " hit=%.0f read=%.0f", n.number("Shared Hit Blocks"), n.number("Shared Read Blocks"))
	return line.String()
}

func (e walkProbeExplained) span(root int) []int {
	members := []int{root}
	for at := root + 1; at < len(e.nodes) && e.nodes[at].depth > e.nodes[root].depth; at++ {
		members = append(members, at)
	}
	return members
}

func (e walkProbeExplained) relationsUnder(root int) []string {
	relations := []string{}
	for _, at := range e.span(root) {
		if relation := e.nodes[at].text("Relation Name"); relation != "" && !slices.Contains(relations, relation) {
			relations = append(relations, relation)
		}
	}
	slices.Sort(relations)
	return relations
}

func (e walkProbeExplained) reads(relation string) []int {
	var reads []int
	for at, node := range e.nodes {
		if node.text("Relation Name") == relation {
			reads = append(reads, at)
		}
	}
	return reads
}

func (e walkProbeExplained) commentArms() []int {
	var arms []int
	for _, node := range e.nodes {
		if node.text("Subplan Name") != "CTE walk" {
			continue
		}
		for up := node.parent; up >= 0; up = e.nodes[up].parent {
			if e.nodes[up].text("Parent Relationship") == "SubPlan" {
				if !slices.Contains(arms, up) {
					arms = append(arms, up)
				}
				break
			}
		}
	}
	return arms
}

func (e walkProbeExplained) stepReads() (keyed, unkeyed int) {
	for _, at := range e.reads("comments") {
		switch cond := e.nodes[at].cond(); {
		case strings.Contains(cond, "reply_to"):
			keyed++
		case cond == "":
			unkeyed++
		}
	}
	return keyed, unkeyed
}

func walkProbeReport(t *testing.T, label string, explained walkProbeExplained) {
	t.Helper()
	t.Logf("causes-p1 %s: planning %.3f ms, execution %.3f ms, %d plan nodes", label, explained.planning, explained.execution, len(explained.nodes))
	for at, node := range explained.nodes {
		if relationship := node.text("Parent Relationship"); relationship == "SubPlan" || relationship == "InitPlan" {
			t.Logf("causes-p1 %s: %s %q loops=%.0f rows/loop=%.2f reads %v", label, relationship, node.text("Subplan Name"),
				node.number("Actual Loops"), node.number("Actual Rows"), explained.relationsUnder(at))
		}
	}
	arms := explained.commentArms()
	if len(arms) == 0 {
		t.Errorf("causes-p1 %s: UNKNOWN: no CTE walk under a SubPlan, so the comment arm was not found", label)
		return
	}
	for _, arm := range arms {
		lines := []string{}
		for _, at := range explained.span(arm) {
			lines = append(lines, explained.nodes[at].String())
		}
		t.Logf("causes-p1 %s: the comment arm %q node by node:\n%s", label, explained.nodes[arm].text("Subplan Name"), strings.Join(lines, "\n"))
	}
	reads := explained.reads("comments")
	if len(reads) == 0 {
		t.Errorf("causes-p1 %s: UNKNOWN: the plan reads comments nowhere", label)
		return
	}
	loops, rows := 0.0, 0.0
	for _, at := range reads {
		node := explained.nodes[at]
		loops += node.number("Actual Loops")
		rows += node.number("Actual Rows") * node.number("Actual Loops")
	}
	verdict := "never executed"
	switch {
	case loops > 0 && rows == 0:
		verdict = "runs and reads 0 rows"
	case loops > 0:
		verdict = fmt.Sprintf("runs and reads %.0f rows", rows)
	}
	keyed, unkeyed := explained.stepReads()
	t.Logf("causes-p1 %s verdict: the comment arm %s (%d reads of comments, %.0f loops in all); reads of comments keyed by reply_to %d, with no index condition %d",
		label, verdict, len(reads), loops, keyed, unkeyed)
}

func walkProbePercentile(values []float64, share float64) float64 {
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	rank := int(math.Ceil(share*float64(len(sorted)))) - 1
	return sorted[max(rank, 0)]
}

func walkProbeSamples(values []float64) string {
	parts := make([]string, len(values))
	for at, value := range values {
		parts[at] = fmt.Sprintf("%.3f", value)
	}
	return strings.Join(parts, " ")
}

func walkProbeTimes(t *testing.T, ctx context.Context, q walkProbeRower, label string, variants []walkProbeVariant, args []any) {
	t.Helper()
	planning := make([][]float64, len(variants))
	execution := make([][]float64, len(variants))
	for round := range walkProbeWarmup + walkProbeRounds {
		for step := range variants {
			at := (round + step) % len(variants)
			explained := walkProbeExplain(t, ctx, q, "analyze, timing off, summary", variants[at].sql, args)
			if explained.planning <= 0 || explained.execution <= 0 {
				t.Fatalf("causes-p1 %s: UNKNOWN: %s reported planning %.3f ms and execution %.3f ms", label, variants[at].name, explained.planning, explained.execution)
			}
			if round >= walkProbeWarmup {
				planning[at] = append(planning[at], explained.planning)
				execution[at] = append(execution[at], explained.execution)
			}
		}
	}
	for at, variant := range variants {
		t.Logf("causes-p1 %s times: %s: %d plans, planning p50 %.3f ms p90 %.3f ms; execution p50 %.3f ms p90 %.3f ms",
			label, variant.name, len(planning[at]), walkProbePercentile(planning[at], 0.5), walkProbePercentile(planning[at], 0.9),
			walkProbePercentile(execution[at], 0.5), walkProbePercentile(execution[at], 0.9))
		t.Logf("causes-p1 %s samples: %s: planning ms %s", label, variant.name, walkProbeSamples(planning[at]))
		t.Logf("causes-p1 %s samples: %s: execution ms %s", label, variant.name, walkProbeSamples(execution[at]))
	}
	for at := 1; at < len(variants); at++ {
		t.Logf("causes-p1 %s difference: %s minus %s: planning p50 %+.3f ms, p90 %+.3f ms; execution p50 %+.3f ms, p90 %+.3f ms",
			label, variants[0].name, variants[at].name,
			walkProbePercentile(planning[0], 0.5)-walkProbePercentile(planning[at], 0.5),
			walkProbePercentile(planning[0], 0.9)-walkProbePercentile(planning[at], 0.9),
			walkProbePercentile(execution[0], 0.5)-walkProbePercentile(execution[at], 0.5),
			walkProbePercentile(execution[0], 0.9)-walkProbePercentile(execution[at], 0.9))
	}
}

func walkProbeTextPlan(t *testing.T, ctx context.Context, conn *pgx.Conn, statement string, args []any) string {
	t.Helper()
	rows, err := conn.Query(ctx, "explain (analyze, buffers, summary) "+statement, args...)
	if err != nil {
		t.Fatalf("explain the statement as text: %v", err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the text plan: %v", err)
	}
	return strings.Join(lines, "\n")
}

func walkProbeCensus(t *testing.T, database *store.Store, label string, seeds any) int64 {
	t.Helper()
	var none, message, comment, other int64
	if err := database.Pool.QueryRow(context.Background(), `
		with recursive replies as (
			select id, replies_to_block from messages where in_reply_to = any($1::uuid[])
			union all
			select m.id, m.replies_to_block from replies r join messages m on m.in_reply_to = r.id
		), listed as (
			select replies_to_block from replies
			union all
			select replies_to_block from messages where id = any($1::uuid[])
		)
		select count(*) filter (where replies_to_block is null),
		       count(*) filter (where replies_to_block like 'message/%'),
		       count(*) filter (where replies_to_block like 'comment/%'),
		       count(*) filter (where replies_to_block not like 'message/%' and replies_to_block not like 'comment/%')
		from listed`, seeds).Scan(&none, &message, &comment, &other); err != nil {
		t.Fatalf("count the listed rows by the block they name: %v", err)
	}
	t.Logf("causes-p1 %s census: listed rows naming no block %d, a message block %d, a comment block %d, another holder %d",
		label, none, message, comment, other)
	return none + message + comment + other
}

func walkProbeMeasure(t *testing.T, database *store.Store, label string, args []any, timed bool) {
	t.Helper()
	ctx := context.Background()
	variants := walkProbeVariants(t)
	listed := walkProbeCensus(t, database, label, args[0])
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection: %v", err)
	}
	defer connection.Release()
	conn := connection.Conn()
	walkProbeReport(t, label+" at default planner settings", walkProbeExplain(t, ctx, conn, "analyze, buffers, summary", variants[0].sql, args))
	t.Logf("causes-p1 %s text plan at default planner settings:\n%s", label, walkProbeTextPlan(t, ctx, conn, variants[0].sql, args))
	if timed {
		walkProbeTimes(t, ctx, conn, label, variants, args)
	}
	answered := statementRows(t, database, variants[0].sql, args...)
	if int64(len(answered)) != listed {
		t.Errorf("causes-p1 %s: the statement answers %d rows where the census counted %d listed rows", label, len(answered), listed)
	}
	for _, variant := range variants[1:] {
		rows := statementRows(t, database, variant.sql, args...)
		t.Logf("causes-p1 %s rows: %s answers %d rows, the statement %d; the same rows: %t",
			label, variant.name, len(rows), len(answered), slices.Equal(rows, answered))
	}
}

func walkProbeAnalyze(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), "analyze messages, comments, message_deliveries"); err != nil {
		t.Fatalf("analyze the fixture's tables: %v", err)
	}
}

func walkProbeRoute(t *testing.T, handler http.Handler, trace *dismissedScaleTrace, target string) []any {
	t.Helper()
	trace.take()
	ctx := context.WithValue(context.Background(), dismissedScaleTraced{}, true)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, newDispatchRequest(t, http.MethodGet, target, nil, "alice").WithContext(ctx))
	sent := trace.take()
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	var found [][]any
	for _, statement := range sent {
		if statement.sql == scopedMessageReplyChainsQuery {
			found = append(found, statement.args)
		}
	}
	t.Logf("causes-p1 GET %s sent %d statements the trace saw, %d of them the scoped message reply chains statement", target, len(sent), len(found))
	if len(found) == 0 || len(found[0]) != 2 {
		t.Fatalf("causes-p1 GET %s: UNKNOWN: the scoped statement was sent %d times, want at least once with two arguments", target, len(found))
	}
	for at, arguments := range found {
		seeds, _ := arguments[0].([]string)
		t.Logf("causes-p1 GET %s statement %d bound %d seed ids; the first is measured", target, at+1, len(seeds))
	}
	return found[0]
}

func TestWalkProbeSeededAgentConversation(t *testing.T) {
	t.Parallel()
	trace := &dismissedScaleTrace{}
	handler, database, root, reply, _ := directConversationOn(t, "alice", testServerOptions{tracer: trace})
	for n := 1; n <= walkProbeAgentReplies; n++ {
		if response := reply(fmt.Sprintf("Reply %d of the session's longest conversation.", n)); response.Code != http.StatusCreated {
			t.Fatalf("reply %d: status=%d body=%s", n, response.Code, response.Body.String())
		}
	}
	var written int64
	if err := database.Pool.QueryRow(context.Background(), agentScaleHistory, 1, walkProbeEarlierConversations).Scan(&written); err != nil {
		t.Fatalf("write the session's earlier conversations: %v", err)
	}
	t.Logf("causes-p1 agent fixture: conversation %s with %d replies through POST /api/v1/messages/{id}/reply, and %d rows of %d earlier conversations",
		root.ID, walkProbeAgentReplies, written, walkProbeEarlierConversations)
	walkProbeAnalyze(t, database)
	args := walkProbeRoute(t, handler, trace, "/api/v1/agents/s1/messages")
	walkProbeMeasure(t, database, "agent window", args, true)
}

func TestWalkProbeSeededIssueMessageThreads(t *testing.T) {
	t.Parallel()
	trace := &dismissedScaleTrace{}
	handler, database, _ := newTestServer(t, testServerOptions{tracer: trace})
	issue := createInteractionIssue(t, handler, "PRESS", "Press", "# Spec\n\nThe spec.\n")
	ctx := context.Background()
	for _, thread := range []struct {
		label  string
		blocks bool
	}{
		{"issue-message thread", false},
		{"issue-message thread with message-block replies", true},
	} {
		root := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "The thread's first paragraph.\n\nIts second paragraph."}, "alice")
		first := map[string]any{"body": "Message reply 2.", "in_reply_to": root.ID}
		if thread.blocks {
			first["in_reply_to_block"] = "b1"
		}
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", first, "bob"); response.Code != http.StatusCreated {
			t.Fatalf("the %s's first reply: status=%d body=%s", thread.label, response.Code, response.Body.String())
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into messages (issue_key, author, body, in_reply_to, replies_to_block, created_at)
			select $1, '{"kind":"user","id":"bob"}'::jsonb, 'Reply ' || g || '.', $2::uuid,
			       case when $3::boolean and g % 6 = 0 then 'message/' || $2::text || '#b1' end,
			       now() + g * interval '1 millisecond'
			from generate_series(2, $4::int) g`, issue.Key, root.ID, thread.blocks, walkProbeIssueReplies); err != nil {
			t.Fatalf("write the %s's other replies: %v", thread.label, err)
		}
		walkProbeAnalyze(t, database)
		args := walkProbeRoute(t, handler, trace, "/api/v1/issues/"+issue.Key+"/messages/"+root.ID)
		walkProbeMeasure(t, database, thread.label, args, true)
	}
}

func walkProbeCommentBlockThread(t *testing.T, database *store.Store, issueKey string, depth int) string {
	t.Helper()
	ctx := context.Background()
	var parent *string
	for n := 1; n <= depth; n++ {
		var id string
		if err := database.Pool.QueryRow(ctx, `
			insert into comments (issue_key, author, body, reply_to, created_at)
			values ($1, '{"kind":"user","id":"alice"}'::jsonb, $2, $3::uuid, now() - interval '2 days' + $4::int * interval '1 second')
			returning id::text`, issueKey, fmt.Sprintf("Comment %d of a chain of %d.", n, depth), parent, n).Scan(&id); err != nil {
			t.Fatalf("comment %d of a chain of %d: %v", n, depth, err)
		}
		parent = &id
	}
	var root string
	if err := database.Pool.QueryRow(ctx, `
		with root as (
			insert into messages (issue_key, author, body, created_at)
			values ($1, '{"kind":"user","id":"alice"}'::jsonb, $2, now() - interval '1 day')
			returning id, created_at
		), reply as (
			insert into messages (issue_key, author, body, in_reply_to, replies_to_block, created_at)
			select $1, '{"kind":"user","id":"bob"}'::jsonb, 'A reply that names a comment block.', id,
			       'comment/' || $3::text || '#b1', created_at + interval '1 minute'
			from root
		)
		select id::text from root`, issueKey, fmt.Sprintf("A message whose reply names the last comment of a chain of %d.", depth), *parent).Scan(&root); err != nil {
		t.Fatalf("the message whose reply names a comment block at depth %d: %v", depth, err)
	}
	return root
}

func TestWalkProbeCommentBlockDepths(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "WALK", "Comment block replies", "# Spec\n\nThe spec.\n")
	alice := refs.VisibilityArg(model.Actor{ID: "alice", Kind: "user"})
	var version string
	if err := database.Pool.QueryRow(context.Background(), "select version()").Scan(&version); err != nil {
		t.Fatalf("read the server version: %v", err)
	}
	t.Logf("causes-p1 postgres: %s", version)
	var deepest []any
	for _, depth := range []int{1, 8, 64} {
		root := walkProbeCommentBlockThread(t, database, issue.Key, depth)
		walkProbeAnalyze(t, database)
		args := []any{[]string{root}, alice}
		walkProbeMeasure(t, database, fmt.Sprintf("comment block at depth %d", depth), args, depth == 64)
		deepest = args
	}

	ctx := context.Background()
	statement := walkProbeVariants(t)[0].sql
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection: %v", err)
	}
	defer connection.Release()
	settled := walkProbeExplain(t, ctx, connection.Conn(), "analyze, buffers, summary", statement, deepest)
	if loops := func() float64 {
		total := 0.0
		for _, at := range settled.reads("comments") {
			total += settled.nodes[at].number("Actual Loops")
		}
		return total
	}(); loops > 0 {
		t.Logf("causes-p1 control 2 holds: at depth 64 the comment arm reads comments in %.0f loops", loops)
	} else {
		t.Errorf("causes-p1 control 2 FAILED: at depth 64 no read of comments ran, so this probe cannot see an executed walk")
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the walks test's settings: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "set local enable_seqscan = off; set local enable_nestloop = off"); err != nil {
		t.Fatalf("disable sequential scans and nested loops: %v", err)
	}
	constrained := walkProbeExplain(t, ctx, tx, "analyze, buffers, summary", statement, deepest)
	walkProbeReport(t, "comment block at depth 64 under the walks test's settings", constrained)
	if keyed, unkeyed := constrained.stepReads(); keyed == 0 && unkeyed > 0 {
		t.Logf("causes-p1 control 1 holds: under the walks test's settings the walk reads comments with no index condition %d times and keyed by reply_to 0 times", unkeyed)
	} else {
		t.Errorf("causes-p1 control 1 FAILED: under the walks test's settings the walk reads comments keyed by reply_to %d times and with no index condition %d times", keyed, unkeyed)
	}
}

package events

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The thread a reply's write walks: a root on the spec and wideThreadReplies replies by
// threadWriters sessions and a person. recipients.MaxDepth of the replies form a chain, each under
// the one before, so its deepest comment is as deep as a walk reads; the rest are under the root
// and the chain's comments. threadLeavers of the writers left the thread, and threadFollowers other
// sessions follow it. Each leaver wrote once more after its leave, in a thread of its own, as a
// session that leaves one thread goes on writing in others: a leave stands only where no comment
// of its session in the thread is later than it, and a session that wrote nothing since the leave
// needs no walk of the thread to tell.
const (
	wideThreadReplies = 320
	threadWriters     = 80
	threadLeavers     = 20
	threadFollowers   = 20
)

// seedWideThread writes a thread on issue whose root comments on spec, the issue's document, and
// answers the id of the deepest comment of its chain.
func seedWideThread(t *testing.T, database *store.Store, issue, spec string) string {
	t.Helper()
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var chain []string
	if err := database.Pool.QueryRow(ctx, `
		with chain as (
			select n, gen_random_uuid() as id from generate_series(0, $4::integer) n
		), written as (
			insert into comments (id, issue_key, author, body, reply_to, anchor, created_at)
			select c.id, $1, jsonb_build_object('kind', 'session', 'id', 'thread-writer-' || c.n % $5),
			       'Comment ' || c.n || ' of the chain.', p.id,
			       case when c.n = 0 then jsonb_build_object('artifact_id', $2::text) end,
			       $3::timestamptz + make_interval(secs => c.n)
			from chain c left join chain p on p.n = c.n - 1
		)
		select array_agg(id::text order by n) from chain
	`, issue, spec, base, recipients.MaxDepth, threadWriters).Scan(&chain); err != nil {
		t.Fatalf("write the chain of %s's thread: %v", issue, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body, reply_to, created_at)
		select $1,
		       case when k % 10 = 0 then '{"kind":"user","id":"bob"}'::jsonb
		            else jsonb_build_object('kind', 'session', 'id', 'thread-writer-' || k % $5) end,
		       'Reply ' || k || '.', ($2::uuid[])[1 + k % $6], $3::timestamptz + make_interval(secs => 100 + k)
		from generate_series(1, $4::integer) k
	`, issue, chain, base, wideThreadReplies-recipients.MaxDepth, threadWriters, recipients.MaxDepth); err != nil {
		t.Fatalf("write the replies of %s's thread: %v", issue, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into comment_thread_follows (comment_id, session_id, follows, since)
		select $1::uuid, 'thread-writer-' || k, false, $2::timestamptz + interval '1 day'
		from generate_series(1, $3::integer) k
		union all
		select $1::uuid, 'thread-follower-' || k, true, $2::timestamptz + interval '1 day'
		from generate_series(1, $4::integer) k
	`, chain[0], base, threadLeavers, threadFollowers); err != nil {
		t.Fatalf("write the leaves and follows of %s's thread: %v", issue, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body, created_at)
		select $1, jsonb_build_object('kind', 'session', 'id', 'thread-writer-' || k), 'Elsewhere, after leaving.',
		       $2::timestamptz + interval '1 day 1 hour'
		from generate_series(1, $3::integer) k
	`, issue, base, threadLeavers); err != nil {
		t.Fatalf("write the leavers' later comments on %s: %v", issue, err)
	}
	return chain[len(chain)-1]
}

// The comments of other threads, on PP-2: crowdThreads roots of crowdReplies replies each, some
// thirty times the wide thread's rows. Over the thread's rows alone the planner reads comments
// whole in a few pages, so a read of comments that runs once for each leaver of the thread costs
// little; over this many it costs what it costs over a table larger than one thread, and the
// budget sees it.
const (
	crowdThreads = 1000
	crowdReplies = 9
)

// seedCrowd writes the crowd of threads on issue.
func seedCrowd(t *testing.T, database *store.Store, issue string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		with threads as (
			select r, gen_random_uuid() as id from generate_series(1, $2::integer) r
		)
		insert into comments (id, issue_key, author, body, reply_to, created_at)
		select case when k = 0 then t.id else gen_random_uuid() end, $1,
		       jsonb_build_object('kind', 'session', 'id', 'crowd-writer-' || (t.r + k) % 50),
		       'Comment ' || k || ' of thread ' || t.r || '.', case when k > 0 then t.id end,
		       timestamptz '2026-11-01' + make_interval(secs => k)
		from threads t cross join generate_series(0, $3::integer) k
	`, issue, crowdThreads, crowdReplies); err != nil {
		t.Fatalf("write the threads of %s: %v", issue, err)
	}
}

// statementBuffers is the shared buffers, hit and read, that every node of plan, one plan of a
// statement, ran on: its root's, which hold those of every node the root ran, and those of each
// CTE that no node of the plan scans. Such a CTE is a data-modifying one, which Postgres runs to
// its end after the root, so the root's buffers hold none of its work.
func statementBuffers(t *testing.T, plan json.RawMessage) float64 {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	scanned := map[string]bool{}
	for _, node := range nodes {
		if node.CTE != "" {
			scanned[node.CTE] = true
		}
	}
	buffers := nodes[0].SharedHitBlocks + nodes[0].SharedReadBlocks
	for _, node := range nodes {
		if name, ok := strings.CutPrefix(node.SubplanName, "CTE "); ok && !scanned[name] {
			buffers += node.SharedHitBlocks + node.SharedReadBlocks
		}
	}
	return buffers
}

// tableRowsRead is the rows the nodes of plan that read relation's table read of it, each node's
// RowsRead (explaintest.ScanReads), and not the entries a Bitmap Index Scan read of its index.
func tableRowsRead(t *testing.T, plan json.RawMessage, relation string) float64 {
	t.Helper()
	var rows float64
	for _, read := range explaintest.ScanReads(t, plan) {
		if read.Node.Relation == relation {
			rows += read.RowsRead
		}
	}
	return rows
}

// The budget of the write's statement, per write and plan-cache mode: the shared buffers, hit and
// read, its plan may run on (statementBuffers). Each is about twice what the statement runs on over
// this seed, so a read that comes to run once for each row of another passes it, such as a walk of
// the thread for each of its leavers, where a small change of plan does not.
var writeBufferBudgets = map[string]map[string]float64{
	replyWrite:    {"force_custom_plan": 9000, "force_generic_plan": 9200},
	documentWrite: {"force_custom_plan": 1250, "force_generic_plan": 1250},
}

// The two writes the budget is held over.
const (
	replyWrite    = "a person's reply to the deepest comment of the thread"
	documentWrite = "a person's comment that heads a thread on the spec"
)

// A person's comment on an issue with no route and no claimant runs the reads of the write's
// statement that grow with the data: arm 3 reads every version of the issue's spec and each
// version's credits, arm 4a walks the replied thread up and down to recipients.MaxDepth and reads
// the credits of the thread's document, and arm 4b reads every version of the commented document.
// One event takes arm 4a or arm 4b, by whether it replies, so the budget is held over two writes on
// PP-1, whose spec holds largeSpecVersions versions: a reply to the deepest comment of a thread of
// wideThreadReplies replies on the spec, and a comment on the spec that heads a thread. PP-2 holds
// as large a spec, so a read of the spec's versions that loses its index reads twice the rows, and
// the crowd of comments (seedCrowd). Each statement is the one Broker.QueueAppend builds, explained
// after the event's insert under each plan-cache mode, as the planner plans it for this seed with
// no setting of its own.
//
// The budget is the work the statement does, not the time it takes: the shared buffers its plan
// ran on (writeBufferBudgets), every page it asked for, cached or not, which no load of the runner
// moves, so the test runs beside the others in every run. A reading of the clock is the runner's
// load as much as the statement's, which only benchtime's timing lane holds and CI never runs.
// Each write also reads the spec's versions once for arm 3 and once for arm 4a or 4b, and no more:
// a read of them that loses its index, or runs once for each row of another, reads more, and a
// statement that reads none measured nothing.
func TestTheWritesStatementStaysWithinItsBudgetOverALargeDocumentAndAWideThread(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	spec := seedLargeSpec(t, database, "PP-1")
	seedLargeSpec(t, database, "PP-2")
	deepest := seedWideThread(t, database, "PP-1", spec)
	seedCrowd(t, database, "PP-2")
	settleStatistics(t, database)
	person := model.Actor{Kind: "user", ID: "alice"}
	writes := map[string]model.Event{
		replyWrite: {IssueKey: new("PP-1"), Type: "comment.created", Actor: person, Payload: map[string]any{
			"id": "00000000-0000-4000-8000-0000000073e2", "body": "Below the deepest reply.", "reply_to": deepest,
		}},
		documentWrite: {IssueKey: new("PP-1"), Type: "comment.created", Actor: person, Payload: map[string]any{
			"id": "00000000-0000-4000-8000-0000000073e3", "body": "On the spec.", "anchor": map[string]any{"artifact_id": spec},
		}},
	}
	noSetup := func(pgx.Tx) {}

	for _, name := range []string{replyWrite, documentWrite} {
		before, statement := writeOfEvent(t, writes[name])
		for _, mode := range explaintest.PlanCacheModes {
			plan := explainAfterTheEvent(t, database, noSetup, before, statement, mode)
			buffers, budget := statementBuffers(t, plan), writeBufferBudgets[name][mode]
			versions, comments := tableRowsRead(t, plan, "artifact_versions"), tableRowsRead(t, plan, "comments")
			t.Logf("the write's statement of %s under %s runs on %.0f shared buffers, at most %.0f, and reads %.0f rows of artifact_versions and %.0f of comments",
				name, mode, buffers, budget, versions, comments)
			if buffers > budget {
				t.Errorf("the write's statement of %s under %s runs on %.0f shared buffers, want at most %.0f:\n%s",
					name, mode, buffers, budget, explaintest.Outline(t, plan))
			}
			if versions < largeSpecVersions || versions > 2*largeSpecVersions {
				t.Errorf("the write's statement of %s under %s reads %.0f rows of artifact_versions, want from %d to %d, each of the spec's versions once or twice:\n%s",
					name, mode, versions, largeSpecVersions, 2*largeSpecVersions, explaintest.Outline(t, plan))
			}
		}
	}
}

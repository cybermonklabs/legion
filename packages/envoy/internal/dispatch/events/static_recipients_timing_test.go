package events

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/recipients"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

// A leave stands only where no comment of its session in the thread is later than
// it. A session that wrote nothing since the leave needs no thread walk, so each
// leaver also writes a later comment in another thread.
const (
	wideThreadReplies = 320
	threadWriters     = 80
	threadLeavers     = 20
	threadFollowers   = 20
)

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

// Over the thread's rows alone the planner reads comments whole in a few pages,
// so a read of comments that runs once for each leaver costs little. This crowd
// makes that work visible to the budget.
//
// The two triggers that mark a comment for the lists showing it take most of the crowd's time and
// write only tables that the statement does not read, so they stay off in the test's own database.
// Every trigger of the schema that sets a column of comments stays on: over narrower rows the
// statement gets another plan, and the budget misses that work. The rows have no node: the statement
// reads none, and the budget was measured without them.
const (
	crowdThreads = 1000
	crowdReplies = 9
)

func seedCrowd(t *testing.T, database *store.Store, issue string) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		alter table comments disable trigger comments_watermark, disable trigger comments_scope_marks
	`); err != nil {
		t.Fatalf("disable the comment list triggers: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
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

// Postgres runs unscanned data-modifying CTEs to completion after the root,
// so the root's buffers exclude their work.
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

// Bitmap Index Scan entries are not table rows.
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

// Each budget is about twice what the statement runs on over this seed, so a read
// that comes to run once for each row of another passes it, such as a walk of the
// thread for each of its leavers, where a small change of plan does not.
var writeBufferBudgets = map[string]map[string]float64{
	replyWrite:    {"force_custom_plan": 9000, "force_generic_plan": 9200},
	documentWrite: {"force_custom_plan": 1250, "force_generic_plan": 1250},
}

const (
	replyWrite    = "a person's reply to the deepest comment of the thread"
	documentWrite = "a person's comment that heads a thread on the spec"
)

// Shared-buffer counts do not vary with runner load as elapsed time does.
// Each write reads the spec for arm 3 and arm 4a or 4b; more reads expose lost
// indexes or per-row rescans, while no reads would measure no spec-credit work.
func TestTheWritesStatementStaysWithinItsBudgetOverALargeDocumentAndAWideThread(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	facts.LetRowsDiffer(t, database.Pool)
	seedEventOwners(t, database)
	spec := seedLargeSpec(t, database, "PP-1")
	seedLargeSpec(t, database, "PP-2")
	deepest := seedWideThread(t, database, "PP-1", spec)
	seedCrowd(t, database, "PP-2")
	person := model.Actor{Kind: "user", ID: "alice"}
	writes := map[string]model.Event{
		replyWrite: {IssueKey: new("PP-1"), Type: "comment.created", Actor: person, Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: "00000000-0000-4000-8000-0000000073e2", Body: "Below the deepest reply.", ReplyTo: &deepest,
		}}},
		documentWrite: {IssueKey: new("PP-1"), Type: "comment.created", Actor: person, Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: "00000000-0000-4000-8000-0000000073e3", Body: "On the spec.", Anchor: &model.Anchor{ArtifactID: spec},
		}}},
	}
	noSetup := func(pgx.Tx) {}

	for _, name := range []string{replyWrite, documentWrite} {
		before, statement := writeOfEvent(t, database, writes[name])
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

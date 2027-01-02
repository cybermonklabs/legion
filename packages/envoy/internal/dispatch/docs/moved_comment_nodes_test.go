package docs

import (
	"context"
	"math/rand/v2"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func TestTheMovedPostsTickGivesAMessageOfThePreviousReleaseItsCommentsNode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := blockIndexService(t)
	facts.LetRowsDiffer(t, database.Pool)
	const session = "ses_rolled_conversation"
	var message string
	if err := database.Pool.QueryRow(ctx, `
		insert into messages (issue_key, author, body, target) values (null, '{"kind":"user","id":"alice"}', 'Directly.', 'session:' || $1)
		returning id::text
	`, session).Scan(&message); err != nil {
		t.Fatalf("send the direct message as the release before: %v", err)
	}
	if left := commentsNamingNoNode(t, database); left != 1 {
		t.Fatalf("%d comment(s) name no node before the tick, want the message's", left)
	}

	if wait := service.movedPostsTick(ctx); wait != BlockIndexReconcileInterval {
		t.Errorf("the tick asked for the next one after %s, want %s: it left nothing", wait, BlockIndexReconcileInterval)
	}

	if left := commentsNamingNoNode(t, database); left != 0 {
		t.Errorf("%d comment(s) name no node after the tick, want none", left)
	}
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindComment, message)
	if want := []string{"person:alice", "session:" + session}; err != nil || !held || node.State != graphstore.StateLive || node.Project != "" ||
		!slices.Equal(slices.Sorted(slices.Values(node.Parties)), want) {
		t.Errorf("the node of comment %s is %+v (held %t, %v), want it live between %v", message, node, held, err, want)
	}
}

func TestTheMovedPostsTickComesAgainSoonWhileCommentsNameNoNode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := blockIndexService(t)
	facts.LetRowsDiffer(t, database.Pool)
	const bound = movedPostsCommentBatches * 200
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body)
		select 'CORE-1', '{"kind":"user","id":"alice"}', 'Remark ' || n from generate_series(1, $1::int) n
	`, bound+1); err != nil {
		t.Fatalf("write one comment more than a tick gives its node: %v", err)
	}
	if wait, left := service.movedPostsTick(ctx), commentsNamingNoNode(t, database); wait != blockIndexStep || left != 1 {
		t.Fatalf("the first tick asked for the next one after %s and left %d comment(s) naming no node, want %s and one", wait, left, blockIndexStep)
	}
	if wait, left := service.movedPostsTick(ctx), commentsNamingNoNode(t, database); wait != BlockIndexReconcileInterval || left != 0 {
		t.Errorf("the next tick asked for the next one after %s and left %d comment(s) naming no node, want %s and none", wait, left, BlockIndexReconcileInterval)
	}
}

func commentsNamingNoNode(t *testing.T, database *store.Store) int {
	t.Helper()
	var left int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from comments where node_kind is null`).Scan(&left); err != nil {
		t.Fatalf("count the comments naming no node: %v", err)
	}
	return left
}

// TestNodePassStockCost measures the moved posts' tick over a stock of copied posts: each tick's
// time, and how long a write of one issue waits for that issue's lock meanwhile.
func TestNodePassStockCost(t *testing.T) {
	ctx := context.Background()
	database, service := blockIndexService(t)
	facts.LetRowsDiffer(t, database.Pool)
	const issues, stock, fillers = 4000, 16000, 50000
	seeded := time.Now()
	for _, statement := range []string{
		`insert into issues (key, project_key, number, title, created_by, rank)
		 select 'CORE-' || n, 'CORE', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'V' || lpad(n::text, 6, '0')
		 from generate_series(10, 9 + ` + strconv.Itoa(issues) + `) n`,
		`select set_config('dispatch.mirroring', 'on', true);
		 insert into comments (issue_key, author, body, created_at, moved, direct_session_id)
		 select case when n % 10 > 0 then 'CORE-' || (10 + n % ` + strconv.Itoa(issues) + `) end,
		        case when n % 3 = 0 then jsonb_build_object('kind', 'user', 'id', 'person-' || n % 50)
		             else jsonb_build_object('kind', 'session', 'id', 'ses_author_' || n % 2000) end,
		        repeat('A copied post of some length. ', 20), now() - n * interval '1 minute', true,
		        case when n % 10 = 0 then 'ses_direct_' || n % 500 end
		 from generate_series(1, ` + strconv.Itoa(stock) + `) n`,
		`insert into events (issue_key, seq, type, actor, payload, notify)
		 select issue_key, case when issue_key is null then 0 else row_number() over (partition by issue_key order by created_at) end,
		        'message.created', author, jsonb_build_object('id', id::text, 'body', body), false
		 from comments where moved`,
		`insert into events (issue_key, seq, type, actor, payload, notify)
		 select 'CORE-1', n, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false from generate_series(1, ` + strconv.Itoa(fillers) + `) n`,
		`analyze comments, events, issues, graph_nodes, graph_tuples`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the stock: %v\n%s", err, statement)
		}
	}
	t.Logf("NODEPASS seeded %d posts on %d issues in %s", commentsNamingNoNode(t, database), issues, time.Since(seeded))

	stop, done := make(chan struct{}), make(chan error, 1)
	waits := make(chan time.Duration, 100000)
	go func() {
		for {
			select {
			case <-stop:
				done <- nil
				return
			case <-time.After(5 * time.Millisecond):
			}
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				done <- err
				return
			}
			asked := time.Now()
			err = store.LockOwners(ctx, tx, store.IssueOwner("CORE-"+strconv.Itoa(10+rand.IntN(issues))))
			waits <- time.Since(asked)
			if rollback := tx.Rollback(ctx); err == nil {
				err = rollback
			}
			if err != nil {
				done <- err
				return
			}
		}
	}()
	waited := func() []time.Duration {
		var read []time.Duration
		for len(waits) > 0 {
			read = append(read, <-waits)
		}
		slices.Sort(read)
		return read
	}
	report := func(what string, took []time.Duration) {
		if len(took) == 0 {
			t.Logf("NODEPASS %s: none", what)
			return
		}
		var sum time.Duration
		for _, one := range took {
			sum += one
		}
		t.Logf("NODEPASS %s: n=%d mean=%s median=%s p99=%s max=%s", what, len(took), sum/time.Duration(len(took)),
			took[len(took)/2], took[len(took)*99/100], took[len(took)-1])
	}
	time.Sleep(time.Second)
	report("lock waits with no tick", waited())

	var ticks []time.Duration
	var written int64
	tick := func() bool {
		started := time.Now()
		did, err := service.ReconcileMovedPosts(ctx)
		if err != nil {
			t.Fatalf("the tick: %v", err)
		}
		ticks, written = append(ticks, time.Since(started)), written+did.CommentNodes
		return did.More
	}
	for range 10 {
		tick()
	}
	slices.Sort(ticks)
	report("ticks of four batches", ticks)
	report("lock waits during the ticks", waited())

	var held string
	if err := database.Pool.QueryRow(ctx, `
		select issue_key from (select id, issue_key from comments where node_kind is null and node_address is null order by id limit 200) batch
		where issue_key is not null order by issue_key collate "C" desc limit 1`).Scan(&held); err != nil {
		t.Fatalf("choose the issue to hold: %v", err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.LockOwners(ctx, tx, store.IssueOwner(held)); err != nil {
		t.Fatal(err)
	}
	freed := make(chan error, 1)
	go func() {
		time.Sleep(5 * time.Second)
		freed <- tx.Rollback(ctx)
	}()
	ticks = nil
	tick()
	if err := <-freed; err != nil {
		t.Fatal(err)
	}
	report("the tick beside one issue held for 5 s ("+held+")", ticks)
	report("lock waits beside it", waited())

	ticks = nil
	for tick() {
	}
	slices.Sort(ticks)
	report("the other ticks", ticks)
	ticks = nil
	tick()
	report("a tick with nothing left", ticks)
	close(stop)
	if err := <-done; err != nil {
		t.Fatalf("the writer beside the ticks: %v", err)
	}
	var nodes, tuples int
	if err := database.Pool.QueryRow(ctx, `select (select count(*) from graph_nodes), (select count(*) from graph_tuples)`).Scan(&nodes, &tuples); err != nil {
		t.Fatal(err)
	}
	t.Logf("NODEPASS wrote %d rows, left %d, and the store holds %d nodes and %d tuples", written, commentsNamingNoNode(t, database), nodes, tuples)
}

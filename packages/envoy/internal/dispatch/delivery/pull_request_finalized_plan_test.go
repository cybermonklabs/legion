package delivery

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const (
	finalizedEventsIndex  = "events_pull_request_finalized"
	finalizedPlanIssues   = 4
	finalizedPlanEvents   = 3000
	finalizedPlanPulls    = 160
	finalizedPlanRecorded = 40
)

func requireFinalizedLookupByIndex(t testing.TB, plan json.RawMessage, subject string, lookups, most float64) {
	t.Helper()
	var ran, read float64
	for _, scan := range explaintest.ScanReads(t, plan) {
		if scan.Relation != "events" {
			continue
		}
		ran, read = ran+scan.Node.Loops, read+scan.RowsRead
		if scan.Node.Index != finalizedEventsIndex || !strings.Contains(scan.Node.IndexCond, "issue_key") {
			t.Errorf("%s looks for the earlier event by %s on `%s`, want %s by issue_key:\n%s",
				subject, scan.Node, scan.Node.IndexCond, finalizedEventsIndex, explaintest.Outline(t, plan))
		}
	}
	if ran != lookups {
		t.Errorf("%s ran %v lookups, want one for each of the %v finished pull requests:\n%s", subject, ran, lookups, explaintest.Outline(t, plan))
	}
	if read > most {
		t.Errorf("%s read %v events, want at most %v:\n%s", subject, read, most, explaintest.Outline(t, plan))
	}
}

func TestTheFinalizedLookupReadsNoOtherEventOfTheIssue(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	for number := range finalizedPlanIssues {
		seedHeadIssue(t, ctx, pool, 500+number)
	}
	if _, err := pool.Exec(ctx, `insert into events (issue_key, seq, type, actor, payload, notify)
		select 'HEAD-' || 500 + i, s, 'comment.created', '{"kind":"system","id":"test"}', '{}', false
		from generate_series(0, $1::int - 1) i cross join generate_series(1, $2::int) s`, finalizedPlanIssues, finalizedPlanEvents); err != nil {
		t.Fatalf("seed the events of the issues: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into pull_request_heads
		(repo, number, head_sha, head_ref, base_ref, state, merge_commit_sha, issue_key, attribution_complete, attribution_source)
		select 'acme/widgets', n, md5(n::text), 'work-' || n, 'main', 'merged', md5('merge ' || n), 'HEAD-' || 500 + n % $1::int, true, 'branch'
		from generate_series(1, $2::int) n`, finalizedPlanIssues, finalizedPlanPulls); err != nil {
		t.Fatalf("seed the finished pull requests: %v", err)
	}
	repos, numbers := make([]string, finalizedPlanPulls), make([]int, finalizedPlanPulls)
	for i := range numbers {
		repos[i], numbers[i] = "acme/widgets", i+1
	}
	callers := []struct {
		name      string
		statement explaintest.Statement
	}{
		{"a repository's default branch", explaintest.Statement{SQL: finalizedCorrections, Args: []any{"acme/widgets", 0, finalizedPlanPulls}}},
		{"the written heads", explaintest.Statement{SQL: finalizedWrittenHeads, Args: []any{repos, numbers}}},
	}
	check := func(t *testing.T, state string, most float64) {
		t.Helper()
		if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze events, pull_request_heads`); err != nil {
			t.Fatal(err)
		}
		for _, caller := range callers {
			for _, mode := range explaintest.PlanCacheModes {
				subject := caller.name + " with " + state + " under " + mode
				requireFinalizedLookupByIndex(t, explaintest.ExplainBuffered(t, ctx, pool, caller.statement, mode, "json"), subject, finalizedPlanPulls, most)
			}
		}
	}
	check(t, "no earlier event", 0)
	if _, err := pool.Exec(ctx, `insert into events (issue_key, seq, type, actor, payload, notify)
		select issue_key, $1::int + number, $2, '{"kind":"system","id":"test"}',
			jsonb_build_object('repository', repo, 'number', number, 'state', state, 'protected', false), false
		from pull_request_heads where number <= $3::int`, finalizedPlanEvents, FinalizedEventType, finalizedPlanRecorded); err != nil {
		t.Fatalf("seed the earlier events: %v", err)
	}
	check(t, "some earlier events", finalizedPlanPulls*finalizedPlanRecorded/finalizedPlanIssues)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if _, err := tx.Exec(ctx, "drop index "+finalizedEventsIndex); err != nil {
		t.Fatal(err)
	}
	for _, caller := range callers {
		plan := json.RawMessage(explaintest.ExplainBuffered(t, ctx, tx, caller.statement, "force_custom_plan", "json"))
		explaintest.RequireControlFails(t, caller.name, "without the index", "a lookup that reads the issue's other events", plan, func(t testing.TB) {
			requireFinalizedLookupByIndex(t, plan, caller.name, finalizedPlanPulls, finalizedPlanPulls*finalizedPlanRecorded/finalizedPlanIssues)
		})
	}
}

// A pass works out the blockers of up to attributionMovesTogether merges ahead of their write, while it holds the locks of
// what they name. Each of them looks at each other merge of the pass, so what it reads follows the pairs of those merges and
// not every merge of the repository.
func TestTheJoinedBlockerReadLeavesTheRepositorysOtherMergesUnread(t *testing.T) {
	t.Parallel()
	const unrelated, most, mostOfAPair = 5000, 200, 3
	pool, ctx := deliveryTestPool(t)
	storetest.SeedMergeSources(t, pool)
	blockEachMergedIssue(t, ctx, pool)
	storetest.SeedUnrelatedMerges(t, pool, unrelated)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	stored := finalizedEventsOfStoredPulls(t, ctx, tx)
	together := []model.Event{stored[storetest.MergeSourcesChain]}
	for _, number := range slices.Backward(slices.Sorted(maps.Keys(stored))) {
		if len(together) == attributionMovesTogether {
			break
		}
		together = append(together, stored[number])
	}
	for _, pass := range []struct {
		name      string
		merges    []model.Event
		predicted bool
	}{
		{"one written merge", together[:1], false},
		{"one merge ahead of its write", together[:1], true},
		{"a whole pass ahead of its write", together, true},
	} {
		recorded := &explaintest.RecordedTx{Tx: tx}
		blockers, err := joinedFinalizationBlockers(ctx, recorded, pass.merges, pass.predicted)
		if err != nil || len(blockers) != 3 {
			t.Fatalf("%s: the merge that three pull requests merged through delivers the blockers %v, want their three issues: %v", pass.name, blockers, err)
		}
		statement := recorded.Holding(t, "merge_targets")
		bound := float64(most + mostOfAPair*len(pass.merges)*len(pass.merges))
		for _, mode := range explaintest.PlanCacheModes {
			plan := explaintest.ExplainBuffered(t, ctx, tx, statement, mode, "json")
			var read float64
			for _, scan := range explaintest.ScanReads(t, plan) {
				if scan.Relation == "pull_request_heads" {
					read += scan.RowsRead
				}
			}
			t.Logf("%s under %s: %.0f rows for %d merges", pass.name, mode, read, len(pass.merges))
			if read == 0 || read > bound {
				t.Errorf("%s under %s, beside %d other merges: the read of %d takes %.0f rows of pull_request_heads, want some and at most %.0f:\n%s",
					pass.name, mode, unrelated, len(pass.merges), read, bound, explaintest.Outline(t, plan))
			}
		}
	}
}

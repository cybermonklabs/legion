//go:build testhooks

package going_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestEveryReadOfARunsLeaseEndReadsItsRowsByKey: each statement that reads a run's lease end
// reads going_requests and graph_nodes by a probe of an index's key, once for each row that drives
// it, under a custom plan and a generic one. It plans them first beside 4,000 run nodes with no
// rows, one in twenty live and the rest gone, as most of a history is, before going_requests is
// analyzed and with sequential scans off, where a join of the lease to the run's node reads all of
// graph_nodes_interaction_live; then beside 2,000 runs with rows, half with a lease and half of the
// earlier build with none.
// The sweep of the overdue runs reads every live run once, as its own set: that one read is its own.
func TestEveryReadOfARunsLeaseEndReadsItsRowsByKey(t *testing.T) {
	t.Parallel()
	rig := newGoingRig(t)
	ctx := testwait.Context(t)
	pool := rig.Database.Pool
	run := rig.Record(t, "whose lease ends next?")
	credential, err := access.CredentialArgument(signedInAsker)
	if err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, rig.Database, "run nodes with no rows, one in twenty live", `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		select $1, gen_random_uuid()::text, $1, $2, case when n % 20 = 0 then $3 else $4 end, jsonb_build_object($5::text, $6::text),
		       now() - n * interval '1 minute', '{"kind":"user","id":"alice"}', 0
		from generate_series(1, 4000) n`,
		graphstore.KindInteraction, graphstore.VisibilityAuthor, graphstore.StateLive, graphstore.StateGone,
		graphstore.AttributeSource, graphstore.SourceGoingRequests)
	analyzeForPlans(t, ctx, pool, "graph_nodes")
	keys := explaintest.NewIndexKeys(pool)
	byKey := map[string]string{"going_requests": "going_requests_pkey", "graph_nodes": explaintest.AnyIndex}
	pastTheHour := []any{contracts.GoingRequestTTL.Seconds(), apigoing.GoingGoneBatchForTest, nil}
	reads := []leaseEndRead{
		{name: "the read of a run", statement: explaintest.Statement{SQL: apigoing.GoingRequestReadForTest, Args: []any{run.ID, credential, nil}}},
		{name: "the read of whether a run is live", statement: explaintest.Statement{SQL: apigoing.GoingRunLiveForTest, Args: []any{run.ID}}},
		{name: "the renewal of a lease", statement: explaintest.Statement{SQL: apigoing.GoingRunRenewalForTest, Args: []any{run.ID, apigoing.GoingRunLeaseForTest.Seconds()}}},
		{name: "the stream's read of a run's state", statement: explaintest.Statement{SQL: apigoing.GoingRunStateOfForTest, Args: []any{run.ID, nil}}},
		{name: "the sweep of the overdue runs", sweeps: true, statement: explaintest.Statement{SQL: apigoing.GoingOverdueRunsForTest, Args: []any{nil, core.MaintenanceSweepBatch}}},
		{name: "the sweep of the runs past the hour", statement: explaintest.Statement{SQL: apigoing.GoingRunsPastTheHourForTest, Args: pastTheHour}},
	}
	rowless := []explaintest.Statement{{SQL: "set local enable_seqscan = off"}}
	planEachLeaseEndRead(t, ctx, pool, keys, byKey, "beside live nodes with no rows, with sequential scans off", rowless, reads)
	explaintest.RequireTheCheckFails(t, ctx, pool, keys, byKey,
		"the sweep of the runs past the hour with the lease end read through a join of the run's node", explaintest.PlanCacheModes, rowless,
		explaintest.Statement{SQL: leaseEndThroughTheNode(t, apigoing.GoingRunsPastTheHourForTest), Args: pastTheHour})

	facts.Exec(t, pool, `
		insert into going_requests (author, project, words, created_at, ends_at, lease_ends_at)
		select '{"kind":"user","id":"alice"}', '', 'a run for the planner ' || n, now() - n * interval '1 minute',
		       now() - n * interval '1 minute' + interval '20 minutes',
		       case when n % 2 = 0 then now() - n * interval '1 minute' + interval '30 seconds' end
		from generate_series(1, 2000) n`)
	analyzeForPlans(t, ctx, pool, "graph_nodes", "going_requests")
	planEachLeaseEndRead(t, ctx, pool, keys, byKey, "beside 2,000 runs with rows", nil, reads)
}

type leaseEndRead struct {
	name      string
	statement explaintest.Statement
	sweeps    bool
}

func planEachLeaseEndRead(t *testing.T, ctx context.Context, pool *store.Pool, keys *explaintest.IndexKeys, byKey map[string]string,
	condition string, before []explaintest.Statement, reads []leaseEndRead,
) {
	t.Helper()
	for _, read := range reads {
		for _, mode := range explaintest.PlanCacheModes {
			plan := explaintest.ExplainAfter(t, ctx, pool, before, read.statement, mode, "json")
			forbidden, allowed := explaintest.UnprobedReads(t, keys, plan, byKey)
			if read.sweeps {
				forbidden, allowed = theSweepsOwnRead(forbidden, allowed)
			}
			if len(forbidden) > 0 {
				t.Errorf("%s %s under %s reads a table other than by a probe of its key, or again for each row:\n  %s\nplan:\n%s",
					read.name, condition, mode, strings.Join(forbidden, "\n  "), explaintest.ExplainAfter(t, ctx, pool, before, read.statement, mode, "text"))
				continue
			}
			t.Logf("%s %s under %s:\n  %s", read.name, condition, mode, strings.Join(allowed, "\n  "))
		}
	}
}

func leaseEndThroughTheNode(t *testing.T, statement string) string {
	t.Helper()
	today := apigoing.GoingLeaseEndForTest("r")
	if strings.Count(statement, today) != 1 {
		t.Fatalf("the statement holds the lease end %q %d times, not once:\n%s", today, strings.Count(statement, today), statement)
	}
	return strings.Replace(statement, today, `(select coalesce(lease.lease_ends_at, node.ends_at) from going_requests lease
		join going_request_facts node on node.id = lease.id::text where lease.id = (r.id)::uuid)`, 1)
}

func analyzeForPlans(t *testing.T, ctx context.Context, pool *store.Pool, tables ...string) {
	t.Helper()
	for _, table := range tables {
		if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze `+table); err != nil {
			t.Fatalf("analyze %s before planning the reads: %v", table, err)
		}
	}
}

func theSweepsOwnRead(forbidden, allowed []string) ([]string, []string) {
	var kept []string
	own := false
	for _, one := range forbidden {
		if !own && strings.Contains(one, "graph_nodes") && strings.Contains(one, " ran 1 time(s)") {
			own = true
			allowed = append(allowed, "the sweep's own set: "+one)
			continue
		}
		kept = append(kept, one)
	}
	return kept, allowed
}

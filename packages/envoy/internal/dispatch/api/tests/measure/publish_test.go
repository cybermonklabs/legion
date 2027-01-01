//go:build testhooks

package measure_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/holdmeasure"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	measureRounds = 3
	basePull      = 1000
)

var publishSections = []holdmeasure.Starter{
	{Name: "serial", Contains: "select serial from check_state_serials where issue_key = $1"},
	{Name: "read published", Contains: "from check_states s"},
	{Name: "read workflow", Contains: "i.closed_at is null, i.last_seq"},
	{Name: "loop over heads", Contains: "delete from check_state_pull_scope_owed"},
	{Name: "loop over heads", Contains: "update check_states set ci_result_id"},
	{Name: "loop over heads", Contains: "insert into check_state_sets"},
	{Name: "gone heads", Contains: "delete from check_states held using"},
	{Name: "gone heads", Contains: "delete from check_state_sets held using"},
	{Name: "marks and stamps", Contains: "insert into check_state_serials as held"},
	{Name: "marks and stamps", Contains: "delete from check_states_owed"},
	{Name: "commit", Contains: "=commit"},
}

type measuredHeads struct {
	issue, artifact, repo string
	heads                 int
	checks                []string
	version               int
	results               string
	first                 []delivery.HeadStatesForTest
	scope                 []string
}

func measuredChecks(count int) []string {
	ids := make([]string, count)
	for index := range ids {
		ids[index] = fmt.Sprintf("n%02d", index+1)
	}
	return ids
}

func measuredBlocks(count int) string {
	var blocks strings.Builder
	for _, id := range measuredChecks(count) {
		blocks.WriteString(apitest.CheckStatesBlock(id, apitest.CiCheckOrdinary+` ci_check="acme-unit"`, "The server keeps the rule "+id+" names.") + "\n")
	}
	return blocks.String()
}

func (m measuredHeads) computed() *delivery.CheckStatesComputedForTest {
	heads := append([]delivery.HeadStatesForTest(nil), m.first...)
	for n := 1; n <= m.heads; n++ {
		states := make([]delivery.CheckStateAtForTest, len(m.checks))
		for index, check := range m.checks {
			states[index] = *delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{
				Check: check, State: model.PassStandsNo, Reason: model.PassSubjectReasonFail, Version: 1,
				CiJobName: "acme-unit (3)", CiLogURL: "https://github.com/acme/widgets/actions/runs/1234567890/job/" + m.results + check,
			})
			*delivery.CheckStateAtCiResultForTest(&states[index]) = m.results + "-" + check
		}
		heads = append(heads, *delivery.NewHeadStatesForTest(delivery.HeadStatesFieldsForTest{
			Checks: m.checks, Head: fmt.Sprintf("%040x", n), PullRequests: []int{basePull + n}, Repo: m.repo, States: states,
			VerificationVersion: m.version,
			PullChecks:          []workflowstore.PullCheckScope{{Repository: m.repo, Number: basePull + n, Branch: fmt.Sprintf("change-%d", n), Checks: m.checks}},
		}))
	}
	return delivery.NewCheckStatesComputedForTest(delivery.CheckStatesComputedFieldsForTest{Artifact: &m.artifact, Heads: heads, PullScopeOwed: m.scope})
}

func settleMarks(t *testing.T, database *store.Store, issue string) []int64 {
	t.Helper()
	holdmeasure.Seed(t, database.Pool, `delete from check_states_owed where issue_key = $1`, issue)
	holdmeasure.Seed(t, database.Pool, `select check_states_owe($1)`, issue)
	var marks []int64
	if err := database.Pool.QueryRow(context.Background(), `select array(select id from check_states_owed where issue_key = $1)`, issue).Scan(&marks); err != nil {
		t.Fatal(err)
	}
	return marks
}

func settleOnce(t *testing.T, settler *delivery.CheckStatesSettlerForTest, database *store.Store, tracer *holdmeasure.Tracer, issue string, computed *delivery.CheckStatesComputedForTest) (holdmeasure.Hold, int, int, time.Duration) {
	t.Helper()
	marks := settleMarks(t, database, issue)
	ctx := poolguard.WithTransactionTracking(context.Background())
	tracer.Reset()
	settled, err := delivery.CheckStatesSettlerPublishForTest(settler, ctx, issue, marks, 0, *computed)
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	holds := tracer.Holds()
	if len(holds) == 0 {
		t.Fatal("the tracer saw no transaction that took an owner lock")
	}
	longest := holds[0]
	t.Logf("MEASURE last part | ms %s | trips %d", holdmeasure.Millis(holds[len(holds)-1].Held()), holds[len(holds)-1].Trips())
	for _, hold := range holds {
		if hold.Held() > longest.Held() {
			longest = hold
		}
	}
	return longest, delivery.CheckStatesSettledEventsForTest(&settled), delivery.CheckStatesSettledPartsForTest(&settled), delivery.CheckStatesSettledLongestForTest(&settled)
}

func seedHeads(t *testing.T, settler *delivery.CheckStatesSettlerForTest, database *store.Store, tracer *holdmeasure.Tracer, m *measuredHeads) {
	t.Helper()
	whole := m.heads
	head := fmt.Sprintf("%040x", 1)
	apitest.WriteHead(t, database, m.repo, basePull+1, head, "open", m.issue)
	m.heads = 1
	settleOnce(t, settler, database, tracer, m.issue, m.computed())
	m.heads = whole
	each, copies := len(m.checks), whole-1
	if copies == 0 {
		return
	}
	series := fmt.Sprintf(`select n, lpad(to_hex(n + 1), 40, '0') as head, n * %d as later from generate_series(1, %d) n`, each, copies)
	pull := fmt.Sprintf(`(%d + n)`, basePull+1)
	holdmeasure.Copy(t, database.Pool, "events", `held.issue_key = $1 and held.type = 'check.state_changed' and held.payload->>'head' = $2`, series,
		`src || jsonb_build_object('seq', (src->>'seq')::bigint + later, 'published_at', now(), 'payload', src->'payload' ||
			jsonb_build_object('head', head, 'serial', (src#>>'{payload,serial}')::bigint + later, 'pull_requests', jsonb_build_array(`+pull+`)))`, m.issue, head)
	holdmeasure.Copy(t, database.Pool, "check_states", `held.issue_key = $1 and held.head_sha = $2`, series,
		`src || jsonb_build_object('head_sha', head, 'event_seq', (src->>'event_seq')::bigint + later)`, m.issue, head)
	holdmeasure.Copy(t, database.Pool, "check_state_sets", `held.issue_key = $1 and held.head_sha = $2`, series,
		`src || jsonb_build_object('head_sha', head, 'event_seq', (src->>'event_seq')::bigint + later, 'pull_requests', jsonb_build_array(`+pull+`),
			'pull_checks', src->'pull_checks' || jsonb_build_object('event_seq', (src#>>'{pull_checks,event_seq}')::bigint + later,
				'pulls', jsonb_build_array(src#>'{pull_checks,pulls,0}' || jsonb_build_object('number', `+pull+`, 'branch', 'change-' || (n + 1)))))`, m.issue, head)
	holdmeasure.Copy(t, database.Pool, "pull_request_heads", `held.repo = $1 and held.number = $2`, series,
		`src || jsonb_build_object('number', `+pull+`, 'head_sha', head, 'head_ref', 'change-' || (n + 1), 'pull_request_id', (src->>'pull_request_id')::bigint + n)`, m.repo, basePull+1)
	later := each * copies
	holdmeasure.Seed(t, database.Pool, `update issues set last_seq = last_seq + $2 where key = $1`, m.issue, later)
	holdmeasure.Seed(t, database.Pool, `update check_state_serials set serial = serial + $2, verification_serial = verification_serial + $2 where issue_key = $1`, m.issue, later)
	holdmeasure.Seed(t, database.Pool, `update events set published_at = now() where published_at is null`)
	holdmeasure.Settle(t, database.Pool)
}

func measureSettles(t *testing.T, settler *delivery.CheckStatesSettlerForTest, database *store.Store, tracer *holdmeasure.Tracer, label string, m *measuredHeads, list bool) {
	t.Helper()
	kinds := []struct {
		name   string
		change func(round int)
	}{
		{"nothing changed", func(int) {}},
		{"each set changed without an event", func(int) { m.version++ }},
		{"each CI result changed", func(round int) { m.results = fmt.Sprintf("result-%d", round) }},
	}
	if m.first != nil {
		kinds = append(kinds, struct {
			name   string
			change func(round int)
		}{"one pull request's head moved (a scope mark)", func(int) {
			holdmeasure.Seed(t, database.Pool, `delete from check_state_pull_scope_owed where issue_key = $1`, m.issue)
			holdmeasure.Seed(t, database.Pool, `insert into check_state_pull_scope_owed (issue_key, generation) values ($1, pg_current_xact_id())`, m.issue)
			if err := database.Pool.QueryRow(context.Background(), `select array(select generation::text from check_state_pull_scope_owed where issue_key = $1)`, m.issue).Scan(&m.scope); err != nil {
				t.Fatal(err)
			}
		}})
	}
	for _, kind := range kinds {
		var slowest holdmeasure.Hold
		for round := range measureRounds {
			kind.change(round)
			hold, events, parts, longest := settleOnce(t, settler, database, tracer, m.issue, m.computed())
			t.Logf("MEASURE settle | %s | %s | round %d | ms %s | trips %d | statements %d | events %d | parts %d | logged longest ms %s", label, kind.name, round+1,
				holdmeasure.Millis(hold.Held()), hold.Trips(), hold.Queued(), events, parts, holdmeasure.Millis(longest))
			if hold.Held() > slowest.Held() {
				slowest = hold
			}
			if round == 0 && kind.name == "nothing changed" && events != 0 {
				t.Errorf("%s: a settle of what is stored wrote %d events, want none", label, events)
			}
		}
		slowest.Report(t, label+" | "+kind.name, publishSections)
		if list {
			slowest.List(t, label+" | "+kind.name, 60)
		}
	}
}

func TestMeasurePublishWithoutATaskWorkflow(t *testing.T) {
	for _, size := range []struct{ heads, checks int }{{900, 1}, {900, 10}, {9000, 1}} {
		t.Run(fmt.Sprintf("heads-%d-checks-%d", size.heads, size.checks), func(t *testing.T) {
			rig := testserver.NewCheckStatesRig(t, measuredBlocks(size.checks))
			tracer := &holdmeasure.Tracer{}
			served, _ := testserver.NewSettlerServerWith(t, storetest.TracedStore(t, rig.Database, tracer), apitest.SettlerServerOptions{})
			settler := rig.SettlerOf(t, *api.ServerDepsForTest(served), "measure", core.CheckStatesHooksForTest{})
			m := &measuredHeads{issue: rig.Issue, artifact: rig.Verification, repo: apitest.CiJobRepository, heads: size.heads, checks: measuredChecks(size.checks), version: 1, results: "seed"}
			seedHeads(t, settler, rig.Database, tracer, m)
			measureSettles(t, settler, rig.Database, tracer, fmt.Sprintf("no workflow, %d heads x %d checks", size.heads, size.checks), m, size.checks == 1)
		})
	}
}

func TestMeasureTheLockWaitInTheLoggedTransaction(t *testing.T) {
	rig := testserver.NewCheckStatesRig(t, measuredBlocks(1))
	tracer := &holdmeasure.Tracer{}
	served, _ := testserver.NewSettlerServerWith(t, storetest.TracedStore(t, rig.Database, tracer), apitest.SettlerServerOptions{})
	settler := rig.SettlerOf(t, *api.ServerDepsForTest(served), "measure", core.CheckStatesHooksForTest{})
	m := &measuredHeads{issue: rig.Issue, artifact: rig.Verification, repo: apitest.CiJobRepository, heads: 900, checks: measuredChecks(1), version: 1, results: "seed"}
	seedHeads(t, settler, rig.Database, tracer, m)
	hold := apitest.HoldIssueElsewhere(t, storetest.SecondProcess(t, rig.Database), rig.Issue)
	held := time.NewTimer(3 * time.Second)
	released := make(chan struct{})
	go func() {
		defer close(released)
		<-held.C
		hold.Release()
	}()
	measured, events, _, longest := settleOnce(t, settler, rig.Database, tracer, rig.Issue, m.computed())
	<-released
	t.Logf("MEASURE wait | another process held the lock for 3 s | events %d | lock asked to lock granted ms %s | granted to committed ms %s | logged longest_transaction ms %s",
		events, holdmeasure.Millis(measured.Granted.Sub(measured.Asked)), holdmeasure.Millis(measured.Held()), holdmeasure.Millis(longest))
}

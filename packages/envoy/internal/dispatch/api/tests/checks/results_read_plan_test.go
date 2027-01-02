//go:build testhooks

package checks_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type resultLookups struct {
	mu   sync.Mutex
	sent []explaintest.Statement
}

func (r *resultLookups) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if accesslog.TimingOf(ctx) != nil && strings.Contains(data.SQL, "check_block_id = any(") {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.sent = append(r.sent, explaintest.Statement{SQL: data.SQL, Args: data.Args})
	}
	return ctx
}

func (*resultLookups) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *resultLookups) take() []explaintest.Statement {
	r.mu.Lock()
	defer r.mu.Unlock()
	sent := r.sent
	r.sent = nil
	return sent
}

// A read of an issue's checks finds the results of its check nodes, and of the blocks moved to them,
// by index: no statement it sends scans the results of other checks, with no moved block or with
// one, as Dispatch's request role and as its owner, with a custom plan and with a generic one.
func TestAReadOfACheckNodesResultsScansNoOtherResult(t *testing.T) {
	t.Parallel()
	lookups := &resultLookups{}
	rig := newCheckNodeRig(t, "CNPLN", testserver.TestServerOptions{Tracer: lookups})
	moved := rig.siblingIssue("A block moved to a node")
	document := apitest.UploadDocument(t, rig.handler, "/api/v1/issues/"+moved, "verification.md", apitest.TwoChecks).Artifact.ID
	rig.recorded(moved, apitest.ResultBody("k2", "pass", apitest.HeadCommit, nil))
	movedNode := rig.check(moved, afterMergeWords, rig.requirement(moved), map[string]string{"when": "after_merge"})
	var refKey string
	if err := rig.database.Pool.QueryRow(t.Context(), `select ref_key from artifacts where id = $1`, document).Scan(&refKey); err != nil {
		t.Fatalf("read the document's graph key: %v", err)
	}
	apitest.PlantMovedTo(t, rig.database, refKey+"#k2", graphstore.KindCheck, strings.TrimPrefix(movedNode.Address, "dispatch://check/"))
	node := rig.check(rig.issue, afterMergeWords, rig.requirement(rig.issue), map[string]string{"when": "after_merge"})
	rig.recorded(rig.issue, apitest.ResultBody(node.Address, "pass", apitest.HeadCommit, nil))

	const others = 60000
	if err := pgx.BeginFunc(t.Context(), rig.database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
				check_version, check_revision, check_sha256, role, commit_sha, verdict, actor, observed)
			select $1, $1, case when n % 2 = 0 then '9c000000-0000-4000-8000-0000000000ff'::uuid end,
				case when n % 2 = 0 then 'other-' || n else 'dispatch://check/' || gen_random_uuid() end,
				(n % 2 = 0)::int, case when n % 2 = 1 then 1 end, repeat('f', 64), '', repeat('a', 40), 'pass',
				'{"kind":"user","id":"alice"}', repeat('x', 512)
			from generate_series(1, $2::int) n`, rig.issue, others)
		return err
	}); err != nil {
		t.Fatalf("store %d results of other checks: %v", others, err)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `analyze check_results`); err != nil {
		t.Fatalf("analyze check_results: %v", err)
	}

	asRequest := []string{
		`set local role dispatch_app`,
		`select set_config('dispatch.viewer_sees', 'CNPLN', true), set_config('dispatch.viewer_open', 'true', true)`,
	}
	for _, issue := range []struct{ name, key string }{{"a node", rig.issue}, {"a node with a moved block", moved}} {
		lookups.take()
		response := apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/"+issue.key+"/checks", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read the checks of %s: status=%d body=%s", issue.key, response.Code, response.Body.String())
		}
		sent := lookups.take()
		if len(sent) < 2 {
			t.Fatalf("the checks read of %s sent %d statements that find results by their checks, want the results and their retractions", issue.name, len(sent))
		}
		for _, statement := range sent {
			plans := map[string]func() []explaintest.Node{
				"the owner's custom plan": func() []explaintest.Node {
					return explaintest.Nodes(t, explaintest.AnalyzedPlanUnder(t, t.Context(), rig.database.Pool, statement.SQL, nil, statement.Args...))
				},
				"the request role's custom plan": func() []explaintest.Node {
					return explaintest.Nodes(t, explaintest.AnalyzedPlanUnder(t, t.Context(), rig.database.Pool, statement.SQL, asRequest, statement.Args...))
				},
				"the owner's generic plan": func() []explaintest.Node {
					return explaintest.Nodes(t, genericPlan(t, rig.database, statement))
				},
			}
			for name, plan := range plans {
				var blocks float64
				for _, scan := range plan() {
					if scan.Relation != "check_results" {
						continue
					}
					if scan.Type == "Seq Scan" {
						t.Errorf("%s: %s of a read of its checks scans check_results whole:\n%s", issue.name, name, statement.SQL)
					}
					blocks += scan.SharedHitBlocks + scan.SharedReadBlocks
				}
				if blocks > 100 {
					t.Errorf("%s: %s of a read of its checks touches %.0f buffers of check_results, want at most 100:\n%s",
						issue.name, name, blocks, statement.SQL)
				}
			}
		}
	}
}

func genericPlan(t *testing.T, database *store.Store, statement explaintest.Statement) []byte {
	t.Helper()
	literals := make([]string, len(statement.Args))
	for index, argument := range statement.Args {
		switch value := argument.(type) {
		case string:
			literals[index] = store.QuoteLiteral(value)
		case []string:
			quoted := make([]string, len(value))
			for at, element := range value {
				quoted[at] = `"` + element + `"`
			}
			literals[index] = store.QuoteLiteral("{" + strings.Join(quoted, ",") + "}")
		default:
			t.Fatalf("argument %d of %s is a %T", index+1, statement.SQL, argument)
		}
	}
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	for _, setup := range []string{`set local plan_cache_mode = force_generic_plan`, "prepare result_lookup as " + statement.SQL} {
		if _, err := tx.Exec(t.Context(), setup); err != nil {
			t.Fatalf("%s: %v", setup, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(t.Context(), "explain (analyze, buffers, format json) execute result_lookup("+strings.Join(literals, ", ")+")").Scan(&raw); err != nil {
		t.Fatalf("explain the generic plan of %s: %v", statement.SQL, err)
	}
	if _, err := tx.Exec(t.Context(), `deallocate result_lookup`); err != nil {
		t.Fatal(err)
	}
	return explaintest.OnePlan(t, raw)
}

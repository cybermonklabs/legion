//go:build testhooks

package inbox_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

func countDismissedScale(
	t *testing.T, connection *pgx.Conn, name, statement string, args []any, generic bool,
) (apitest.SpeedWork, json.RawMessage) {
	t.Helper()
	ctx := context.Background()
	explain, bound := "explain (analyze, buffers, format json) "+statement, args
	if generic {
		if _, err := connection.Exec(ctx, "set plan_cache_mode = force_generic_plan"); err != nil {
			t.Fatalf("force the generic plan for %s: %v", name, err)
		}
		described, err := connection.Prepare(ctx, "dismissed_scale", statement)
		if err != nil {
			t.Fatalf("prepare %s: %v", name, err)
		}
		defer func() {
			if err := connection.Deallocate(ctx, "dismissed_scale"); err != nil {
				t.Errorf("deallocate after counting %s: %v", name, err)
			}
			if _, err := connection.Exec(ctx, "reset plan_cache_mode"); err != nil {
				t.Errorf("reset plan_cache_mode after counting %s: %v", name, err)
			}
		}()
		explain = "explain (analyze, buffers, format json) execute dismissed_scale" +
			apitest.DismissedScaleLiterals(t, connection, name, described.ParamOIDs, args)
		bound = nil
	}
	count := func() (apitest.SpeedWork, json.RawMessage) {
		tx, err := connection.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the count of %s: %v", name, err)
		}
		defer tx.Rollback(ctx)
		var raw []byte
		if err := tx.QueryRow(ctx, explain, bound...).Scan(&raw); err != nil {
			t.Fatalf("explain %s: %v", name, err)
		}
		var plans []struct {
			Plan apitest.AnalyzedNode `json:"Plan"`
		}
		if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
			t.Fatalf("read the plan of %s: %d plans, %v", name, len(plans), err)
		}
		top := plans[0].Plan
		work := apitest.SpeedWork{Name: name, Answered: top.Rows * max(top.Loops, 1), Buffers: top.SharedHitBlocks + top.SharedReadBlocks}
		for _, node := range top.EveryNode() {
			work.Nodes++
			if node.NodeType == "Recursive Union" {
				work.Walks++
			}
			work.Rows += node.Loops * (node.Rows + node.RemovedByFilter + node.RemovedByJoin + node.RemovedByRecheck)
		}
		return work, explaintest.OnePlan(t, raw)
	}
	count()
	least, plan := count()
	counts := []string{fmt.Sprintf("%.0f rows and %.0f buffer accesses", least.Rows, least.Buffers)}
	differ := false
	for range dismissedScaleCounts - 1 {
		next, _ := count()
		if next.Nodes != least.Nodes || next.Walks != least.Walks || next.Answered != least.Answered {
			t.Fatalf("%s ran %d plan nodes answering %.0f rows, then %d answering %.0f: its plan changed between counts, so nothing was measured",
				name, least.Nodes, least.Answered, next.Nodes, next.Answered)
		}
		counts = append(counts, fmt.Sprintf("%.0f rows and %.0f buffer accesses", next.Rows, next.Buffers))
		differ = differ || next.Rows != least.Rows || next.Buffers != least.Buffers
		least.Rows, least.Buffers = min(least.Rows, next.Rows), min(least.Buffers, next.Buffers)
	}
	if differ {
		t.Logf("%s counted %s; the least of each is held", name, strings.Join(counts, ", then "))
	}
	if least.Nodes == 0 {
		t.Fatalf("%s counted no plan node: the plan was not read, so nothing was measured", name)
	}
	return least, plan
}

const dismissedScaleCounts = 3

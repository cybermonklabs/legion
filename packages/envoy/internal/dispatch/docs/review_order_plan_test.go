package docs

import (
	"context"
	"encoding/json"
	"testing"
)

const reviewOrderIndex = "artifact_reviews_by_artifact_event_seq"

var newestReviewQueries = []struct {
	name     string
	constant string
	sql      string
	args     []any
}{
	{"the latest approval", "latestApprovedReviewQuery", latestApprovedReviewQuery, []any{reviewPlanDocument}},
	{"the newest review", "newestReviewQuery", newestReviewQuery, []any{reviewPlanDocument}},
}

const reviewPlanDocument = "00000000-0000-4000-8000-000000000000"

func TestNewestReviewReadsTakeTheReviewOrderIndex(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin explain transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, setting := range []string{"set local enable_seqscan = off", "set local enable_bitmapscan = off"} {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	for _, query := range newestReviewQueries {
		t.Run(query.name, func(t *testing.T) {
			var planJSON []byte
			if err := tx.QueryRow(ctx, "explain (format json) "+query.sql, query.args...).Scan(&planJSON); err != nil {
				t.Fatalf("explain query: %v", err)
			}
			var plans []struct {
				Plan json.RawMessage `json:"Plan"`
			}
			if err := json.Unmarshal(planJSON, &plans); err != nil || len(plans) != 1 {
				t.Fatalf("decode explain output (%v): %s", err, planJSON)
			}
			if !planUsesIndex(t, plans[0].Plan, reviewOrderIndex) {
				t.Fatalf("query plan does not read %s:\n%s", reviewOrderIndex, planJSON)
			}
			if planSorts(t, plans[0].Plan) {
				t.Fatalf("query plan sorts the document's reviews; want the first entry of %s:\n%s", reviewOrderIndex, planJSON)
			}
		})
	}
}

func planSorts(t *testing.T, planJSON json.RawMessage) bool {
	t.Helper()
	var node struct {
		NodeType string            `json:"Node Type"`
		Plans    []json.RawMessage `json:"Plans"`
	}
	if err := json.Unmarshal(planJSON, &node); err != nil {
		t.Fatalf("decode plan node: %v", err)
	}
	if node.NodeType == "Sort" || node.NodeType == "Incremental Sort" {
		return true
	}
	for _, child := range node.Plans {
		if planSorts(t, child) {
			return true
		}
	}
	return false
}

func planUsesIndex(t *testing.T, planJSON json.RawMessage, index string) bool {
	t.Helper()
	var node struct {
		IndexName string            `json:"Index Name"`
		Plans     []json.RawMessage `json:"Plans"`
	}
	if err := json.Unmarshal(planJSON, &node); err != nil {
		t.Fatalf("decode plan node: %v", err)
	}
	if node.IndexName == index {
		return true
	}
	for _, child := range node.Plans {
		if planUsesIndex(t, child, index) {
			return true
		}
	}
	return false
}

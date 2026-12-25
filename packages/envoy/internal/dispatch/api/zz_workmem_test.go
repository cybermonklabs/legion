package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestZZWorkMemOfTheBigListing(t *testing.T) {
	requireIssueListScaleTests(t)
	for _, n := range []int{7558, 75580} {
		rawDB, corpus := openScaleCorpus(t, n)
		sent := &storetest.SentStatements{}
		sentDB := storetest.SentStore(t, rawDB, sent)
		trace := &speedTrace{}
		handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: sentDB, tracer: trace, identity: headerIdentity(sentDB)})
		target := "/api/v1/issues?project=" + corpus.LargestProject
		before := len(sent.Statements())
		trace.take()
		req := httptest.NewRequestWithContext(context.WithValue(context.Background(), countedRead{}, true), http.MethodGet, target, nil)
		req.Header.Set("X-Dispatch-User", scaleCorpusReader)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %.200s", target, rec.Code, rec.Body.String())
		}
		declared := ""
		for _, ws := range sent.Statements()[before:] {
			if query, ok := splitCursorDeclare(ws.SQL); ok {
				declared = query
			}
		}
		traced, _ := trace.take()
		var arguments []any
		found := false
		for _, st := range traced {
			if st.sql == declared {
				arguments, found = st.arguments, true
			}
		}
		if declared == "" || !found {
			t.Fatalf("no declared listing in the trace")
		}
		for _, workMem := range []string{"", "16MB"} {
			var settings []string
			if workMem != "" {
				settings = []string{"set local work_mem = '" + workMem + "'"}
			}
			for run := range 2 {
				plan := explaintest.AnalyzedPlanUnder(t, context.Background(), rawDB.Pool, declared, settings, arguments...)
				var root map[string]any
				if err := json.Unmarshal(plan, &root); err != nil {
					t.Fatal(err)
				}
				if p, ok := root["Plan"].(map[string]any); ok {
					root = p
				}
				num := func(node map[string]any, key string) float64 {
					v, _ := node[key].(float64)
					return v
				}
				var disk []string
				var memSorts, hashPeak, cteTemp, memSum float64
				nodes := map[string]int{}
				var walk func(node map[string]any)
				walk = func(node map[string]any) {
					switch {
					case node["Sort Space Type"] == "Disk":
						disk = append(disk, fmt.Sprintf("sort %v %.0fkB", node["Sort Method"], num(node, "Sort Space Used")))
					case node["Sort Space Type"] == "Memory":
						memSorts = max(memSorts, num(node, "Sort Space Used"))
						memSum += num(node, "Sort Space Used")
					}
					memSum += num(node, "Peak Memory Usage")
					if t, _ := node["Node Type"].(string); t == "Sort" || t == "Hash" || t == "Aggregate" && node["Strategy"] == "Hashed" {
						nodes[t]++
					}
					if node["Node Type"] == "Hash" {
						hashPeak = max(hashPeak, num(node, "Peak Memory Usage"))
						if num(node, "Hash Batches") > 1 {
							disk = append(disk, fmt.Sprintf("hash %.0f batches", num(node, "Hash Batches")))
						}
					}
					if node["Node Type"] == "CTE Scan" && num(node, "Temp Written Blocks") > 0 {
						cteTemp += num(node, "Temp Written Blocks")
					}
					children, _ := node["Plans"].([]any)
					for _, child := range children {
						if c, ok := child.(map[string]any); ok {
							walk(c)
						}
					}
				}
				walk(root)
				t.Logf("WORKMEM n=%d work_mem=%q run=%d: top %v %v %.0fkB; root temp read=%.0f written=%.0f; CTE temp written=%.0f; shared hit=%.0f read=%.0f; spills=[%s]; largest memory sort %.0fkB; largest hash %.0fkB; summed node memory %.0fkB; nodes %v; actual %.1f ms",
					n, workMem, run, root["Sort Method"], root["Sort Space Type"], num(root, "Sort Space Used"),
					num(root, "Temp Read Blocks"), num(root, "Temp Written Blocks"), cteTemp,
					num(root, "Shared Hit Blocks"), num(root, "Shared Read Blocks"), strings.Join(disk, "; "),
					memSorts, hashPeak, memSum, nodes, num(root, "Actual Total Time"))
			}
		}
	}
}

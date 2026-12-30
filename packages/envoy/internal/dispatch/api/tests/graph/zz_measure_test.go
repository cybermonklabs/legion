//go:build measure

package graph_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type notedPlans struct {
	mu    sync.Mutex
	plans []string
}

func (n *notedPlans) note(_ *pgconn.PgConn, notice *pgconn.Notice) {
	if _, plan, found := strings.Cut(notice.Message, "plan:\n"); found {
		n.mu.Lock()
		n.plans = append(n.plans, plan)
		n.mu.Unlock()
	}
}

func (n *notedPlans) take() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	taken := n.plans
	n.plans = nil
	return taken
}

type measuredOp struct {
	Op      string            `json:"op"`
	Runs    []float64         `json:"runs_ms"`
	Failed  int               `json:"failed"`
	Plans   []json.RawMessage `json:"plans"`
	Example string            `json:"example"`
}

func TestMeasure(t *testing.T) {
	ctx := context.Background()
	opened, err := store.Open(ctx, os.Getenv("MEASURE_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	plans := &notedPlans{}
	explained := storetest.Reopened(t, opened, func(config *pgxpool.Config) {
		config.ConnConfig.OnNotice = plans.note
		for name, value := range map[string]string{
			"session_preload_libraries": "auto_explain", "auto_explain.log_min_duration": "0", "auto_explain.log_analyze": "on",
			"auto_explain.log_buffers": "on", "auto_explain.log_timing": "off", "auto_explain.log_triggers": "off",
			"auto_explain.log_format": "json", "auto_explain.log_level": "notice", "auto_explain.log_nested_statements": "on",
		} {
			config.ConnConfig.RuntimeParams[name] = value
		}
	})
	plain, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: opened, Settle: 24 * time.Hour})
	watched, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: explained, Settle: 24 * time.Hour})
	out, err := os.Create(os.Getenv("MEASURE_OUT"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	encoder := json.NewEncoder(out)

	pick := func(sql string, args ...any) []string {
		t.Helper()
		rows, err := opened.Pool.Query(ctx, sql, args...)
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		picked, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return picked
	}
	measure := func(op string, count int, run func(handler http.Handler, n int) (int, string)) {
		t.Helper()
		measured := measuredOp{Op: op}
		for n := range count {
			begun := time.Now()
			status, body := run(plain, n)
			measured.Runs = append(measured.Runs, float64(time.Since(begun).Microseconds())/1000)
			if status >= 300 {
				measured.Failed++
				measured.Example = body
			}
		}
		plans.take()
		run(watched, count)
		for _, plan := range plans.take() {
			measured.Plans = append(measured.Plans, json.RawMessage(plan))
		}
		slices.Sort(measured.Runs)
		t.Logf("%-46s median %8.1f ms  max %8.1f ms  statements %3d  failed %d %.300s", op, measured.Runs[len(measured.Runs)/2],
			measured.Runs[len(measured.Runs)-1], len(measured.Plans), measured.Failed, measured.Example)
		if err := encoder.Encode(measured); err != nil {
			t.Fatal(err)
		}
	}
	get := func(op string, targets []string) {
		t.Helper()
		if len(targets) == 0 {
			t.Logf("%s: no target in this database", op)
			return
		}
		for _, target := range targets[:min(3, len(targets))] {
			apitest.DispatchRequest(t, plain, http.MethodGet, target, nil, "alice")
		}
		measure(op, len(targets)-1, func(handler http.Handler, n int) (int, string) {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, targets[n%len(targets)], nil, "alice")
			return response.Code, response.Body.String()
		})
	}
	issues := pick(`select key from issues where exists (select from comments c where c.issue_key = issues.key) order by md5(key) limit 13`)
	heavy := pick(`select to_id from refs where to_kind = 'issue' and to_id in (select key from issues) group by to_id order by count(*) desc, to_id limit 5`)
	busy := pick(`select c.issue_key from comments c join issues i on i.key = c.issue_key group by c.issue_key order by count(*) desc, c.issue_key limit 5`)
	each := func(keys []string, path func(string) string) []string {
		targets := make([]string, len(keys))
		for index, key := range keys {
			targets[index] = path(key)
		}
		return targets
	}
	tree := func(key string) string { return "/api/v2/issues/" + key + "/tree" }
	get("tree, sampled issues", each(issues, tree))
	get("tree, busiest issues", each(busy, tree))
	get("tree of the plan, sampled issues", each(issues, func(key string) string { return tree(key) + "?view=plan" }))
	into := func(key string) string { return "/api/v1/references?" + url.Values{"to": {"dispatch://" + key}}.Encode() }
	get("references into, sampled issues", each(issues, into))
	get("references into, most cited issues", each(heavy, into))
	get("references of a depth of 3, sampled issues", each(issues, func(key string) string { return into(key) + "&depth=3" }))
	get("reference targets, sampled", each(issues, func(key string) string {
		return "/api/v2/reference-targets?" + url.Values{"address": {"dispatch://" + key}}.Encode()
	}))
	comments := pick(`select id::text from comments where deleted_at is null order by md5(id::text) limit 13`)
	get("a comment", each(comments, func(id string) string { return "/api/v2/comments/" + id }))
	get("a short id of a comment", each(comments, func(id string) string {
		return "/api/v2/reference-targets?" + url.Values{"address": {"comment/" + id[:8]}}.Encode()
	}))
	get("question map, sampled documents", each(pick(`select d.node_id from document_blocks d where d.type in ('requirement', 'check') order by md5(d.node_id) limit 13`), func(id string) string {
		return "/api/v1/references/questions?" + url.Values{"to": {"dispatch://" + id}}.Encode()
	}))
	get("a person's nodes", each(pick(`select login from people order by md5(login) limit 7`), func(login string) string { return "/api/v1/people/" + url.PathEscape(login) + "/nodes" }))

	cited := pick(`select key from issues order by md5('cited' || key) limit 600`)
	words := func(from, count int) string {
		var text strings.Builder
		for n := range count {
			fmt.Fprintf(&text, "The step of %s waits for %s, and nothing else does.\n\n", cited[(from+2*n)%len(cited)], cited[(from+2*n+1)%len(cited)])
		}
		return text.String()
	}
	send := func(handler http.Handler, method, path string, body map[string]any) (int, string, string) {
		response := apitest.DispatchRequest(t, handler, method, path, body, "alice")
		var made struct {
			ID      string `json:"id"`
			Comment struct {
				ID string `json:"id"`
			} `json:"comment"`
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
		}
		_ = json.Unmarshal(response.Body.Bytes(), &made)
		id := made.ID
		if id == "" {
			id = made.Comment.ID + made.Artifact.ID
		}
		return response.Code, response.Body.String(), id
	}
	made := map[string][]string{}
	create := func(op, path string, body func(n int) map[string]any) {
		measure(op, 12, func(handler http.Handler, n int) (int, string) {
			status, answer, id := send(handler, http.MethodPost, path, body(n))
			made[op] = append(made[op], id)
			return status, answer
		})
	}
	home := issues[0]
	create("write a comment with 40 links", "/api/v1/issues/"+home+"/comments", func(n int) map[string]any { return map[string]any{"body": words(40*n, 20)} })
	measure("edit a comment, half of 40 links change", 12, func(handler http.Handler, n int) (int, string) {
		status, answer, _ := send(handler, http.MethodPatch, "/api/v1/comments/"+made["write a comment with 40 links"][n], map[string]any{"body": words(40*n+20, 20)})
		return status, answer
	})
	create("ask with 40 links", "/api/v1/issues/"+home+"/asks", func(n int) map[string]any {
		return map[string]any{"question": words(40*n, 20), "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}}
	})
	create("a message with 40 links", "/api/v1/issues/"+home+"/messages", func(n int) map[string]any { return map[string]any{"body": words(40*n, 20)} })
	create("a document of 200 paragraphs, 400 links", "/api/v1/issues/"+home+"/artifacts", func(n int) map[string]any {
		return map[string]any{"name": fmt.Sprintf("measured-%d.md", n), "content": "# Measured\n\n" + words(7*n, 200)}
	})
	measure("a version, 100 of 200 paragraphs change", 12, func(handler http.Handler, n int) (int, string) {
		status, answer, _ := send(handler, http.MethodPost, "/api/v1/artifacts/"+made["a document of 200 paragraphs, 400 links"][n]+"/versions",
			map[string]any{"content": "# Measured\n\n" + words(7*n, 100) + words(7*n+311, 100)})
		return status, answer
	})
	measure("delete a comment", 12, func(handler http.Handler, n int) (int, string) {
		status, answer, _ := send(handler, http.MethodDelete, "/api/v1/comments/"+made["write a comment with 40 links"][n], nil)
		return status, answer
	})
	measure("remove a document", 12, func(handler http.Handler, n int) (int, string) {
		status, answer, _ := send(handler, http.MethodDelete, "/api/v1/artifacts/"+made["a document of 200 paragraphs, 400 links"][n], nil)
		return status, answer
	})
}

//go:build testhooks

package asks_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type timedStatement struct {
	sql   string
	raw   string
	args  []any
	start time.Time
	took  time.Duration
}

type statementTimes struct {
	mu   sync.Mutex
	on   bool
	list []*timedStatement
}

type timedKey struct{}

func (s *statementTimes) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.on {
		return ctx
	}
	held := &timedStatement{sql: strings.Join(strings.Fields(data.SQL), " "), raw: data.SQL, args: data.Args, start: time.Now()}
	s.list = append(s.list, held)
	return context.WithValue(ctx, timedKey{}, held)
}

func (s *statementTimes) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if held, ok := ctx.Value(timedKey{}).(*timedStatement); ok {
		s.mu.Lock()
		held.took = time.Since(held.start)
		s.mu.Unlock()
	}
}

func (s *statementTimes) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.on {
		return ctx
	}
	var all []string
	for _, queued := range data.Batch.QueuedQueries {
		all = append(all, strings.Join(strings.Fields(queued.SQL), " "))
	}
	held := &timedStatement{sql: fmt.Sprintf("BATCH of %d: %s", len(all), strings.Join(all, " ;; ")), start: time.Now()}
	s.list = append(s.list, held)
	return context.WithValue(ctx, timedKey{}, held)
}

func (*statementTimes) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (s *statementTimes) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchEndData) {
	s.TraceQueryEnd(ctx, conn, pgx.TraceQueryEndData{})
}

func TestTimeOfTheDecisionsInTheNodeList(t *testing.T) {
	if os.Getenv("NODES_TIME") == "" {
		t.Skip("a measurement: set NODES_TIME")
	}
	times := &statementTimes{}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Tracer: times})
	documents := deps.Docs.(*docs.Service)
	type sized struct {
		project                string
		files, decisions, asks int
	}
	sizes := []sized{{"LARGE", 10, 50, 20}, {"OTHER", 30, 40, 60}, {"SMALL", 1, 4, 2}, {"MIDDLE", 3, 20, 10}, {"THREE", 5, 40, 20}}
	keys := map[string]string{}
	for _, size := range sizes {
		apitest.CreateReferenceAPIProject(t, handler, size.project)
		issue := apitest.CreateSpecIssue(t, handler, size.project, "A spec.\n")
		for file := range size.files {
			var text strings.Builder
			for n := range size.decisions {
				fmt.Fprintf(&text, ":::decision{#d%d}\nWe ship part %d of file %d first, because the other parts read it.\n:::\n\n", n, n, file)
			}
			apitest.AgentUploadAs(t, handler, issue.Key, fmt.Sprintf("choices-%d.md", file), text.String(), nil)
			var questions strings.Builder
			for n := range size.asks {
				fmt.Fprintf(&questions, ":::ask{#a%d urgency=\"med\" multiple=\"false\"}\nWhich transport for part %d of file %d?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n\n", n, n, file)
			}
			apitest.UploadAs(t, handler, issue.Key, fmt.Sprintf("asks-%d.md", file), questions.String(), "alice")
		}
		apitest.SettleIssue(t, documents, issue.Key)
		opened := apitest.DecodeBody[[]struct{ ID string }](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks?state=all", nil, "alice"))
		for n, ask := range opened {
			if n%2 == 0 {
				apitest.AnswerDecisionBlock(t, handler, ask.ID, "bob", []string{"REST"}, "REST, until a client streams.", nil)
			}
		}
		apitest.SettleIssue(t, documents, issue.Key)
		keys[size.project] = issue.Key
	}
	apitest.SeedExec(t, database, "the planner's statistics", "analyze")
	for _, size := range sizes {
		if size.project == "OTHER" {
			continue
		}
		issue := struct{ Key string }{keys[size.project]}
		v1, v2 := "/api/v1/issues/"+issue.Key+"/decisions", "/api/v2/issues/"+issue.Key+"/decisions?limit=200"
		list := "/api/v2/nodes?kind=decision&issue=" + issue.Key
		targets := []string{v1, v2, list, list + "&limit=200"}
		wholes := []string{list + "&limit=200"}
		targets = append(targets, "WHOLE "+wholes[0])
		took := map[string][]time.Duration{}
		for round := range 65 {
			for at := range targets {
				target := targets[(at+round)%len(targets)]
				address, whole := strings.CutPrefix(target, "WHOLE ")
				start := time.Now()
				next := readOnce(t, handler, address)
				for whole && next != "" {
					next = readOnce(t, handler, next)
				}
				spent := time.Since(start)
				if round >= 5 {
					took[target] = append(took[target], spent)
				}
			}
		}
		for _, target := range []string{v1, list + "&limit=200"} {
			times.mu.Lock()
			times.on, times.list = true, nil
			times.mu.Unlock()
			start := time.Now()
			readOnce(t, handler, target)
			all := time.Since(start)
			times.mu.Lock()
			times.on = false
			fmt.Printf("TRACE %d decisions | %s | %v\n", size.files*(size.decisions+size.asks), strings.ReplaceAll(target, issue.Key, "{key}"), all.Round(10*time.Microsecond))
			for _, held := range times.list {
				fmt.Printf("TRACE   at %v took %v | %.150s\n", held.start.Sub(start).Round(10*time.Microsecond), held.took.Round(10*time.Microsecond), held.sql)
			}
			slow := slices.Clone(times.list)
			times.mu.Unlock()
			for _, held := range slow {
				if held.raw == "" || held.took < 5*time.Millisecond {
					continue
				}
				rows, err := database.Pool.Query(t.Context(), "explain (analyze, costs on, timing on) "+held.raw, held.args...)
				if err != nil {
					t.Fatal(err)
				}
				lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatal(err)
				}
				fmt.Printf("PLAN of %.60s, %d decisions\n", held.sql, size.files*(size.decisions+size.asks))
				for _, line := range lines {
					fmt.Printf("PLAN %.190s\n", line)
				}
			}
		}
		for _, target := range targets {
			spent := took[target]
			slices.Sort(spent)
			fmt.Printf("TIME %d decisions | %s | median %v | p90 %v | min %v\n",
				size.files*(size.decisions+size.asks), strings.ReplaceAll(target, issue.Key, "{key}"),
				spent[len(spent)/2].Round(10*time.Microsecond), spent[len(spent)*9/10].Round(10*time.Microsecond), spent[0].Round(10*time.Microsecond))
		}
	}
}

func readOnce(t *testing.T, handler http.Handler, address string) string {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodGet, address, nil, "alice")
	request.Header.Set(texttrees.Header, "1")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", address, response.Code, response.Body.String())
	}
	if !strings.Contains(address, "/api/v2/") {
		return ""
	}
	var list struct {
		Next *string `json:"next"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Next == nil {
		return ""
	}
	return *list.Next
}

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type forcedWalkTracer struct {
	mu    sync.Mutex
	sent  []forcedWalkSent
	taken int
}

type forcedWalkSent struct {
	pid   uint32
	sql   string
	args  []any
	state string
	ended time.Time
}

type forcedWalkKey struct{}

func (r *forcedWalkTracer) add(sent forcedWalkSent) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, sent)
	return r.taken + len(r.sent) - 1
}

func (r *forcedWalkTracer) end(at int, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	at -= r.taken
	if at < 0 {
		return
	}
	r.sent[at].ended = time.Now()
	if err != nil {
		r.sent[at].state = "error"
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			r.sent[at].state = pgErr.Code
		}
	}
}

func (r *forcedWalkTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, forcedWalkKey{}, r.add(forcedWalkSent{pid: conn.PgConn().PID(), sql: data.SQL, args: slices.Clone(data.Args)}))
}

func (r *forcedWalkTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if at, ok := ctx.Value(forcedWalkKey{}).(int); ok {
		r.end(at, data.Err)
	}
}

func (r *forcedWalkTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (r *forcedWalkTracer) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	r.end(r.add(forcedWalkSent{pid: conn.PgConn().PID(), sql: data.SQL, args: slices.Clone(data.Args)}), data.Err)
}

func (r *forcedWalkTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (r *forcedWalkTracer) take() []forcedWalkSent {
	r.mu.Lock()
	defer r.mu.Unlock()
	sent := r.sent
	r.sent, r.taken = nil, r.taken+len(sent)
	return sent
}

type forcedWalkItem struct {
	at       int
	kind     string
	graph    string
	project  string
	sent     forcedWalkSent
	settings []explaintest.Statement
}

func forcedWalkItems(sent []forcedWalkSent) []forcedWalkItem {
	var items []forcedWalkItem
	for at, statement := range sent {
		marker, found := strings.CutPrefix(statement.sql, "/* meaning ")
		if !found {
			continue
		}
		fields := strings.Fields(marker)
		item := forcedWalkItem{at: at, kind: fields[0], graph: fields[1], sent: statement}
		args := forcedWalkArgs(statement.args)
		if item.kind == "walk" || item.kind == "exact" || item.kind == "short" {
			offset := 3
			if item.kind != "walk" {
				offset = 1
				if item.kind == "short" {
					offset = 2
				}
			}
			if project, ok := args[len(args)-offset].(string); ok {
				item.project = project
			}
		}
		begun := 0
		for before := at - 1; before >= 0; before-- {
			if sent[before].pid == statement.pid && strings.HasPrefix(strings.ToLower(sent[before].sql), "begin") {
				begun = before
				break
			}
		}
		for _, earlier := range sent[begun:at] {
			if earlier.pid != statement.pid {
				continue
			}
			if earlier.sql == localSettingSQL {
				item.settings = append(item.settings, explaintest.Statement{SQL: earlier.sql, Args: earlier.args})
				continue
			}
			for _, part := range strings.Split(earlier.sql, "; ") {
				if strings.HasPrefix(part, "set local ") || strings.HasPrefix(part, "reset ") {
					item.settings = append(item.settings, explaintest.Statement{SQL: part})
				}
			}
		}
		items = append(items, item)
	}
	return items
}

func forcedWalkArgs(arguments []any) []any {
	return slices.DeleteFunc(slices.Clone(arguments), func(argument any) bool {
		_, mode := argument.(pgx.QueryExecMode)
		return mode
	})
}

func forcedWalkPlan(t testing.TB, database *store.Store, sql string, arguments []any, settings []explaintest.Statement) []explaintest.Node {
	t.Helper()
	return forcedWalkExplain(t, database, "explain (format json) ", sql, arguments, settings)
}

func forcedWalkExplain(t testing.TB, database *store.Store, explain, sql string, arguments []any, settings []explaintest.Statement) []explaintest.Node {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.BeginTx(ctx, presentSearchTx)
	if err != nil {
		t.Fatalf("begin the plan's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting.SQL, setting.Args...); err != nil {
			t.Fatalf("replay %s %v: %v", setting.SQL, setting.Args, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, explain+sql, forcedWalkArgs(arguments)...).Scan(&raw); err != nil {
		t.Fatalf("explain %.80s: %v", sql, err)
	}
	return explaintest.Nodes(t, explaintest.OnePlan(t, raw))
}

func walkSubtree(nodes []explaintest.Node) []int {
	at := slices.IndexFunc(nodes, func(node explaintest.Node) bool {
		return strings.HasPrefix(node.SubplanName, "CTE ") && strings.HasSuffix(node.SubplanName, "_walk")
	})
	if at < 0 {
		return nil
	}
	return explaintest.Subtree(nodes, at)
}

func requireGraphWalk(t testing.TB, what string, nodes []explaintest.Node, project, key string) {
	t.Helper()
	subtree := walkSubtree(nodes)
	if subtree == nil {
		t.Errorf("%s: the plan holds no walk of the %s graph", what, key)
		return
	}
	partition := "meaning_vectors_p_" + strings.ToLower(project)
	graph := store.MeaningGraphName(partition, key)
	walked := false
	var sorts []int
	for _, at := range subtree {
		node := nodes[at]
		switch {
		case node.Index == partition+"_hnsw":
			t.Errorf("%s: the walk of %s scans the retired graph %s", what, project, node.Index)
		case node.Type == "Index Scan" && node.Index == graph:
			walked = true
		}
		if node.Relation != partition {
			continue
		}
		for above := node.Parent; above >= 0 && slices.Contains(subtree, above); above = nodes[above].Parent {
			if kind := nodes[above].Type; (kind == "Sort" || kind == "Incremental Sort") && !slices.Contains(sorts, above) {
				sorts = append(sorts, above)
			}
		}
	}
	for _, at := range sorts {
		t.Errorf("%s: the walk of %s's %s graph sorts (%s)", what, project, key, nodes[at].String())
	}
	if !walked {
		t.Errorf("%s: the walk of %s's %s slice scans no %s", what, project, key, graph)
	}
}

type forcedWalkWorld struct {
	database *store.Store
	handler  http.Handler
	served   *server
	tracer   *forcedWalkTracer
}

func newForcedWalkWorld(t *testing.T) *forcedWalkWorld {
	t.Helper()
	database := storetest.OpenFilled(t, walkTwinBaseFilled(t))
	database.TextVersionsReachMargin = asOfReachMargin
	markMeaningVectorGraphsResident(t, database)
	tracer := &forcedWalkTracer{}
	handler, _, _, served := newRegisteredTestServer(t, walkTwinServerOptions(t, database, tracer))
	return &forcedWalkWorld{database: database, handler: handler, served: served, tracer: tracer}
}

func forcedWalkTarget(project string) string {
	query := url.Values{"q": {walkTwinQuery}, "limit": {fmt.Sprint(searchMaxLimit)}}
	if project != "" {
		query.Set("project", project)
	}
	return "/api/v1/search/results?" + query.Encode()
}

func (w *forcedWalkWorld) search(t *testing.T, target string) (string, []forcedWalkSent) {
	t.Helper()
	w.served.detached.Wait()
	w.tracer.take()
	response := wantStatus(t, "GET "+target, dispatchRequest(t, w.handler, http.MethodGet, target, nil, walkTwinReader), http.StatusOK)
	w.served.detached.Wait()
	return response.Body.String(), w.tracer.take()
}

func forcedWalkResults(t *testing.T, body string) string {
	t.Helper()
	var response struct {
		Total   int `json:"total"`
		Results []struct {
			Kind string  `json:"kind"`
			ID   string  `json:"id"`
			Rank float64 `json:"rank"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(body), &response); err != nil {
		t.Fatalf("decode the search's answer: %v", err)
	}
	ranked := []string{fmt.Sprintf("total=%d", response.Total)}
	for _, result := range response.Results {
		ranked = append(ranked, fmt.Sprintf("%s %s %.9f", result.Kind, result.ID, result.Rank))
	}
	return strings.Join(ranked, ", ")
}

func (w *forcedWalkWorld) cause(t *testing.T, body string) string {
	t.Helper()
	var response struct {
		SearchID string `json:"search_id"`
	}
	if err := json.Unmarshal([]byte(body), &response); err != nil {
		t.Fatalf("decode the search's answer: %v", err)
	}
	var cause *string
	if err := w.database.Pool.QueryRow(t.Context(), `select degraded_cause from search_records where id = $1::uuid`, response.SearchID).Scan(&cause); err != nil {
		t.Fatalf("read the record of search %s: %v", response.SearchID, err)
	}
	return deref(cause)
}

func (w *forcedWalkWorld) cut(t *testing.T) asof.Cut {
	t.Helper()
	awaitBackgroundWrites(t, w.served)
	safeHorizon(t, w.served)
	cut := databaseCut(t, w.database)
	fillTextVersionsPast(t, w.database, cut)
	return cut
}

func (w *forcedWalkWorld) related(t *testing.T) (*displaymodel.Suggestions, []forcedWalkSent) {
	t.Helper()
	w.served.detached.Wait()
	w.tracer.take()
	response := wantStatus(t, "the related-item check of HOME", dispatchRequest(t, w.handler, http.MethodPost, "/api/v1/projects/HOME/related",
		map[string]any{"title": walkTwinCheckTitle, "text": walkTwinCheckText}, walkTwinReader), http.StatusOK)
	w.served.detached.Wait()
	return decodeBody[*displaymodel.Suggestions](t, response), w.tracer.take()
}

func forcedWalkLeg(statement forcedWalkSent) bool {
	return strings.Contains(statement.sql, relatedOtherProjectsArm.name+"_")
}

const forcedWalkAlterEmbeddings = `alter table public.embeddings add column if not exists kind text`

func (w *forcedWalkWorld) searchAheadOf(t *testing.T, target, statement string) *httptest.ResponseRecorder {
	t.Helper()
	locked, proceed := make(chan struct{}), make(chan struct{})
	var once sync.Once
	w.served.afterMeaningQueueLocks = func(context.Context) {
		once.Do(func() {
			close(locked)
			<-proceed
		})
	}
	w.served.meaningFirstHelperOffShared = true
	w.served.meaningArmsAcquire = armsAcquireForTest
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- dispatchRequest(t, w.handler, http.MethodGet, target, nil, walkTwinReader)
	}()
	testwait.Receive(t, "the first helper's lock batch", locked)
	r := startRebuild(t, w.database, statement)
	testwait.Until(t, statement+" to queue behind the search", func() (bool, bool) {
		var waits bool
		if err := w.database.Pool.QueryRow(t.Context(), `select cardinality(pg_blocking_pids($1::int)) > 0`, r.pid).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits, waits
	})
	close(proceed)
	response := testwait.Receive(t, "the search's answer", answered)
	if err := r.wait(t, statement+" to end"); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	w.served.detached.Wait()
	return response
}

func TestATimedOutItemRunsOnTheFirstHelper(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, statement string }{
		{"a REINDEX that the item's plan waits for", `reindex index public.` + store.MeaningGraphName("meaning_vectors_p_home", "issue")},
		{"an ALTER TABLE that the item's parse waits for", forcedWalkAlterEmbeddings},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newForcedWalkWorld(t)
			target := forcedWalkTarget("")
			reference, _ := w.search(t, target)
			// A connection that has prepared an item's statement parses it no more.
			w.served.deps.Store.Pool.Reset()
			started := time.Now()
			response := w.searchAheadOf(t, target, row.statement)
			if took := time.Since(started); took >= searchStatementBound {
				t.Errorf("the search answered in %s, past its bound %s", took.Round(time.Millisecond), searchStatementBound)
			}
			answer := wantStatus(t, "the search ahead of "+row.statement, response, http.StatusOK).Body.String()
			if got, want := forcedWalkResults(t, answer), forcedWalkResults(t, reference); got != want {
				t.Errorf("with %s queued the search answered\n%s\nwhere with none it answered\n%s", row.statement, got, want)
			}
		})
	}
}

func TestASearchThatLosesItsTransactionToAnItemAnswersByKeywords(t *testing.T) {
	t.Parallel()
	w := newForcedWalkWorld(t)
	w.served.meaningArmsInline = true
	target := "/api/v1/search/results?" + url.Values{"q": {"meridian"}, "kind": {"issue"}}.Encode()
	for _, state := range []string{pgerrcode.LockNotAvailable, pgerrcode.DivisionByZero} {
		w.served.beforeMeaningItem = func(context.Context, meaningItemSeen) []string {
			return []string{meaningItemRelease, `do $$ begin raise exception using errcode = '` + state + `'; end $$`}
		}
		response := dispatchRequest(t, w.handler, http.MethodGet, target, nil, walkTwinReader)
		w.served.detached.Wait()
		wantStatus(t, "the search whose item failed with "+state+" and no savepoint", response, http.StatusOK)
		if degraded := armsDegraded(t, response); degraded != contracts.SearchDegradedMeaningTimeout {
			t.Errorf("the search whose item failed with %s and no savepoint answered marked %q, want the keyword fallback's %s",
				state, degraded, contracts.SearchDegradedMeaningTimeout)
		}
	}
}

func TestAColdGraphsWalkEndsAtItsShare(t *testing.T) {
	t.Parallel()
	t.Run("more than ten dropped meaning items", testColdBudgetDropRecordsTheFullCountAndABoundedSample)
	forget := func(t *testing.T, w *forcedWalkWorld, project string) {
		t.Helper()
		seedExec(t, w.database, "forget "+project+"'s issue graph was read", `delete from public.meaning_vectors_residency
			where graph_oid = to_regclass('public.' || $1)`, store.MeaningGraphName("meaning_vectors_p_"+strings.ToLower(project), "issue"))
	}
	target := "/api/v1/search/results?" + url.Values{"q": {walkTwinQuery}, "kind": {"issue"}, "limit": {fmt.Sprint(searchMaxLimit)}}.Encode()
	marked := func(t *testing.T, w *forcedWalkWorld, answer string) (bool, string, string) {
		t.Helper()
		var response struct {
			Results []struct {
				ID string `json:"id"`
			} `json:"results"`
			Degraded string `json:"degraded"`
		}
		if err := json.Unmarshal([]byte(answer), &response); err != nil {
			t.Fatalf("decode the answer: %v", err)
		}
		home := slices.ContainsFunc(response.Results, func(result struct {
			ID string `json:"id"`
		}) bool {
			return strings.HasPrefix(result.ID, "HOME-")
		})
		return home, response.Degraded, w.cause(t, answer)
	}
	t.Run("its share, while Postgres parses its text", func(t *testing.T) {
		t.Parallel()
		w := newForcedWalkWorld(t)
		forget(t, w, "HOME")
		w.served.deps.Clock = clocktest.New(time.Now())
		w.served.meaningQueueHelpers = 1
		w.served.meaningColdBudget = meaningArmsLockWait / 2
		answer := wantStatus(t, "the search whose cold walk waits in its parse",
			w.searchAheadOf(t, target, forcedWalkAlterEmbeddings), http.StatusOK).Body.String()
		home, degraded, cause := marked(t, w, answer)
		if home || !strings.Contains(answer, `"SIDE-`) || degraded != contracts.SearchDegradedMeaningPartial || cause != searchCauseGraphCold {
			t.Errorf("the search whose cold walk ended in its parse answered HOME's issues %t and SIDE's %t, marked %q with cause %q, want SIDE's alone, meaning_partial and graph_cold",
				home, strings.Contains(answer, `"SIDE-`), degraded, cause)
		}
	})
	for _, row := range []struct {
		name    string
		control bool
	}{{"its share", false}, {"its share, the control: under the time left", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newForcedWalkWorld(t)
			forget(t, w, "HOME")
			w.served.meaningQueueHelpers = 1
			w.served.meaningArmsAcquire = time.Minute
			w.served.meaningColdBudget = -1
			w.served.meaningColdUnderTimeLeft = row.control
			var mu sync.Mutex
			coldConn, coldTaken, coldShare := -1, false, time.Duration(0)
			next := make(chan struct{})
			w.served.beforeMeaningItem = func(_ context.Context, seen meaningItemSeen) []string {
				mu.Lock()
				defer mu.Unlock()
				if seen.cold {
					coldConn, coldShare = seen.conn, seen.share
					return []string{fmt.Sprintf("select pg_sleep(%.3f)", (seen.share + time.Second).Seconds())}
				}
				if seen.conn == coldConn && !coldTaken {
					coldTaken = true
					close(next)
					return nil
				}
				if coldConn >= 0 && !coldTaken {
					wait := coldShare + 2*time.Second
					mu.Unlock()
					select {
					case <-next:
					case <-time.After(wait):
					}
					mu.Lock()
				}
				return nil
			}
			started := time.Now()
			answer, _ := w.search(t, forcedWalkTarget(""))
			took := time.Since(started)
			home, degraded, cause := marked(t, w, answer)
			check := func(tb testing.TB) {
				if home || degraded != contracts.SearchDegradedMeaningPartial || cause != searchCauseGraphCold {
					tb.Errorf("the search answered HOME's issues %t marked %q with cause %q, want none, meaning_partial and graph_cold", home, degraded, cause)
				}
				mu.Lock()
				went := coldTaken
				mu.Unlock()
				if !went {
					tb.Error("the cold walk's connection did not take another item")
				}
			}
			if row.control {
				if !home || degraded != "" {
					t.Errorf("control: under the time left the search answered HOME's issues %t marked %q, want them and no mark", home, degraded)
				}
				explaintest.RequireControlFails(t, "the search", "with the cold walk under the time left", "the share check", nil, check)
				return
			}
			check(t)
			if took >= searchStatementBound {
				t.Errorf("the search answered in %s, past its bound %s", took.Round(time.Millisecond), searchStatementBound)
			}
		})
	}
	for _, row := range []struct {
		name    string
		control bool
	}{{"a graph not built", false}, {"a graph not built, the control: left out", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newForcedWalkWorld(t)
			seedExec(t, w.database, "drop HOME's issue graph", `drop index public.`+store.MeaningGraphName("meaning_vectors_p_home", "issue"))
			w.served.meaningMissingLeftOut = row.control
			answer, _ := w.search(t, target)
			home, degraded, _ := marked(t, w, answer)
			check := func(tb testing.TB) {
				if !home || degraded != "" {
					tb.Errorf("with HOME's issue graph not built the search answered HOME's issues %t and marked %q, want its issues and no mark", home, degraded)
				}
			}
			if row.control {
				explaintest.RequireControlFails(t, "the search", "with a missing graph's slice left out", "the exact-read check", nil, check)
				return
			}
			check(t)
		})
	}
	for _, row := range []struct {
		name    string
		control bool
	}{{"the cap", false}, {"the cap, the control: no cap", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newForcedWalkWorld(t)
			fake := clocktest.New(time.Now())
			w.served.deps.Clock = fake
			w.served.meaningArmsInline = true
			forget(t, w, "HOME")
			forget(t, w, "SIDE")
			if row.control {
				w.served.meaningColdBudget = -1
			}
			var mu sync.Mutex
			var colds []string
			w.served.beforeMeaningItem = func(_ context.Context, seen meaningItemSeen) []string {
				if !seen.cold {
					return nil
				}
				mu.Lock()
				colds = append(colds, seen.projects...)
				second := len(colds) == 2
				mu.Unlock()
				if second {
					fake.Advance(meaningColdBudget + time.Nanosecond)
				}
				return nil
			}
			answer, _ := w.search(t, target)
			_, degraded, cause := marked(t, w, answer)
			mu.Lock()
			if len(colds) != 2 {
				t.Fatalf("the queue took %d cold items, %v, want HOME's and SIDE's", len(colds), colds)
			}
			second := colds[1]
			mu.Unlock()
			check := func(tb testing.TB) {
				var response struct {
					SearchID string `json:"search_id"`
					Results  []struct {
						ID string `json:"id"`
					} `json:"results"`
				}
				if err := json.Unmarshal([]byte(answer), &response); err != nil {
					tb.Fatalf("decode the search: %v", err)
				}
				record := oneSearchRecord(t, w.database, "id = $1::uuid", response.SearchID)
				at := slices.IndexFunc(record.Steps, func(step searchStep) bool { return step.Name == searchStepColdDropped })
				var dropped *searchColdDrops
				if at >= 0 {
					dropped = record.Steps[at].Dropped
				}
				if dropped == nil || dropped.Count != 1 || !slices.Equal(dropped.Sample, [][2]string{{"issue", second}}) ||
					degraded != contracts.SearchDegradedMeaningPartial || cause != searchCauseGraphCold {
					tb.Errorf("past the cold budget %s's record names drops %+v, marked %q with cause %q, want one issue/%s drop, meaning_partial and graph_cold", second, dropped, degraded, cause, second)
				}
				if slices.ContainsFunc(response.Results, func(result struct {
					ID string `json:"id"`
				}) bool {
					return strings.HasPrefix(result.ID, second+"-")
				}) {
					tb.Errorf("the search returned a row of dropped cold slice %s", second)
				}
			}
			if row.control {
				explaintest.RequireControlFails(t, "the search", "with no cap", "the cap check", nil, check)
				return
			}
			check(t)
		})
	}
}

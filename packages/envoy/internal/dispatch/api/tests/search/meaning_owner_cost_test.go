//go:build testhooks

package search_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math/bits"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const costRuns = 100

var costCallersRead = regexp.MustCompile(`\n   where current_user <> 'dispatch_app' or case a\.kind\n           when '[a-z]+' then exists \([^\n]*\)\n           else false end`)

type costKey struct{}

type costStatement struct {
	sql  string
	args []any
}

type costTracer struct {
	mu    sync.Mutex
	trips []string
	page  costStatement
	list  costStatement
}

func (c *costTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(costKey{}) == nil {
		return ctx
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	line := strings.Join(strings.Fields(data.SQL), " ")
	c.trips = append(c.trips, line[:min(len(line), 110)])
	if strings.Contains(data.SQL, "meaning_vector_graphs as materialized") && strings.Contains(data.SQL, "jsonb_to_recordset") {
		c.page = costStatement{data.SQL, slices.Clone(data.Args)}
	}
	if strings.Contains(data.SQL, "dispatch_viewer_projects()") && strings.Contains(data.SQL, "from public.projects p order by p.key") {
		c.list = costStatement{data.SQL, slices.Clone(data.Args)}
	}
	return ctx
}

func (c *costTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *costTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if ctx.Value(costKey{}) == nil {
		return ctx
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.trips = append(c.trips, "batch of "+strconv.Itoa(data.Batch.Len()))
	return ctx
}

func (c *costTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (c *costTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func costSummary(took []time.Duration) string {
	slices.Sort(took)
	return "n=" + strconv.Itoa(len(took)) + " median=" + took[len(took)/2].String() + " p90=" + took[len(took)*9/10].String()
}

func costTimes(t *testing.T, runs int, once func() error) string {
	t.Helper()
	took := make([]time.Duration, 0, runs)
	for range runs {
		start := time.Now()
		if err := once(); err != nil {
			t.Fatal(err)
		}
		took = append(took, time.Since(start))
	}
	return costSummary(took)
}

func costDrain(ctx context.Context, tx pgx.Tx, sql string, args []any) ([]string, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	var lines []string
	for rows.Next() {
		if values := rows.RawValues(); len(values) == 1 {
			lines = append(lines, string(values[0]))
		} else {
			lines = append(lines, "row")
		}
	}
	rows.Close()
	return lines, rows.Err()
}

func (w *meaningOwnerWorld) costSearch(t *testing.T, login string, onRequests bool, mark context.Context) time.Duration {
	t.Helper()
	viewer := w.viewers[login]
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{
		Text: meaningOwnerProbe, Limit: searchkit.SearchDefaultLimit, Viewer: viewer, Who: model.BrowserActor(login),
	})
	var took time.Duration
	run := func(ctx context.Context) {
		if mark != nil {
			ctx = context.WithValue(ctx, costKey{}, true)
		}
		ctx = core.WithHeldViewer(ctx, viewer)
		start := time.Now()
		page, err := api.ServerRunMeaningSearchForTest(w.f.Served, ctx, parameters, searchkit.ReadyEmbeddingForTest(apitest.QueryVector()))
		took = time.Since(start)
		if err != nil || len(page.SearchResponse.Results) == 0 {
			t.Fatalf("search of %s on requests %t: %d results, %v", login, onRequests, len(page.SearchResponse.Results), err)
		}
	}
	if !onRequests {
		run(t.Context())
		return took
	}
	handler := w.f.Served.OnRequestPool(func(rw http.ResponseWriter, r *http.Request) {
		run(r.Context())
		rw.WriteHeader(http.StatusNoContent)
	})
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, testserver.WithAdmittedCaller(t, w.f.Served, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/search", nil, login)))
	apitest.WantStatus(t, "the request of "+login, recorder, http.StatusNoContent)
	return took
}

func measureMeaningOwner(t *testing.T, restricted bool) {
	tracer := &costTracer{}
	testserver.ProjectAccessTracerForScratch = tracer
	var w *meaningOwnerWorld
	logins := []string{meaningOwnerFull}
	if restricted {
		w = newMeaningOwnerWorld(t)
		logins = append(logins, meaningOwnerLimited)
	} else {
		w = newMeaningOwnerWorldWithout(t)
	}
	label := "full members only"
	if restricted {
		label = "with one restricted member"
	}
	var out []map[string]any
	for _, login := range logins {
		for _, onRequests := range []bool{false, true} {
			pool := "owner's pool"
			if onRequests {
				pool = "request pool"
			}
			name := label + ", " + login + ", " + pool
			var items atomic.Int64
			w.f.Served.Hooks.BeforeMeaningItem = func(context.Context, core.MeaningItemSeen) []string { items.Add(1); return nil }
			w.costSearch(t, login, onRequests, nil)
			w.f.Served.Hooks.BeforeMeaningItem = nil
			t.Logf("MEANINGOWNER-COST %s: queue statements per search: %d", name, items.Load())
			tracer.trips, tracer.page, tracer.list = nil, costStatement{}, costStatement{}
			w.costSearch(t, login, onRequests, t.Context())
			t.Logf("MEANINGOWNER-COST %s: round trips of one search: %d: %q", name, len(tracer.trips), tracer.trips)
			page, list := tracer.page, tracer.list
			if page.sql == "" {
				t.Fatalf("%s: no page statement recorded", name)
			}
			var took []time.Duration
			for range costRuns {
				took = append(took, w.costSearch(t, login, onRequests, nil))
			}
			t.Logf("MEANINGOWNER-COST %s: whole search %s", name, costSummary(took))
			replay := func(ctx context.Context) {
				tx, err := api.ServerBeginMeaningReadForTest(w.f.Served, ctx, *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{
					Text: meaningOwnerProbe, Limit: searchkit.SearchDefaultLimit, Viewer: w.viewers[login], Who: model.BrowserActor(login),
				}), apitest.PastTheRun)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				var role string
				var settings []string
				if err := tx.QueryRow(ctx, `select current_user::text, array(select s.name || '=' || coalesce(current_setting(s.name, true), '') from (values ('statement_timeout'), ('lock_timeout'), ('idle_in_transaction_session_timeout'), ('work_mem'), ('jit'), ('plan_cache_mode'), ('dispatch.request_role'), ('dispatch.viewer_sees'), ('dispatch.viewer_open'), ('dispatch.viewer_person'), ('dispatch.viewer_project'), ('dispatch.viewer_session')) s(name)) || array(select name || '=' || setting from pg_settings where source = 'session' order by name)`).Scan(&role, &settings); err != nil {
					t.Fatal(err)
				}
				drain := func(sql string, args []any) ([]string, error) { return costDrain(ctx, tx, sql, args) }
				with := page.sql
				without := costCallersRead.ReplaceAllString(page.sql, "")
				t.Logf("MEANINGOWNER-COST %s: as %s, %d caller's reads in the page statement", name, role, len(costCallersRead.FindAllString(with, -1)))
				for range 2 {
					t.Logf("MEANINGOWNER-COST %s: page statement with the caller's read %s", name, costTimes(t, costRuns, func() error { _, err := drain(with, page.args); return err }))
					t.Logf("MEANINGOWNER-COST %s: page statement without the caller's read %s", name, costTimes(t, costRuns, func() error { _, err := drain(without, page.args); return err }))
				}
				costExplain(t, ctx, w.f.Served.StoreOf(ctx).Pool, name, with, without, page.args)
				if onRequests {
					t.Logf("MEANINGOWNER-COST %s: select 1 %s", name, costTimes(t, costRuns, func() error { _, err := drain(`select 1`, nil); return err }))
					t.Logf("MEANINGOWNER-COST %s: the read of the list %s", name, costTimes(t, costRuns, func() error {
						_, err := searchkit.ServerOpenMeaningQueueProjectsForTest(w.f.Served.Server, ctx, tx, nil)
						return err
					}))
					if list.sql == "" {
						t.Fatalf("%s: no list read recorded", name)
					}
					out = append(out, map[string]any{"world": label, "login": login, "role": role, "session_settings": settings,
						"statement_timeout_and_scan": "the transaction of BeginMeaningRead",
						"list":                       map[string]any{"sql": list.sql, "args": list.args},
						"page":                       map[string]any{"sql": page.sql, "args": costArgs(page.args)}})
				}
			}
			if onRequests {
				w.asRequest(t, login, replay)
			} else {
				replay(t.Context())
			}
		}
	}
	dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	encoded, err := json.MarshalIndent(out, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	name := "meaning-owner-statements-full.json"
	if restricted {
		name = "meaning-owner-statements-restricted.json"
	}
	if err := os.WriteFile(filepath.Join(dir, name), encoded, 0o644); err != nil {
		t.Fatal(err)
	}
}

func costArgs(args []any) []any {
	var out []any
	for _, arg := range args {
		switch arg.(type) {
		case pgx.QueryExecMode, pgx.QueryResultFormats, pgx.QueryResultFormatsByOID:
		default:
			out = append(out, arg)
		}
	}
	return out
}

func newMeaningOwnerWorldWithout(t *testing.T) *meaningOwnerWorld {
	t.Helper()
	f := testserver.SeedProjectAccessBesideRequests(t, true)
	apitest.FillMeaningVectors(t, t.Context(), f.Database)
	w := &meaningOwnerWorld{f: f, viewers: map[string]model.Viewer{}}
	viewer, err := access.Resolve(t.Context(), f.Database.Pool, model.BrowserActor(meaningOwnerFull))
	if err != nil {
		t.Fatal(err)
	}
	w.viewers[meaningOwnerFull] = viewer
	return w
}

func TestMeasureTheMeaningOwnerReads(t *testing.T) {
	t.Run("full members only", func(t *testing.T) { measureMeaningOwner(t, false) })
	t.Run("with one restricted member", func(t *testing.T) { measureMeaningOwner(t, true) })
}

func TestMeasureTheMeaningPagesWithoutTheCallersReadHashAsBefore(t *testing.T) {
	missing := []store.SearchIndexSet{0}
	for at := range store.PresentSearchIndexes() {
		missing = append(missing, store.SearchIndexSet(1)<<at)
	}
	stripped, plain := sha256.New(), sha256.New()
	reads := 0
	for kinds := searchkit.SearchKinds(0); kinds < searchkit.SearchNoKind; kinds++ {
		left := len(searchkit.SearchIndexedKinds) - bits.OnesCount64(uint64(kinds))
		for _, set := range missing {
			if set != 0 && left != 1 && left != len(searchkit.SearchIndexedKinds) {
				continue
			}
			for _, builtin := range []bool{false, true} {
				_, _, meaning := searchkit.SearchStatementTextsForTest(kinds, set, builtin, kindLists)
				for _, text := range meaning {
					reads += len(costCallersRead.FindAllString(text, -1))
					plain.Write([]byte(text + "\x00"))
					stripped.Write([]byte(costCallersRead.ReplaceAllString(text, "") + "\x00"))
				}
			}
		}
	}
	t.Logf("MEANINGOWNER-HASH meaning pages %s; without the caller's %d reads %s", hex.EncodeToString(plain.Sum(nil)), reads, hex.EncodeToString(stripped.Sum(nil)))
}

var costExplainTime = regexp.MustCompile(`^(Planning|Execution) Time: ([0-9.]+) ms$`)

func costExplain(t *testing.T, ctx context.Context, pool *store.Pool, name, with, without string, args []any) {
	t.Helper()
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var role string
		if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil {
			return err
		}
		for _, text := range []struct{ name, sql string }{{"with", with}, {"without", without}} {
			plan, err := costDrain(ctx, tx, `explain (analyze, costs off, summary) `+text.sql, args)
			if err != nil {
				return err
			}
			t.Logf("MEANINGOWNER-PLAN %s, as %s, %s the caller's read:\n%s", name, role, text.name, strings.Join(plan, "\n"))
		}
		for round := range 2 {
			for _, text := range []struct{ name, sql string }{{"with", with}, {"without", without}} {
				var planning, execution []time.Duration
				for range 40 {
					lines, err := costDrain(ctx, tx, `explain (analyze, costs off, timing off, summary) `+text.sql, args)
					if err != nil {
						return err
					}
					for _, line := range lines {
						if m := costExplainTime.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
							ms, _ := strconv.ParseFloat(m[2], 64)
							took := time.Duration(ms * float64(time.Millisecond))
							if m[1] == "Planning" {
								planning = append(planning, took)
							} else {
								execution = append(execution, took)
							}
						}
					}
				}
				t.Logf("MEANINGOWNER-COST %s: as %s, round %d, %s the caller's read: planning %s; execution %s", name, role, round, text.name, costSummary(planning), costSummary(execution))
			}
		}
		return nil
	})
	if err != nil {
		t.Errorf("MEANINGOWNER-COST %s: explain: %v", name, err)
	}
}

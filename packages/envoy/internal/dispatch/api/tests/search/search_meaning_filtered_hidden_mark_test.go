//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	filteredAdded     = "FADDED"
	filteredAddedRows = 3 * filteredDepth
	filteredAddedAt   = 700
	filteredAddedFar  = 250
	filteredRowsBound = 32
)

func (w *filteredWorld) addNearestComments(t *testing.T, issue string) []string {
	t.Helper()
	comments := make([]string, filteredAddedRows)
	for at := range comments {
		comments[at] = apitest.SearchComment(t, w.handler, issue, filteredAuthor, filteredCommentText(0, filteredAddedAt+at))
	}
	return comments
}

func (w *filteredWorld) addNearestDocuments(t *testing.T, project, issue string) []string {
	t.Helper()
	documents := make([]string, filteredAddedRows)
	for at := range documents {
		documents[at] = filteredUpload(t, w.handler, issue, filteredAuthor,
			filteredDocumentName(project, 0, filteredAddedAt+at), filteredDocumentText(0, filteredAddedAt+at))
	}
	return documents
}

func (w *filteredWorld) addStatusComments(t *testing.T, hamming int) []string {
	t.Helper()
	rig := &testserver.PrivateProjectRig{BrokerTokenRig: &testserver.BrokerTokenRig{Handler: w.handler, Deps: w.deps, Database: w.database, Served: w.served}}
	issue := w.issue(t, filteredNear, filteredStatus)
	comments := make([]string, filteredAddedRows)
	for at := range comments {
		comments[at] = testserver.StoreLegacyStatusComment(t, rig, issue, "Dispatch changed the issues below.\n\n- "+filteredHidden+
			"-1 moved from `triage` to `done` (`include_children`) "+filteredMarker(hamming, filteredAddedAt+at))
	}
	return comments
}

func (w *filteredWorld) addCopiedStatusComments(t *testing.T, hamming int) {
	t.Helper()
	comments := w.addStatusComments(t, hamming)
	w.settle(t)
	for _, comment := range comments {
		plantStatusCopy(t, w.database, comment)
	}
}

func (w *filteredWorld) addPrivateProject(t *testing.T) {
	t.Helper()
	apitest.CreateInteractionIssue(t, w.handler, filteredAdded, "Filtered triage thread of "+filteredAdded, "")
	issue := apitest.CreateSearchIssue(t, w.handler, filteredAdded, "Filtered backlog thread of "+filteredAdded, "")
	apitest.SetIssueStatus(t, w.handler, issue, filteredStatus)
	w.addNearestComments(t, issue)
	w.addNearestDocuments(t, filteredAdded, issue)
	testserver.MakeProjectPrivate(t, w.database, w.deps, filteredAdded)
}

func (w *filteredWorld) takeAdded(t *testing.T) {
	t.Helper()
	w.settle(t)
	apitest.DrainSearchItems(t, t.Context(), w.database)
	graphs(t, w.database)
	markMeaningVectorGraphsResident(t, w.database)
	w.readRows(t)
}

func (w *filteredWorld) marksOf(t *testing.T, of filteredSearchOf, login string) string {
	t.Helper()
	reader, err := access.Resolve(t.Context(), w.database.Pool, model.BrowserActor(login))
	if err != nil {
		t.Fatalf("resolve what %s may read: %v", login, err)
	}
	of.reader = &reader
	got := w.search(t, of)
	if got.err != nil {
		t.Fatalf("%s failed: %v", got.what, got.err)
	}
	var steps, counted []string
	for _, step := range got.record.Steps {
		if step.Name == core.SearchStepFilteredPassForTest || step.Name == core.SearchStepColdDroppedForTest {
			steps = append(steps, step.Name+" "+step.Path+" "+step.Outcome)
		}
	}
	for series, count := range searchDegradedCounts(t, w.registry) {
		if rise := count - got.before[series]; rise != 0 {
			counted = append(counted, fmt.Sprintf("%s +%d", series, rise))
		}
	}
	slices.Sort(counted)
	return fmt.Sprintf("answer %q, record %q for %q, counters %v, steps %v",
		got.answer.Degraded, core.Deref(got.record.Degraded), core.Deref(got.record.DegradedCause), counted, steps)
}

type filteredMarks struct {
	form  string
	first bool
	of    filteredSearchOf
	marks string
}

func (w *filteredWorld) forgetSearches(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, w.database, "forget the searches of the form before", `delete from search_records`)
}

func (w *filteredWorld) marksOfEach(t *testing.T, login string) []filteredMarks {
	t.Helper()
	var each []filteredMarks
	for _, kind := range filteredKinds {
		for _, filter := range filteredFilters {
			named := filter
			named.set = func(p *core.SearchParameters) {
				filter.set(p)
				(*core.SearchParametersProjectsForTest(p)) = []string{filteredNear, filteredAdded}
			}
			for _, scope := range []struct {
				name   string
				filter filteredFilter
			}{{"in every project", filter}, {"in two projects named", named}} {
				w.forgetSearches(t)
				form := fmt.Sprintf("a %s search with %s %s", kind, filter.name, scope.name)
				of := filteredSearchOf{kind: kind, filter: scope.filter}
				first := true
				mark := func() {
					each = append(each, filteredMarks{form: form, first: first, of: of, marks: w.marksOf(t, of, login)})
					first = false
				}
				for _, of.exact = range []int64{1, 4} {
					mark()
				}
				completes := sort.Search(filteredRowsBound, func(rows int) bool {
					bounded := of
					bounded.rows = 1 + int64(rows)
					got := w.search(t, bounded)
					return len(got.passes) == 1 && core.MeaningFilteredEventOutcomeForTest(&got.passes[0]) == core.MeaningFilteredCompleteForTest
				})
				if completes == 0 || completes == filteredRowsBound {
					t.Fatalf("%s completes its count at R %d, want an R from 2 to %d", form, 1+completes, filteredRowsBound)
				}
				for _, of.rows = range []int64{int64(completes), 1 + int64(completes)} {
					mark()
				}
			}
		}
	}
	return each
}

func TestAFilteredSearchsMarksTellNothingOfRowsItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	t.Run("result_page_plan_reuse", compareFilteredPagePlanReuse)
	var untouchedOnce sync.Once
	var untouchedMarks []filteredMarks
	untouched := func(t *testing.T) []filteredMarks {
		t.Helper()
		untouchedOnce.Do(func() {
			world := newFilteredWorld(t)
			world.takeAdded(t)
			untouchedMarks = world.marksOfEach(t, filteredAuthor)
		})
		if untouchedMarks == nil {
			t.Fatal("the row that read the marks without the added rows failed, so this row has none to compare with")
		}
		return untouchedMarks
	}
	for _, row := range []struct {
		name      string
		add, twin func(t *testing.T, w *filteredWorld)
		login     string
		seen      bool
	}{
		{"a private project's", func(t *testing.T, w *filteredWorld) { w.addPrivateProject(t) }, nil, filteredAuthor, false},
		{"control: a private project's, as its owner", func(t *testing.T, w *filteredWorld) { w.addPrivateProject(t) }, nil, "alice", true},
		{"deleted", func(t *testing.T, w *filteredWorld) {
			issue := w.issue(t, filteredNear, filteredStatus)
			comments, documents := w.addNearestComments(t, issue), w.addNearestDocuments(t, filteredNear, issue)
			w.settle(t)
			for _, comment := range comments {
				apitest.AsOfWrite(t, w.handler, http.MethodDelete, "/api/v1/comments/"+comment, nil, filteredAuthor)
			}
			for _, document := range documents {
				apitest.MarkDeleted(t, w.database, document, 1)
			}
		}, nil, filteredAuthor, false},
		{"control: the deleted rows, kept", func(t *testing.T, w *filteredWorld) {
			issue := w.issue(t, filteredNear, filteredStatus)
			w.addNearestComments(t, issue)
			w.addNearestDocuments(t, filteredNear, issue)
		}, nil, filteredAuthor, true},
		{"a status comment's hidden lines", func(t *testing.T, w *filteredWorld) { w.addStatusComments(t, 0) },
			func(t *testing.T, w *filteredWorld) { w.addStatusComments(t, filteredAddedFar) }, filteredAuthor, false},
		{"a status comment's hidden lines, with the copies of the release before",
			func(t *testing.T, w *filteredWorld) { w.addCopiedStatusComments(t, 0) },
			func(t *testing.T, w *filteredWorld) { w.addCopiedStatusComments(t, filteredAddedFar) }, filteredAuthor, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			subject := newFilteredWorld(t)
			row.add(t, subject)
			subject.takeAdded(t)
			var without []filteredMarks
			if row.twin != nil || row.login != filteredAuthor {
				twin := newFilteredWorld(t)
				if row.twin != nil {
					row.twin(t, twin)
				}
				twin.takeAdded(t)
				without = twin.marksOfEach(t, row.login)
			} else {
				without = untouched(t)
			}
			compared, marked, differed := 0, 0, 0
			for _, want := range without {
				if want.first {
					subject.forgetSearches(t)
				}
				got := subject.marksOf(t, want.of, row.login)
				compared++
				if strings.Contains(want.marks, core.SearchCauseFilterBudget) {
					marked++
				}
				if got == want.marks {
					continue
				}
				differed++
				if !row.seen {
					t.Errorf("%s, T %d and R %d, is marked otherwise with the added rows:\n  %s\nwithout\n  %s", want.form, want.of.exact, want.of.rows, got, want.marks)
				}
			}
			if marked == 0 || marked == compared {
				t.Errorf("control: %d of %d searches without the added rows are marked %s, want some and not all", marked, compared, core.SearchCauseFilterBudget)
			}
			if row.seen && differed == 0 {
				t.Errorf("rows that %s may read changed the marks of none of %d searches", row.login, compared)
			}
			t.Logf("%d searches compared, %d marked %s without the added rows, %d differ with them", compared, marked, core.SearchCauseFilterBudget, differed)
		})
	}
}

type filteredPageStatement struct {
	sql  string
	args []any
}

type filteredPageCapture struct {
	mu       sync.Mutex
	settings map[*pgx.Conn][]filteredPageStatement
	page     filteredPageStatement
	applied  []filteredPageStatement
}

func (c *filteredPageCapture) record(conn *pgx.Conn, sql string, args []any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.settings == nil || c.page.sql != "" {
		return
	}
	trimmed := strings.TrimSpace(sql)
	lower := strings.ToLower(trimmed)
	switch {
	case lower == "begin" || strings.HasPrefix(lower, "begin "):
		delete(c.settings, conn)
	case strings.HasPrefix(lower, "set ") || strings.HasPrefix(lower, "select set_config("):
		c.settings[conn] = append(c.settings[conn], filteredPageStatement{sql, slices.Clone(args)})
	case strings.HasPrefix(trimmed, "with q as not materialized (") && strings.Contains(trimmed, "p.passage_score is null"):
		c.page = filteredPageStatement{sql, slices.Clone(args)}
		c.applied = slices.Clone(c.settings[conn])
	}
}

func (c *filteredPageCapture) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.record(conn, data.SQL, data.Args)
	return ctx
}

func (*filteredPageCapture) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *filteredPageCapture) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch == nil {
		return ctx
	}
	for _, query := range data.Batch.QueuedQueries {
		c.record(conn, query.SQL, query.Arguments)
	}
	return ctx
}

func (*filteredPageCapture) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (*filteredPageCapture) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

type filteredPageMode struct {
	name, setting string
	generic       bool
}

func replayFilteredPage(t *testing.T, cfg *pgx.ConnConfig, settings []filteredPageStatement, page filteredPageStatement, mode filteredPageMode, round int) [][]any {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.ConnectConfig(ctx, cfg.Copy())
	if err != nil {
		t.Fatalf("%s: open a replay connection: %v", mode.name, err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: begin the replay: %v", mode.name, err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting.sql, setting.args...); err != nil {
			t.Fatalf("%s: replay the original transaction setting: %v", mode.name, err)
		}
	}
	if _, err := tx.Exec(ctx, "set local plan_cache_mode = "+mode.setting); err != nil {
		t.Fatalf("%s: set the page plan mode: %v", mode.name, err)
	}
	args := page.args
	if len(args) > 0 {
		if _, ok := args[0].(pgx.QueryExecMode); ok {
			args = args[1:]
		}
	}
	prepared, err := tx.Prepare(ctx, "filtered_page", page.sql)
	if err != nil || len(args) == 0 || len(prepared.ParamOIDs) != len(args) {
		t.Fatalf("%s: prepare the original SQL with %d arguments: %v", mode.name, len(args), err)
	}
	placeholders := make([]string, len(args))
	bindings := []any{pgx.QueryExecModeSimpleProtocol}
	for i, arg := range args {
		placeholders[i] = fmt.Sprintf("$%d", i+1)
		encoded, err := conn.TypeMap().Encode(prepared.ParamOIDs[i], pgx.TextFormatCode, arg, nil)
		if err != nil {
			t.Fatalf("%s: encode page parameter %d: %v", mode.name, i+1, err)
		}
		if encoded == nil {
			bindings = append(bindings, nil)
		} else {
			bindings = append(bindings, string(encoded))
		}
	}
	execute := "execute filtered_page(" + strings.Join(placeholders, ",") + ")"
	var measuredRows int
	for _, sample := range []string{"first", "reuse"} {
		var raw []byte
		if err := tx.QueryRow(ctx, "explain (analyze, timing off, summary on, format json) "+execute, bindings...).Scan(&raw); err != nil {
			t.Fatalf("%s %s: analyze the actual prepared page: %v", mode.name, sample, err)
		}
		var plans []struct {
			Plan struct {
				ActualRows float64 `json:"Actual Rows"`
			} `json:"Plan"`
			Planning  float64 `json:"Planning Time"`
			Execution float64 `json:"Execution Time"`
		}
		if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
			t.Fatalf("%s %s: expected one measured plan: %v", mode.name, sample, err)
		}
		plan := plans[0]
		if n := plan.Plan.ActualRows; n < 1 || n != math.Trunc(n) || plan.Execution <= 0 || (sample == "first" && plan.Planning <= 0) {
			t.Fatalf("%s %s: expected a nonempty page with positive measured time, got %+v", mode.name, sample, plan)
		}
		if measuredRows != 0 && measuredRows != int(plan.Plan.ActualRows) {
			t.Fatalf("%s %s: plan row count changed from %d to %.0f", mode.name, sample, measuredRows, plan.Plan.ActualRows)
		}
		measuredRows = int(plan.Plan.ActualRows)
		t.Logf("FILTERED PAGE REUSE round=%d mode=%s sample=%s plan_ms=%.6f exec_ms=%.6f rows=%d", round, mode.name, sample, plan.Planning, plan.Execution, measuredRows)
	}
	var genericPlans, customPlans int
	if err := tx.QueryRow(ctx, `select generic_plans, custom_plans from pg_prepared_statements where name = 'filtered_page'`).Scan(&genericPlans, &customPlans); err != nil {
		t.Fatalf("%s: read prepared-page plan counters: %v", mode.name, err)
	}
	if (mode.generic && (genericPlans != 2 || customPlans != 0)) || (!mode.generic && (genericPlans != 0 || customPlans != 2)) {
		t.Fatalf("%s: expected two plans in the chosen mode: generic=%d custom=%d", mode.name, genericPlans, customPlans)
	}
	t.Logf("FILTERED PAGE REUSE COUNTS round=%d mode=%s generic=%d custom=%d", round, mode.name, genericPlans, customPlans)
	rows, err := tx.Query(ctx, execute, bindings...)
	if err != nil {
		t.Fatalf("%s: replay the prepared page: %v", mode.name, err)
	}
	values, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([]any, error) { return row.Values() })
	if err != nil || len(values) != measuredRows {
		t.Fatalf("%s: read %d rows from the page whose plan measured %d: %v", mode.name, len(values), measuredRows, err)
	}
	return values
}

func compareFilteredPagePlanReuse(t *testing.T) {
	t.Helper()
	capture := &filteredPageCapture{}
	database := storetest.OpenFilled(t, filteredBaseFilled(t))
	database.Pool = storetest.Traced(t, database.Pool, capture, nil)
	world := newFilteredWorldOnDatabase(t, database)
	world.takeAdded(t)
	cfg := database.Pool.Config().ConnConfig
	modes := []filteredPageMode{{"custom", "force_custom_plan", false}, {"generic", "force_generic_plan", true}}
	for _, kind := range filteredKinds {
		for _, filter := range filteredFilters {
			named := filter
			named.set = func(p *core.SearchParameters) {
				filter.set(p)
				*core.SearchParametersProjectsForTest(p) = []string{filteredNear, filteredAdded}
			}
			for _, scope := range []struct {
				name   string
				filter filteredFilter
			}{{"every", filter}, {"named", named}} {
				t.Run(kind+"_"+filter.name+"_"+scope.name, func(t *testing.T) {
					world.forgetSearches(t)
					capture.mu.Lock()
					capture.settings = make(map[*pgx.Conn][]filteredPageStatement)
					capture.page = filteredPageStatement{}
					capture.applied = nil
					capture.mu.Unlock()
					got := world.search(t, filteredSearchOf{kind: kind, filter: scope.filter, exact: 4})
					if got.err != nil || len(got.answer.Results) == 0 {
						t.Fatalf("capture the original filtered page: %d results, %v", len(got.answer.Results), got.err)
					}
					capture.mu.Lock()
					page, settings := capture.page, capture.applied
					capture.settings = nil
					capture.mu.Unlock()
					if page.sql == "" || len(settings) == 0 {
						t.Fatal("the original search did not run a recognizable page with transaction settings")
					}
					t.Logf("FILTERED PAGE REUSE CAPTURE arguments=%d settings=%d", len(page.args), len(settings))
					for round, order := range [][2]int{{0, 1}, {1, 0}, {0, 1}} {
						first := replayFilteredPage(t, cfg, settings, page, modes[order[0]], round+1)
						second := replayFilteredPage(t, cfg, settings, page, modes[order[1]], round+1)
						if !reflect.DeepEqual(first, second) {
							t.Fatalf("generic page changed the original query's rows in round %d (%d and %d rows)", round+1, len(first), len(second))
						}
						t.Logf("FILTERED PAGE REUSE PARITY round=%d rows=%d", round+1, len(first))
					}
				})
			}
		}
	}
}

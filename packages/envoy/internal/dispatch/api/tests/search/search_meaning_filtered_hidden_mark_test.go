//go:build testhooks

package search_test

import (
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

type filteredMarkTiming struct {
	calls, marks, records                                                                                int
	open, writes, ready, clear, reader, prepare, search, detached, capture, lookup, recordHTTP, counters time.Duration
}

func openTimedFilteredMarkWorld(t *testing.T) *filteredWorld {
	t.Helper()
	started := time.Now()
	world := newFilteredWorld(t)
	world.markTiming = &filteredMarkTiming{open: time.Since(started)}
	return world
}

func (p *filteredMarkTiming) log(t *testing.T, world string) {
	t.Helper()
	t.Logf("FILTERED MARKS world=%s calls=%d marks=%d records=%d open_ns=%d writes_ns=%d ready_ns=%d clear_ns=%d reader_ns=%d prepare_ns=%d search_ns=%d detached_ns=%d capture_ns=%d lookup_ns=%d record_http_ns=%d counters_ns=%d",
		world, p.calls, p.marks, p.records, p.open, p.writes, p.ready, p.clear, p.reader, p.prepare, p.search, p.detached, p.capture, p.lookup, p.recordHTTP, p.counters)
}

func (w *filteredWorld) marksOf(t *testing.T, of filteredSearchOf, login string) string {
	t.Helper()
	started := time.Now()
	reader, err := access.Resolve(t.Context(), w.database.Pool, model.BrowserActor(login))
	if p := w.markTiming; p != nil {
		p.reader += time.Since(started)
	}
	if err != nil {
		t.Fatalf("resolve what %s may read: %v", login, err)
	}
	of.reader = &reader
	got := w.search(t, of)
	if got.err != nil {
		t.Fatalf("%s failed: %v", got.what, got.err)
	}
	started = time.Now()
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
	if p := w.markTiming; p != nil {
		p.marks++
		p.counters += time.Since(started)
	}
	return fmt.Sprintf("answer %q, record %q for %q, counters %v, steps %v",
		got.answer.Degraded, core.Deref(got.record.Degraded), core.Deref(got.record.DegradedCause), counted, steps)
}

func (w *filteredWorld) logMarkPlanning(t *testing.T, world string) {
	t.Helper()
	ctx := t.Context()
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Errorf("%s: begin planning control: %v", world, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	const control = `select /* filtered marks planning control */ count(*) from generate_series(1, 2017) as s(n) where n < 4000`
	for _, setting := range []string{"off", "on"} {
		if _, err := tx.Exec(ctx, "set local pg_stat_statements.track_planning = "+setting); err != nil {
			t.Errorf("%s: set planning tracking to %s: %v", world, setting, err)
			return
		}
		var count int
		if err := tx.QueryRow(ctx, control, pgx.QueryExecModeExec).Scan(&count); err != nil || count != 2017 {
			t.Errorf("%s: planning control at %s ran for %d rows: %v", world, setting, count, err)
			return
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Errorf("%s: commit planning control: %v", world, err)
		return
	}

	const stats = `with statements as (
		select case
			when query like 'select /* filtered marks planning control */ %' then 'control'
			when ltrim(query) like 'with q as not materialized (%' then case
				when strpos(query, 'p.passage_score is null') > 0 then 'present-result-page'
				when strpos(query, '_pass_gate as materialized (') > 0 then 'pass'
				when strpos(query, '_code as materialized (') > 0 then 'code'
				when strpos(query, '_walk as materialized (') > 0 then 'walk'
				when strpos(query, 'meaning_keyed as (') > 0 then 'candidates'
				when strpos(query, '_exact as materialized (') > 0 then case
					when strpos(query, 'counted as materialized (') > 0 then 'short'
					else 'exact'
				end
				else 'other'
			end
			when ltrim(query) like 'with bm25_probe as materialized (%' then 'keyword-bm25'
			when ltrim(query) like 'with author_issue as materialized (%' then 'keyword-author'
		else 'other' end as family, calls, plans, total_plan_time, total_exec_time
		from pg_stat_statements
		where dbid = (select oid from pg_database where datname = current_database()) and toplevel
	)
	select family, count(*)::bigint, sum(calls)::bigint, sum(plans)::bigint, sum(total_plan_time), sum(total_exec_time)
	from statements group by family order by family`
	rows, err := w.database.Pool.Query(ctx, stats)
	if err != nil {
		t.Errorf("%s: read planning statistics: %v", world, err)
		return
	}
	defer rows.Close()
	var controlSeen, filteredPassSeen, pageSeen bool
	for rows.Next() {
		var family string
		var forms, calls, plans int64
		var planMS, execMS float64
		if err := rows.Scan(&family, &forms, &calls, &plans, &planMS, &execMS); err != nil {
			t.Errorf("%s: scan planning statistics: %v", world, err)
			return
		}
		if family == "control" {
			controlSeen = forms == 1 && calls == 2 && plans == 1 && planMS > 0 && execMS > 0
		}
		if family == "present-result-page" {
			pageSeen = calls == int64(w.markTiming.calls) && plans > 0 && planMS > 0 && execMS > 0
		}
		if family == "pass" {
			filteredPassSeen = calls >= int64(w.markTiming.calls) && plans > 0 && planMS > 0 && execMS > 0
		}
		t.Logf("FILTERED SQL world=%q family=%s forms=%d calls=%d plans=%d plan_ms=%.3f exec_ms=%.3f", world, family, forms, calls, plans, planMS, execMS)
	}
	if err := rows.Err(); err != nil || !controlSeen || !filteredPassSeen || !pageSeen {
		t.Errorf("%s: incomplete planning statistics (control=%t, pass=%t, page=%t): %v", world, controlSeen, filteredPassSeen, pageSeen, err)
	}
}

type filteredMarks struct {
	form  string
	first bool
	of    filteredSearchOf
	marks string
}

func (w *filteredWorld) forgetSearches(t *testing.T) {
	t.Helper()
	started := time.Now()
	apitest.SeedExec(t, w.database, "forget the searches of the form before", `delete from search_records`)
	if p := w.markTiming; p != nil {
		p.clear += time.Since(started)
	}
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
	var untouchedOnce sync.Once
	var untouchedMarks []filteredMarks
	untouched := func(t *testing.T) []filteredMarks {
		t.Helper()
		untouchedOnce.Do(func() {
			world := openTimedFilteredMarkWorld(t)
			defer world.markTiming.log(t, "shared")
			defer world.logMarkPlanning(t, "shared")
			started := time.Now()
			world.takeAdded(t)
			world.markTiming.ready = time.Since(started)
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
			subject := openTimedFilteredMarkWorld(t)
			defer subject.markTiming.log(t, "subject")
			defer subject.logMarkPlanning(t, "subject")
			started := time.Now()
			row.add(t, subject)
			subject.markTiming.writes = time.Since(started)
			started = time.Now()
			subject.takeAdded(t)
			subject.markTiming.ready = time.Since(started)
			var without []filteredMarks
			if row.twin != nil || row.login != filteredAuthor {
				twin := openTimedFilteredMarkWorld(t)
				defer twin.markTiming.log(t, "twin")
				defer twin.logMarkPlanning(t, "twin")
				if row.twin != nil {
					started := time.Now()
					row.twin(t, twin)
					twin.markTiming.writes = time.Since(started)
				}
				started := time.Now()
				twin.takeAdded(t)
				twin.markTiming.ready = time.Since(started)
				without = twin.marksOfEach(t, row.login)
			} else {
				started := time.Now()
				without = untouched(t)
				t.Logf("FILTERED MARKS REFERENCE wait_ns=%d", time.Since(started))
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

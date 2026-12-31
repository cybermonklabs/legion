//go:build testhooks

package search_test

import (
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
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

type filteredMarkProfile struct {
	calls, pages, marks                                                 int
	prepare, search, settle, capture, lookup, reader, counters, records time.Duration
}

func (w *filteredWorld) logMarkProfile(t *testing.T, world string) {
	t.Helper()
	p := w.markProfile
	t.Logf("FILTERED PROFILE world=%q calls=%d pages=%d marks=%d prepare=%s search=%s settle=%s capture=%s lookup=%s reader=%s counters=%s records=%s", world, p.calls, p.pages, p.marks, p.prepare, p.search, p.settle, p.capture, p.lookup, p.reader, p.counters, p.records)
	w.logMarkPlanning(t, world)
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
				when strpos(query, '_pass_gate as materialized (') > 0 then 'pass'
				when strpos(query, '_code as materialized (') > 0 then 'code'
				when strpos(query, '_walk as materialized (') > 0 then 'walk'
				when strpos(query, 'meaning_keyed as (') > 0 then 'candidates'
				when strpos(query, '_exact as materialized (') > 0 then case
					when strpos(query, 'counted as materialized (') > 0 then 'short'
					else 'exact'
				end
				when strpos(query, 'p.passage_score is null') > 0 then 'present-result-page'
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
	var controlSeen, filteredPassSeen bool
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
		if family == "pass" {
			filteredPassSeen = calls >= int64(w.markProfile.calls) && plans > 0 && planMS > 0 && execMS > 0
		}
		t.Logf("FILTERED SQL world=%q family=%s forms=%d calls=%d plans=%d plan_ms=%.3f exec_ms=%.3f", world, family, forms, calls, plans, planMS, execMS)
	}
	if err := rows.Err(); err != nil || !controlSeen || !filteredPassSeen {
		t.Errorf("%s: incomplete planning statistics (control=%t, pass=%t): %v", world, controlSeen, filteredPassSeen, err)
	}
}

type filteredMark struct {
	id       string
	degraded string
	counted  []string
}

func (w *filteredWorld) searchMark(t *testing.T, of filteredSearchOf, login string) filteredMark {
	t.Helper()
	started := time.Now()
	reader, err := access.Resolve(t.Context(), w.database.Pool, model.BrowserActor(login))
	w.markProfile.reader += time.Since(started)
	if err != nil {
		t.Fatalf("resolve what %s may read: %v", login, err)
	}
	of.reader = &reader
	running, ran := w.runSearch(t, of, nil)
	got, id := w.resultAndRecordID(t, running, ran)
	if got.err != nil {
		t.Fatalf("%s failed: %v", got.what, got.err)
	}
	started = time.Now()
	var counted []string
	for series, count := range searchDegradedCounts(t, w.registry) {
		if rise := count - got.before[series]; rise != 0 {
			counted = append(counted, fmt.Sprintf("%s +%d", series, rise))
		}
	}
	slices.Sort(counted)
	w.markProfile.marks++
	w.markProfile.counters += time.Since(started)
	return filteredMark{id: id, degraded: got.answer.Degraded, counted: counted}
}

func (mark filteredMark) withRecord(record search.SearchRecordReadForTest) string {
	var steps []string
	for _, step := range record.Steps {
		if step.Name == core.SearchStepFilteredPassForTest || step.Name == core.SearchStepColdDroppedForTest {
			steps = append(steps, step.Name+" "+step.Path+" "+step.Outcome)
		}
	}
	return fmt.Sprintf("answer %q, record %q for %q, counters %v, steps %v",
		mark.degraded, core.Deref(record.Degraded), core.Deref(record.DegradedCause), mark.counted, steps)
}

func (w *filteredWorld) markRecords(t *testing.T, ids []string) map[string]search.SearchRecordReadForTest {
	t.Helper()
	started := time.Now()
	records, body := searchRecordPage(t, w.handler)
	w.markProfile.pages++
	w.markProfile.records += time.Since(started)
	byID := make(map[string]search.SearchRecordReadForTest, len(records))
	for _, record := range records {
		byID[record.ID] = record
	}
	if len(ids) == 0 || len(records) != len(ids) || len(byID) != len(ids) {
		t.Fatalf("the search-records API returned %d records with %d distinct IDs, want %d searches: %s",
			len(records), len(byID), len(ids), body)
	}
	for _, id := range ids {
		if _, ok := byID[id]; !ok {
			t.Fatalf("the search-records API returned no record of %s: %s", id, body)
		}
	}
	return byID
}

type filteredMarkForm struct {
	name  string
	cases []filteredSearchOf
	marks []string
}

func (w *filteredWorld) forgetSearches(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, w.database, "forget the searches of the form before", `delete from search_records`)
}

func (w *filteredWorld) marksOfEach(t *testing.T, login string) []filteredMarkForm {
	t.Helper()
	w.markProfile = &filteredMarkProfile{}
	defer w.logMarkProfile(t, "reference")
	var each []filteredMarkForm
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
				form := filteredMarkForm{name: fmt.Sprintf("a %s search with %s %s", kind, filter.name, scope.name)}
				of := filteredSearchOf{kind: kind, filter: scope.filter}
				var ids []string
				var marks []filteredMark
				mark := func() {
					got := w.searchMark(t, of, login)
					form.cases = append(form.cases, of)
					marks = append(marks, got)
					ids = append(ids, got.id)
				}
				for _, of.exact = range []int64{1, 4} {
					mark()
				}
				completes := sort.Search(filteredRowsBound, func(rows int) bool {
					bounded := of
					bounded.rows = 1 + int64(rows)
					running, ran := w.runSearch(t, bounded, nil)
					got, id := w.resultAndRecordID(t, running, ran)
					if got.err != nil {
						t.Fatalf("%s failed: %v", got.what, got.err)
					}
					ids = append(ids, id)
					return len(got.passes) == 1 && core.MeaningFilteredEventOutcomeForTest(&got.passes[0]) == core.MeaningFilteredCompleteForTest
				})
				if completes == 0 || completes == filteredRowsBound {
					t.Fatalf("%s completes its count at R %d, want an R from 2 to %d", form.name, 1+completes, filteredRowsBound)
				}
				for _, of.rows = range []int64{int64(completes), 1 + int64(completes)} {
					mark()
				}
				records := w.markRecords(t, ids)
				for _, mark := range marks {
					form.marks = append(form.marks, mark.withRecord(records[mark.id]))
				}
				each = append(each, form)
			}
		}
	}
	return each
}

func TestAFilteredSearchsMarksTellNothingOfRowsItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	untouched := newFilteredWorld(t)
	untouched.takeAdded(t)
	untouchedMarks := untouched.marksOfEach(t, filteredAuthor)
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
			without := untouchedMarks
			if row.twin != nil || row.login != filteredAuthor {
				twin := newFilteredWorld(t)
				if row.twin != nil {
					row.twin(t, twin)
				}
				twin.takeAdded(t)
				without = twin.marksOfEach(t, row.login)
			}
			subject.markProfile = &filteredMarkProfile{}
			defer subject.logMarkProfile(t, "subject")
			compared, marked, differed := 0, 0, 0
			for _, form := range without {
				subject.forgetSearches(t)
				marks := make([]filteredMark, len(form.cases))
				ids := make([]string, len(form.cases))
				for i, of := range form.cases {
					marks[i] = subject.searchMark(t, of, row.login)
					ids[i] = marks[i].id
				}
				records := subject.markRecords(t, ids)
				for i, of := range form.cases {
					want := form.marks[i]
					got := marks[i].withRecord(records[marks[i].id])
					compared++
					if strings.Contains(want, core.SearchCauseFilterBudget) {
						marked++
					}
					if got == want {
						continue
					}
					differed++
					if !row.seen {
						t.Errorf("%s, T %d and R %d, is marked otherwise with the added rows:\n  %s\nwithout\n  %s", form.name, of.exact, of.rows, got, want)
					}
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

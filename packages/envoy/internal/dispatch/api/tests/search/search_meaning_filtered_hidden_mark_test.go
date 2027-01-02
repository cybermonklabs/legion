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

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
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
	done := scratchTime("take: settle")
	w.settle(t)
	done()
	done = scratchTime("take: drain")
	apitest.DrainSearchItems(t, t.Context(), w.database)
	done()
	done = scratchTime("take: graphs")
	graphs(t, w.database)
	done()
	done = scratchTime("take: resident+rows")
	markMeaningVectorGraphsResident(t, w.database)
	w.readRows(t)
	done()
}

func (w *filteredWorld) marksOf(t *testing.T, of filteredSearchOf, login string) string {
	t.Helper()
	done := scratchTime("marks: resolve")
	reader, err := access.Resolve(t.Context(), w.database.Pool, model.BrowserActor(login))
	done()
	if err != nil {
		t.Fatalf("resolve what %s may read: %v", login, err)
	}
	of.reader = &reader
	got := w.search(t, of)
	if got.err != nil {
		t.Fatalf("%s failed: %v", got.what, got.err)
	}
	var steps, counted []string
	for _, step := range got.stored.Steps {
		if step.Name == searchkit.SearchStepFilteredPassForTest || step.Name == searchkit.SearchStepColdDroppedForTest {
			steps = append(steps, step.Name+" "+step.Path+" "+step.Outcome)
		}
	}
	done = scratchTime("marks: scrape after")
	defer done()
	for series, count := range searchDegradedCounts(t, w.registry) {
		if rise := count - got.before[series]; rise != 0 {
			counted = append(counted, fmt.Sprintf("%s +%d", series, rise))
		}
	}
	slices.Sort(counted)
	return fmt.Sprintf("answer %q, record %q for %q, counters %v, steps %v",
		got.answer.Degraded, core.Deref(got.stored.Degraded), core.Deref(got.stored.DegradedCause), counted, steps)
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
			named.set = func(p *searchkit.SearchParameters) {
				filter.set(p)
				(*searchkit.SearchParametersProjectsForTest(p)) = []string{filteredNear, filteredAdded}
			}
			for _, scope := range []struct {
				name   string
				filter filteredFilter
			}{{"in every project", filter}, {"in two projects named", named}} {
				done := scratchTime("marks: forget")
				w.forgetSearches(t)
				done()
				form := fmt.Sprintf("a %s search with %s %s", kind, filter.name, scope.name)
				of := filteredSearchOf{kind: kind, filter: scope.filter, stored: true}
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
					return len(got.passes) == 1 && core.MeaningFilteredEventOutcomeForTest(&got.passes[0]) == core.MeaningFilteredComplete
				})
				if completes == 0 || completes == filteredRowsBound {
					t.Fatalf("%s completes its count at R %d, want an R from 2 to %d", form, 1+completes, filteredRowsBound)
				}
				scratchLog("%s %s: R %d", t.Name(), form, 1+completes)
				for _, of.rows = range []int64{int64(completes), 1 + int64(completes)} {
					mark()
				}
				for _, marked := range each[len(each)-4:] {
					scratchLog("%s %s T %d R %d: %s", t.Name(), form, marked.of.exact, marked.of.rows, marked.marks)
				}
			}
		}
	}
	return each
}

func (w *filteredWorld) addNearestRows(t *testing.T) (comments, documents []string) {
	t.Helper()
	issue := w.issue(t, filteredNear, filteredStatus)
	return w.addNearestComments(t, issue), w.addNearestDocuments(t, filteredNear, issue)
}

type filteredMarksRow struct {
	name      string
	add, twin func(t *testing.T, w *filteredWorld)
	login     string
	seen      bool
}

func requireFilteredMarksOfRows(t *testing.T, rows []filteredMarksRow) {
	t.Helper()
	var untouchedOnce sync.Once
	var untouchedMarks []filteredMarks
	untouched := func(t *testing.T) []filteredMarks {
		t.Helper()
		untouchedOnce.Do(func() {
			began := time.Now()
			world := newFilteredWorld(t)
			scratchLog("%s untouched world made in %.3fs", t.Name(), time.Since(began).Seconds())
			world.takeAdded(t)
			scratchLog("%s untouched world taken at %.3fs", t.Name(), time.Since(began).Seconds())
			untouchedMarks = world.marksOfEach(t, filteredAuthor)
			scratchLog("%s untouched marks read at %.3fs: %d searches, %d marks", t.Name(), time.Since(began).Seconds(), world.searches, len(untouchedMarks))
		})
		if untouchedMarks == nil {
			t.Fatal("the row that read the marks without the added rows failed, so this row has none to compare with")
		}
		return untouchedMarks
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			began := time.Now()
			subject := newFilteredWorld(t)
			scratchLog("%s subject world made in %.3fs", t.Name(), time.Since(began).Seconds())
			row.add(t, subject)
			scratchLog("%s subject added at %.3fs", t.Name(), time.Since(began).Seconds())
			subject.takeAdded(t)
			scratchLog("%s subject taken at %.3fs", t.Name(), time.Since(began).Seconds())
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
				scratchLog("%s untouched marks had at %.3fs", t.Name(), time.Since(began).Seconds())
			}
			compared, marked, differed := 0, 0, 0
			for _, want := range without {
				if want.first {
					subject.forgetSearches(t)
				}
				got := subject.marksOf(t, want.of, row.login)
				compared++
				if strings.Contains(want.marks, searchkit.SearchCauseFilterBudget) {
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
				t.Errorf("control: %d of %d searches without the added rows are marked %s, want some and not all", marked, compared, searchkit.SearchCauseFilterBudget)
			}
			if row.seen && differed == 0 {
				t.Errorf("rows that %s may read changed the marks of none of %d searches", row.login, compared)
			}
			t.Logf("%d searches compared, %d marked %s without the added rows, %d differ with them", compared, marked, searchkit.SearchCauseFilterBudget, differed)
			scratchLog("%s compared at %.3fs: %d searches of the subject", t.Name(), time.Since(began).Seconds(), subject.searches)
		})
	}
}

func TestAFilteredSearchsMarksTellNothingOfRowsItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	t.Cleanup(func() { scratchReport(t.Name()) })
	requireFilteredMarksOfRows(t, []filteredMarksRow{
		{name: "a private project's", add: func(t *testing.T, w *filteredWorld) { w.addPrivateProject(t) }, login: filteredAuthor},
		{name: "deleted", add: func(t *testing.T, w *filteredWorld) {
			comments, documents := w.addNearestRows(t)
			w.settle(t)
			for _, comment := range comments {
				apitest.AsOfWrite(t, w.handler, http.MethodDelete, "/api/v1/comments/"+comment, nil, filteredAuthor)
			}
			for _, document := range documents {
				apitest.MarkDeleted(t, w.database, document, 1)
			}
		}, login: filteredAuthor},
		{name: "control: the deleted rows, kept", add: func(t *testing.T, w *filteredWorld) { w.addNearestRows(t) }, login: filteredAuthor, seen: true},
	})
}

func TestAPrivateProjectsRowsChangeTheFilteredSearchMarksOfItsOwner(t *testing.T) {
	t.Parallel()
	requireFilteredMarksOfRows(t, []filteredMarksRow{
		{name: "control: a private project's, as its owner", add: func(t *testing.T, w *filteredWorld) { w.addPrivateProject(t) }, login: "alice", seen: true},
	})
}

func TestAFilteredSearchsMarksTellNothingOfAStatusCommentsHiddenLines(t *testing.T) {
	t.Parallel()
	requireFilteredMarksOfRows(t, []filteredMarksRow{
		{name: "a status comment's hidden lines",
			add:   func(t *testing.T, w *filteredWorld) { w.addStatusComments(t, 0) },
			twin:  func(t *testing.T, w *filteredWorld) { w.addStatusComments(t, filteredAddedFar) },
			login: filteredAuthor},
		{name: "a status comment's hidden lines, with the copies of the release before",
			add:   func(t *testing.T, w *filteredWorld) { w.addCopiedStatusComments(t, 0) },
			twin:  func(t *testing.T, w *filteredWorld) { w.addCopiedStatusComments(t, filteredAddedFar) },
			login: filteredAuthor},
	})
}

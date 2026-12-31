//go:build testhooks

package search_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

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
	form     string
	of       filteredSearchOf
	projects []string
	marks    string
}

func (w *filteredWorld) forgetSearches(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, w.database, "forget the searches of the form before", `delete from search_records`)
}

func filteredMarkForms() []filteredMarks {
	var forms []filteredMarks
	for _, kind := range filteredKinds {
		for _, filter := range filteredFilters {
			two := []string{filteredNear, filteredAdded}
			named := filter
			named.set = func(p *core.SearchParameters) {
				filter.set(p)
				(*core.SearchParametersProjectsForTest(p)) = two
			}
			for _, scope := range []struct {
				name     string
				filter   filteredFilter
				projects []string
			}{{"in every project", filter, []string{filteredFar, filteredNear}}, {"in two projects named", named, two}} {
				forms = append(forms, filteredMarks{form: fmt.Sprintf("a %s search with %s %s", kind, filter.name, scope.name),
					of: filteredSearchOf{kind: kind, filter: scope.filter}, projects: scope.projects})
			}
		}
	}
	return forms
}

func (w *filteredWorld) marksOfForm(t *testing.T, form filteredMarks, login string) []filteredMarks {
	t.Helper()
	w.forgetSearches(t)
	var each []filteredMarks
	mark := func() {
		form.marks = w.marksOf(t, form.of, login)
		each = append(each, form)
	}
	for _, form.of.exact = range []int64{1, 4} {
		mark()
	}
	completes := w.leastRowsPastTheFirst(t, form)
	for _, form.of.rows = range []int64{int64(completes), 1 + int64(completes)} {
		mark()
	}
	return each
}

func (w *filteredWorld) leastRowsPastTheFirst(t *testing.T, form filteredMarks) int {
	t.Helper()
	completes := func(rows int) bool {
		form.of.rows = 1 + int64(rows)
		got := w.search(t, form.of)
		return len(got.passes) == 1 && core.MeaningFilteredEventOutcomeForTest(&got.passes[0]) == core.MeaningFilteredCompleteForTest
	}
	rows := -1
	for _, project := range form.projects {
		rows += int(w.count(form.of.kind, project, form.of.filter))
	}
	if completes(rows) {
		for rows > 0 && completes(rows-1) {
			rows--
		}
	} else {
		for rows++; rows < filteredRowsBound && !completes(rows); rows++ {
		}
	}
	if rows <= 0 || rows >= filteredRowsBound {
		t.Fatalf("%s completes its count at R %d, want an R from 2 to %d", form.form, 1+rows, filteredRowsBound)
	}
	return rows
}

type filteredMarksRow struct {
	name      string
	add, twin func(t *testing.T, w *filteredWorld)
	login     string
	seen      bool
}

func compareFilteredMarks(t *testing.T, rows []filteredMarksRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			forms := filteredMarkForms()
			without := make(chan []filteredMarks, len(forms))
			compared, marked, differed := 0, 0, 0
			run, wait := apitest.SideBySide(t)
			run("without the added rows", func(t *testing.T) {
				defer close(without)
				twin := newFilteredWorld(t)
				if row.twin != nil {
					row.twin(t, twin)
				}
				twin.takeAdded(t)
				for _, form := range forms {
					without <- twin.marksOfForm(t, form, row.login)
				}
			})
			run("with the added rows", func(t *testing.T) {
				subject := newFilteredWorld(t)
				row.add(t, subject)
				subject.takeAdded(t)
				for wants := range without {
					subject.forgetSearches(t)
					for _, want := range wants {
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
				}
			})
			wait()
			if want := 4 * len(forms); compared != want {
				t.Fatalf("%d searches were compared, want %d", compared, want)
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

func TestAFilteredSearchsMarksTellNothingOfAPrivateProject(t *testing.T) {
	t.Parallel()
	add := func(t *testing.T, w *filteredWorld) { w.addPrivateProject(t) }
	compareFilteredMarks(t, []filteredMarksRow{
		{name: "a private project's", add: add, login: filteredAuthor},
		{name: "control: a private project's, as its owner", add: add, login: "alice", seen: true},
	})
}

func TestAFilteredSearchsMarksTellNothingOfDeletedRows(t *testing.T) {
	t.Parallel()
	add := func(t *testing.T, w *filteredWorld) (comments, documents []string) {
		issue := w.issue(t, filteredNear, filteredStatus)
		return w.addNearestComments(t, issue), w.addNearestDocuments(t, filteredNear, issue)
	}
	compareFilteredMarks(t, []filteredMarksRow{
		{name: "deleted", add: func(t *testing.T, w *filteredWorld) {
			comments, documents := add(t, w)
			w.settle(t)
			for _, comment := range comments {
				apitest.AsOfWrite(t, w.handler, http.MethodDelete, "/api/v1/comments/"+comment, nil, filteredAuthor)
			}
			for _, document := range documents {
				apitest.MarkDeleted(t, w.database, document, 1)
			}
		}, login: filteredAuthor},
		{name: "control: the deleted rows, kept", add: func(t *testing.T, w *filteredWorld) { add(t, w) }, login: filteredAuthor, seen: true},
	})
}

func TestAFilteredSearchsMarksTellNothingOfAStatusCommentsHiddenLines(t *testing.T) {
	t.Parallel()
	compareFilteredMarks(t, []filteredMarksRow{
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

//go:build testhooks

package search_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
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

type filteredMarkForm struct {
	name string
	of   filteredSearchOf
}

func filteredMarkForms() []filteredMarkForm {
	var forms []filteredMarkForm
	for _, kind := range filteredKinds {
		for _, filter := range filteredFilters {
			named := filter
			named.set = func(p *core.SearchParameters) {
				filter.set(p)
				(*core.SearchParametersProjectsForTest(p)) = []string{filteredNear, filteredAdded}
			}
			forms = append(forms,
				filteredMarkForm{fmt.Sprintf("a %s search with %s in every project", kind, filter.name), filteredSearchOf{kind: kind, filter: filter}},
				filteredMarkForm{fmt.Sprintf("a %s search with %s in two projects named", kind, filter.name), filteredSearchOf{kind: kind, filter: named}})
		}
	}
	return forms
}

type filteredMarks struct {
	of    filteredSearchOf
	marks string
}

func (w *filteredWorld) forgetSearches(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, w.database, "forget the searches of the form before", `delete from search_records where words = any($1)`, w.asked)
	w.asked = nil
}

const (
	filteredMarkServers    = 3
	filteredServerSearches = 1000
)

func (w *filteredWorld) eachMarkForm(t *testing.T, rows string, marks func(t *testing.T, w *filteredWorld, form int) []filteredMarks) [][]filteredMarks {
	t.Helper()
	servers := make(chan *filteredWorld, filteredMarkServers)
	servers <- w
	for number := 1; number < filteredMarkServers; number++ {
		beside := filteredWorldOn(t, w.database)
		beside.rows, beside.searches = w.rows, number*filteredServerSearches
		servers <- beside
	}
	forms := filteredMarkForms()
	each := make([][]filteredMarks, len(forms))
	run, wait := apitest.SideBySide(t)
	for index, form := range forms {
		run(form.name+" "+rows, func(t *testing.T) {
			w := <-servers
			defer func() { servers <- w }()
			w.forgetSearches(t)
			each[index] = marks(t, w, index)
		})
	}
	wait()
	return each
}

func (w *filteredWorld) marksOfEach(t *testing.T, login string) [][]filteredMarks {
	t.Helper()
	forms := filteredMarkForms()
	return w.eachMarkForm(t, "without the added rows", func(t *testing.T, w *filteredWorld, form int) (marks []filteredMarks) {
		of := forms[form].of
		mark := func() { marks = append(marks, filteredMarks{of, w.marksOf(t, of, login)}) }
		for _, of.exact = range []int64{1, 4} {
			mark()
		}
		completes := w.leastRowsPastTheFirst(t, of)
		for _, of.rows = range []int64{int64(completes), 1 + int64(completes)} {
			mark()
		}
		return marks
	})
}

func (w *filteredWorld) leastRowsPastTheFirst(t *testing.T, of filteredSearchOf) int {
	t.Helper()
	completes := func(rows int) bool {
		of.rows = 1 + int64(rows)
		got := w.search(t, of)
		return len(got.passes) == 1 && core.MeaningFilteredEventOutcomeForTest(&got.passes[0]) == core.MeaningFilteredCompleteForTest
	}
	rows := int(w.count(of.kind, filteredFar, of.filter) + w.count(of.kind, filteredNear, of.filter))
	for rows < filteredRowsBound && !completes(rows) {
		rows++
	}
	for rows > 0 && completes(rows-1) {
		rows--
	}
	if rows == 0 || rows >= filteredRowsBound {
		t.Fatalf("the count completes at R %d, want an R from 2 to %d", 1+rows, filteredRowsBound)
	}
	return rows
}

func TestAFilteredSearchsMarksTellNothingOfRowsItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	forms := filteredMarkForms()
	var readUntouched sync.Once
	var untouchedMarks [][]filteredMarks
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
			var without [][]filteredMarks
			if row.twin != nil || row.login != filteredAuthor {
				twin := newFilteredWorld(t)
				if row.twin != nil {
					row.twin(t, twin)
				}
				twin.takeAdded(t)
				without = twin.marksOfEach(t, row.login)
			} else {
				readUntouched.Do(func() {
					untouched := newFilteredWorld(t)
					untouched.takeAdded(t)
					untouchedMarks = untouched.marksOfEach(t, filteredAuthor)
				})
				without = untouchedMarks
			}
			if len(without) != len(forms) || slices.ContainsFunc(without, func(marks []filteredMarks) bool { return len(marks) == 0 }) {
				t.Fatal("the marks without the added rows were not all read")
			}
			with := subject.eachMarkForm(t, "with the added rows", func(t *testing.T, w *filteredWorld, form int) (marks []filteredMarks) {
				for _, want := range without[form] {
					marks = append(marks, filteredMarks{want.of, w.marksOf(t, want.of, row.login)})
				}
				return marks
			})
			if t.Failed() {
				return
			}
			compared, marked, differed := 0, 0, 0
			for form, wants := range without {
				for at, want := range wants {
					compared++
					if strings.Contains(want.marks, core.SearchCauseFilterBudget) {
						marked++
					}
					got := with[form][at].marks
					if got == want.marks {
						continue
					}
					differed++
					if !row.seen {
						t.Errorf("%s, T %d and R %d, is marked otherwise with the added rows:\n  %s\nwithout\n  %s", forms[form].name, want.of.exact, want.of.rows, got, want.marks)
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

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
	started := time.Now()
	w.settle(t)
	settled := time.Now()
	apitest.DrainSearchItems(t, t.Context(), w.database)
	drained := time.Now()
	graphs(t, w.database)
	graphed := time.Now()
	markMeaningVectorGraphsResident(t, w.database)
	w.readRows(t)
	t.Logf("SEARCH PROFILE filtered-settle settle=%s drain=%s graphs=%s mark_and_read=%s",
		settled.Sub(started), drained.Sub(settled), graphed.Sub(drained), time.Since(graphed))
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
	started := time.Now()
	var markedTime, probeTime time.Duration
	var probes int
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
					started := time.Now()
					each = append(each, filteredMarks{form: form, first: first, of: of, marks: w.marksOf(t, of, login)})
					markedTime += time.Since(started)
					first = false
				}
				for _, of.exact = range []int64{1, 4} {
					mark()
				}
				probeStarted := time.Now()
				completes := sort.Search(filteredRowsBound, func(rows int) bool {
					probes++
					bounded := of
					bounded.rows = 1 + int64(rows)
					got := w.search(t, bounded)
					return len(got.passes) == 1 && core.MeaningFilteredEventOutcomeForTest(&got.passes[0]) == core.MeaningFilteredCompleteForTest
				})
				probeTime += time.Since(probeStarted)
				if completes == 0 || completes == filteredRowsBound {
					t.Fatalf("%s completes its count at R %d, want an R from 2 to %d", form, 1+completes, filteredRowsBound)
				}
				for _, of.rows = range []int64{int64(completes), 1 + int64(completes)} {
					mark()
				}
			}
		}
	}
	t.Logf("SEARCH PROFILE filtered-reference elapsed=%s probes=%d probe_time=%s marks=%d mark_time=%s",
		time.Since(started), probes, probeTime, len(each), markedTime)
	return each
}

func TestAFilteredSearchsMarksTellNothingOfRowsItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	started := time.Now()
	untouched := newFilteredWorld(t)
	opened := time.Now()
	untouched.takeAdded(t)
	ready := time.Now()
	untouchedMarks := untouched.marksOfEach(t, filteredAuthor)
	t.Logf("SEARCH PROFILE filtered-untouched open=%s prepare=%s reference=%s", opened.Sub(started), ready.Sub(opened), time.Since(ready))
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
			started := time.Now()
			subject := newFilteredWorld(t)
			opened := time.Now()
			row.add(t, subject)
			added := time.Now()
			subject.takeAdded(t)
			ready := time.Now()
			without := untouchedMarks
			if row.twin != nil || row.login != filteredAuthor {
				twin := newFilteredWorld(t)
				if row.twin != nil {
					row.twin(t, twin)
				}
				twin.takeAdded(t)
				without = twin.marksOfEach(t, row.login)
			}
			twinReady := time.Now()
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
			t.Logf("SEARCH PROFILE filtered-subject open=%s add=%s settle=%s twin_and_reference=%s compare=%s searches=%d",
				opened.Sub(started), added.Sub(opened), ready.Sub(added), twinReady.Sub(ready), time.Since(twinReady), compared)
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

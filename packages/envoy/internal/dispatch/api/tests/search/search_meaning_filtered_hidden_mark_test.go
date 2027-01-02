//go:build testhooks

package search_test

import (
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	for _, step := range got.stored.Steps {
		if step.Name == searchkit.SearchStepFilteredPassForTest || step.Name == searchkit.SearchStepColdDroppedForTest {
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
		got.answer.Degraded, core.Deref(got.stored.Degraded), core.Deref(got.stored.DegradedCause), counted, steps)
}

type filteredMarks struct {
	form  string
	of    filteredSearchOf
	marks string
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
			named.set = func(p *searchkit.SearchParameters) {
				filter.set(p)
				(*searchkit.SearchParametersProjectsForTest(p)) = []string{filteredNear, filteredAdded}
			}
			for _, scope := range []struct {
				name   string
				filter filteredFilter
			}{{"in every project", filter}, {"in two projects named", named}} {
				forms = append(forms, filteredMarkForm{
					name: fmt.Sprintf("a %s search with %s %s", kind, filter.name, scope.name),
					of:   filteredSearchOf{kind: kind, filter: scope.filter, stored: true},
				})
			}
		}
	}
	return forms
}

func (w *filteredWorld) marksOfForm(t *testing.T, form filteredMarkForm, login string) []filteredMarks {
	t.Helper()
	var each []filteredMarks
	of := form.of
	mark := func() {
		each = append(each, filteredMarks{form: form.name, of: of, marks: w.marksOf(t, of, login)})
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
		t.Fatalf("%s completes its count at R %d, want an R from 2 to %d", form.name, 1+completes, filteredRowsBound)
	}
	for _, of.rows = range []int64{int64(completes), 1 + int64(completes)} {
		mark()
	}
	return each
}

const filteredMarkLanes = 4

type filteredLanes struct {
	mu    sync.Mutex
	next  int
	units int
	ended sync.WaitGroup
}

func (l *filteredLanes) take() (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.next == l.units {
		return 0, false
	}
	l.ended.Add(1)
	l.next++
	return l.next - 1, true
}

func (l *filteredLanes) work(open func() *filteredWorld, unit func(lane *filteredWorld, at int)) {
	var lane *filteredWorld
	for at, ok := l.take(); ok; at, ok = l.take() {
		func() {
			defer l.ended.Done()
			if lane == nil {
				lane = open()
			}
			unit(lane, at)
		}()
	}
}

func (w *filteredWorld) inLanes(t *testing.T, name string, units int, unit func(t *testing.T, lane *filteredWorld, at int)) {
	t.Helper()
	lanes := &filteredLanes{units: units}
	var own atomic.Bool
	if !t.Run(name, func(t *testing.T) {
		for n := range filteredMarkLanes {
			t.Run(fmt.Sprintf("lane %d", 1+n), func(t *testing.T) {
				t.Parallel()
				lanes.work(func() *filteredWorld {
					if own.CompareAndSwap(false, true) {
						return w
					}
					return w.beside(t)
				}, func(lane *filteredWorld, at int) { unit(t, lane, at) })
			})
		}
	}) {
		t.FailNow()
	}
}

func (w *filteredWorld) marksInLanes(t *testing.T, forms []filteredMarkForm, login string) []filteredMarks {
	t.Helper()
	marks := make([][]filteredMarks, len(forms))
	w.inLanes(t, "the marks to compare with", len(forms), func(t *testing.T, lane *filteredWorld, at int) {
		marks[at] = lane.marksOfForm(t, forms[at], login)
	})
	return slices.Concat(marks...)
}

func (w *filteredWorld) replayInLanes(t *testing.T, without []filteredMarks, login string) []string {
	t.Helper()
	got := make([]string, len(without))
	w.inLanes(t, "with the added rows", len(without), func(t *testing.T, lane *filteredWorld, at int) {
		got[at] = lane.marksOf(t, without[at].of, login)
	})
	return got
}

type filteredUntouched struct {
	database *store.Store
	searches *atomic.Int64
	forms    []filteredMarkForm
	once     sync.Once
	world    *filteredWorld
	made     bool
	lanes    filteredLanes
	marks    [][]filteredMarks
}

func newFilteredUntouched(t *testing.T, forms []filteredMarkForm) *filteredUntouched {
	t.Helper()
	return &filteredUntouched{database: openFilteredDatabase(t), searches: new(atomic.Int64), forms: forms,
		lanes: filteredLanes{units: len(forms)}, marks: make([][]filteredMarks, len(forms))}
}

func (u *filteredUntouched) lane(t *testing.T) *filteredWorld {
	t.Helper()
	first := false
	u.once.Do(func() {
		u.world = serveFilteredWorld(t, u.database, u.searches)
		u.world.takeAdded(t)
		u.made, first = true, true
	})
	if !u.made {
		t.Fatal("the lane that made the world without the added rows failed, so this lane has none to search")
	}
	if first {
		return u.world
	}
	return u.world.beside(t)
}

func (u *filteredUntouched) help(t *testing.T) {
	t.Helper()
	u.lanes.work(func() *filteredWorld { return u.lane(t) }, func(lane *filteredWorld, at int) {
		u.marks[at] = lane.marksOfForm(t, u.forms[at], filteredAuthor)
	})
}

func (u *filteredUntouched) wait(t *testing.T) []filteredMarks {
	t.Helper()
	u.lanes.ended.Wait()
	if slices.ContainsFunc(u.marks, func(marks []filteredMarks) bool { return marks == nil }) {
		t.Fatal("the lane that read the marks without the added rows failed, so this row has none to compare with")
	}
	return slices.Concat(u.marks...)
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

func (row filteredMarksRow) untouched() bool {
	return row.twin == nil && row.login == filteredAuthor
}

func requireFilteredMarksOfRows(t *testing.T, rows []filteredMarksRow) {
	t.Helper()
	forms := filteredMarkForms()
	var untouched *filteredUntouched
	if slices.ContainsFunc(rows, filteredMarksRow.untouched) {
		untouched = newFilteredUntouched(t, forms)
		t.Run("without the added rows", func(t *testing.T) {
			t.Parallel()
			for n := range filteredMarkLanes {
				t.Run(fmt.Sprintf("lane %d", 1+n), func(t *testing.T) {
					t.Parallel()
					untouched.help(t)
				})
			}
		})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			subject := newFilteredWorld(t)
			row.add(t, subject)
			subject.takeAdded(t)
			var without []filteredMarks
			if row.untouched() {
				untouched.help(t)
				without = untouched.wait(t)
			} else {
				twin := newFilteredWorld(t)
				if row.twin != nil {
					row.twin(t, twin)
				}
				twin.takeAdded(t)
				without = twin.marksInLanes(t, forms, row.login)
			}
			got := subject.replayInLanes(t, without, row.login)
			compared, marked, differed := 0, 0, 0
			for at, want := range without {
				compared++
				if strings.Contains(want.marks, searchkit.SearchCauseFilterBudget) {
					marked++
				}
				if got[at] == want.marks {
					continue
				}
				differed++
				if !row.seen {
					t.Errorf("%s, T %d and R %d, is marked otherwise with the added rows:\n  %s\nwithout\n  %s", want.form, want.of.exact, want.of.rows, got[at], want.marks)
				}
			}
			if marked == 0 || marked == compared {
				t.Errorf("control: %d of %d searches without the added rows are marked %s, want some and not all", marked, compared, searchkit.SearchCauseFilterBudget)
			}
			if row.seen && differed == 0 {
				t.Errorf("rows that %s may read changed the marks of none of %d searches", row.login, compared)
			}
			t.Logf("%d searches compared, %d marked %s without the added rows, %d differ with them", compared, marked, searchkit.SearchCauseFilterBudget, differed)
		})
	}
}

func TestAFilteredSearchsMarksTellNothingOfRowsItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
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

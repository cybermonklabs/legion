//go:build testhooks

package search_test

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const filteredSmall = "FSMALL"

type filteredAdmissionKey struct{}

type filteredAdmissionHook func(ctx context.Context, seen core.MeaningItemSeenForTest) []string

type filteredGate struct {
	arrived chan core.MeaningItemSeenForTest
	holding chan struct{}
	ended   chan struct{}
	proceed chan struct{}
	taken   sync.Once
	open    func()
	end     func()
}

func newFilteredGate(t *testing.T) *filteredGate {
	t.Helper()
	g := &filteredGate{arrived: make(chan core.MeaningItemSeenForTest, 1), holding: make(chan struct{}), ended: make(chan struct{}), proceed: make(chan struct{})}
	g.open = sync.OnceFunc(func() { close(g.proceed) })
	g.end = sync.OnceFunc(func() { close(g.ended) })
	testcleanup.Add(t, g.open)
	return g
}

func (g *filteredGate) hold(ctx context.Context, seen core.MeaningItemSeenForTest) {
	first := false
	g.taken.Do(func() { first = true })
	if !first {
		return
	}
	g.arrived <- seen
	close(g.holding)
	go func() {
		select {
		case <-ctx.Done():
			g.end()
		case <-g.proceed:
		}
	}()
	<-g.proceed
}

func (g *filteredGate) awaitHolding() {
	select {
	case <-g.holding:
	case <-g.proceed:
	}
}

func filteredCleanupHook(gate *filteredGate, injected string) filteredAdmissionHook {
	return func(ctx context.Context, seen core.MeaningItemSeenForTest) []string {
		if core.MeaningItemSeenFilteredForTest(&seen) != searchkit.MeaningFilteredCodeForTest {
			return nil
		}
		if core.MeaningItemSeenRoleForTest(&seen) != searchkit.MeaningConn0ForTest {
			gate.hold(ctx, seen)
			return nil
		}
		gate.awaitHolding()
		if injected != "" {
			return []string{injected}
		}
		return nil
	}
}

// One search admitted to the process's extended-budget place holds it across both kinds until all
// its filtered work has ceased, whether it completes, its caller cancels it or a statement of it
// fails: every search beside it runs no count pass and answers its first-search walks marked
// filter_budget, without waiting for the place, while a search with no dependent slice, or no
// filter, answers as it does with the place free; once the holder's work has ceased, the next
// search takes the place and answers its exact read. Admission is read from the searches' pass
// ends, their records and their answers, each competitor at one helper beside its own connection.
func TestFilteredSearchAdmissionCoversBothKindsAndReleases(t *testing.T) {
	t.Parallel()
	w := newFilteredWorld(t)
	w.served.MeaningQueueHelpers = 1
	w.served.MeaningArmsAcquire = time.Minute
	var passEnds atomic.Int64
	recorded := w.served.MeaningFilteredSeen
	w.served.MeaningFilteredSeen = func(event core.MeaningFilteredEventForTest) {
		if core.MeaningFilteredEventPathForTest(&event) == searchkit.MeaningFilteredPassForTest && !core.MeaningFilteredEventStartedForTest(&event) {
			passEnds.Add(1)
		}
		recorded(event)
	}
	w.served.BeforeMeaningItem = func(ctx context.Context, seen core.MeaningItemSeenForTest) []string {
		if hook, ok := ctx.Value(filteredAdmissionKey{}).(filteredAdmissionHook); ok {
			return hook(ctx, seen)
		}
		return nil
	}
	smallReader := writeFilteredSmall(t, w)
	author := filteredFilters[slices.IndexFunc(filteredFilters, func(filter filteredFilter) bool { return filter.name == "author" })]
	const ample = 1 << 20
	every := func(kind string) filteredSearchOf {
		return filteredSearchOf{kind: kind, filter: author, exact: ample}
	}
	unfiltered := filteredSearchOf{kind: "document", filter: filteredUnfiltered, exact: ample}
	ordinary := w.search(t, unfiltered)
	if ordinary.err != nil || len(ordinary.named) == 0 || len(ordinary.passes) != 0 {
		t.Fatalf("%s with the place free answered %v, %v and ran the passes %v, want rows and no pass", ordinary.what, ordinary.named, ordinary.err, ordinary.passes)
	}
	obtains := func(t *testing.T) {
		t.Helper()
		got := w.search(t, every("document"))
		w.requireAnswer(t, got, w.exactCodeAnswer("document", "", author), "")
		requireFilteredPass(t, got, "document", core.MeaningFilteredCompleteForTest)
	}
	await := func(t *testing.T, running *filteredRunning) filteredRan {
		t.Helper()
		return testwait.Receive(t, "the search that held the place to return", running.answered)
	}
	if !t.Run("held across document and comment slices until it completes", func(t *testing.T) {
		documents, comments := newFilteredGate(t), newFilteredGate(t)
		first := w.prepare(t, every("document+comment"))
		w.launch(context.WithValue(t.Context(), filteredAdmissionKey{}, filteredAdmissionHook(func(ctx context.Context, seen core.MeaningItemSeenForTest) []string {
			switch {
			case core.MeaningItemSeenFilteredForTest(&seen) != searchkit.MeaningFilteredCodeForTest:
			case core.MeaningItemSeenGraphForTest(&seen) == "document":
				documents.hold(ctx, seen)
			case core.MeaningItemSeenGraphForTest(&seen) == "comment":
				comments.hold(ctx, seen)
			}
			return nil
		})), first)
		testwait.Receive(t, "a document slice of the admitted search at its barrier", documents.arrived)
		testwait.Receive(t, "a comment slice of the admitted search at its barrier", comments.arrived)
		requireFilteredRefused(t, w, &passEnds, every("document"), every("comment"),
			filteredSearchOf{kind: "comment", filter: author, project: filteredNear, exact: ample})
		got := w.search(t, unfiltered)
		w.requireAnswer(t, got, ordinary.named, "")
		small := w.search(t, filteredSearchOf{kind: "document", filter: author, project: filteredSmall, exact: ample, reader: &smallReader})
		w.requireAnswer(t, small, w.answer(filteredSmall, w.passing("document", filteredSmall, author)), "")
		if len(small.passes) != 0 {
			t.Errorf("%s, which has no dependent slice, ran the passes %v", small.what, small.passes)
		}
		documents.open()
		requireFilteredRefused(t, w, &passEnds, every("document"))
		comments.open()
		got = w.result(t, first, await(t, first))
		want := slices.Sorted(slices.Values(slices.Concat(w.exactCodeAnswer("document", "", author), w.exactCodeAnswer("comment", "", author))))
		if got.err != nil || got.answer.Degraded != "" || !slices.Equal(slices.Sorted(slices.Values(got.named)), want) {
			t.Errorf("%s answered %v marked %q, %v; want %v unmarked", got.what, got.named, got.answer.Degraded, got.err, want)
		}
		for _, kind := range filteredKinds {
			var ended []string
			for _, step := range got.record.Steps {
				if step.Name == searchkit.SearchStepFilteredPassForTest && step.Path == kind {
					ended = append(ended, step.Outcome)
				}
			}
			if core.Deref(got.record.Degraded) != "" || !slices.Equal(ended, []string{core.MeaningFilteredCompleteForTest.String()}) {
				t.Errorf("%s's record holds degraded %q and the %s passes %v, want no mark and one complete pass", got.what, core.Deref(got.record.Degraded), kind, ended)
			}
		}
		obtains(t)
	}) {
		return
	}
	if !t.Run("after its caller cancels it", func(t *testing.T) {
		gate := newFilteredGate(t)
		running := w.prepare(t, every("document+comment"))
		ctx, cancel := context.WithCancel(context.WithValue(t.Context(), filteredAdmissionKey{}, filteredCleanupHook(gate, "")))
		defer cancel()
		passes := passEnds.Load()
		w.launch(ctx, running)
		testwait.Receive(t, "a code read of the search at its cleanup barrier", gate.arrived)
		testwait.Until(t, "the search's two passes to end", func() (int64, bool) {
			ended := passEnds.Load() - passes
			return ended, ended == 2
		})
		cancel()
		testwait.Receive(t, "the held code read's context to end", gate.ended)
		requireFilteredRefused(t, w, &passEnds, every("document"), every("comment"))
		gate.open()
		if ran := await(t, running); ran.err == nil {
			t.Errorf("the cancelled search answered %d results, want its cancellation", len(ran.answer.Results))
		}
		api.ServerDetachedForTest(w.served).Wait()
		obtains(t)
	}) {
		return
	}
	t.Run("after a statement of it fails", func(t *testing.T) {
		gate := newFilteredGate(t)
		running := w.prepare(t, every("document+comment"))
		w.launch(context.WithValue(t.Context(), filteredAdmissionKey{}, filteredCleanupHook(gate, "select 1/0")), running)
		testwait.Receive(t, "a code read of the search at its cleanup barrier", gate.arrived)
		testwait.Receive(t, "the held code read's context to end", gate.ended)
		requireFilteredRefused(t, w, &passEnds, every("document"), every("comment"))
		gate.open()
		if ran := await(t, running); ran.err == nil {
			t.Errorf("the failed search answered %d results, want its error", len(ran.answer.Results))
		}
		api.ServerDetachedForTest(w.served).Wait()
		obtains(t)
	})
}

func requireFilteredRefused(t *testing.T, w *filteredWorld, passEnds *atomic.Int64, ofs ...filteredSearchOf) {
	t.Helper()
	before, passes := searchDegradedCounts(t, w.registry), passEnds.Load()
	running := make([]*filteredRunning, len(ofs))
	for at, of := range ofs {
		running[at] = w.prepare(t, of)
		w.launch(t.Context(), running[at])
	}
	ran := make([]filteredRan, len(ofs))
	for at := range running {
		ran[at] = testwait.Receive(t, "a competing search's answer", running[at].answered)
	}
	if ended := passEnds.Load() - passes; ended != 0 {
		t.Errorf("%d count passes ended while %d searches ran beside the search that holds the place, want none", ended, len(ofs))
	}
	for at, of := range ofs {
		got := w.result(t, running[at], ran[at])
		if got.err != nil {
			t.Errorf("%s beside the holder failed: %v", got.what, got.err)
			continue
		}
		if want := w.walkAnswer(of.kind, of.project, of.filter); !slices.Equal(got.named, want) {
			t.Errorf("%s beside the holder answered\n  %v\nwant its first-search walks'\n  %v", got.what, got.named, want)
		}
		passed := slices.ContainsFunc(got.record.Steps, func(step searchkit.SearchStep) bool { return step.Name == searchkit.SearchStepFilteredPassForTest })
		if got.answer.Degraded != contracts.SearchDegradedMeaningPartial || core.Deref(got.record.Degraded) != contracts.SearchDegradedMeaningPartial ||
			core.Deref(got.record.DegradedCause) != searchkit.SearchCauseFilterBudget || passed {
			t.Errorf("%s beside the holder answered degraded %q, its record %q with cause %q and a filtered_pass step %t; want meaning_partial, filter_budget and none",
				got.what, got.answer.Degraded, core.Deref(got.record.Degraded), core.Deref(got.record.DegradedCause), passed)
		}
	}
	requireSearchDegradedCountChange(t, w.registry, before, contracts.SearchDegradedMeaningPartial, searchkit.SearchCauseFilterBudget, int64(len(ofs)))
}

func writeFilteredSmall(t *testing.T, w *filteredWorld) model.Viewer {
	t.Helper()
	apitest.CreateInteractionIssue(t, w.handler, filteredSmall, "Filtered triage thread of "+filteredSmall, "")
	backlog := apitest.CreateSearchIssue(t, w.handler, filteredSmall, "Filtered backlog thread of "+filteredSmall, "")
	apitest.SetIssueStatus(t, w.handler, backlog, filteredStatus)
	const hamming, similarity = 1, 900
	apitest.SearchComment(t, w.handler, backlog, filteredAuthor, filteredCommentText(hamming, similarity))
	filteredUpload(t, w.handler, backlog, filteredAuthor, filteredDocumentName(filteredSmall, hamming, similarity), filteredDocumentText(hamming, similarity))
	w.settle(t)
	apitest.DrainSearchItems(t, t.Context(), w.database)
	w.readRows(t)
	return model.Viewer{Person: filteredAuthor, Open: true, AnyPrivate: true, Sees: []string{filteredSmall}}
}

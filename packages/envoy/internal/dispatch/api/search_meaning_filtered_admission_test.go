package api

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// filteredSmall is a project whose document and comment slices hold one passing row each, at the
// exact-read bound the fixture's server reads every slice of more than one copy above, so a
// filtered search of it has no dependent slice and asks for no place.
const filteredSmall = "FSMALL"

// filteredAdmissionKey carries, on a search's context, the hook its meaning items run
// (filteredAdmissionHook): the admission test's server runs every search's items through the one
// hook of the server, which holds only the items of a search whose context carries one.
type filteredAdmissionKey struct{}

type filteredAdmissionHook func(ctx context.Context, seen meaningItemSeen) []string

// filteredGate holds the first item it is given until it is opened, whatever the item's context
// does meanwhile: arrived answers the item once it is held, holding closes then, and ended closes
// once the held item's context ends.
type filteredGate struct {
	arrived chan meaningItemSeen
	holding chan struct{}
	ended   chan struct{}
	proceed chan struct{}
	taken   sync.Once
	open    func()
	end     func()
}

func newFilteredGate(t *testing.T) *filteredGate {
	t.Helper()
	g := &filteredGate{arrived: make(chan meaningItemSeen, 1), holding: make(chan struct{}), ended: make(chan struct{}), proceed: make(chan struct{})}
	g.open = sync.OnceFunc(func() { close(g.proceed) })
	g.end = sync.OnceFunc(func() { close(g.ended) })
	testcleanup.Add(t, g.open)
	return g
}

func (g *filteredGate) hold(ctx context.Context, seen meaningItemSeen) {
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

// awaitHolding waits until the gate holds an item, or is opened.
func (g *filteredGate) awaitHolding() {
	select {
	case <-g.holding:
	case <-g.proceed:
	}
}

// filteredCleanupHook holds the first code read a helper of its search takes at gate, and holds
// each code read its own connection takes until then, so the held item is a helper's and the search
// itself ends on its own connection: with injected, where not "", that statement queued in the
// batch of each code read the search's own connection runs.
func filteredCleanupHook(gate *filteredGate, injected string) filteredAdmissionHook {
	return func(ctx context.Context, seen meaningItemSeen) []string {
		if seen.filtered != meaningFilteredCode {
			return nil
		}
		if seen.role != meaningConn0 {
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
	w.served.meaningQueueHelpers = 1
	w.served.meaningArmsAcquire = time.Minute
	var passEnds atomic.Int64
	recorded := w.served.meaningFilteredSeen
	w.served.meaningFilteredSeen = func(event meaningFilteredEvent) {
		if event.path == meaningFilteredPass && !event.started {
			passEnds.Add(1)
		}
		recorded(event)
	}
	w.served.beforeMeaningItem = func(ctx context.Context, seen meaningItemSeen) []string {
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
		requireFilteredPass(t, got, "document", meaningFilteredComplete)
	}
	await := func(t *testing.T, running *filteredRunning) filteredRan {
		t.Helper()
		return testwait.Receive(t, "the search that held the place to return", running.answered)
	}
	// A phase runs only where the one before it passed: after a failed one the place may still be
	// held, and the next phase's search, refused it, would wait for a code read it never takes.
	if !t.Run("held across document and comment slices until it completes", func(t *testing.T) {
		documents, comments := newFilteredGate(t), newFilteredGate(t)
		first := w.prepare(t, every("document+comment"))
		w.launch(context.WithValue(t.Context(), filteredAdmissionKey{}, filteredAdmissionHook(func(ctx context.Context, seen meaningItemSeen) []string {
			switch {
			case seen.filtered != meaningFilteredCode:
			case seen.graph == "document":
				documents.hold(ctx, seen)
			case seen.graph == "comment":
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
				if step.Name == searchStepFilteredPass && step.Path == kind {
					ended = append(ended, step.Outcome)
				}
			}
			if deref(got.record.Degraded) != "" || !slices.Equal(ended, []string{meaningFilteredComplete.String()}) {
				t.Errorf("%s's record holds degraded %q and the %s passes %v, want no mark and one complete pass", got.what, deref(got.record.Degraded), kind, ended)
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
		w.served.detached.Wait()
		obtains(t)
	}) {
		return
	}
	t.Run("after a statement of it fails", func(t *testing.T) {
		gate := newFilteredGate(t)
		running := w.prepare(t, every("document+comment"))
		w.launch(context.WithValue(t.Context(), filteredAdmissionKey{}, filteredCleanupHook(gate, "select 1/0")), running)
		testwait.Receive(t, "a code read of the search at its cleanup barrier", gate.arrived)
		// The helper's context ends once the search's failed connection has stopped its queue,
		// which then waits for the held code read alone.
		testwait.Receive(t, "the held code read's context to end", gate.ended)
		requireFilteredRefused(t, w, &passEnds, every("document"), every("comment"))
		gate.open()
		if ran := await(t, running); ran.err == nil {
			t.Errorf("the failed search answered %d results, want its error", len(ran.answer.Results))
		}
		w.served.detached.Wait()
		obtains(t)
	})
}

// requireFilteredRefused runs ofs at once beside a search that holds the place and fails t unless
// each answers, without waiting for the holder, its first-search walk's rows marked meaning_partial
// with cause filter_budget in its answer and its record, with no filtered_pass step, while no count
// pass ends, and unless the degraded counter rises once for each.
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
		passed := slices.ContainsFunc(got.record.Steps, func(step searchStep) bool { return step.Name == searchStepFilteredPass })
		if got.answer.Degraded != contracts.SearchDegradedMeaningPartial || deref(got.record.Degraded) != contracts.SearchDegradedMeaningPartial ||
			deref(got.record.DegradedCause) != searchCauseFilterBudget || passed {
			t.Errorf("%s beside the holder answered degraded %q, its record %q with cause %q and a filtered_pass step %t; want meaning_partial, filter_budget and none",
				got.what, got.answer.Degraded, deref(got.record.Degraded), deref(got.record.DegradedCause), passed)
		}
	}
	requireSearchDegradedCountChange(t, w.registry, before, contracts.SearchDegradedMeaningPartial, searchCauseFilterBudget, int64(len(ofs)))
}

// writeFilteredSmall writes FSMALL's passing comment and document, on its backlog issue, and answers
// a reader of FSMALL alone. search_items takes them as the worker would.
func writeFilteredSmall(t *testing.T, w *filteredWorld) model.Viewer {
	t.Helper()
	createInteractionIssue(t, w.handler, filteredSmall, "Filtered triage thread of "+filteredSmall, "")
	backlog := createSearchIssue(t, w.handler, filteredSmall, "Filtered backlog thread of "+filteredSmall, "")
	setIssueStatus(t, w.handler, backlog, filteredStatus)
	const hamming, similarity = 1, 900
	searchComment(t, w.handler, backlog, filteredAuthor, filteredCommentText(hamming, similarity))
	filteredUpload(t, w.handler, backlog, filteredAuthor, filteredDocumentName(filteredSmall, hamming, similarity), filteredDocumentText(hamming, similarity))
	w.settle(t)
	drainSearchItems(t, t.Context(), w.database)
	w.readRows(t)
	return model.Viewer{Person: filteredAuthor, Open: true, AnyPrivate: true, Sees: []string{filteredSmall}}
}

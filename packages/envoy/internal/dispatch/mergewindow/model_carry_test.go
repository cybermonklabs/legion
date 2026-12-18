package mergewindow_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/modelreplay"
)

// carryScenarioFile is the Quint file the carry replay runs, from the repository root as modelreplay.RunOptions
// takes it.
const carryScenarioFile = "packages/envoy/internal/dispatch/mergewindow/testdata/carry_scenarios.qnt"

// carrySampled is the sampled run of every step the carry replay drives (carrySample): the seed of the model's
// simulate stage, eight runs of 12 steps.
var carrySampled = modelreplay.RunOptions{
	Main: carryScenarioFile, Module: "carrySample", Seed: "6540", Traces: 8, Samples: 8, Steps: 12,
}

// carryScenario is one scripted module of testdata/carry_scenarios.qnt: its steps, and the steps it exists to reach,
// each of which the replay must drive and compare.
type carryScenario struct {
	module  string
	steps   int
	reaches []carryReach
}

// carryReach is a step a scripted run must reach: what it is, and whether the step from prev to next is it.
type carryReach struct {
	what    string
	reached func(prev, next carryState) bool
}

// judged is whether next is a pass of the evaluator that posts #n's verdict at head, and n's readiness there.
func judged(next carryState, n, head int) (carryReadied, bool) {
	if next.taken.kind != "evaluate" {
		return carryReadied{}, false
	}
	for _, p := range next.posts {
		if _, ok := p.members[n]; ok && p.head == head {
			return next.shown.prs[n], true
		}
	}
	return carryReadied{}, false
}

var carryScenarios = []carryScenario{
	{"cleanMergeCarriesApproval", 6, []carryReach{
		{"a pass leaves #2 Not judged at head 6 on its checks, read only at head 2, with its approval at head 2 carried", func(_, next carryState) bool {
			r, ok := judged(next, 2, 6)
			return ok && !r.ready && r.unread == "checks" && slices.Equal(r.carried, []int{2})
		}},
		{"a pass judges #2 not ready at head 6 while its required check runs there", func(_, next carryState) bool {
			r, ok := judged(next, 2, 6)
			return ok && !r.ready && r.unread == "" && slices.Equal(r.carried, []int{2}) && next.recorded.prs[2].checkResults[modelRequired] == modelRunning
		}},
		{"a pass judges #2 ready at head 6 on its approval at head 2, carried across a forward merge of the base that resolved no conflict", func(_, next carryState) bool {
			r, ok := judged(next, 2, 6)
			return ok && r.ready && r.basis == "carried" && slices.Equal(r.carried, []int{2})
		}},
	}},
	{"resolvingMergeCarriesApproval", 6, []carryReach{
		{"a pass judges #2 ready at head 6 on its approval at head 2 carried across a conflict-resolving base merge, with checks passed and no resolution review", func(_, next carryState) bool {
			r, ok := judged(next, 2, 6)
			return ok && r.ready && r.basis == "carried" && slices.Equal(r.carried, []int{2}) &&
				slices.Equal(r.resolved, []int{2}) && slices.Equal(next.recorded.prs[2].approvals, []int{2}) &&
				next.recorded.prs[2].checkResults[modelRequired] == modelPassed
		}},
		{"a pass judges #2 ready at head 6 on a new approval there", func(_, next carryState) bool {
			r, ok := judged(next, 2, 6)
			return ok && r.ready && r.basis == "head"
		}},
	}},
	{"resolvingMergeChecksMustBeCurrent", 6, []carryReach{
		{"a pass leaves #2 unread at head 6 on its checks read only at head 2, despite its approval carrying across a resolving base merge", func(_, next carryState) bool {
			r, ok := judged(next, 2, 6)
			return ok && !r.ready && r.unread == "checks" && slices.Equal(r.carried, []int{2}) && slices.Equal(r.resolved, []int{2}) &&
				next.recorded.prs[2].checksHead == 2
		}},
		{"a pass judges #2 not ready at head 6 while its required check runs there", func(_, next carryState) bool {
			r, ok := judged(next, 2, 6)
			return ok && !r.ready && r.unread == "" && slices.Equal(r.resolved, []int{2}) &&
				next.recorded.prs[2].checkResults[modelRequired] == modelRunning
		}},
		{"a pass judges #2 ready at head 6 on its earlier approval after required checks pass there", func(_, next carryState) bool {
			r, ok := judged(next, 2, 6)
			return ok && r.ready && r.basis == "carried" && slices.Equal(r.resolved, []int{2})
		}},
	}},
	{"cleanMergeKeepsResolvedCarry", 7, []carryReach{
		{"a pass judges #2 ready at the start's resolving head 6 and holds #4 by it", func(_, next carryState) bool {
			r, ok := judged(next, 2, 6)
			if !ok || !r.ready || r.basis != "carried" || !slices.Equal(r.resolved, []int{2}) {
				return false
			}
			for _, p := range next.posts {
				if m, ok := p.members[4]; ok && slices.Contains(m.holders, 2) {
					return true
				}
			}
			return false
		}},
		{"a pass carries #2's approval at head 2 to head 7 through both resolving and clean base merges", func(_, next carryState) bool {
			r, ok := judged(next, 2, 7)
			p := next.recorded.prs[2]
			return ok && r.ready && r.basis == "carried" && slices.Equal(r.resolved, []int{2}) &&
				slices.Equal(p.carriedFrom, []int{2, 6}) && p.checkResults[modelRequired] == modelPassed
		}},
		{"a pass judges #2 ready at head 7 on a new approval there", func(_, next carryState) bool {
			r, ok := judged(next, 2, 7)
			return ok && r.ready && r.basis == "head"
		}},
	}},
	{"dismissalClearsCarry", 8, []carryReach{
		{"a pass judges #2 ready at head 6 on its carried approval", func(_, next carryState) bool {
			r, ok := judged(next, 2, 6)
			return ok && r.ready && r.basis == "carried"
		}},
		{"a pass after the dismissal of #2's approval, with #2 out of the window", func(prev, next carryState) bool {
			if next.taken.kind != "evaluate" || prev.taken.kind != "dismiss" {
				return false
			}
			for _, p := range next.posts {
				if _, ok := p.members[2]; ok {
					return false
				}
			}
			return len(next.recorded.prs[2].carriedFrom) == 0
		}},
		{"a pass judges #2 ready at head 6 on a new approval there alone, nothing carried", func(_, next carryState) bool {
			r, ok := judged(next, 2, 6)
			return ok && r.ready && r.basis == "head" && len(r.carried) == 0 && next.recorded.prs[2].approvals[0] == 6
		}},
	}},
	{"resolvingMergeMakerReviewDoesNotBlockCarry", 6, []carryReach{
		{"a pass judges #2 ready on its approval at head 2 before any resolving merge or maker review", func(_, next carryState) bool {
			r, ok := judged(next, 2, 2)
			return ok && r.ready && r.basis == "head" && slices.Equal(next.recorded.prs[2].approvals, []int{2}) &&
				len(next.recorded.prs[2].resolvedFrom) == 0 && len(next.makers[2]) == 0
		}},
		{"a pass judges #2 ready at head 6 after the merge's maker reviewed it", func(_, next carryState) bool {
			r, ok := judged(next, 2, 6)
			return ok && r.ready && r.basis == "head" && slices.Equal(r.resolved, []int{2}) &&
				slices.Equal(next.recorded.prs[2].approvals, []int{2, 6}) && slices.Equal(next.makers[2], []int{6})
		}},
	}},
	{"ownCommitDoesNotCarry", 6, []carryReach{
		{"a pass refuses #2 at head 6 after an own commit despite passing current-head checks", func(_, next carryState) bool {
			r, ok := judged(next, 2, 6)
			p := next.recorded.prs[2]
			return ok && !r.ready && r.unread == "" && len(r.carried) == 0 && len(p.carriedFrom) == 0 &&
				slices.Equal(p.approvals, []int{2}) && p.checksHead == 6 && p.checkResults[modelRequired] == modelPassed
		}},
		{"a new approval at the own commit makes #2 ready", func(_, next carryState) bool {
			r, ok := judged(next, 2, 6)
			return ok && r.ready && r.basis == "head" && len(r.carried) == 0
		}},
	}},
	{"ownEditInCleanMergeDoesNotCarry", 6, []carryReach{
		{"a pass refuses #2 at head 6 after an own edit in an otherwise clean two-parent merge", func(_, next carryState) bool {
			r, ok := judged(next, 2, 6)
			p := next.recorded.prs[2]
			return ok && !r.ready && r.unread == "" && len(r.carried) == 0 && len(p.carriedFrom) == 0 &&
				slices.Equal(p.approvals, []int{2}) && p.checksHead == 6 && p.checkResults[modelRequired] == modelPassed
		}},
		{"a new approval at the edited merge makes #2 ready", func(_, next carryState) bool {
			r, ok := judged(next, 2, 6)
			return ok && r.ready && r.basis == "head" && len(r.carried) == 0
		}},
	}},
}

// TestWindowCarryAgreesWithTheModel binds the evaluator's approval carry (Evaluator.carry's source and suffix proofs,
// over the real forward-merge worker, and Ready) to the merge-window model's rule: an approval carries across
// base merges, including conflict resolutions, without a resolution read, and never across an own commit or an own
// edit in an otherwise clean merge (merge_window.qnt, push, carriedFrom, readiness). It drives the merge window
// in the harness (mergewindowtest.Harness, on a test database) through the model's steps (testdata/carry_actions.qnt):
// an approval, a dismissal
// and a checks settlement as GitHub's events, delivered or lost; a push of a head; an entry to the merge queue; the
// reconcile; and the evaluator. Each head a trace creates is a real commit of the origin, built from the step that
// creates it (carryDriver.build): a forward merge of the base that resolved no conflict, a forward merge that
// resolved one, a new head that merges nothing, or a clean two-parent merge with an own edit. Each merge's author
// and committer are one linked account (carryMaker). The makerReview step approves as that account; other approvals
// use fresh reviewers. The evaluator asks the real conflict worker about forward merges (conflicts.NewHandler over the
// origin), and a stand-in answers its conflict questions from the model's conflict facts, which no commit of a trace
// realizes (carryDriver.worker).
//
// After each step it compares GitHub's merge queue, the dequeue calls the fake GitHub took, Dispatch's records (each
// pull request's head, queue place, approved commits and checks) and the check run at each head with the model's
// state, as the sequence replay does, and above all each pull request's readiness: at each head the model posts at,
// the line of each pull request in the window's check run says it ready on the basis the model gives, the approval
// at its head, an approval the model carries, or its queue place; not ready; or unread on the fact the model names
// (carryDriver.compareReadiness). The readiness is the evaluator's own, read from the check run it posted, and the
// model's is its own too, recorded beside its state (carry_actions.qnt, shown). Where the model owes no evaluation,
// one more pass of the evaluator must post nothing. The traces are the scripted runs of testdata/carry_scenarios.qnt
// and a seeded sample of every step the replay drives, one after another, each in a harness of its own over one
// origin, to which only the running trace pushes. It fails, never skips, without the pinned Quint or Postgres, and
// fails a run that never reaches clean and conflict-resolving carry, own-commit and edited-merge refusals, or unread
// older-head checks (carryCount.require and each scenario's reaches).
//
// Out of its scope, refused where a trace reaches it (carryScoped): a conflict with the base, a queue cap, a read
// age, a repository never read, a moved base, an unread fact and a stack. A lost push and a lost entry are no steps
// of its vocabulary (carry_actions.qnt). The replay compares raw standing review identities and commits.
func TestWindowCarryAgreesWithTheModel(t *testing.T) {
	t.Parallel()
	quint := modelreplay.Quint(t)
	requireDatabase(t)
	origin := mergewindowtest.NewOrigin(t)
	graph := newCarryGraph(t, origin)
	count := newCarryCount()
	for _, s := range carryScenarios {
		t.Run(s.module, func(t *testing.T) {
			trace := scriptedTrace(t, quint, carryScenarioFile, s.module, s.steps)
			reached := make([]bool, len(s.reaches))
			replayCarry(t, origin, graph, trace, count, func(prev, next carryState) {
				for k, r := range s.reaches {
					reached[k] = reached[k] || r.reached(prev, next)
				}
			}, s.reaches)
			for k, r := range s.reaches {
				if !reached[k] {
					t.Errorf("the scripted run %s drove no step where %s", s.module, r.what)
				}
			}
		})
	}
	t.Logf("Quint replay main=%s, module=%s, seed=%s, traces=%d, samples=%d, steps=%d",
		carrySampled.Main, carrySampled.Module, carrySampled.Seed, carrySampled.Traces, carrySampled.Samples, carrySampled.Steps)
	for _, trace := range sampledTraces(t, quint, carrySampled) {
		t.Run(trace.Name, func(t *testing.T) {
			replayCarry(t, origin, graph, trace, count, nil, nil)
		})
	}
	count.require(t)
}

// replayCarry drives the window through trace from its start, in a harness over origin, and compares after each step
// (carryDriver.compare). It stops at the first step with a difference. seen, when set, is given each step compared
// with no difference. reaches are the scripted run's: each disagreement of a step names, as its fact reach, the
// 1-based place of each reach that step is, read from the model's states alone.
func replayCarry(t *testing.T, origin *mergewindowtest.Origin, graph *carryGraph, trace modelreplay.Trace, count *carryCount, seen func(prev, next carryState), reaches []carryReach) {
	t.Helper()
	vars := carryVarsOf(t, trace)
	states := make([]carryState, len(trace.States))
	for i, s := range trace.States {
		state, err := decodeCarryState(s, vars)
		if err != nil {
			t.Fatalf("%s state %d (%s): read the model's state: %v", trace.Name, s.Index, s.Action, err)
		}
		states[i] = state
	}
	if len(states) == 0 || states[0].taken.kind != "init" {
		t.Fatalf("%s does not start at the model's init", trace.Name)
	}
	d := newCarryDriver(t, origin, graph, states[0], count)
	at := 0
	modelreplay.Replay(t, trace, func(modelreplay.State) error {
		next := states[at]
		var prev carryState
		if at > 0 {
			prev = states[at-1]
			d.answer(next.recorded.conflicts)
			if err := d.step(next.taken); err != nil {
				return err
			}
			count.taken(next.taken)
		}
		if err := d.compare(prev, next, count); err != nil {
			var places []int
			for k, r := range reaches {
				if r.reached(prev, next) {
					places = append(places, k+1)
				}
			}
			for _, difference := range modelreplay.Disagreements(err) {
				tagReached(difference, places)
			}
			return err
		}
		if at > 0 && seen != nil {
			seen(prev, next)
		}
		count.states++
		at++
		return nil
	})
	t.Logf("%s: completed all %d states (%d steps), including every queue, record, verdict and readiness assertion", trace.Name, at, at-1)
}

// carryTaken is one step the carry replay drives: the taken record of testdata/carry_actions.qnt. kind names the
// model's action, n the pull request it takes, failed a checks result, delivered whether GitHub's event reaches
// Dispatch, and forward, resolved and head a push's arguments.
type carryTaken struct {
	kind                                 string
	n, head                              int
	failed, delivered, forward, resolved bool
}

var carryTakenFields = []string{"kind", "n", "failed", "delivered", "forward", "resolved", "head"}

// carryReadied is a pull request's readiness as the model gives it (carry_actions.qnt, Readied): ready or not, the
// fact it is unread on, the basis it is ready on (queued, head or carried), the approvals that carry, and the subset
// whose carry crosses a conflict resolution.
type carryReadied struct {
	ready             bool
	unread, basis     string
	carried, resolved []int
}

var carryReadiedFields = []string{"ready", "unread", "basis", "carried", "resolved"}

// carryShown is the facts a state's posts were judged on, and each pull request's readiness on them.
type carryShown struct {
	facts modelFacts
	prs   map[int]carryReadied
}

// carryReview is one raw standing review, before eligibility: its reviewer and model commit.
type carryReview struct {
	reviewer string
	commit   int
}

// carryState is what the replay reads of one state of the model: GitHub's facts, Dispatch's records, the verdicts
// posted, whether an evaluation is owed (pending), the step that led to it, and the readiness of its posts.
type carryState struct {
	facts, recorded modelFacts
	posts           []modelPost
	owed            bool
	taken           carryTaken
	shown           carryShown
	makers          map[int][]int
}

// carryVars names a trace's model state, step, shown readiness and separately recorded maker reviews.
type carryVars struct{ state, taken, shown, makers string }

func carryVarsOf(t *testing.T, trace modelreplay.Trace) carryVars {
	t.Helper()
	var v carryVars
	for _, name := range trace.Vars {
		switch {
		case strings.HasSuffix(name, "::state"):
			if v.state != "" {
				t.Fatalf("%s has two model states, %s and %s", trace.Name, v.state, name)
			}
			v.state = name
		case name == "taken" || strings.HasSuffix(name, "::taken"):
			v.taken = name
		case name == "shown" || strings.HasSuffix(name, "::shown"):
			v.shown = name
		case name == "makers" || strings.HasSuffix(name, "::makers"):
			v.makers = name
		}
	}
	if v.state == "" || v.taken == "" || v.shown == "" || v.makers == "" {
		t.Fatalf("%s lacks the model state, the step taken, the readiness shown or the raw maker reviews among its variables %v", trace.Name, trace.Vars)
	}
	return v
}

// decodeCarryState reads one state of a trace with modelDecoder. A state outside the replay's scope (carryScoped)
// is one it cannot drive.
func decodeCarryState(s modelreplay.State, vars carryVars) (carryState, error) {
	d := &modelDecoder{}
	state, ok := s.Vars[vars.state].(modelreplay.Record)
	if !ok {
		return carryState{}, fmt.Errorf("the model's state is %T, not a record", s.Vars[vars.state])
	}
	out := carryState{
		facts: d.facts(state["facts"], "state.facts"), recorded: d.facts(state["recorded"], "state.recorded"),
		posts: d.posts(state), owed: len(d.ints(state["pending"], "state.pending")) > 0,
	}
	r := d.record(s.Vars[vars.taken], "taken", carryTakenFields)
	out.taken = carryTaken{
		kind: d.text(r["kind"], "taken.kind"), n: d.integer(r["n"], "taken.n"), failed: d.flag(r["failed"], "taken.failed"),
		delivered: d.flag(r["delivered"], "taken.delivered"), forward: d.flag(r["forward"], "taken.forward"),
		resolved: d.flag(r["resolved"], "taken.resolved"), head: d.integer(r["head"], "taken.head"),
	}
	shown := d.record(s.Vars[vars.shown], "shown", []string{"facts", "prs"})
	out.shown = carryShown{facts: d.facts(shown["facts"], "shown.facts"), prs: map[int]carryReadied{}}
	for _, e := range d.entries(shown["prs"], "shown.prs") {
		n := d.integer(e.Key, "a key of shown.prs")
		path := "shown.prs[" + strconv.Itoa(n) + "]"
		p := d.record(e.Value, path, carryReadiedFields)
		out.shown.prs[n] = carryReadied{
			ready: d.flag(p["ready"], path+".ready"), unread: d.text(p["unread"], path+".unread"), basis: d.text(p["basis"], path+".basis"),
			carried: d.ints(p["carried"], path+".carried"), resolved: d.ints(p["resolved"], path+".resolved"),
		}
	}
	makers := d.record(s.Vars[vars.makers], "makers", []string{"facts", "recorded"})
	out.makers = map[int][]int{}
	for _, e := range d.entries(makers["recorded"], "makers.recorded") {
		n := d.integer(e.Key, "a key of makers.recorded")
		out.makers[n] = d.ints(e.Value, "makers.recorded["+strconv.Itoa(n)+"]")
	}
	if d.err != nil {
		return out, d.err
	}
	for _, source := range []struct {
		name  string
		facts modelFacts
	}{{"GitHub's facts", out.facts}, {"Dispatch's records", out.recorded}, {"the facts shown", out.shown.facts}} {
		if err := carryScoped(source.facts); err != nil {
			return out, fmt.Errorf("%s: %w", source.name, err)
		}
	}
	for _, p := range out.posts {
		if err := carryScoped(p.facts); err != nil {
			return out, fmt.Errorf("head %d's post: %w", p.head, err)
		}
	}
	return out, nil
}

// carryScoped is an error where f holds a fact outside the carry replay's scope: a queue cap, a read age or a
// repository never read (readAndUncapped), a base other than the one the replay starts at, a conflict answer
// unread, and a pull request that is not open, is a draft, conflicts with the base, is in a stack, lands elsewhere
// than the default branch or holds an unread fact. No step of carry_actions.qnt makes one.
func carryScoped(f modelFacts) error {
	if err := readAndUncapped(f); err != nil {
		return err
	}
	if f.base != 0 || len(f.unreadConflicts) > 0 {
		return fmt.Errorf("the facts are at base %d with conflict answers unread at %v, which this replay drives no step of", f.base, f.unreadConflicts)
	}
	for _, n := range sortedKeys(f.prs) {
		p := f.prs[n]
		if p.status != "open" || p.draft || p.baseConflict || p.stack != 0 || !p.stackKnown || p.baseRef != modelTrunk || len(p.unread) > 0 {
			return fmt.Errorf("#%d is %s, draft %t, conflicting with the base %t, in stack %d (read %t) onto %s, with %v unread, which this replay drives no step of",
				n, p.status, p.draft, p.baseConflict, p.stack, p.stackKnown, p.baseRef, p.unread)
		}
	}
	return nil
}

// carryGraph is the commits every trace of the replay shares, built once on the replay's origin before any harness
// starts, and the clone each commit of the replay is built in. fork is the origin's main, from which every pull
// request starts; apart edits q5 and conflicting edits s5, each on fork; main, the base every trace's window is at
// (the model's base 0), merges the two, so the base holds each. Each pull request's start head edits s5 as only it
// does: a merge of apart into a head that took no edit of q5 resolves no conflict, and a merge of conflicting into a
// head that took no edit of s5 from the base resolves one. elsewhere is each commit the replay built for a model
// commit no pull request's history holds, an approval of an older head that GitHub keeps (merge_window.qnt,
// initialPR: #1's and #4's approvals of commit 5).
type carryGraph struct {
	origin                         *mergewindowtest.Origin
	work                           string
	fork, apart, conflicting, main string
	heads                          map[int]string
	elsewhere                      map[int]string
}

func newCarryGraph(t *testing.T, o *mergewindowtest.Origin) *carryGraph {
	t.Helper()
	work := o.Clone(t)
	g := &carryGraph{origin: o, work: work, fork: o.SHA("main"), heads: map[int]string{}, elsewhere: map[int]string{}}
	g.apart = o.Commit(t, work, g.fork, "main edits q5, which no pull request edits", map[string]string{"q.txt": body("q", map[int]string{5: "q5 base"})})
	g.conflicting = o.Commit(t, work, g.fork, "main edits s5, which every pull request edits", map[string]string{"s.txt": body("s", map[int]string{5: "s5 base"})})
	g.main = mergeOn(t, o, work, g.conflicting, g.apart, "main takes both edits")
	for n := 1; n <= 4; n++ {
		g.heads[n] = o.Commit(t, work, g.fork, fmt.Sprintf("#%d edits s5", n), map[string]string{"s.txt": body("s", map[int]string{5: fmt.Sprintf("s5 #%d", n)})})
	}
	return g
}

// elsewhereCommit is the commit the replay gives model commit c that no pull request's history holds.
func (g *carryGraph) elsewhereCommit(t *testing.T, c int) string {
	t.Helper()
	if sha, ok := g.elsewhere[c]; ok {
		return sha
	}
	sha := g.origin.Commit(t, g.work, g.fork, fmt.Sprintf("model commit %d, which no pull request's history holds", c),
		map[string]string{fmt.Sprintf("elsewhere-%d.txt", c): fmt.Sprintf("commit %d\n", c)})
	g.elsewhere[c] = sha
	return sha
}

// carryMaker is the account used by makerReview; approveAt supplies fresh independent reviewers.
const carryMaker = "merge-maker"

// carryDriver runs the merge window end to end in the harness for one trace, as windowDriver does, over real commits:
// commits is the commit of each model commit the trace names, labels its inverse, and relation the model's conflict
// answers the stand-in worker gives (worker), each under mu, which the worker's server reads.
type carryDriver struct {
	*windowDriver
	graph                      *carryGraph
	mu                         sync.Mutex
	commits                    map[int]string
	labels                     map[string]int
	relation                   map[[2]int]bool
	reviewFacts, reviewRecords map[int][]carryReview
}

// newCarryDriver starts the window in a new harness over origin at start, the model's state before a trace's first
// step: main at graph.main; each pull request's head built (startable), opened with its issue's rank, its checks
// settled and its approvals given; a reconcile; and a pass, which posts the verdicts the model's start posts.
func newCarryDriver(t *testing.T, origin *mergewindowtest.Origin, graph *carryGraph, start carryState, count *carryCount) *carryDriver {
	t.Helper()
	if err := carryStartable(start); err != nil {
		t.Fatalf("the replay cannot start the window where the trace starts: %v", err)
	}
	h := mergewindowtest.NewHarnessOn(t, storetest.Open(t), origin)
	if start.facts.windowRequired {
		h.SetRequiredChecksForRead(modelRequired, mergewindow.CheckRunName)
	}
	d := &carryDriver{
		windowDriver: &windowDriver{t: t, h: h, base: graph.main, issues: map[string]string{}, numbers: map[string]int{}, heads: map[int]int{}, ranks: map[int]modelRank{}},
		graph:        graph, commits: map[int]string{}, labels: map[string]int{},
		reviewFacts: map[int][]carryReview{}, reviewRecords: map[int][]carryReview{},
	}
	d.answer(start.recorded.conflicts)
	h.Evaluator.Worker = d.worker(origin)
	h.PushMain(graph.fork, graph.main)
	for n := 1; n <= 4; n++ {
		d.name(n, graph.heads[n])
	}
	for _, n := range sortedKeys(start.facts.prs) {
		p := start.facts.prs[n]
		if p.head != n {
			d.name(p.head, d.merge(n, graph.heads[n], len(p.resolvedFrom) > 0))
			if len(p.resolvedFrom) > 0 {
				count.startResolved++
			}
		}
	}
	for _, n := range sortedKeys(start.facts.prs) {
		for _, c := range start.facts.prs[n].approvals {
			if _, ok := d.commit(c); !ok {
				d.name(c, graph.elsewhereCommit(t, c))
			}
		}
	}
	for _, n := range sortedKeys(start.facts.prs) {
		p := start.facts.prs[n]
		d.heads[n], d.ranks[n] = p.head, p.rank
		issue := ""
		if p.rank.hasIssue {
			issue = d.issue(p.rank)
			d.writeRank(p.rank)
		}
		h.Open(n, issue, d.sha(p.head), p.headRef, p.baseRef)
		h.Settle(n, d.sha(p.checksHead), p.checksWith(modelFailed)...)
		for _, c := range p.approvals {
			d.approveAt(n, d.sha(c))
		}
	}
	h.Reconcile()
	h.Pass()
	return d
}

// carryStartable is an error where the replay cannot start the window at s: Dispatch's records as GitHub's facts,
// each pull request not queued, its facts and checks read at its head and each check passed or failed there, which is
// all a settlement in the harness writes, its issue blocking none, and its head either its own start head (its number)
// with nothing carried, or one base merge into that head, with that head carried and any conflict resolution
// recorded as construction metadata: the heads newCarryDriver builds.
func carryStartable(s carryState) error {
	f := s.facts
	if !reflect.DeepEqual(f, s.recorded) {
		return errors.New("Dispatch's records start apart from GitHub's facts")
	}
	for _, n := range sortedKeys(f.prs) {
		p := f.prs[n]
		if len(s.makers[n]) > 0 {
			return fmt.Errorf("#%d starts with maker reviews %v, which the replay starts without", n, s.makers[n])
		}
		own := p.head == n && len(p.carriedFrom) == 0 && len(p.resolvedFrom) == 0
		merged := p.head > 4 && slices.Equal(p.carriedFrom, []int{n}) && (len(p.resolvedFrom) == 0 || slices.Equal(p.resolvedFrom, []int{n}))
		switch {
		case n < 1 || n > 4 || p.queued:
			return fmt.Errorf("#%d starts queued %t", n, p.queued)
		case !own && !merged:
			return fmt.Errorf("#%d starts at head %d, carried from %v, resolutions after %v, which the replay builds no commits for", n, p.head, p.carriedFrom, p.resolvedFrom)
		case p.factsHead != p.head || p.checksHead != p.head:
			return fmt.Errorf("#%d starts with facts at %d and checks at %d, not its head %d", n, p.factsHead, p.checksHead, p.head)
		case !settledChecks(p.checkResults):
			return fmt.Errorf("#%d starts with check results %v, of which the harness settles only passed and failed", n, p.checkResults)
		case len(p.rank.blocks) > 0 || p.rank.finished || !writableRank(p.rank):
			return fmt.Errorf("#%d starts at a rank the replay does not write: %+v", n, p.rank)
		}
	}
	return nil
}

// name makes sha the commit of model commit c.
func (d *carryDriver) name(c int, sha string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.commits[c], d.labels[sha] = sha, c
}

// commit is the commit of model commit c, if the trace has named one.
func (d *carryDriver) commit(c int) (string, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	sha, ok := d.commits[c]
	return sha, ok
}

// sha is the commit of model commit c, which the trace must have named.
func (d *carryDriver) sha(c int) string {
	d.t.Helper()
	sha, ok := d.commit(c)
	if !ok {
		d.t.Fatalf("the model names commit %d, which the replay built no commit for", c)
	}
	return sha
}

// label is the model commit of sha, if the trace named one.
func (d *carryDriver) label(sha string) (int, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c, ok := d.labels[sha]
	return c, ok
}

// labelOfShort is the model commit whose commit begins with short, a commit as a check run's line names it.
func (d *carryDriver) labelOfShort(short string) (int, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for c, sha := range d.commits {
		if strings.HasPrefix(sha, short) {
			return c, true
		}
	}
	return 0, false
}

// answer makes relation the model's conflict answers the stand-in worker gives from now on.
func (d *carryDriver) answer(relation map[[2]int]bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.relation = relation
}

// worker is the evaluator's conflict worker: the real one over origin answers every forward-merge question from the
// commits themselves (conflicts.NewHandler), and a stand-in answers each conflict question from the model's conflict
// answers (relation): a question conflicts where the relation holds the pair of its head's and its protected head's
// model commits, and is clean otherwise. Those answers are the model's for heads no commit of the replay makes
// conflict, and a head's conflicts with others are not what this replay binds.
func (d *carryDriver) worker(origin *mergewindowtest.Origin) *conflicts.Client {
	d.t.Helper()
	real := conflicts.NewHandler(d.t.TempDir(), origin.URL(), 4)
	mux := http.NewServeMux()
	mux.Handle("POST /v1/forward-merges", real)
	mux.HandleFunc("POST /v1/conflicts", func(w http.ResponseWriter, r *http.Request) {
		var req conflicts.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		res := conflicts.Response{Answers: make([]conflicts.Answer, len(req.Questions))}
		for k, q := range req.Questions {
			a := conflicts.Answer{Question: q, Verdict: conflicts.VerdictClean, Files: []string{}, Method: conflicts.MethodVersion}
			head, headOK := d.label(q.Head)
			protected, protectedOK := d.label(q.Protected)
			d.mu.Lock()
			conflict := d.relation[[2]int{head, protected}]
			d.mu.Unlock()
			switch {
			case !headOK || !protectedOK:
				a.Verdict, a.Error = conflicts.VerdictError, "a commit the model does not have"
			case conflict:
				a.Verdict, a.Files, a.FileCount = conflicts.VerdictConflict, []string{"s.txt"}, 1
			}
			res.Answers[k] = a
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(res); err != nil {
			d.t.Errorf("the stand-in worker's answer: %v", err)
		}
	})
	server := httptest.NewServer(mux)
	d.t.Cleanup(server.Close)
	return conflicts.NewClient(server.URL, server.Client())
}

// merge is a forward merge of the base into pull request n's head prev, pushed to the origin: of graph.conflicting,
// resolving the conflict at s5 its head's edit makes, where resolved, and of graph.apart, which resolves none,
// otherwise.
func (d *carryDriver) merge(n int, prev string, resolved bool) string {
	d.t.Helper()
	g := d.graph
	other := g.apart
	if resolved {
		other = g.conflicting
	}
	var sha string
	if resolved {
		sha = mergeWithEdits(d.t, g.origin, g.work, prev, map[string]string{"s.txt": body("s", map[int]string{5: fmt.Sprintf("s5 base and #%d", n)})},
			fmt.Sprintf("merge main into #%d, resolving s5", n), prev, other)
	} else {
		sha = mergeOn(d.t, g.origin, g.work, prev, other, fmt.Sprintf("merge main into #%d", n))
	}
	return sha
}

// build constructs a fresh model head: a base merge, an own commit that merges nothing, or an own edit in a merge
// whose parents merge cleanly. The latter two both take the model's non-carrying push.
func (d *carryDriver) build(taken carryTaken) string {
	d.t.Helper()
	if _, ok := d.commit(taken.head); ok {
		d.t.Fatalf("the model pushes #%d to commit %d, which the trace named already: a push goes to a fresh head (carry_actions.qnt)", taken.n, taken.head)
	}
	prev := d.sha(d.heads[taken.n])
	var sha string
	if taken.kind == "ownMerge" {
		g := d.graph
		clean := d.merge(taken.n, prev, false)
		sha = mergeWithEdits(d.t, g.origin, g.work, clean,
			map[string]string{fmt.Sprintf("own-edit-%d.txt", taken.head): "an own edit beyond the parents' clean merge\n"},
			fmt.Sprintf("#%d adds an own edit in a clean base merge", taken.n), prev, g.apart)
	} else if taken.forward {
		sha = d.merge(taken.n, prev, taken.resolved)
	} else {
		g := d.graph
		sha = g.origin.Commit(d.t, g.work, prev, fmt.Sprintf("#%d pushes model commit %d, which merges nothing", taken.n, taken.head),
			map[string]string{fmt.Sprintf("pushed-%d.txt", taken.head): fmt.Sprintf("#%d at commit %d\n", taken.n, taken.head)})
	}
	d.name(taken.head, sha)
	return sha
}

// approveAt uses the shared replay's fresh reviewer and keeps the raw input facts for an independent comparison.
// A delivered review refreshes all standing opinions of that pull request, including an earlier lost one.
func (d *carryDriver) approveAt(n int, sha string) {
	d.t.Helper()
	d.windowDriver.approveAt(n, sha)
	d.rememberReview(n, "reviewer-"+strconv.Itoa(d.reviews), sha)
}

func (d *carryDriver) rememberReview(n int, reviewer, sha string) {
	c, ok := d.label(sha)
	if !ok {
		d.t.Fatalf("the replay reviewed %s, which is no model commit", sha)
	}
	d.reviewFacts[n] = append(slices.DeleteFunc(d.reviewFacts[n], func(r carryReview) bool { return r.reviewer == reviewer }),
		carryReview{reviewer: reviewer, commit: c})
	if !d.h.Lose {
		d.reviewRecords[n] = slices.Clone(d.reviewFacts[n])
	}
}

// step drives one step of a trace: the model's action taken, as GitHub, Dispatch and the window take it. A lost event
// changes GitHub alone (Harness.Lose).
func (d *carryDriver) step(taken carryTaken) error {
	d.t.Helper()
	h := d.h
	switch taken.kind {
	case "approve":
		commit := d.sha(d.heads[taken.n])
		d.lose(taken.delivered, func() { d.approveAt(taken.n, commit) })
	case "makerReview":
		if !taken.delivered {
			return fmt.Errorf("the replay drives no lost maker review of #%d (carry_actions.qnt)", taken.n)
		}
		commit := d.sha(d.heads[taken.n])
		h.ApproveAs(taken.n, carryMaker, commit)
		d.rememberReview(taken.n, carryMaker, commit)
	case "dismiss":
		d.lose(taken.delivered, func() { h.DismissAll(taken.n) })
		d.reviewFacts[taken.n] = nil
		if taken.delivered {
			d.reviewRecords[taken.n] = nil
		}
	case "checks":
		var failed []string
		if taken.failed {
			failed = []string{modelRequired}
		}
		head := d.sha(d.heads[taken.n])
		d.lose(taken.delivered, func() { h.Settle(taken.n, head, failed...) })
	case "push", "ownMerge":
		if !taken.delivered {
			return fmt.Errorf("the replay drives no lost push of #%d (carry_actions.qnt)", taken.n)
		}
		sha := d.build(taken)
		h.CI.Running(sha)
		d.heads[taken.n] = taken.head
		h.PushUnstacked(taken.n, sha)
	case "enter":
		run, ok := d.latest()[d.heads[taken.n]]
		if !ok || run.Conclusion != "success" {
			return fmt.Errorf("GitHub admits #%d to the merge queue only on a passing check run at its head, and the window's there is %+v", taken.n, run)
		}
		return d.moveQueue(sequenceTaken{kind: "enter", n: taken.n, delivered: taken.delivered})
	case "evaluate":
		h.Pass()
	case "reconcile":
		h.Reconcile()
		for n, reviews := range d.reviewFacts {
			d.reviewRecords[n] = slices.Clone(reviews)
		}
	case "idle":
	default:
		return fmt.Errorf("the replay drives no %q step", taken.kind)
	}
	return nil
}

// latest is the window's latest check run at each model commit as GitHub shows it: its last create, with the title
// and summary of a later patch of that run.
func (d *carryDriver) latest() map[int]mergewindowtest.PostedCheckRun {
	latest := map[int]mergewindowtest.PostedCheckRun{}
	for _, run := range d.h.Posted() {
		head, ok := d.label(run.Head)
		if !ok {
			continue
		}
		if run.Method == http.MethodPost {
			latest[head] = run
			continue
		}
		if last, ok := latest[head]; ok && last.ID == run.ID {
			last.Title, last.Summary = run.Title, run.Summary
			latest[head] = last
		}
	}
	return latest
}

// compare runs every assertion of a state: the model's conflict answers, GitHub's merge queue and the dequeue calls
// the fake GitHub took, Dispatch's records, the check run at each head, each pull request's readiness at each head
// the model posts at, and, where the model owes no evaluation, that one more pass of the evaluator posts nothing.
// prev is the state before the step.
func (d *carryDriver) compare(prev, next carryState, count *carryCount) error {
	refreshed := d.refreshed
	d.refreshed = nil
	var differences []error
	if !reflect.DeepEqual(next.facts.conflicts, next.recorded.conflicts) {
		differences = append(differences, fmt.Errorf("the model's conflict answers are %v on GitHub's facts and %v in Dispatch's records; the replay's base never moves", next.facts.conflicts, next.recorded.conflicts))
	}
	if err := d.noDequeues(); err != nil {
		differences = append(differences, err)
	}
	queue := queuedNumbers(next.facts.prs)
	if got := d.h.GitHub.Queue(); !slices.Equal(got, queue) {
		differences = append(differences, fmt.Errorf("GitHub's merge queue holds %v, and the model's %v", got, queue))
	}
	if refreshed != nil {
		differences = append(differences, refreshed.preserved(prev.recorded))
	}
	snapshot, err := d.h.Evaluator.Load(d.t.Context(), mergewindowtest.Repo, d.h.Clock.Now())
	if err != nil {
		differences = append(differences, fmt.Errorf("read Dispatch's records: %w", err))
	} else if err := d.compareRecords(snapshot, next.recorded, next.makers); err != nil {
		differences = append(differences, fmt.Errorf("Dispatch's records: %w", err))
	}
	differences = append(differences, d.comparePosts(next, count))
	if !next.owed {
		differences = append(differences, d.owesNothing())
		count.owedNothing++
	}
	return errors.Join(differences...)
}

// compareRecords compares Dispatch's records, as the evaluator loads them, with the model's (recorded): the base, and
// each pull request the window reads, which is each open one approved or queued, at its head and facts head, with its
// queue place, its approved commits, the checks at its head while an approval stands outside the queue, nothing
// unread, no stack, and its rank.
func (d *carryDriver) compareRecords(s mergewindow.Snapshot, recorded modelFacts, makers map[int][]int) error {
	if s.Unread != "" {
		return fmt.Errorf("GitHub is unread as a whole (%s), which the model leaves out", s.Unread)
	}
	if s.BaseSHA != d.base {
		return fmt.Errorf("the base is %s, and the model's base 0 is the replay's main, %s", s.BaseSHA, d.base)
	}
	if slices.Contains(s.RequiredChecks, mergewindow.CheckRunName) != recorded.windowRequired {
		return fmt.Errorf("required checks %v, model windowRequired=%t", s.RequiredChecks, recorded.windowRequired)
	}
	code := map[int]mergewindow.PullRequest{}
	for _, p := range s.PullRequests {
		if _, ok := recorded.prs[p.Number]; !ok {
			return fmt.Errorf("Dispatch reads #%d, which is no pull request of the model", p.Number)
		}
		code[p.Number] = p
	}
	for _, n := range sortedKeys(recorded.prs) {
		m := recorded.prs[n]
		p, ok := code[n]
		if !ok {
			if len(m.approvals) > 0 || len(makers[n]) > 0 || m.queued {
				return fmt.Errorf("#%d: Dispatch reads no row of it, and the model's records hold it approved at %v, queued %t", n, m.approvals, m.queued)
			}
			continue
		}
		if err := d.comparePull(p, m, makers[n]); err != nil {
			return fmt.Errorf("#%d: %w", n, err)
		}
	}
	return nil
}

// comparePull compares raw review identities and commits with the input actions, then compares all approval commits
// with the model's approvals and maker commits with the replay's separate metadata.
// No Approval.Proof or code-derived readiness supplies the model's expected approvals.
func (d *carryDriver) comparePull(p mergewindow.PullRequest, m modelPull, makers []int) error {
	if p.Head != d.sha(m.head) || p.FactsHead != d.sha(m.factsHead) {
		return fmt.Errorf("head %s with facts read at %s, and the model's head %d (%s) with facts at %d", p.Head, p.FactsHead, m.head, d.sha(m.head), m.factsHead)
	}
	queueUnread := slices.Contains(p.Unread, mergewindow.UnreadQueue)
	if queueUnread || p.QueueStay || p.Queued != m.queued {
		return fmt.Errorf("queued %t with its queue place unread %t and a queue stay %t, and the model's records queued %t", p.Queued, queueUnread, p.QueueStay, m.queued)
	}
	raw := make([]carryReview, 0, len(p.Approvals))
	var approvals, makerApprovals []int
	for _, a := range p.Approvals {
		c, ok := d.label(a.Commit)
		if !ok {
			return fmt.Errorf("an approval at %s, which is no model commit", a.Commit)
		}
		raw = append(raw, carryReview{reviewer: a.Reviewer, commit: c})
		if !slices.Contains(approvals, c) {
			approvals = append(approvals, c)
		}
		if a.Reviewer == carryMaker && !slices.Contains(makerApprovals, c) {
			makerApprovals = append(makerApprovals, c)
		}
	}
	order := func(a, b carryReview) int {
		if a.reviewer != b.reviewer {
			return strings.Compare(a.reviewer, b.reviewer)
		}
		return a.commit - b.commit
	}
	wantRaw := slices.Clone(d.reviewRecords[p.Number])
	slices.SortFunc(raw, order)
	slices.SortFunc(wantRaw, order)
	if !slices.Equal(raw, wantRaw) {
		return fmt.Errorf("raw standing reviews %v, and the replay's input records %v", raw, wantRaw)
	}
	slices.Sort(approvals)
	slices.Sort(makerApprovals)
	if !slices.Equal(approvals, m.approvals) || !slices.Equal(makerApprovals, makers) {
		return fmt.Errorf("approvals at %v and maker reviews at %v, and the model's approvals at %v with maker reviews recorded at %v",
			approvals, makerApprovals, m.approvals, makers)
	}
	if len(m.approvals) > 0 && !m.queued {
		none := p.ChecksHead == "" || slices.Contains(p.Unread, mergewindow.UnreadChecks)
		modelNone := m.checksHead != m.head
		switch {
		case none != modelNone:
			return fmt.Errorf("checks at %q, unread %t, and the model's records at %d, its head %d", p.ChecksHead, none, m.checksHead, m.head)
		case !none && p.ChecksHead != d.sha(m.checksHead):
			return fmt.Errorf("checks at %s; the model's at %d", p.ChecksHead, m.checksHead)
		}
		if !none {
			if err := compareCheckResults(p, m); err != nil {
				return err
			}
		}
	}
	var unread []string
	for _, fact := range p.Unread {
		if fact != mergewindow.UnreadChecks && fact != mergewindow.UnreadQueue {
			unread = append(unread, fact)
		}
	}
	if len(unread) > 0 {
		return fmt.Errorf("unread %v, and the model's records hold nothing unread", unread)
	}
	if !p.StackKnown || p.Stack != nil {
		return fmt.Errorf("stack %+v (read %t), and the model's records no stack", p.Stack, p.StackKnown)
	}
	return d.compareRank(p.Rank, m.rank)
}

// comparePosts compares the check run at each head: none new at a head the model posts at no verdict at, each head's
// latest the model's verdict there (compareSequencePosts, with no rank control: no rank of a trace has a gap of the
// window's code), and each pull request's readiness in it the model's (compareReadiness).
func (d *carryDriver) comparePosts(next carryState, count *carryCount) error {
	posted := d.h.Posted()
	present := map[int]bool{}
	for _, p := range next.posts {
		present[p.head] = true
	}
	var differences []error
	for _, run := range posted[d.read:] {
		if head, ok := d.label(run.Head); ok && !present[head] {
			differences = append(differences, fmt.Errorf("the window posted a check run at head %d (%q), where the model posts no verdict", head, run.Title))
		}
	}
	d.read = len(posted)
	latest := d.latest()
	known, err := compareSequencePosts(next.posts, nil, latest, count.sequence)
	differences = append(differences, err)
	if len(known) > 0 {
		differences = append(differences, fmt.Errorf("known failures of the rank with no rank control: %v", known))
	}
	for _, p := range next.posts {
		if !reflect.DeepEqual(p.facts, next.shown.facts) {
			differences = append(differences, fmt.Errorf("head %d: the model's post was judged on facts other than those its readiness is shown on (carry_actions.qnt, shown)", p.head))
			continue
		}
		run, ok := latest[p.head]
		if !ok {
			continue // compareSequencePosts names the missing check run
		}
		differences = append(differences, d.compareReadiness(p, next.shown, run, count))
	}
	return errors.Join(differences...)
}

// carriedSuffix is what a line of the window's check run adds to an approval of an earlier head that carries across
// merges of main, the pull request's base (Ready, reviewApproval).
const carriedSuffix = ", carried across merges of " + modelTrunk

// compareReadiness compares each pull request's readiness at head p.head, as its line in the window's check run run
// says it (lineBasis), with the model's (shown): ready on its queue place, on the approval at its head or on an
// approval the model carries; unread on the fact the model names; or not ready.
func (d *carryDriver) compareReadiness(p modelPost, shown carryShown, run mergewindowtest.PostedCheckRun, count *carryCount) error {
	var differences []error
	head := d.sha(p.head)
	for _, n := range sortedKeys(p.members) {
		want, ok := shown.prs[n]
		if !ok {
			differences = append(differences, fmt.Errorf("head %d: the model shows no readiness of #%d", p.head, n))
			continue
		}
		basis, ok := lineBasis(run.Summary, n)
		if !ok {
			differences = append(differences, fmt.Errorf("head %d: the window's check run has no line of #%d, whose readiness the model shows %+v: %q", p.head, n, want, run.Summary))
			continue
		}
		var kind string
		var err error
		switch {
		case want.ready && want.basis == "queued":
			kind = "queued"
			if basis != "queued" {
				err = errors.New("the model's readiness is its queue place")
			}
		case want.ready && want.basis == "head":
			kind = "head"
			if basis != "approved at "+head[:7] {
				err = fmt.Errorf("the model's readiness is the approval at its head %d (%s)", p.head, head[:7])
			}
		case want.ready && want.basis == "carried":
			kind = "carried"
			short, found := strings.CutPrefix(strings.TrimSuffix(basis, carriedSuffix), "approved at ")
			c, named := d.labelOfShort(short)
			if !found || !strings.HasSuffix(basis, carriedSuffix) || !named || !slices.Contains(want.carried, c) {
				err = fmt.Errorf("the model's readiness is an approval of %v carried across forward merges of the base", want.carried)
			}
		case !want.ready && want.unread == "checks":
			kind = "unread"
			if basis != fmt.Sprintf("the checks of #%d at %s not read", n, head[:7]) {
				err = errors.New("the model's readiness is unread on the checks at its head")
			}
		case !want.ready && want.unread == "":
			kind = "refused"
			if basis != "not ready" && !strings.HasPrefix(basis, "not ready: ") {
				err = errors.New("the model's pull request is not ready, with nothing unread")
			}
		default:
			err = fmt.Errorf("the model's readiness %+v is none this replay maps", want)
		}
		if err != nil {
			differences = append(differences, modelreplay.Disagree(fmt.Errorf("head %d: #%d's line says %q: %w (model %+v)", p.head, n, basis, err, want),
				"readiness", "pr", strconv.Itoa(n), "head", strconv.Itoa(p.head), "model", kind, "code", lineReadiness(basis)))
			continue
		}
		count.readiness[kind]++
		if want.ready && want.basis == "carried" {
			if len(want.resolved) > 0 {
				count.readiness["resolved"]++
			} else {
				count.readiness["clean"]++
			}
		}
	}
	return errors.Join(differences...)
}

// lineReadiness is what a readiness basis of the window's check run line says of its pull request: ready on its queue
// place or an approval, unread, not ready, or other.
func lineReadiness(basis string) string {
	switch {
	case basis == "queued" || strings.HasPrefix(basis, "approved at "):
		return "ready"
	case strings.HasSuffix(basis, " not read"):
		return "unread"
	case basis == "not ready" || strings.HasPrefix(basis, "not ready: "):
		return "not-ready"
	}
	return "other"
}

// lineBasis is the readiness pull request n's line in summary, the summary of a check run of the window, says: the
// line "#<n> (<rank>; <readiness>)..." of its head (Evaluate's line, basisText).
func lineBasis(summary string, n int) (string, bool) {
	prefix := fmt.Sprintf("#%d (", n)
	for _, line := range strings.Split(summary, "\n\n") {
		rest, ok := strings.CutPrefix(line, prefix)
		if !ok {
			continue
		}
		inner, _, closed := strings.Cut(rest, ")")
		_, basis, split := strings.Cut(inner, "; ")
		if !closed || !split {
			return "", false
		}
		return basis, true
	}
	return "", false
}

// carryCount counts what the carry replay drove and compared, so a run that drove nothing of a kind fails: the
// states, the steps by kind, the pushes by the head they make, the forward merges that resolved a conflict a start
// holds, each pull request's readiness compared by what it is, the states at which the evaluator was held to owing
// nothing, and the check runs compareSequencePosts compared (sequence).
type carryCount struct {
	states, startResolved, owedNothing int
	kinds, pushes, readiness           map[string]int
	sequence                           *sequenceCount
}

func newCarryCount() *carryCount {
	return &carryCount{kinds: map[string]int{}, pushes: map[string]int{}, readiness: map[string]int{}, sequence: newSequenceCount()}
}

// taken counts step t.
func (c *carryCount) taken(t carryTaken) {
	c.kinds[t.kind]++
	if t.kind != "push" && t.kind != "ownMerge" {
		return
	}
	switch {
	case t.kind == "ownMerge":
		c.pushes["own-merge"]++
	case t.forward && t.resolved:
		c.pushes["resolving"]++
	case t.forward:
		c.pushes["clean"]++
	default:
		c.pushes["plain"]++
	}
}

// require fails unless the replay compares carry across clean and conflict-resolving base merges, drives both kinds
// of own commit, and compares the other readiness outcomes and steps it drives. Each scripted scenario also requires
// its own semantic reaches.
func (c *carryCount) require(t *testing.T) {
	t.Helper()
	t.Logf("compared %d states; drove steps by kind %v and pushes by the head they make %v; built %d resolving base merges for a start; compared readiness by kind %v; agreed check runs by kind %v; held the evaluator to owing nothing at %d states",
		c.states, c.kinds, c.pushes, c.startResolved, c.readiness, c.sequence.checks, c.owedNothing)
	c.sequence.rank.report(t, "the carry replay")
	for name, n := range map[string]int{
		"readiness carried across a clean base merge":              c.readiness["clean"],
		"readiness carried across a conflict-resolving base merge": c.readiness["resolved"],
		"forward merge of the base that resolved a conflict":       c.pushes["resolving"],
		"forward merge of the base that resolved no conflict":      c.pushes["clean"],
		"own commit that merges nothing":                           c.pushes["plain"],
		"own edit in an otherwise clean two-parent merge":          c.pushes["own-merge"],
		"refused readiness":                          c.readiness["refused"],
		"readiness on an approval at the head":       c.readiness["head"],
		"readiness unread on the checks at the head": c.readiness["unread"],
		"state at which the evaluator owes nothing":  c.owedNothing,
	} {
		if n == 0 {
			t.Errorf("could not compare: the replay compared no %s", name)
		}
	}
	for _, kind := range []string{"approve", "dismiss", "checks", "push", "evaluate", "reconcile"} {
		if c.kinds[kind] == 0 {
			t.Errorf("could not compare: the replay drove no %s step", kind)
		}
	}
}

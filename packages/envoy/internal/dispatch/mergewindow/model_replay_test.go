package mergewindow_test

//ci:reads tests/models/merge-window/merge_window.qnt TestVerdictAgreesWithTheModel, TestSampleTakesEveryEvent and TestConflictOnlySampleTakesEveryNonOrderEvent have Quint run the merge-window model, which each module of testdata/model_scenarios.qnt and merge_window_checks.qnt imports
//ci:reads tests/models/merge-window/merge_window_checks.qnt TestSampleTakesEveryEvent and TestConflictOnlySampleTakesEveryNonOrderEvent have Quint sample its module merge_window_full (modelFullSampled)
//ci:reads tests/models/merge-window/traces/accepted-race.itf.json TestVerdictAgreesWithTheModel reads the model's saved race (modelRacePath, ../../../../.. from this package)
//ci:reads packages/envoy/internal/dispatch/mergewindow/testdata/model_scenarios.qnt TestVerdictAgreesWithTheModel has Quint run each of its scripted modules (modelScenarios), and it and TestConflictOnlySampleTakesEveryNonOrderEvent sample its module conflictOnlyWindow (modelSampled)

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"maps"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/modelreplay"
)

// The model's files: the scripted runs and the conflict-only sample beside this test, the model's own
// full sample, and the model's saved race. Main paths are relative to the repository root, as
// modelreplay.RunOptions takes them; the race is read from this package's directory. modelStartModule is the
// scripted run of the model's start alone, whose rank control the saved race takes (modelStartControl).
const (
	modelScenarioFile = "packages/envoy/internal/dispatch/mergewindow/testdata/model_scenarios.qnt"
	modelChecksFile   = "tests/models/merge-window/merge_window_checks.qnt"
	modelRacePath     = "../../../../../tests/models/merge-window/traces/accepted-race.itf.json"
	modelStartModule  = "modelStart"
)

// modelSampled is the sampled run of the model's step with no explicit merge order
// (conflictOnlyWindow): the seed of tests/models/merge-window's ci simulate stage, 64 behaviours, and
// that stage's 30 steps. modelFullSampled is the same sample of the full model, its explicit merge
// order included (merge_window_full, the module the ci simulate stage samples): the denominator of the
// actions the conflict-only sample must take (TestConflictOnlySampleTakesEveryNonOrderEvent).
var (
	modelSampled = modelreplay.RunOptions{
		Main: modelScenarioFile, Module: "conflictOnlyWindow", Seed: "6540", Traces: 64, Samples: 64, Steps: 30,
	}
	modelFullSampled = modelreplay.RunOptions{
		Main: modelChecksFile, Module: "merge_window_full", Seed: "6540", Traces: 64, Samples: 64, Steps: 30,
	}
)

// modelReach is a state a scripted run exists to reach, which the replay must compare: what it is, and
// the post that shows it.
type modelReach struct {
	reaches string
	reached func(modelPost) bool
}

// modelScenario is one scripted module of testdata/model_scenarios.qnt: the steps it takes, and the
// states it exists to reach. Sampled traces need not reach these states.
//
// No replayed run is known to reach three cases. The shared-head stack-mate rule (window.go
// joinsStack, the model's excluded in judgeIn): no scripted run has two open pull requests at one head
// with one of them a stack mate of a holder; merge_window_checks' shared-layer fixture has, and this
// test samples conflictOnlyWindow alone, without counting whether a sample reaches it. A head held when
// every top is held, apart from one held when any is: tiedTopsAtSharedHead holds both its tops. A
// FactsHead other than the Head: no model action writes one.
type modelScenario struct {
	module string
	steps  int
	reach  []modelReach
}

var modelScenarios = []modelScenario{
	{"staleStackRead", 3, []modelReach{{"head 2 Not judged while #2's stack read is refused", func(p modelPost) bool {
		pr, ok := p.facts.prs[2]
		return p.head == 2 && ok && !pr.stackKnown && p.members[2].kind == "not-judged"
	}}}},
	{"tiedTopsAtSharedHead", 1, []modelReach{{"head 3, the tied tops #3 and #4, held by #1 and #2", func(p modelPost) bool {
		if p.head != 3 || len(p.members) != 2 {
			return false
		}
		for _, m := range p.members {
			if m.kind != "held" || !slices.Equal(m.holders, []int{1, 2}) {
				return false
			}
		}
		return true
	}}}},
	{"tiedTopsInAStack", 1, []modelReach{{"#3 free at the ranks #4 lends it, though its change conflicts with heads 1 and 2", func(p modelPost) bool {
		upper, ok := p.facts.prs[4]
		return p.head == 3 && ok && upper.baseRef == "p3" && p.facts.conflicts[[2]int{3, 1}] && p.facts.conflicts[[2]int{3, 2}] &&
			p.members[3].kind == "free"
	}}}},
	{"failedHolderCheck", 2, []modelReach{{"#4 free while #2, approved at its head, has a failed required check there", func(p modelPost) bool {
		holder, ok := p.facts.prs[2]
		return p.head == 4 && ok && holder.checksHead == holder.head && slices.Contains(holder.failedChecks, modelRequired) &&
			p.members[4].kind == "free"
	}}}},
	{"queuedEntry", 2, []modelReach{
		{"head 2's verdict queued", func(p modelPost) bool { return p.head == 2 && p.members[2].kind == "queued" }},
		{"#3 held by the queued #2, of another project at its priority and board place, which does not rank above it (R25)", func(p modelPost) bool {
			holder, held := p.facts.prs[2], p.facts.prs[3]
			return p.head == 3 && holder.queued && holder.rank.project != held.rank.project && holder.rank.priority == held.rank.priority &&
				holder.rank.boardRank == held.rank.boardRank && p.members[3].kind == "held" && slices.Equal(p.members[3].holders, []int{2})
		}},
	}},
	{"queuedAliasHeld", 1, []modelReach{{"head 3 passing while #3 is queued there and its alias #4 is held by #1", func(p modelPost) bool {
		return p.head == 3 && p.passes && p.members[3].kind == "queued" && p.members[4].kind == "held" &&
			slices.Equal(p.members[4].holders, []int{1})
	}}}},
	{"issueReadRefused", 2, []modelReach{{"#4 Not judged on #2's issue alone", func(p modelPost) bool {
		return p.head == 4 && p.members[4].kind == "not-judged" && slices.Equal(p.members[4].unread, []string{"issue"})
	}}}},
	{"checksReadRefused", 2, []modelReach{
		{"head 2 Not judged on #2's own checks alone (R8)", func(p modelPost) bool {
			return p.head == 2 && p.members[2].kind == "not-judged" && slices.Equal(p.members[2].unread, []string{"checks"})
		}},
		{"#4 Not judged on #2's state alone", func(p modelPost) bool {
			return p.head == 4 && p.members[4].kind == "not-judged" && slices.Equal(p.members[4].unread, []string{"state"})
		}},
	}},
	{"reviewsReadRefused", 2, []modelReach{{"head 2 Not judged on #2's own reviews alone while their read is refused (R8)", func(p modelPost) bool {
		pr, ok := p.facts.prs[2]
		return p.head == 2 && ok && slices.Contains(pr.unread, "reviews") && p.members[2].kind == "not-judged" &&
			slices.Equal(p.members[2].unread, []string{"reviews"})
	}}}},
	{"conflictAnswerRefused", 2, []modelReach{{"#4 Not judged on its conflict with #2 alone", func(p modelPost) bool {
		return p.head == 4 && p.members[4].kind == "not-judged" && slices.Equal(p.members[4].unread, []string{"conflict"})
	}}}},
	{"sharedHeadOwnUnreadChecks", 1, []modelReach{{"head 2 failing, #3 Not judged on its own checks beside the free top #2 (R8)", func(p modelPost) bool {
		return p.head == 2 && !p.passes && p.members[2].kind == "free" && p.members[3].kind == "not-judged" &&
			slices.Equal(p.members[3].unread, []string{"checks"})
	}}}},
	{"sharedHeadOwnUnreadRank", 1, []modelReach{{"head 2 failing, #4 Not judged on its own issue beside the free top #2 (R8)", func(p modelPost) bool {
		return p.head == 2 && !p.passes && p.members[2].kind == "free" && p.members[4].kind == "not-judged" &&
			slices.Equal(p.members[4].unread, []string{"issue"})
	}}}},
	{"priorityBeforeBoard", 1, []modelReach{{"#2 held by #1 of its project, above it by priority though below it by board rank", func(p modelPost) bool {
		holder, held := p.facts.prs[1], p.facts.prs[2]
		return p.head == 2 && holder.rank.project == held.rank.project && holder.rank.priority < held.rank.priority &&
			holder.rank.boardRank > held.rank.boardRank && p.members[2].kind == "held" && slices.Equal(p.members[2].holders, []int{1})
	}}}},
	{"crossProjectRankGap", 4, []modelReach{
		{"#3 held by ready #2, of another project at its priority and an earlier board place (R1, one board order)", func(p modelPost) bool {
			holder, held := p.facts.prs[2], p.facts.prs[3]
			return p.head == 3 && holder.rank.project != held.rank.project && holder.rank.priority == held.rank.priority &&
				holder.rank.boardRank == "U" && held.rank.boardRank == "V" && p.members[3].kind == "held" && slices.Equal(p.members[3].holders, []int{2})
		}},
		{"#3 free once #2's required check has failed, a state after that hold", func(p modelPost) bool {
			return p.head == 3 && p.facts.prs[3].rank.boardRank == "V" && slices.Contains(p.facts.prs[2].failedChecks, modelRequired) &&
				p.members[3].kind == "free"
		}},
	}},
}

// TestVerdictAgreesWithTheModel replays the merge-window model's traces (tests/models/merge-window)
// against the window's verdict function (dispatch://INFRA-6540/spec R7). In every state, each head
// the model posts a verdict for is judged again by Needed and Evaluate on the facts that verdict was
// computed from, with the conflict worker's answers taken from those facts, and the two must agree:
// the same heads, the same pull requests at each, each one's kind, conflict holders, order holders, unread
// facts, unenforced predecessors, wait for the queue cap and lower layer waited for, and the conclusion. The
// traces are the scripted runs of testdata/model_scenarios.qnt, the model's saved race, and a seeded sample of
// the model's step with no explicit merge order (conflictOnlyWindow), which
// TestConflictOnlySampleTakesEveryNonOrderEvent holds to the model; TestExplicitOrderAgreesWithTheModel replays
// the explicit order.
//
// Verification v28, c-conformance: every comparison of every state runs. A difference the window's code gives
// because it ranks two projects' issues of one priority equal, or has no board-rank-alone setting, is a known
// failure of the rank until INFRA-6648's change to CompareRank is on the base: the code gives there the verdict of
// the rank control, the model's own rule under the code's rank (merge_window.qnt, perProjectAt). The replay counts
// those apart, never as agreement, logs each, goes on through the state and the trace, and states in its log that
// full conformance stays FAIL while one remains. Any other difference fails the trace at its state, a state that
// holds a known failure too. The queue cap's and the read gap's states are compared as every other: the replay
// maps the model's cap, read age and repository never read into the code's inputs (modelSnapshot), and its
// verdicts of the cap, the layer wait and the give-way into the code's (modelKinds, modelWaitFields); it compares
// the run the code keeps at each head (headView) and its admission list (compareAdmissions) with what the model's
// verdicts imply. A base conflict or an approval behind a conflict-resolving merge is refused until the readiness
// producer is integrated: such a failure is not a rank exception or a skipped state.
//
// The scripted runs and the saved race run at once, beside the sample's Quint run (replayGroup), and the sampled
// traces' replays as parallel subtests. Each replay counts on its own; once every one has ended, the test adds the
// counts up in the order a run of them one after another takes them, and logs and requires the totals.
func TestVerdictAgreesWithTheModel(t *testing.T) {
	t.Parallel()
	group := newReplayGroup(t)
	defer group.wait()
	sampling := group.hold() // first, before the scripted runs take slots: the sampled replays wait for the sample alone
	defer sampling()
	quint := modelreplay.Quint(t)
	var counts []*modelReplayCount // each replay's own, in the order a run of them one after another takes them
	newCount := func() *modelReplayCount {
		c := newModelReplayCount()
		c.rank.keep = true
		counts = append(counts, c)
		return c
	}
	for _, s := range modelScenarios {
		count := newCount()
		group.run(s.module, func(t *testing.T) {
			traces := quint.Run(t, modelreplay.RunOptions{Main: modelScenarioFile, Module: s.module, Seed: "6540", Traces: 1, Samples: 1, Steps: s.steps})
			if len(traces) != 1 || len(traces[0].States) != s.steps+1 {
				t.Fatalf("the scripted run %s gave %d traces; want one of %d states", s.module, len(traces), s.steps+1)
			}
			reached := make([]bool, len(s.reach))
			replayModelVerdicts(t, traces[0], count, func(p modelPost) {
				for k, r := range s.reach {
					reached[k] = reached[k] || r.reached(p)
				}
			}, nil)
			for k, r := range s.reach {
				if !reached[k] {
					t.Errorf("the scripted run %s compared no state where %s", s.module, r.reaches)
				}
			}
		})
	}
	race := newCount()
	group.run("accepted-race", func(t *testing.T) {
		replayModelVerdicts(t, readSavedTrace(t, modelRacePath), race, nil, modelStartControl(t, quint))
	})
	t.Logf("Quint replay main=%s, module=%s, seed=%s, traces=%d, samples=%d, steps=%d",
		modelSampled.Main, modelSampled.Module, modelSampled.Seed, modelSampled.Traces, modelSampled.Samples, modelSampled.Steps)
	traces := sampledTraces(t, quint, modelSampled)
	sampling()
	for _, trace := range traces {
		count := newCount()
		t.Run(trace.Name, func(t *testing.T) {
			t.Parallel()
			replayModelVerdicts(t, trace, count, nil, nil)
		})
	}
	t.Cleanup(func() {
		total := newModelReplayCount()
		for _, c := range counts {
			total.merge(t, c)
		}
		total.require(t)
	})
}

// replaySlots bounds the replays this package's model replay tests run at once (replayGroup), each a Quint run or a
// harness's run of its own, by go test's -parallel: one bound for every such test, as for parallel tests.
var replaySlots = sync.OnceValue(func() chan struct{} {
	return make(chan struct{}, flag.Lookup("test.parallel").Value.(flag.Getter).Get().(int))
})

// replayGroup runs a test's replays at once, each a subtest of the test, while a slot of replaySlots is free. Each
// runs in a goroutine of the test's function, not as a parallel subtest, which would wait for that function to
// return, so a Quint run of the function's own (hold) runs beside them. A replay it runs must therefore not call
// t.Parallel, and the function defers wait, so that it returns, also past a Fatal, only once every replay has ended
// (testing.T.Run).
type replayGroup struct {
	t    *testing.T
	runs sync.WaitGroup
}

func newReplayGroup(t *testing.T) *replayGroup { return &replayGroup{t: t} }

// run runs f as the test's subtest name once a slot is free.
func (g *replayGroup) run(name string, f func(t *testing.T)) {
	g.runs.Go(func() {
		replaySlots() <- struct{}{}
		defer func() { <-replaySlots() }()
		g.t.Run(name, f)
	})
}

// hold takes a slot for work in the test's own goroutine until release, which may be called more than once.
func (g *replayGroup) hold() (release func()) {
	replaySlots() <- struct{}{}
	return sync.OnceFunc(func() { <-replaySlots() })
}

// wait waits for every replay run started.
func (g *replayGroup) wait() { g.runs.Wait() }

// sampledTraces is the sample opts names, each trace whole: as many traces as it asks for, each of its
// steps and one state more. The model's stutter keeps a step enabled in every state, so a shorter
// trace is one Quint cut short, which the replay would read as a pass for the states it lacks.
func sampledTraces(t *testing.T, quint modelreplay.QuintRunner, opts modelreplay.RunOptions) []modelreplay.Trace {
	t.Helper()
	traces := quint.Run(t, opts)
	if len(traces) != opts.Traces {
		t.Fatalf("the sample %s of %s gave %d traces; want %d", opts.Module, opts.Main, len(traces), opts.Traces)
	}
	for _, trace := range traces {
		if len(trace.States) != opts.Steps+1 {
			t.Fatalf("the sampled trace %s has %d states; want %d, its %d steps and its start", trace.Name, len(trace.States), opts.Steps+1, opts.Steps)
		}
	}
	return traces
}

// readSavedTrace reads a trace the model directory keeps, from this package's directory.
func readSavedTrace(t *testing.T, path string) modelreplay.Trace {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("model replay unavailable: %v", err)
	}
	defer file.Close()
	trace, err := modelreplay.ReadITF(file)
	if err != nil {
		t.Fatalf("model replay unavailable: %s: %v", path, err)
	}
	trace.Name = filepath.Base(path)
	return trace
}

// modelOrderEvents is the model's environment event of each explicit merge order step it counts
// (merge_window.qnt: addOrder spends "order", completeIssue spends "complete"). Its failed order
// reads spend "unread" with every failed read, so modelOrderActions names them instead.
var modelOrderEvents = []string{"order", "complete"}

// modelOrderActions is the model's four explicit merge order steps, the actions stepWith(false) leaves
// out of its environment (merge_window.qnt, environmentWith): the one difference between the full
// model's step and the conflict-only sample's.
var modelOrderActions = []string{"addOrder", "completeIssue", "failedOrdersRead", "failedCompletionRead"}

// modelSample is what a sample of the model took: how many of its behaviours took each environment
// event the states count (each event the model declares, EVENTS), how many took each action, and how
// many states carry an explicit merge order fact.
type modelSample struct {
	behaviours, states, orderStates int
	events, actions                 map[string]int
}

// sampleTaken reads every state of the sample opts names: the events each behaviour took from its
// states' counts, never from a list of the test's own, the actions from each state's action, and each
// state's explicit merge order facts. A state the replay cannot read fails t.
func sampleTaken(t *testing.T, quint modelreplay.QuintRunner, opts modelreplay.RunOptions) modelSample {
	t.Helper()
	s := modelSample{events: map[string]int{}, actions: map[string]int{}}
	for _, trace := range sampledTraces(t, quint, opts) {
		var name string
		for _, v := range trace.Vars {
			if v == "state" || strings.HasSuffix(v, "::state") {
				name = v
			}
		}
		if name == "" {
			t.Fatalf("could not compare: %s has no model state among its variables %v", trace.Name, trace.Vars)
		}
		s.behaviours++
		last := map[string]int{}
		took := map[string]bool{}
		for _, state := range trace.States {
			d := &modelDecoder{}
			r, ok := state.Vars[name].(modelreplay.Record)
			if !ok {
				t.Fatalf("%s state %d (%s): the model's state is %T, not a record", trace.Name, state.Index, state.Action, state.Vars[name])
			}
			f := d.record(r["facts"], "state.facts", modelFactsFields)
			ordered := !d.flag(f["ordersKnown"], "state.facts.ordersKnown")
			for _, field := range []string{"mergeAfter", "complete", "completionUnread"} {
				ordered = ordered || len(d.set(f[field], "state.facts."+field)) > 0
			}
			clear(last)
			for _, e := range d.entries(r["counts"], "state.counts") {
				last[d.text(e.Key, "a key of state.counts")] = d.integer(e.Value, "a count of state.counts")
			}
			if d.err != nil {
				t.Fatalf("%s state %d (%s): read the model's state: %v", trace.Name, state.Index, state.Action, d.err)
			}
			s.states++
			if ordered {
				s.orderStates++
			}
			took[state.Action] = true
		}
		for event, n := range last {
			if _, ok := s.events[event]; !ok {
				s.events[event] = 0
			}
			if n > 0 {
				s.events[event]++
			}
		}
		for action := range took {
			s.actions[action]++
		}
	}
	t.Logf("sample %s of %s, seed %s: %d behaviours, %d states, %d of them with an explicit merge order fact; behaviours that took each environment event the model counts: %v; behaviours that took each action: %v",
		opts.Module, opts.Main, opts.Seed, s.behaviours, s.states, s.orderStates, s.events, s.actions)
	if len(s.events) == 0 {
		t.Fatal("could not compare: the sample's states count no environment event")
	}
	return s
}

// TestSampleTakesEveryEvent holds the model's full sample (modelFullSampled, merge_window_full at the
// ci simulate stage's seed and steps) to the model's environment: every environment event the model
// declares and counts (EVENTS) is taken in some sampled behaviour, and so is each of the four explicit
// merge order steps (modelOrderActions), two of which spend the event of every failed read. It is the
// denominator TestConflictOnlySampleTakesEveryNonOrderEvent reads the conflict-only sample against: an
// action this sample never takes is one neither test could see the conflict-only sample leave out.
func TestSampleTakesEveryEvent(t *testing.T) {
	t.Parallel()
	full := sampleTaken(t, modelreplay.Quint(t), modelFullSampled)
	for _, event := range modelOrderEvents {
		if _, ok := full.events[event]; !ok {
			t.Errorf("the model counts no environment event %q, which this test takes for an explicit merge order event", event)
		}
	}
	for _, event := range sortedKeys(full.events) {
		if full.events[event] == 0 {
			t.Errorf("the full sample never took the model's environment event %q: no sampled behaviour reaches it", event)
		}
	}
	for _, action := range modelOrderActions {
		if full.actions[action] == 0 {
			t.Errorf("the full sample never took the model's explicit merge order step %q", action)
		}
	}
	if full.orderStates == 0 {
		t.Error("no state of the full sample carries an explicit merge order fact")
	}
}

// TestConflictOnlySampleTakesEveryNonOrderEvent holds the sample TestVerdictAgreesWithTheModel replays
// (modelSampled, the same seeded run) to the model. Each state counts the environment events its
// behaviour took, one for each event the model declares (EVENTS), and the test reads the events from
// those counts, never from a list of its own: every event but the explicit merge order events must be
// taken in some sampled behaviour, and no order event in any. The actions are held to the full
// model's sample of the same seed and bounds (modelFullSampled): every action it takes but the four
// explicit merge order steps (modelOrderActions) must be taken here too, and none of the four. A
// non-order step the model adds is then sampled by the replay, or this test names it. No sampled
// state may carry an explicit merge order fact: order conformance is a test of its own
// (TestExplicitOrderAgreesWithTheModel), against the explicit-order evaluator.
func TestConflictOnlySampleTakesEveryNonOrderEvent(t *testing.T) {
	t.Parallel()
	quint := modelreplay.Quint(t)
	sample := sampleTaken(t, quint, modelSampled)
	full := sampleTaken(t, quint, modelFullSampled)
	if sample.orderStates > 0 {
		t.Errorf("%d states of the conflict-only sample carry an explicit merge order fact", sample.orderStates)
	}
	for _, event := range modelOrderEvents {
		if _, ok := sample.events[event]; !ok {
			t.Errorf("the model counts no environment event %q, which this test takes for an explicit merge order event", event)
		}
		if sample.events[event] > 0 {
			t.Errorf("%d behaviours of the conflict-only sample took the explicit merge order event %q", sample.events[event], event)
		}
	}
	for _, event := range sortedKeys(sample.events) {
		if !slices.Contains(modelOrderEvents, event) && sample.events[event] == 0 {
			t.Errorf("the conflict-only sample never took the model's environment event %q: no sampled behaviour reaches it", event)
		}
	}
	for _, action := range modelOrderActions {
		if sample.actions[action] > 0 {
			t.Errorf("%d behaviours of the conflict-only sample took the explicit merge order step %q", sample.actions[action], action)
		}
	}
	for _, action := range sortedKeys(full.actions) {
		if !slices.Contains(modelOrderActions, action) && sample.actions[action] == 0 {
			t.Errorf("the full model's sample took the action %q in %d behaviours, and the conflict-only sample in none", action, full.actions[action])
		}
	}
}

// modelVars names a trace's model state and, in a run of a replay module of this package (testdata), its perProject:
// the rank control of the posts an evaluation of the state before writes (merge_window.qnt, perProjectOf), and at the
// start that of the start's posts (perProjectAt).
type modelVars struct{ state, control string }

func modelVarsOf(t *testing.T, trace modelreplay.Trace) modelVars {
	t.Helper()
	var v modelVars
	for _, name := range trace.Vars {
		switch {
		case name == "state" || strings.HasSuffix(name, "::state"):
			if v.state != "" {
				t.Fatalf("%s has two model states, %s and %s", trace.Name, v.state, name)
			}
			v.state = name
		case name == "perProject" || strings.HasSuffix(name, "::perProject"):
			v.control = name
		}
	}
	if v.state == "" {
		t.Fatalf("%s has no model state among its variables %v", trace.Name, trace.Vars)
	}
	return v
}

// modelStartControl is the rank control of the model's start, as the scripted run modelStartModule records it. The
// saved race records no perProject of its own and takes no evaluation, so each of its states posts on the start's
// facts, and the replay reads this control for them (rankControls.of holds it to those facts).
func modelStartControl(t *testing.T, quint modelreplay.QuintRunner) *modelControl {
	t.Helper()
	traces := quint.Run(t, modelreplay.RunOptions{Main: modelScenarioFile, Module: modelStartModule, Seed: "6540", Traces: 1, Samples: 1, Steps: 1})
	if len(traces) != 1 || len(traces[0].States) != 2 {
		t.Fatalf("the scripted run %s gave %d traces; want one of 2 states", modelStartModule, len(traces))
	}
	vars := modelVarsOf(t, traces[0])
	if vars.control == "" {
		t.Fatalf("the scripted run %s records no perProject among its variables %v", modelStartModule, traces[0].Vars)
	}
	start, err := readControl(traces[0].States[0], vars.control)
	if err == nil && start == nil {
		err = errors.New("the start records no rank control")
	}
	if err != nil {
		t.Fatalf("read the start of %s: %v", modelStartModule, err)
	}
	return start
}

// readControl is the rank control state records in the variable name: nil where the trace records none (name "") or
// the state records none present, with the error of a control that could not be read. It is read apart from the
// state's posts, since a replay needs it only where the posts are new (rankControls.of).
func readControl(state modelreplay.State, name string) (*modelControl, error) {
	if name == "" {
		return nil, nil
	}
	d := &modelDecoder{}
	c := d.control(state.Vars[name], name)
	if d.err != nil {
		return nil, d.err
	}
	return c, nil
}

// rankControls finds the rank control of a state's posts (Verification v28). A replay module records, in each state,
// the control of the facts an evaluation of the state before posts (merge_window.qnt, perProjectOf), and at the start
// that of the start's posts. A state's posts are new where the state's own control names their facts; a state that
// posts the last posts' facts, stale posts, keeps the last control; and last starts as the control of a trace that
// records none (the saved race). A control serves only posts on its own facts, so no control is read for posts it was
// not computed for, and posts with none fail.
type rankControls struct{ last *modelControl }

func (r *rankControls) of(facts modelFacts, own *modelControl, ownErr error) (*modelControl, error) {
	switch {
	case own != nil && reflect.DeepEqual(own.facts, facts):
		r.last = own
	case r.last != nil && reflect.DeepEqual(r.last.facts, facts):
	case ownErr != nil:
		return nil, fmt.Errorf("read the rank control of the posts: %w", ownErr)
	default:
		return nil, errors.New("no rank control names the facts the posts were computed from: neither the state's own, of the facts an evaluation of the state before posts, nor the last posts'")
	}
	return r.last, nil
}

// replayModelVerdicts compares every state of trace that posts a verdict with the verdict function: every head and
// every pull request of the state, on the facts its posts were computed from, and against the rank control of those
// facts (rankControls): the trace's own perProject, or, for a trace that records none (the saved race), start, the
// control of the model's start. A known failure of the rank (compareModelHead) is counted apart, logged once, and the
// replay goes on through the state and the trace (Verification v28, c-conformance). It fails at the first state with
// any other difference, and fails a trace in which no state posts a verdict. seen, when set, is given each post
// compared with no difference but a known failure.
func replayModelVerdicts(t *testing.T, trace modelreplay.Trace, count *modelReplayCount, seen func(modelPost), start *modelControl) {
	t.Helper()
	vars := modelVarsOf(t, trace)
	if vars.control == "" && start == nil {
		t.Fatalf("%s records no perProject, so the replay has no rank control for its posts", trace.Name)
	}
	controls := rankControls{last: start}
	posted := 0
	modelreplay.Replay(t, trace, func(state modelreplay.State) error {
		d := &modelDecoder{}
		posts := d.posts(state.Vars[vars.state])
		if d.err != nil {
			return fmt.Errorf("read the model's state: %w", d.err)
		}
		if len(posts) == 0 {
			return nil
		}
		posted++
		facts := posts[0].facts
		for _, p := range posts[1:] {
			if !reflect.DeepEqual(p.facts, facts) {
				return fmt.Errorf("heads %d and %d carry verdicts of different facts, which one evaluation does not post", posts[0].head, p.head)
			}
		}
		own, ownErr := readControl(state, vars.control)
		control, err := controls.of(facts, own, ownErr)
		if err != nil {
			return err
		}
		known, err := compareModelPosts(posts, facts, control, count, seen)
		for _, k := range known {
			count.rank.log(t, fmt.Sprintf("%+v|%s", facts, k), fmt.Sprintf("%s state %d (%s): %s", trace.Name, state.Index, state.Action, k))
		}
		if err != nil {
			return err
		}
		count.states++
		return nil
	})
	if posted == 0 {
		t.Fatalf("could not compare: no state of %s posts a verdict", trace.Name)
	}
}

// compareModelPosts compares every verdict the model posts in one state, all on the facts given, with the code's
// (codeEvaluation) and the rank control's (compareJudged), and the code's admission list with the one the posts
// imply (compareAdmissions). One evaluation posts every head (merge_window.qnt, evaluateWith and startState), so the
// posts of a state share their facts. It answers each known failure of the rank, and an error naming every other
// difference.
func compareModelPosts(posts []modelPost, facts modelFacts, control *modelControl, count *modelReplayCount, seen func(modelPost)) ([]string, error) {
	evaluation, err := codeEvaluation(facts)
	if err != nil {
		return nil, err
	}
	judged, err := byModelHead(evaluation.Heads)
	if err != nil {
		return nil, err
	}
	known, err := compareJudged(posts, control, judged, count, seen)
	admitted, differences := compareAdmissions(posts, control, evaluation.Admissions, count)
	known = append(known, admitted...)
	if len(differences) > 0 {
		err = errors.Join(err, errors.New(strings.Join(differences, "; ")))
	}
	return known, err
}

// codeEvaluation is the window's evaluation of the model's facts f: Evaluate of f's snapshot, with the conflict
// worker's answer to every question Needed asks of it taken from f.
func codeEvaluation(f modelFacts) (mergewindow.Evaluation, error) {
	snapshot, err := modelSnapshot(f)
	if err != nil {
		return mergewindow.Evaluation{}, err
	}
	answers, err := modelAnswers(snapshot, f)
	if err != nil {
		return mergewindow.Evaluation{}, err
	}
	return mergewindow.Evaluate(snapshot, answers), nil
}

// codeVerdicts is the window's verdict of each head on the model's facts f, by model head (codeEvaluation).
func codeVerdicts(f modelFacts) (map[int]mergewindow.HeadVerdict, error) {
	evaluation, err := codeEvaluation(f)
	if err != nil {
		return nil, err
	}
	return byModelHead(evaluation.Heads)
}

// byModelHead is the code's head verdicts, by model head.
func byModelHead(heads []mergewindow.HeadVerdict) (map[int]mergewindow.HeadVerdict, error) {
	judged := map[int]mergewindow.HeadVerdict{}
	for _, v := range heads {
		head, ok := modelCommitOf(v.Head)
		if !ok {
			return nil, fmt.Errorf("the code judged %q, which is no model head", v.Head)
		}
		judged[head] = v
	}
	return judged, nil
}

// compareJudged compares judged, the code's verdict of each head, with posts, the model's verdicts of one state, and
// with control, the rank control of their facts: the code must judge exactly the heads the model posts, and then every
// head is compared (compareModelHead), also after one holds a known failure of the rank. It answers each known failure,
// and an error naming every other difference of the state.
func compareJudged(posts []modelPost, control *modelControl, judged map[int]mergewindow.HeadVerdict, count *modelReplayCount, seen func(modelPost)) ([]string, error) {
	want := make([]int, 0, len(posts))
	for _, p := range posts {
		want = append(want, p.head)
	}
	if got := sortedKeys(judged); !slices.Equal(want, got) {
		count.rank.count(differs, crossProjectGap)
		return nil, fmt.Errorf("the model posts verdicts at heads %v, and the code judges heads %v", want, got)
	}
	var known, differences []string
	for _, p := range posts {
		cv, ok := control.at(p)
		if !ok {
			count.rank.count(differs, gapOf(p.facts))
			differences = append(differences, fmt.Sprintf("head %d: the rank control has no verdict here", p.head))
			continue
		}
		k, d := compareModelHead(p, cv, judged[p.head], count)
		count.heads++
		count.on(p.facts)
		count.post(p)
		for _, s := range k {
			known = append(known, fmt.Sprintf("head %d: %s", p.head, s))
		}
		for _, s := range d {
			differences = append(differences, fmt.Sprintf("head %d: %s", p.head, s))
		}
		if len(d) == 0 && seen != nil {
			seen(p)
		}
	}
	if len(differences) > 0 {
		return known, errors.New(strings.Join(differences, "; "))
	}
	return known, nil
}

// modelKinds is the model's name of each verdict kind the window gives a pull request, and the one table of those
// names: the model calls the code's WaitsForCap, WaitsForLayer and GivesWay waits-for-cap, waits-for-layer and
// gives-way (README, "Trace contract for the Go replays"). The model has no ConflictsWithBase (README, "Record
// coverage and gaps") and no merge group, so the code's verdict of either kind matches no model verdict.
var modelKinds = map[mergewindow.VerdictKind]string{
	mergewindow.Free: "free", mergewindow.Held: "held", mergewindow.NotJudged: "not-judged", mergewindow.Queued: "queued",
	mergewindow.WaitsForCap: "waits-for-cap", mergewindow.WaitsForLayer: "waits-for-layer", mergewindow.GivesWay: "gives-way",
}

// compareModelHead compares the code's verdict of one head with the model's post there, comparison by comparison: the
// pull requests at it, each one's verdict (memberView), and the head's check (headView). Each comparison agrees; or it
// is a known failure of the rank, where the model's answer differs and the code gives control's, the head's verdict
// under the code's rank (classify); or it differs. It answers each known failure and each difference, and counts each
// comparison. The pull requests at the head are never a known failure, since no rank decides which pull requests a
// head's verdict judges.
func compareModelHead(want modelPost, control modelVerdict, got mergewindow.HeadVerdict, count *modelReplayCount) (known, differences []string) {
	gap := gapOf(want.facts)
	members := map[int]mergewindow.PullRequestVerdict{}
	for _, v := range got.PullRequests {
		if _, twice := members[v.Number]; twice {
			differences = append(differences, fmt.Sprintf("the code gives #%d two verdicts", v.Number))
		}
		members[v.Number] = v
	}
	numbers := sortedKeys(want.members)
	if got := sortedKeys(members); !slices.Equal(numbers, got) {
		count.rank.count(differs, gap)
		return known, append(differences, fmt.Sprintf("the model judges pull requests %v here, and the code %v", numbers, got))
	}
	for _, n := range numbers {
		model, err := modelView(want.members[n])
		if err != nil {
			count.rank.count(differs, gap)
			differences = append(differences, fmt.Sprintf("#%d: %v", n, err))
			continue
		}
		code, err := codeView(members[n])
		if err != nil {
			count.rank.count(differs, gap)
			differences = append(differences, fmt.Sprintf("#%d: %v", n, err))
			continue
		}
		ctl, ctlErr := modelView(control.members[n])
		_, hasControl := control.members[n]
		hasControl = hasControl && ctlErr == nil
		o := classify(model, ctl, code, hasControl, memberView.equal)
		count.rank.count(o, gap)
		switch o {
		case agreed:
			count.member(want.members[n], want.facts)
		case knownRankFailure:
			known = append(known, fmt.Sprintf("#%d: a known failure of the rank (%s): the model says %s; the code says %s, the rank control's verdict (%q)",
				n, gap, model, code, members[n].Unread))
		default:
			says := "has no verdict of it"
			if hasControl {
				says = "says " + ctl.String()
			}
			differences = append(differences, fmt.Sprintf("#%d: the model says %s; the code says %s (%q); the rank control %s",
				n, model, code, members[n].Unread, says))
		}
	}
	check := headView{passes: got.Conclusion == "success", kept: got.Kept}
	o := classify(headView{passes: want.passes}, headView{passes: control.passes}, check, true, func(a, b headView) bool { return a == b })
	count.rank.count(o, gap)
	switch o {
	case knownRankFailure:
		known = append(known, fmt.Sprintf("a known failure of the rank (%s): the model's verdict passes is %t, and the code's conclusion is %q, the rank control's",
			gap, want.passes, got.Conclusion))
	case differs:
		kept := ""
		if got.Kept {
			kept = ", and it keeps the run published there, which no model verdict keeps"
		}
		differences = append(differences, fmt.Sprintf("the model's verdict passes is %t, and the code's conclusion is %q%s", want.passes, got.Conclusion, kept))
	}
	return known, differences
}

// headView is a head's check as the model and the code can both say it: whether it passes, and whether the code keeps
// the run published there as it is (HeadVerdict.Kept). A keep needs a pull request the recorded queue names whose
// queue move waits for a read, with a run published at its head (queuecap.go, keptAsRecorded: queuePlaceUnread and
// Snapshot.Published). The model has no unread queue place (README, "Record coverage and gaps"), so it keeps no run:
// its verdict and the rank control's are each kept false, and modelSnapshot marks no queue place unread and
// publishes no run.
type headView struct{ passes, kept bool }

// memberView is one pull request's verdict as the model and the code can both say it: its kind, its conflict holders
// as a set of numbers (the code keeps one per holder and layer head), its order holders as a set of issues and reasons,
// apart from them, its unread facts by category, and the predecessors its check cannot enforce while a queued pull
// request stays at its head, each sorted; and what it waits on under the queue cap: a place, by the queue's length,
// its cap and how many wait above it (Wait), or a layer below it (LowerLayer), zero for every other verdict.
type memberView struct {
	kind         string
	holders      []int
	orderHolders []modelOrderHolder
	unread       []string
	unenforced   []string
	wait         mergewindow.CapWait
	lowerLayer   int
}

func (a memberView) equal(b memberView) bool {
	return a.kind == b.kind && slices.Equal(a.holders, b.holders) && slices.Equal(a.orderHolders, b.orderHolders) &&
		slices.Equal(a.unread, b.unread) && slices.Equal(a.unenforced, b.unenforced) && a.wait == b.wait && a.lowerLayer == b.lowerLayer
}

func (a memberView) String() string {
	s := fmt.Sprintf("%s, held by %v and for the merge order of %v, unread %v, unenforced %v", a.kind, a.holders, a.orderHolders, a.unread, a.unenforced)
	if a.wait != (mergewindow.CapWait{}) {
		s += fmt.Sprintf(", waiting on a queue of %d entries, its cap %d, with %d above", a.wait.Length, a.wait.Cap, a.wait.Above)
	}
	if a.lowerLayer != 0 {
		s += fmt.Sprintf(", waiting for the layer #%d", a.lowerLayer)
	}
	return s
}

// modelView is the model's verdict m of one pull request as a memberView.
func modelView(m modelMember) (memberView, error) {
	unread, err := modelUnreadCategories(m.unread)
	if err != nil {
		return memberView{}, err
	}
	return memberView{kind: m.kind, holders: m.holders, orderHolders: m.orderHolders, unread: unread, unenforced: m.unenforced,
		wait: m.wait, lowerLayer: m.lowerLayer}, nil
}

// codeView is the code's verdict v of one pull request as a memberView: a holder with no Reason is a conflict holder,
// and one with a Reason an order holder, its issue and that reason.
func codeView(v mergewindow.PullRequestVerdict) (memberView, error) {
	kind, ok := modelKinds[v.Kind]
	if !ok {
		return memberView{}, fmt.Errorf("the code's verdict kind %d is no kind of the model", v.Kind)
	}
	view := memberView{kind: kind, wait: v.Wait, lowerLayer: v.LowerLayer}
	for _, h := range v.Holders {
		if h.Reason == "" {
			if !slices.Contains(view.holders, h.Number) {
				view.holders = append(view.holders, h.Number)
			}
			continue
		}
		if o := (modelOrderHolder{issue: h.IssueKey, reason: h.Reason}); !slices.Contains(view.orderHolders, o) {
			view.orderHolders = append(view.orderHolders, o)
		}
	}
	slices.Sort(view.holders)
	slices.SortFunc(view.orderHolders, modelOrderHolder.compare)
	unread, err := codeUnreadCategories(v.Unread)
	if err != nil {
		return memberView{}, err
	}
	view.unread = unread
	view.unenforced = slices.Sorted(slices.Values(v.Unenforced))
	return view, nil
}

// admissionWant is the admission list's entries at one head that a model verdict there implies: the kind of each pull
// request listed, by number, in the model's names (modelKinds). maybe is where the model's verdict cannot say whether
// the cap judged the head, so the list may hold each of those entries, or none of them.
type admissionWant struct {
	kinds map[int]string
	maybe bool
}

// modelAdmissions is the admission list's entries at head that the model's verdict members there imply, on facts f.
// The list holds each pull request every rule of the window but the queue cap frees (mergewindow.Evaluation), as the
// model's cap takes them (merge_window.qnt, capIn): at a head where an open request is queued (queuedAt), each subject
// not queued, which takes a place first whatever its verdict, listed free, since that head's check passes for the
// stay; and at a head the cap judges (capCandidate: every other rule frees each subject at it), each subject, with the
// verdict the cap gives it, free where the repository has no cap. The cap changes no other head's verdict, and gives
// every subject at a head it judges one verdict: so a head whose subjects are each free, or each wait for the cap or
// for a layer, is one it judges, and a head with a subject held, given way, or Not judged on a fact other than a rank
// is not. A head whose subjects are each Not judged on a rank alone, under a cap, is either: the cap's, where every
// other rule frees the head and a rank it takes places at was not read (capUnreadAt), or another rule's. The model's
// verdict cannot tell the two apart (maybe).
func modelAdmissions(f modelFacts, head int, members map[int]modelMember) admissionWant {
	want := admissionWant{kinds: map[int]string{}}
	queued := false
	for _, p := range f.prs {
		queued = queued || p.status == "open" && p.head == head && p.queued
	}
	if queued {
		for n := range members {
			if !f.prs[n].queued {
				want.kinds[n] = "free"
			}
		}
		return want
	}
	judged, rankOnly := true, f.queueCap > 0
	for _, m := range members {
		judged = judged && (m.kind == "free" || m.kind == "waits-for-cap" || m.kind == "waits-for-layer")
		rankOnly = rankOnly && m.kind == "not-judged" && len(m.holders) == 0 && len(m.orderHolders) == 0 && len(m.unread) > 0 &&
			!slices.ContainsFunc(m.unread, func(u string) bool { return u != "rank" && u != "issue" })
	}
	switch {
	case judged:
		for n, m := range members {
			want.kinds[n] = m.kind
		}
	case rankOnly:
		for n := range members {
			want.kinds[n] = "not-judged"
		}
		want.maybe = true
	}
	return want
}

// allows is whether got, the code's entries at the head by number, are entries w allows.
func (w admissionWant) allows(got map[int]string) bool {
	return maps.Equal(w.kinds, got) || w.maybe && len(got) == 0
}

func (w admissionWant) String() string {
	if w.maybe {
		return fmt.Sprintf("%v or none", w.kinds)
	}
	return fmt.Sprint(w.kinds)
}

// compareAdmissions compares the code's admission list with the entries the model's posts imply (modelAdmissions),
// head by head, as compareModelHead compares a verdict: a head's entries agree; or they are a known failure of the
// rank, where the code lists what the rank control's verdict there implies; or they differ. An entry at a head the
// model posts no verdict at, a pull request listed twice, a kind the model does not name, and a time of readiness
// (Since), of which the model records none (README, "The queue cap and the read gap"), each differ too. The list's
// order and its text (Reason, Rank, Readiness) are not compared: the model has no admission list (README, "The queue
// cap and the read gap"), and its verdicts imply only which pull requests the list holds, and each one's kind. It
// answers each known failure and each difference, and counts each head (admissionTally).
func compareAdmissions(posts []modelPost, control *modelControl, admissions []mergewindow.Admission, count *modelReplayCount) (known, differences []string) {
	listed := map[int]map[int]string{}
	for _, a := range admissions {
		head, ok := modelCommitOf(a.Head)
		kind, named := modelKinds[a.Kind]
		switch {
		case !ok:
			differences = append(differences, fmt.Sprintf("the admission list: the code lists #%d at %q, which is no model head", a.Number, a.Head))
			continue
		case !named:
			differences = append(differences, fmt.Sprintf("head %d: the admission list: the code lists #%d as the kind %d, which is no kind of the model", head, a.Number, a.Kind))
			continue
		case !a.Since.IsZero():
			differences = append(differences, fmt.Sprintf("head %d: the admission list: the code lists #%d ready since %s, and the model records no time of readiness",
				head, a.Number, a.Since.Format(time.RFC3339)))
		}
		if listed[head] == nil {
			listed[head] = map[int]string{}
		}
		if _, twice := listed[head][a.Number]; twice {
			differences = append(differences, fmt.Sprintf("head %d: the admission list: the code lists #%d twice", head, a.Number))
		}
		listed[head][a.Number] = kind
	}
	posted := map[int]bool{}
	for _, p := range posts {
		posted[p.head] = true
		got := listed[p.head]
		if got == nil {
			got = map[int]string{}
		}
		want := modelAdmissions(p.facts, p.head, p.members)
		cv, hasControl := control.at(p)
		count.admissions.compared++
		switch {
		case want.allows(got) && want.maybe:
			count.admissions.undecided++
		case want.allows(got):
			count.admissions.agreed++
		case hasControl && modelAdmissions(p.facts, p.head, cv.members).allows(got):
			count.admissions.known++
			known = append(known, fmt.Sprintf("head %d: the admission list: a known failure of the rank (%s): the model's verdict lists %s; the code lists %v, as the rank control's verdict does",
				p.head, gapOf(p.facts), want, got))
		default:
			count.admissions.differed++
			differences = append(differences, fmt.Sprintf("head %d: the admission list: the model's verdict lists %s; the code lists %v", p.head, want, got))
		}
	}
	for _, head := range sortedKeys(listed) {
		if !posted[head] {
			differences = append(differences, fmt.Sprintf("the admission list: the code lists %v at head %d, where the model posts no verdict", listed[head], head))
		}
	}
	return known, differences
}

// rankOutcome is how one comparison of the code with the model came out (Verification v28).
type rankOutcome int

const (
	// agreed: the code gives the model's answer.
	agreed rankOutcome = iota
	// knownRankFailure: the code gives the rank control's answer, the model's own rule under the code's rank, where
	// the model's answer differs: a failure that one of the two rank gaps causes, and never an agreement.
	knownRankFailure
	// differs: the code gives another answer, which fails the replay.
	differs
)

// classify is the outcome of one comparison: the code's answer against the model's, then against the rank control's
// where there is one (hasControl). A difference is a known failure only where the code gives the control's answer, and
// the control differs from the model only by the rank, so a difference the rank does not cause, where the control's
// answer is the model's, always differs, also in a head or a state that holds a known failure.
func classify[T any](model, control, code T, hasControl bool, equal func(a, b T) bool) rankOutcome {
	switch {
	case equal(code, model):
		return agreed
	case hasControl && equal(code, control):
		return knownRankFailure
	}
	return differs
}

// rankGap is which of the two rank gaps of Verification v28 a known failure is of, by the facts' rank setting: the
// window's code ranks two projects' issues of one priority equal, where the priority-first setting orders them by
// board rank; and it has no board-rank-alone setting, under which the model orders by board rank alone.
type rankGap string

const (
	crossProjectGap rankGap = "two projects' issues of one priority ranked equal"
	boardAloneGap   rankGap = "no board-rank-alone setting"
)

func gapOf(f modelFacts) rankGap {
	if f.rankOrder == modelBoardAlone {
		return boardAloneGap
	}
	return crossProjectGap
}

// rankTally counts each comparison a replay makes (Verification v28): it agreed; or it is a known failure of one of the
// two rank gaps, which never counts as agreement; or it differs otherwise, which fails the replay. logged holds each
// known failure logged, so stale posts compared again in later states log it once. A tally that keeps its known
// failures (keep), one replay's among replays that run at once, logs none: kept holds each in the order the replay
// met it, and merge logs them, so a test logs each known failure once, where a run of its replays one after another
// would.
type rankTally struct {
	compared, agreed, differed int
	known                      map[rankGap]int
	logged                     map[string]bool
	keep                       bool
	kept                       []keptFailure
}

// keptFailure is a known failure a tally kept: the key it is logged once by, and its line.
type keptFailure struct{ key, line string }

func newRankTally() rankTally { return rankTally{known: map[rankGap]int{}, logged: map[string]bool{}} }

// count counts one comparison's outcome, a known failure under gap.
func (r *rankTally) count(o rankOutcome, gap rankGap) {
	r.compared++
	switch o {
	case agreed:
		r.agreed++
	case knownRankFailure:
		r.known[gap]++
	default:
		r.differed++
	}
}

// log logs line, a known failure, the first time the replay meets it by key; a tally that keeps its known failures
// keeps it instead.
func (r *rankTally) log(t *testing.T, key, line string) {
	t.Helper()
	if r.logged[key] {
		return
	}
	r.logged[key] = true
	if r.keep {
		r.kept = append(r.kept, keptFailure{key: key, line: line})
		return
	}
	t.Log(line)
}

// merge adds o, the tally of a replay that ran apart from r's, to r, and logs each known failure o kept that r has
// not logged, in the order o met them. A test that merges its replays' tallies in the order it starts them logs the
// lines a run of them one after another logs.
func (r *rankTally) merge(t *testing.T, o *rankTally) {
	t.Helper()
	r.compared += o.compared
	r.agreed += o.agreed
	r.differed += o.differed
	for gap, n := range o.known {
		r.known[gap] += n
	}
	for _, k := range o.kept {
		r.log(t, k.key, k.line)
	}
}

func (r *rankTally) knownFailures() int {
	n := 0
	for _, k := range r.known {
		n += k
	}
	return n
}

// report logs what's denominators (Verification v28): every comparison, those that agreed, the known failures of each
// rank gap and the comparisons that differed otherwise; and the full result, which stays FAIL while a known failure
// remains, since a PASS of the test covers every comparison but the known failures, and claims no more.
func (r *rankTally) report(t *testing.T, what string) {
	t.Helper()
	t.Logf("%s: %d comparisons: %d agree with the model; %d are known failures of the rank, none of them counted as agreement (%d where %s, %d with %s); %d differ otherwise",
		what, r.compared, r.agreed, r.knownFailures(), r.known[crossProjectGap], crossProjectGap, r.known[boardAloneGap], boardAloneGap, r.differed)
	if n := r.knownFailures(); n > 0 {
		t.Logf("%s, full conformance: FAIL: %d comparisons give the rank control's verdict, not the model's, until INFRA-6648's change to CompareRank is on the base; this test's result covers every other comparison and claims no full conformance (Verification v28)",
			what, n)
		return
	}
	t.Logf("%s, full conformance: not claimed: this run compared no known failure of the rank, and the test covers only what Verification v28 scopes it to", what)
}

// codeUnreadCategories is the category of each unread fact the code names, each once, sorted. The
// model names facts by category (README, "Record coverage and gaps"); the code names them in the text
// its check run shows, which judge, Ready and BuildSnapshot write. A subject's own readiness fact that
// was not read is the text Ready gives it (ready.go, approvalReadiness: "the state of #n at <head>",
// "the reviews of #n", "the checks of #n at <head>"), which judge adds to the subject's own unread
// facts (window.go, judge: unread.add(w.readiness[i].Unread)); each is the category of its first
// words, as the model's own unread readiness fact is (modelUnreadCategories). A fact of the explicit
// merge order that was not read is the model's one fact `order`: the relation, or a unit's order, not
// read (MergeOrderNotRead), and a predecessor's completion not read, "the merge of <issue>" (order.go,
// mergeFact). A repository the window cannot judge as a whole is the model's one fact `repository`: one
// never read completely, "GitHub not read yet", or one whose last complete read is older than
// GitHubReadBound, "GitHub not read since <time>" (snapshot.go, notReadYet and giveWay), which judge names
// for each subject not queued (window.go, judge: unread: []string{w.s.Unread}).
func codeUnreadCategories(facts []string) ([]string, error) {
	var categories []string
	for _, fact := range facts {
		var category string
		switch {
		case strings.HasPrefix(fact, "the stack of #"):
			category = "stack"
		case strings.HasPrefix(fact, "the state of #"):
			category = "state"
		case strings.HasPrefix(fact, "the conflict of #"):
			category = "conflict"
		case strings.HasPrefix(fact, "the Dispatch issue of #"):
			category = "issue"
		case strings.HasPrefix(fact, "the reviews of #"):
			category = "reviews"
		case strings.HasPrefix(fact, "the checks of #"):
			category = "checks"
		case fact == mergewindow.MergeOrderNotRead, strings.HasPrefix(fact, "the merge of "):
			category = "order"
		case fact == "GitHub not read yet", strings.HasPrefix(fact, "GitHub not read since "):
			category = "repository"
		default:
			return nil, fmt.Errorf("the code names the unread fact %q, which no category of the model names", fact)
		}
		if !slices.Contains(categories, category) {
			categories = append(categories, category)
		}
	}
	slices.Sort(categories)
	return categories, nil
}

// modelUnreadCategories is the category of each unread fact a model verdict names, each once, sorted.
// The model's refused read of a rank and its refused read of an issue link are one fact in the code:
// Dispatch holds no answer for the issue the head names, which BuildSnapshot names "the Dispatch
// issue of #n" (modelSnapshot projects both so). A subject's own unread readiness fact, `reviews` or
// `checks` (merge_window.qnt, readiness), joins its verdict's unread facts (judgeRun's ownUnread, R8),
// as Ready's "the reviews of #n" and "the checks of #n at <head>" join the code's (window.go, judge),
// so each is the category of that name in both. `order` is every fact of the explicit merge order
// that was not read (merge_window.qnt, orderPartWith). `repository` is the repository as a whole, which
// the model's verdict names while it gives way or was never read (merge_window.qnt, judgeIn and
// wholeRepoKind).
func modelUnreadCategories(facts []string) ([]string, error) {
	var categories []string
	for _, fact := range facts {
		category := fact
		switch fact {
		case "stack", "state", "conflict", "issue", "reviews", "checks", "order", "repository":
		case "rank":
			category = "issue"
		default:
			return nil, fmt.Errorf("the model names the unread fact %q, which the replay does not map", fact)
		}
		if !slices.Contains(categories, category) {
			categories = append(categories, category)
		}
	}
	slices.Sort(categories)
	return categories, nil
}

// The model's trunk and its one required check: TRUNK and REQUIRED in merge_window.qnt.
const (
	modelTrunk    = "main"
	modelRequired = "ci-ok"
)

// modelNoPriority is the model's priority of an issue with no priority: 5, after every priority it
// assigns (merge_window.qnt, noPriority; README, "Record coverage and gaps").
const modelNoPriority = 5

// The model's two rank settings (merge_window.qnt, PRIORITY_FIRST and BOARD_ALONE; the window's spec, R19), of
// which CompareRank has the first alone, and its read gap (READ_GAP): READ_GAP read gaps are GitHubReadBound, so
// an age of READ_GAP is at the bound and one past it gives way (R8).
const (
	modelPriorityFirst = "priority-first"
	modelBoardAlone    = "board-alone"
	modelReadGap       = 1
)

// modelNow is the time the replay builds its snapshots at, which the model's read age counts back from
// (modelSnapshot).
var modelNow = time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)

// modelCommitPrefix begins the SHA the replay gives each model commit: heads, approved commits and
// checks heads.
const modelCommitPrefix = "model-commit-"

func modelCommit(c int) string { return modelCommitPrefix + strconv.Itoa(c) }

func modelCommitOf(sha string) (int, bool) {
	rest, ok := strings.CutPrefix(sha, modelCommitPrefix)
	if !ok {
		return 0, false
	}
	c, err := strconv.Atoi(rest)
	return c, err == nil
}

// modelPullUnread is the production name of each unread fact the model keeps on a pull request.
var modelPullUnread = map[string]string{"reviews": mergewindow.UnreadReviews, "checks": mergewindow.UnreadChecks}

// modelSnapshot is the snapshot the window reads for the model's facts f, built by BuildSnapshot from
// the records Dispatch would hold, at modelNow. Only open pull requests are in it, as LoadWindowSnapshot
// reads them. A stack read the model marks refused (stackKnown false) is the row production keeps after a
// refused read (delivery/window_reconcile.go, then LoadWindowSnapshot): the earlier stack, read at the head
// and base the read did not change, with `stack` unread. A rank the model marks unread is an issue
// Dispatch holds no answer for, or a link no read has decided where the model names no issue.
//
// The queue cap is the repository's setting (QueueCaps.Apply), none where the model's is 0. The model's
// read age counts read gaps since the repository's last complete read (merge_window.qnt, readAge and
// READ_GAP): that read began readAge gaps of GitHubReadBound / READ_GAP before modelNow, so `now - ReadAt
// > GitHubReadBound` holds exactly past READ_GAP. It read the merge queue too (QueueReadAt), whose entries
// are the pull requests the facts hold queued, every one counted (merge_window.qnt, queueLength), in
// number order. A repository the model never read completely (everRead false) has no complete read and no
// queue read, and the window began to watch it (watched_at) readAge gaps before modelNow
// (GiveWayUnreadSince). The model has no unread queue place (README, "Record coverage and gaps"), so no
// queue move waits for a read and no run is published for one (Snapshot.Published, nil).
//
// The explicit merge order is the input LoadWindowSnapshot reads, through merge_order_test.go's ordered,
// with the repository's coverage enforced, which the model assumes (README, "Explicit merge order"): a
// failed read of the relation (ordersKnown false) is OrderUnread, with no order and no completion read;
// else each issue has its order read, and each predecessor its completion: complete, pending, or, where
// its read failed (completionUnread), none, a completion no read answered, whatever an earlier read found.
// Facts with no order give a snapshot with no order to apply (hasOrder in order.go).
func modelSnapshot(f modelFacts) (mergewindow.Snapshot, error) {
	now := modelNow
	read := now.Add(-time.Duration(f.readAge) * mergewindow.GitHubReadBound / modelReadGap)
	in := mergewindow.SnapshotInput{
		Repo: "acme/widgets", DefaultBranch: modelTrunk, BaseSHA: "model-base-" + strconv.Itoa(f.base),
		RequiredChecks: []string{modelRequired}, Issues: map[string]mergewindow.IssueFacts{},
	}
	if f.everRead {
		in.ReadAt, in.QueueReadAt = &read, &read
	}
	for _, n := range sortedKeys(f.prs) {
		if p := f.prs[n]; p.queued {
			in.Queue = append(in.Queue, mergewindow.QueueEntry{Number: n, Position: len(in.Queue) + 1, Head: modelCommit(p.head)})
		}
	}
	unheld := map[string]int{}
	for _, n := range sortedKeys(f.prs) {
		p := f.prs[n]
		switch {
		case p.number != n:
			return mergewindow.Snapshot{}, fmt.Errorf("the model's pull request %d is numbered %d", n, p.number)
		case p.status == "closed" || p.status == "landed":
			continue
		case p.status != "open":
			return mergewindow.Snapshot{}, fmt.Errorf("#%d has the status %q, which the model does not declare", n, p.status)
		}
		pr := mergewindow.PullRequest{
			Number: n, Head: modelCommit(p.head), FactsHead: modelCommit(p.factsHead), HeadRef: p.headRef, BaseRef: p.baseRef,
			Draft: p.draft, Queued: p.queued, FailedChecks: p.failedChecks, StackKnown: true,
		}
		if p.checksHead != 0 {
			pr.ChecksHead = modelCommit(p.checksHead)
		}
		for _, c := range p.approvals {
			pr.Approvals = append(pr.Approvals, mergewindow.Approval{Reviewer: "model", Commit: modelCommit(c)})
		}
		for _, c := range p.carriedFrom {
			if slices.Contains(p.resolvedFrom, c) {
				continue
			}
			if pr.CarriedFrom == nil {
				pr.CarriedFrom = map[string]bool{}
			}
			pr.CarriedFrom[modelCommit(c)] = true
		}
		if p.stack != 0 {
			pr.Stack = &mergewindow.StackPlace{Number: p.stack, Trunk: modelTrunk}
		}
		for _, fact := range p.unread {
			name, ok := modelPullUnread[fact]
			if !ok {
				return mergewindow.Snapshot{}, fmt.Errorf("#%d has the unread fact %q, which the replay does not map", n, fact)
			}
			pr.Unread = append(pr.Unread, name)
		}
		if !p.stackKnown {
			pr.Unread = append(pr.Unread, mergewindow.UnreadStack)
		}
		in.PullRequests = append(in.PullRequests, mergewindow.SnapshotPullRequest{PullRequest: pr})
		row := &in.PullRequests[len(in.PullRequests)-1]
		// A rank read again after a refused read keeps that read's name in unread (merge_window.qnt,
		// reranked), which nothing reads while the rank is known.
		r := p.rank
		switch {
		case !r.known && r.unread != "rank" && r.unread != "issue":
			return mergewindow.Snapshot{}, fmt.Errorf("#%d's rank was not read, with the unread fact %q, which the replay does not map", n, r.unread)
		case r.hasIssue && r.issueKey == "":
			return mergewindow.Snapshot{}, fmt.Errorf("#%d's rank has an issue with no key", n)
		case !r.known && r.hasIssue:
			// The head names an issue Dispatch holds no answer for.
			row.IssueKey, row.CheckedAt = r.issueKey, &now
			unheld[r.issueKey] = n
		case !r.known:
			// The head names no issue, and no read has decided its link.
		case !r.hasIssue:
			// A read decided the head names no issue.
			row.CheckedAt = &now
		default:
			issue := mergewindow.IssueFacts{Project: r.project, Rank: r.boardRank}
			if r.priority != modelNoPriority {
				priority := r.priority
				issue.Priority = &priority
			}
			if held, ok := in.Issues[r.issueKey]; ok && !reflect.DeepEqual(held, issue) {
				return mergewindow.Snapshot{}, fmt.Errorf("the model gives issue %s two ranks, which one Dispatch issue cannot have", r.issueKey)
			}
			in.Issues[r.issueKey] = issue
			row.IssueKey, row.CheckedAt = r.issueKey, &now
		}
	}
	for key, n := range unheld {
		if _, ok := in.Issues[key]; ok {
			return mergewindow.Snapshot{}, fmt.Errorf("#%d's rank was not read, but the rank of its issue %s was", n, key)
		}
	}
	s := mergewindow.BuildSnapshot(in, now)
	if !f.everRead {
		s = mergewindow.GiveWayUnreadSince(s, read, now)
	}
	if f.queueCap > 0 {
		s = mergewindow.QueueCaps{s.Repo: f.queueCap}.Apply(s)
	}
	if !f.ordersKnown {
		s.OrderUnread = mergewindow.MergeOrderNotRead
		s.Coverage = mergewindow.Coverage{Enforced: true}
		return s, nil
	}
	o := order{after: map[string][]string{}, unknown: f.completionUnread}
	for e := range f.mergeAfter {
		o.after[e[0]] = append(o.after[e[0]], e[1])
	}
	for _, k := range f.complete {
		if !slices.Contains(f.completionUnread, k) {
			o.done = append(o.done, k)
		}
	}
	return ordered(s, o), nil
}

// modelAnswers is the conflict worker's answer to every question Needed asks of s, from the model's
// facts f: an error where the model holds the pair's answer unread, a conflict where its relation has
// the pair, and clean otherwise. The model's answer for a layer does not depend on the layer below it
// (README, "Record coverage and gaps"), so Below is not read.
func modelAnswers(s mergewindow.Snapshot, f modelFacts) (mergewindow.Answers, error) {
	a := mergewindow.Answers{}
	for _, q := range mergewindow.Needed(s) {
		head, headOK := modelCommitOf(q.Head)
		protected, protectedOK := modelCommitOf(q.Protected)
		if !headOK || !protectedOK {
			return nil, fmt.Errorf("the code asks about %q and %q, which are no model heads", q.Head, q.Protected)
		}
		pair := [2]int{head, protected}
		answer := conflicts.Answer{Question: q, Verdict: conflicts.VerdictClean, Files: []string{}, Method: conflicts.MethodVersion}
		switch {
		case f.unreadConflicts[pair]:
			answer.Verdict, answer.Error = conflicts.VerdictError, "the model's answer for this pair was not read"
		case f.conflicts[pair]:
			answer.Verdict, answer.Files = conflicts.VerdictConflict, []string{"model.txt"}
		}
		a[mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = answer
	}
	return a, nil
}

// modelUnreadKinds is every category of unread fact the conflict-only verdict replay must compare
// (codeUnreadCategories); TestExplicitOrderAgreesWithTheModel requires the explicit order's.
var modelUnreadKinds = []string{"checks", "conflict", "issue", "reviews", "stack", "state"}

// modelReplayCount counts what the replay compared, so a run that compared nothing of a kind fails.
// states and heads count comparisons: a state repeats the posts of the last evaluation until the next
// one, and every trace starts with the start's posts, so the same post is compared in many states.
// members, kinds, holders, queueHeld and unread count the pull request verdicts that agreed with the
// model; a known failure of the rank counts in none of them (Verification v28). distinct holds each post
// compared once, by its head, its facts and its verdict, and the distinct counts are of those posts' pull
// request verdicts. queueHeld counts the agreed pull request verdicts that name a holder queued in the
// facts the verdict was judged on, which R25 holds at any rank. capped, pastGap and neverRead count the
// head verdicts compared on facts with a queue cap, with a read age past the read gap, and of a
// repository never read completely. rank tallies every comparison: agreed, a known failure of the rank,
// or another difference (rankTally); admissions tallies the admission list's (compareAdmissions). A
// replay that runs at once with others counts on its own, and merge adds every field of it to the test's.
type modelReplayCount struct {
	states, heads, members, holders, queueHeld int
	capped, pastGap, neverRead                 int
	kinds, unread                              map[string]int // agreed pull request verdicts by kind, and naming each unread category
	distinct                                   map[string]modelPost
	distinctKinds                              map[string]int
	distinctUnread                             map[string]int
	rank                                       rankTally
	admissions                                 admissionTally
}

// admissionTally counts the admission list's comparisons, one for each head compared (compareAdmissions): those
// that agree with the entries the model's verdict implies; those where the model's verdict cannot say whether the
// cap judged the head and the code's entries are one of the two it allows (admissionWant.maybe), counted apart from
// agreement; the known failures of the rank; and those that differ otherwise.
type admissionTally struct{ compared, agreed, undecided, known, differed int }

func (a *admissionTally) add(b admissionTally) {
	a.compared += b.compared
	a.agreed += b.agreed
	a.undecided += b.undecided
	a.known += b.known
	a.differed += b.differed
}

func newModelReplayCount() *modelReplayCount {
	return &modelReplayCount{kinds: map[string]int{}, unread: map[string]int{}, distinct: map[string]modelPost{},
		distinctKinds: map[string]int{}, distinctUnread: map[string]int{}, rank: newRankTally()}
}

// member counts one pull request verdict that agreed with the model, judged on facts f.
func (c *modelReplayCount) member(v modelMember, f modelFacts) {
	c.members++
	c.kinds[v.kind]++
	if len(v.holders) > 0 {
		c.holders++
	}
	if slices.ContainsFunc(v.holders, func(q int) bool { return f.prs[q].queued }) {
		c.queueHeld++
	}
	categories, _ := modelUnreadCategories(v.unread)
	for _, category := range categories {
		c.unread[category]++
	}
}

// on counts a head verdict compared on facts f by the facts of the queue cap and the read gap.
func (c *modelReplayCount) on(f modelFacts) {
	if f.queueCap > 0 {
		c.capped++
	}
	if f.readAge > modelReadGap {
		c.pastGap++
	}
	if !f.everRead {
		c.neverRead++
	}
}

// post counts p, a post compared, once for each distinct post.
func (c *modelReplayCount) post(p modelPost) {
	c.distinctPost(fmt.Sprintf("%d %+v %+v %t", p.head, p.facts, p.members, p.passes), p)
}

// distinctPost counts p, the post of key, unless a post of key is counted already.
func (c *modelReplayCount) distinctPost(key string, p modelPost) {
	if _, ok := c.distinct[key]; ok {
		return
	}
	c.distinct[key] = p
	for _, n := range sortedKeys(p.members) {
		m := p.members[n]
		c.distinctKinds[m.kind]++
		categories, _ := modelUnreadCategories(m.unread)
		for _, category := range categories {
			c.distinctUnread[category]++
		}
	}
}

// merge adds o, the count of a replay that ran apart from c's, to c: every count, each distinct post of o's that c
// has not counted, the admission list's tally, and the rank's, whose known failures it logs (rankTally.merge).
func (c *modelReplayCount) merge(t *testing.T, o *modelReplayCount) {
	t.Helper()
	c.states += o.states
	c.heads += o.heads
	c.members += o.members
	c.holders += o.holders
	c.queueHeld += o.queueHeld
	c.capped += o.capped
	c.pastGap += o.pastGap
	c.neverRead += o.neverRead
	for kind, n := range o.kinds {
		c.kinds[kind] += n
	}
	for category, n := range o.unread {
		c.unread[category] += n
	}
	for key, p := range o.distinct {
		c.distinctPost(key, p)
	}
	c.admissions.add(o.admissions)
	c.rank.merge(t, &o.rank)
}

// summary logs what the replay compared, and its denominators and full result (rankTally.report).
func (c *modelReplayCount) summary(t *testing.T, what string) {
	t.Helper()
	t.Logf("%s compared %d states and %d head verdicts; %d pull request verdicts agreed with the model, by kind %v: %d naming a holder, %d naming a queued holder, naming each unread category %v",
		what, c.states, c.heads, c.members, c.kinds, c.holders, c.queueHeld, c.unread)
	t.Logf("of them, %d distinct posts, whose pull request verdicts are by kind %v, naming each unread category %v",
		len(c.distinct), c.distinctKinds, c.distinctUnread)
	t.Logf("%s, the queue cap and the read gap: %d head verdicts compared on facts with a queue cap, %d past the read gap, %d of a repository never read; pull request verdicts that agreed with the model: waits-for-cap %d, waits-for-layer %d, gives-way %d; of the distinct posts' pull request verdicts: waits-for-cap %d, waits-for-layer %d, gives-way %d",
		what, c.capped, c.pastGap, c.neverRead, c.kinds["waits-for-cap"], c.kinds["waits-for-layer"], c.kinds["gives-way"],
		c.distinctKinds["waits-for-cap"], c.distinctKinds["waits-for-layer"], c.distinctKinds["gives-way"])
	a := c.admissions
	t.Logf("%s, the admission list: %d heads compared: %d agree with the entries the model's verdict implies; %d where the model's verdict cannot say whether the cap judged the head, each Not judged on a rank alone, and the code lists all or none of them; %d are known failures of the rank; %d differ otherwise",
		what, a.compared, a.agreed, a.undecided, a.known, a.differed)
	c.rank.report(t, what)
}

// require fails the test unless the replay agreed with the model on a verdict of each kind, one naming a
// holder, one held by a queued entry, and one naming an unread fact of each category: a replay that
// compared none of them could not have failed on them.
func (c *modelReplayCount) require(t *testing.T) {
	t.Helper()
	c.summary(t, "the verdict replay")
	for _, kind := range []string{"free", "held", "not-judged", "queued"} {
		if c.kinds[kind] == 0 {
			t.Errorf("could not compare: the replay agreed on no %s verdict", kind)
		}
	}
	if c.holders == 0 {
		t.Error("could not compare: the replay agreed on no verdict that names a holder")
	}
	if c.queueHeld == 0 {
		t.Error("could not compare: the replay agreed on no verdict held by an entry already in the merge queue (R25)")
	}
	for _, category := range modelUnreadKinds {
		if c.unread[category] == 0 {
			t.Errorf("could not compare: the replay agreed on no verdict with %s unread", category)
		}
	}
}

// The model's records, as merge_window.qnt declares them, that the replay reads.
type (
	modelRank struct {
		known     bool
		unread    string
		hasIssue  bool
		issueKey  string
		project   string
		boardRank string
		priority  int
	}
	modelPull struct {
		number       int
		head         int
		factsHead    int
		checksHead   int
		stack        int
		headRef      string
		baseRef      string
		status       string
		draft        bool
		queued       bool
		stackKnown   bool
		baseConflict bool
		approvals    []int
		carriedFrom  []int
		resolvedFrom []int
		failedChecks []string
		unread       []string
		rank         modelRank
	}
	modelFacts struct {
		prs              map[int]modelPull
		conflicts        map[[2]int]bool
		unreadConflicts  map[[2]int]bool
		base             int
		mergeAfter       map[[2]string]bool // each (dependent issue, predecessor issue)
		ordersKnown      bool
		complete         []string
		completionUnread []string
		queueCap         int
		readAge          int
		everRead         bool
		rankOrder        string
	}
	modelMember struct {
		kind         string
		holders      []int
		orderHolders []modelOrderHolder
		unread       []string
		unenforced   []string
		wait         mergewindow.CapWait
		lowerLayer   int
	}
	// modelOrderHolder is an order holder of a verdict: a predecessor's issue, and the reason the check names it for.
	modelOrderHolder struct{ issue, reason string }
	// modelPost is a verdict the model posted at head, and the facts it was computed from.
	modelPost struct {
		head    int
		facts   modelFacts
		members map[int]modelMember
		passes  bool
	}
	// modelVerdict is a head's verdict as the model records it (HeadVerdict): each pull request's, and whether the head
	// passes.
	modelVerdict struct {
		members map[int]modelMember
		passes  bool
	}
	// modelControl is the rank control of the posts on facts (merge_window.qnt, perProjectAt): the verdict the model's
	// own rule gives there under PER_PROJECT, the window's code's rank until INFRA-6648's change to CompareRank, at each
	// head a subject is at. A difference from a post is a known failure of the rank only where the code gives this
	// verdict (classify).
	modelControl struct {
		facts    modelFacts
		verdicts map[int]modelVerdict
	}
)

// at supplies a counterfactual only for the exact facts used by this post.
func (c *modelControl) at(p modelPost) (modelVerdict, bool) {
	if c == nil || !reflect.DeepEqual(c.facts, p.facts) {
		return modelVerdict{}, false
	}
	v, ok := c.verdicts[p.head]
	return v, ok
}

func (o modelOrderHolder) String() string { return o.issue + " " + o.reason }

func (o modelOrderHolder) compare(p modelOrderHolder) int {
	return cmp.Or(cmp.Compare(o.issue, p.issue), cmp.Compare(o.reason, p.reason))
}

// The fields of each record the replay reads, every field merge_window.qnt declares: a record with
// another field fails the replay, so a fact the model adds cannot pass unread. The explicit merge
// order fields (facts' mergeAfter, ordersKnown, complete and completionUnread; a verdict's
// orderHolders and unenforced) are read and compared with the window's explicit-order evaluator. The
// fields of the queue cap and the read gap (facts' queueCap, readAge and everRead; a verdict's wait and
// lowerLayer) are read, the facts into the code's inputs (modelSnapshot) and the verdict's into the
// code's verdict (modelWaitFields), and compared. The base-conflict and conflict-resolving-merge fields
// are strict too; unsupported readiness inputs fail in pull.
// A rank control (perProject) is merge_window.qnt's PerProject.
var (
	modelPostedFields  = []string{"present", "head", "facts", "verdict"}
	modelVerdictFields = []string{"members", "passes"}
	modelMemberFields  = []string{"number", "kind", "holders", "orderHolders", "unread", "unenforced", "wait", "lowerLayer"}
	modelFactsFields   = []string{"prs", "conflicts", "unreadConflicts", "base", "mergeAfter", "ordersKnown", "complete", "completionUnread", "queueCap", "readAge", "everRead", "rankOrder"}
	modelPullFields    = []string{"number", "head", "factsHead", "headRef", "baseRef", "draft", "queued", "status", "baseConflict", "approvals", "carriedFrom", "resolvedFrom", "failedChecks", "checksHead", "stack", "stackKnown", "rank", "unread"}
	modelRankFields    = []string{"known", "unread", "hasIssue", "issueKey", "project", "priority", "boardRank"}
	modelControlFields = []string{"present", "facts", "verdicts"}
)

// modelWaitFields is each field of a verdict's wait for the queue cap, by the model's name (merge_window.qnt,
// CapWait = { length, cap, above }), and the field of the code's CapWait it is (PullRequestVerdict.Wait): the
// fields the decoder reads, and the one table of their names. A verdict's lowerLayer is the code's LowerLayer.
var modelWaitFields = map[string]func(*mergewindow.CapWait) *int{
	"length": func(w *mergewindow.CapWait) *int { return &w.Length },
	"cap":    func(w *mergewindow.CapWait) *int { return &w.Cap },
	"above":  func(w *mergewindow.CapWait) *int { return &w.Above },
}

// modelDecoder reads the model's records out of the values modelreplay decoded, keeping the first
// value that is not the shape merge_window.qnt declares.
type modelDecoder struct{ err error }

func (d *modelDecoder) failf(format string, args ...any) {
	if d.err == nil {
		d.err = fmt.Errorf(format, args...)
	}
}

// posts is every verdict the state v posted that is present, by head.
func (d *modelDecoder) posts(v modelreplay.Value) []modelPost {
	state, ok := v.(modelreplay.Record)
	if !ok {
		d.failf("state: want a record, got %T", v)
		return nil
	}
	var posts []modelPost
	for _, e := range d.entries(state["posted"], "state.posted") {
		head := d.integer(e.Key, "a key of state.posted")
		path := "state.posted[" + strconv.Itoa(head) + "]"
		posted := d.record(e.Value, path, modelPostedFields)
		if !d.flag(posted["present"], path+".present") {
			continue
		}
		if at := d.integer(posted["head"], path+".head"); at != head {
			d.failf("%s.head is %d", path, at)
		}
		verdict := d.verdict(posted["verdict"], path+".verdict")
		posts = append(posts, modelPost{head: head, facts: d.facts(posted["facts"], path+".facts"), members: verdict.members, passes: verdict.passes})
	}
	slices.SortFunc(posts, func(a, b modelPost) int { return cmp.Compare(a.head, b.head) })
	return posts
}

// verdict is the head verdict v at path: each member's verdict by number, and whether the head passes. A member's
// kind is one of the seven the model declares (modelKinds names each), and its wait for the queue cap is read field
// by field into the code's CapWait (modelWaitFields).
func (d *modelDecoder) verdict(v modelreplay.Value, path string) modelVerdict {
	r := d.record(v, path, modelVerdictFields)
	out := modelVerdict{members: map[int]modelMember{}, passes: d.flag(r["passes"], path+".passes")}
	for _, m := range d.entries(r["members"], path+".members") {
		n := d.integer(m.Key, "a key of "+path+".members")
		mpath := path + ".members[" + strconv.Itoa(n) + "]"
		member := d.record(m.Value, mpath, modelMemberFields)
		if number := d.integer(member["number"], mpath+".number"); number != n {
			d.failf("%s.number is %d", mpath, number)
		}
		kind := d.text(member["kind"], mpath+".kind")
		switch kind {
		case "free", "held", "not-judged", "queued", "waits-for-cap", "waits-for-layer", "gives-way":
		default:
			d.failf("%s.kind is %q, which the model does not declare", mpath, kind)
		}
		names := sortedKeys(modelWaitFields)
		fields := d.record(member["wait"], mpath+".wait", names)
		var wait mergewindow.CapWait
		for _, name := range names {
			*modelWaitFields[name](&wait) = d.integer(fields[name], mpath+".wait."+name)
		}
		out.members[n] = modelMember{kind: kind, holders: d.ints(member["holders"], mpath+".holders"),
			orderHolders: d.orderHolders(member["orderHolders"], mpath+".orderHolders"), unread: d.texts(member["unread"], mpath+".unread"),
			unenforced: d.texts(member["unenforced"], mpath+".unenforced"), wait: wait, lowerLayer: d.integer(member["lowerLayer"], mpath+".lowerLayer")}
	}
	return out
}

// control is the rank control v at path (merge_window.qnt, PerProject), or nil where it is not present: a state that
// owes no evaluation records none.
func (d *modelDecoder) control(v modelreplay.Value, path string) *modelControl {
	r := d.record(v, path, modelControlFields)
	if !d.flag(r["present"], path+".present") {
		return nil
	}
	c := &modelControl{facts: d.facts(r["facts"], path+".facts"), verdicts: map[int]modelVerdict{}}
	for _, e := range d.entries(r["verdicts"], path+".verdicts") {
		head := d.integer(e.Key, "a key of "+path+".verdicts")
		c.verdicts[head] = d.verdict(e.Value, path+".verdicts["+strconv.Itoa(head)+"]")
	}
	return c
}

// facts is the facts v, their explicit merge order, queue cap and read age among them. Their rank setting is one of
// the model's two, their cap is none (0) or a number of places, and their read age a count of read gaps.
func (d *modelDecoder) facts(v modelreplay.Value, path string) modelFacts {
	r := d.record(v, path, modelFactsFields)
	f := modelFacts{prs: map[int]modelPull{}, conflicts: d.pairs(r["conflicts"], path+".conflicts"),
		unreadConflicts: d.pairs(r["unreadConflicts"], path+".unreadConflicts"), base: d.integer(r["base"], path+".base"),
		mergeAfter: d.stringPairs(r["mergeAfter"], path+".mergeAfter"), ordersKnown: d.flag(r["ordersKnown"], path+".ordersKnown"),
		complete: d.texts(r["complete"], path+".complete"), completionUnread: d.texts(r["completionUnread"], path+".completionUnread"),
		queueCap: d.integer(r["queueCap"], path+".queueCap"), readAge: d.integer(r["readAge"], path+".readAge"),
		everRead: d.flag(r["everRead"], path+".everRead"), rankOrder: d.text(r["rankOrder"], path+".rankOrder")}
	if f.rankOrder != modelPriorityFirst && f.rankOrder != modelBoardAlone {
		d.failf("%s.rankOrder is %q, which is no rank setting of the model", path, f.rankOrder)
	}
	if f.queueCap < 0 {
		d.failf("%s.queueCap is %d, which is no cap: the model's are 0, for none, and a number of places", path, f.queueCap)
	}
	if f.readAge < 0 {
		d.failf("%s.readAge is %d, which counts no read gaps", path, f.readAge)
	}
	for _, e := range d.entries(r["prs"], path+".prs") {
		n := d.integer(e.Key, "a key of "+path+".prs")
		f.prs[n] = d.pull(e.Value, path+".prs["+strconv.Itoa(n)+"]")
	}
	return f
}

func (d *modelDecoder) pull(v modelreplay.Value, path string) modelPull {
	r := d.record(v, path, modelPullFields)
	rank := d.record(r["rank"], path+".rank", modelRankFields)
	p := modelPull{
		number: d.integer(r["number"], path+".number"), head: d.integer(r["head"], path+".head"),
		factsHead: d.integer(r["factsHead"], path+".factsHead"), checksHead: d.integer(r["checksHead"], path+".checksHead"),
		stack: d.integer(r["stack"], path+".stack"), headRef: d.text(r["headRef"], path+".headRef"),
		baseRef: d.text(r["baseRef"], path+".baseRef"), status: d.text(r["status"], path+".status"),
		draft: d.flag(r["draft"], path+".draft"), queued: d.flag(r["queued"], path+".queued"),
		baseConflict: d.flag(r["baseConflict"], path+".baseConflict"), resolvedFrom: d.ints(r["resolvedFrom"], path+".resolvedFrom"),
		stackKnown: d.flag(r["stackKnown"], path+".stackKnown"), approvals: d.ints(r["approvals"], path+".approvals"),
		carriedFrom: d.ints(r["carriedFrom"], path+".carriedFrom"), failedChecks: d.texts(r["failedChecks"], path+".failedChecks"),
		unread: d.texts(r["unread"], path+".unread"),
		rank: modelRank{
			known: d.flag(rank["known"], path+".rank.known"), unread: d.text(rank["unread"], path+".rank.unread"),
			hasIssue: d.flag(rank["hasIssue"], path+".rank.hasIssue"), issueKey: d.text(rank["issueKey"], path+".rank.issueKey"),
			project: d.text(rank["project"], path+".rank.project"), boardRank: d.text(rank["boardRank"], path+".rank.boardRank"),
			priority: d.integer(rank["priority"], path+".rank.priority"),
		},
	}
	// Refuse the readiness inputs whose producer is not on the base, rather than fabricating the old rule's
	// answer or counting a rank exception as agreement. Decode both fields even on a refused record.
	if p.baseConflict {
		d.failf("%s.baseConflict is true: base-conflict readiness needs its producer on the base", path)
	}
	if slices.ContainsFunc(p.approvals, func(h int) bool {
		return h != p.head && slices.Contains(p.carriedFrom, h) && slices.Contains(p.resolvedFrom, h)
	}) {
		d.failf("%s carries an approval behind a conflict-resolving merge: readiness needs its producer on the base", path)
	}
	return p
}

// record is v as a record with exactly the fields names.
func (d *modelDecoder) record(v modelreplay.Value, path string, names []string) modelreplay.Record {
	r, ok := v.(modelreplay.Record)
	if !ok {
		d.failf("%s: want a record, got %T", path, v)
		return nil
	}
	for _, name := range names {
		if _, ok := r[name]; !ok {
			d.failf("%s has no field %q", path, name)
		}
	}
	if len(r) != len(names) {
		var other []string
		for name := range r {
			if !slices.Contains(names, name) {
				other = append(other, name)
			}
		}
		slices.Sort(other)
		d.failf("%s has the fields %v, which the replay does not read", path, other)
	}
	return r
}

func (d *modelDecoder) entries(v modelreplay.Value, path string) modelreplay.Map {
	m, ok := v.(modelreplay.Map)
	if !ok {
		d.failf("%s: want a map, got %T", path, v)
	}
	return m
}

func (d *modelDecoder) integer(v modelreplay.Value, path string) int {
	n, ok := v.(*big.Int)
	if !ok || !n.IsInt64() || int64(int(n.Int64())) != n.Int64() {
		d.failf("%s: want an int, got %T %v", path, v, v)
		return 0
	}
	return int(n.Int64())
}

func (d *modelDecoder) text(v modelreplay.Value, path string) string {
	s, ok := v.(string)
	if !ok {
		d.failf("%s: want a string, got %T", path, v)
	}
	return s
}

func (d *modelDecoder) flag(v modelreplay.Value, path string) bool {
	b, ok := v.(bool)
	if !ok {
		d.failf("%s: want a bool, got %T", path, v)
	}
	return b
}

func (d *modelDecoder) set(v modelreplay.Value, path string) modelreplay.Set {
	s, ok := v.(modelreplay.Set)
	if !ok {
		d.failf("%s: want a set, got %T", path, v)
	}
	return s
}

// ints is the set v of ints, sorted.
func (d *modelDecoder) ints(v modelreplay.Value, path string) []int {
	s := d.set(v, path)
	out := make([]int, 0, len(s))
	for _, x := range s {
		out = append(out, d.integer(x, "an element of "+path))
	}
	slices.Sort(out)
	return out
}

// texts is the set v of strings, sorted.
func (d *modelDecoder) texts(v modelreplay.Value, path string) []string {
	s := d.set(v, path)
	out := make([]string, 0, len(s))
	for _, x := range s {
		out = append(out, d.text(x, "an element of "+path))
	}
	slices.Sort(out)
	return out
}

// pairs is the set v of (int, int) tuples.
func (d *modelDecoder) pairs(v modelreplay.Value, path string) map[[2]int]bool {
	out := map[[2]int]bool{}
	for _, x := range d.set(v, path) {
		t, ok := x.(modelreplay.Tuple)
		if !ok || len(t) != 2 {
			d.failf("an element of %s: want a pair, got %T %v", path, x, x)
			continue
		}
		out[[2]int{d.integer(t[0], "a pair of "+path), d.integer(t[1], "a pair of "+path)}] = true
	}
	return out
}

// stringPairs is the set v of (str, str) tuples.
func (d *modelDecoder) stringPairs(v modelreplay.Value, path string) map[[2]string]bool {
	out := map[[2]string]bool{}
	for _, x := range d.set(v, path) {
		t, ok := x.(modelreplay.Tuple)
		if !ok || len(t) != 2 {
			d.failf("an element of %s: want a pair, got %T %v", path, x, x)
			continue
		}
		out[[2]string{d.text(t[0], "a pair of "+path), d.text(t[1], "a pair of "+path)}] = true
	}
	return out
}

// orderHolders is the set v of order holders, each a tuple of a predecessor's issue and the reason, sorted.
func (d *modelDecoder) orderHolders(v modelreplay.Value, path string) []modelOrderHolder {
	var out []modelOrderHolder
	for e := range d.stringPairs(v, path) {
		out = append(out, modelOrderHolder{issue: e[0], reason: e[1]})
	}
	slices.SortFunc(out, modelOrderHolder.compare)
	return out
}

// sortedKeys is m's keys, sorted.
func sortedKeys[K cmp.Ordered, V any](m map[K]V) []K {
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

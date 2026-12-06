package mergewindow_test

//ci:reads tests/models/merge-window/merge_window.qnt TestVerdictAgreesWithTheModel, TestSampleTakesEveryEvent and TestConflictOnlySampleTakesEveryNonOrderEvent have Quint run the merge-window model, which each module of testdata/model_scenarios.qnt and merge_window_checks.qnt imports
//ci:reads tests/models/merge-window/merge_window_checks.qnt TestSampleTakesEveryEvent and TestConflictOnlySampleTakesEveryNonOrderEvent have Quint sample its module merge_window_full (modelFullSampled)
//ci:reads tests/models/merge-window/traces/accepted-race.itf.json TestVerdictAgreesWithTheModel reads the model's saved race (modelRacePath, ../../../../.. from this package)
//ci:reads packages/envoy/internal/dispatch/mergewindow/testdata/model_scenarios.qnt TestVerdictAgreesWithTheModel has Quint run each of its scripted modules (modelScenarios), and it and TestConflictOnlySampleTakesEveryNonOrderEvent sample its module conflictOnlyWindow (modelSampled)

import (
	"cmp"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/modelreplay"
)

// The model's files: the scripted runs and the conflict-only sample beside this test, the model's own
// full sample, and the model's saved race. Main paths are relative to the repository root, as
// modelreplay.RunOptions takes them; the race is read from this package's directory. modelStartModule is the
// scripted run of the model's start alone, whose tiesChange the saved race takes (modelStartTies).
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
}

// TestVerdictAgreesWithTheModel replays the merge-window model's traces (tests/models/merge-window)
// against the window's verdict function (dispatch://INFRA-6540/spec R7). In every state, each head
// the model posts a verdict for is judged again by Needed and Evaluate on the facts that verdict was
// computed from, with the conflict worker's answers taken from those facts, and the two must agree:
// the same heads, the same pull requests at each, each one's kind, holders and unread facts, and the
// conclusion. A trace fails at its first state where they differ. The traces are the scripted runs of
// testdata/model_scenarios.qnt, the model's saved race, and a seeded sample of the model's step with
// no explicit merge order (conflictOnlyWindow). The replay is conflict-only: a state with an order
// fact, an order holder or an entry that broke an order fails (modelDecoder.noOrder), since the
// window's runtime judges no explicit order yet; the pipeline checks the order rules.
//
// Verification v24, c-conformance: until INFRA-6648's change to CompareRank is on the base, the replay leaves out
// each state whose posts would change if two projects' issues of one priority ranked equal, as today's CompareRank
// ranks them, and each state under the board-alone rank setting, which CompareRank does not have; it counts each
// kind in its log (replayModelVerdicts). A state with a queue cap, a read age past the read gap, a repository never
// read, or a verdict of the cap or the give-way fails, since those need the code of cybermonklabs/legion#7274 and
// #7256 on the base (modelDecoder.facts, modelDecoder.posts): the sample, which sets caps and passes read gaps,
// cannot pass before then.
func TestVerdictAgreesWithTheModel(t *testing.T) {
	t.Parallel()
	quint := modelreplay.Quint(t)
	count := newModelReplayCount()
	for _, s := range modelScenarios {
		t.Run(s.module, func(t *testing.T) {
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
	t.Run("accepted-race", func(t *testing.T) {
		replayModelVerdicts(t, readSavedTrace(t, modelRacePath), count, nil, modelStartTies(t, quint))
	})
	t.Logf("Quint replay main=%s, module=%s, seed=%s, traces=%d, samples=%d, steps=%d",
		modelSampled.Main, modelSampled.Module, modelSampled.Seed, modelSampled.Traces, modelSampled.Samples, modelSampled.Steps)
	for _, trace := range sampledTraces(t, quint, modelSampled) {
		t.Run(trace.Name, func(t *testing.T) { replayModelVerdicts(t, trace, count, nil, nil) })
	}
	count.require(t)
}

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

// modelVars names a trace's model state and, in a run of testdata/model_scenarios.qnt, its tiesChange: whether the
// posts an evaluation of the state before writes would change if two projects' issues of one priority ranked equal
// (merge_window.qnt, evaluationTiesChange), or at the start whether the start's posts would.
type modelVars struct{ state, ties string }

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
		case name == "tiesChange" || strings.HasSuffix(name, "::tiesChange"):
			v.ties = name
		}
	}
	if v.state == "" {
		t.Fatalf("%s has no model state among its variables %v", trace.Name, trace.Vars)
	}
	return v
}

// modelStart is the model's start as the scripted run modelStartModule posts it: its posts, and whether two
// projects' issues of one priority ranked equal would change them. The saved race, which carries no tiesChange,
// takes it for each of its states, each of which must post the start's verdicts: the race takes no evaluation.
type modelStart struct {
	posts []modelPost
	ties  bool
}

func modelStartTies(t *testing.T, quint modelreplay.QuintRunner) *modelStart {
	t.Helper()
	traces := quint.Run(t, modelreplay.RunOptions{Main: modelScenarioFile, Module: modelStartModule, Seed: "6540", Traces: 1, Samples: 1, Steps: 1})
	if len(traces) != 1 || len(traces[0].States) != 2 {
		t.Fatalf("the scripted run %s gave %d traces; want one of 2 states", modelStartModule, len(traces))
	}
	vars := modelVarsOf(t, traces[0])
	if vars.ties == "" {
		t.Fatalf("the scripted run %s carries no tiesChange among its variables %v", modelStartModule, traces[0].Vars)
	}
	first := traces[0].States[0]
	d := &modelDecoder{}
	start := &modelStart{posts: d.posts(first.Vars[vars.state]), ties: d.flag(first.Vars[vars.ties], vars.ties)}
	if d.err != nil {
		t.Fatalf("read the start of %s: %v", modelStartModule, d.err)
	}
	return start
}

// replayModelVerdicts compares every state of trace with the verdict function, stopping at the first
// state where they differ, and fails a trace in which no state posts a verdict. seen, when set, is given
// each post compared. Verification v24, c-conformance, leaves two kinds of state out until INFRA-6648's change to
// CompareRank is on the base, and the replay counts each: a state whose posts rank by board rank alone, a setting
// (R19) CompareRank does not have; and a state whose posts would change if two projects' issues of one priority
// ranked equal, as CompareRank ranks them. The trace's tiesChange tells the second where a state's posts are new; a
// state that posts the last posts' facts keeps the last answer, since the answer is the facts'; and a trace with no
// tiesChange takes start's.
func replayModelVerdicts(t *testing.T, trace modelreplay.Trace, count *modelReplayCount, seen func(modelPost), start *modelStart) {
	t.Helper()
	vars := modelVarsOf(t, trace)
	if vars.ties == "" && start == nil {
		t.Fatalf("%s carries no tiesChange, so the replay cannot tell which of its states to leave out", trace.Name)
	}
	posted := 0
	var last *modelFacts
	var lastTies bool
	modelreplay.Replay(t, trace, func(state modelreplay.State) error {
		d := &modelDecoder{}
		posts := d.posts(state.Vars[vars.state])
		ties := false
		if vars.ties != "" {
			ties = d.flag(state.Vars[vars.ties], vars.ties)
		}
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
		switch {
		case vars.ties == "":
			if !reflect.DeepEqual(posts, start.posts) {
				return fmt.Errorf("the posts are not the model's start's (%s), and the trace carries no tiesChange of its own", modelStartModule)
			}
			ties = start.ties
		case last != nil && reflect.DeepEqual(*last, facts):
			ties = lastTies
		}
		last, lastTies = &facts, ties
		switch {
		case facts.rankOrder == modelBoardAlone:
			count.boardAloneStates++
			count.boardAlonePosts += len(posts)
			return nil
		case ties:
			count.tiesStates++
			count.tiesPosts += len(posts)
			return nil
		}
		if err := compareModelPosts(posts, facts, count, seen); err != nil {
			return err
		}
		count.states++
		return nil
	})
	if posted == 0 {
		t.Fatalf("could not compare: no state of %s posts a verdict", trace.Name)
	}
}

// compareModelPosts compares every verdict the model posts in one state, all on the facts given. One evaluation
// posts every head (merge_window.qnt, evaluateWith and startState), so the posts of a state share their facts,
// and the code must judge exactly the heads the model posts.
func compareModelPosts(posts []modelPost, facts modelFacts, count *modelReplayCount, seen func(modelPost)) error {
	snapshot, err := modelSnapshot(facts)
	if err != nil {
		return err
	}
	answers, err := modelAnswers(snapshot, facts)
	if err != nil {
		return err
	}
	judged := map[int]mergewindow.HeadVerdict{}
	for _, v := range mergewindow.Evaluate(snapshot, answers) {
		head, ok := modelCommitOf(v.Head)
		if !ok {
			return fmt.Errorf("the code judged %q, which is no model head", v.Head)
		}
		judged[head] = v
	}
	want := make([]int, 0, len(posts))
	for _, p := range posts {
		want = append(want, p.head)
	}
	if got := sortedKeys(judged); !slices.Equal(want, got) {
		return fmt.Errorf("the model posts verdicts at heads %v, and the code judges heads %v", want, got)
	}
	for _, p := range posts {
		if err := compareModelHead(p, judged[p.head], count); err != nil {
			return fmt.Errorf("head %d: %w", p.head, err)
		}
		count.heads++
		count.post(p)
		if seen != nil {
			seen(p)
		}
	}
	return nil
}

// modelKinds is the model's name of each verdict kind the window gives a pull request. The model has
// no ConflictsWithBase (README, "Record coverage and gaps") and no merge group, so the code's verdict
// of either kind matches no model verdict.
var modelKinds = map[mergewindow.VerdictKind]string{
	mergewindow.Free: "free", mergewindow.Held: "held", mergewindow.NotJudged: "not-judged", mergewindow.Queued: "queued",
}

// compareModelHead compares the code's verdict of one head with the verdict the model posted there:
// the pull requests at it, each one's kind, its holders as a set of numbers (the code keeps one per
// holder and layer head), its unread facts by category, and the conclusion.
func compareModelHead(want modelPost, got mergewindow.HeadVerdict, count *modelReplayCount) error {
	members := map[int]mergewindow.PullRequestVerdict{}
	for _, v := range got.PullRequests {
		if _, twice := members[v.Number]; twice {
			return fmt.Errorf("the code gives #%d two verdicts", v.Number)
		}
		members[v.Number] = v
	}
	numbers := sortedKeys(want.members)
	if got := sortedKeys(members); !slices.Equal(numbers, got) {
		return fmt.Errorf("the model judges pull requests %v here, and the code %v", numbers, got)
	}
	for _, n := range numbers {
		w, g := want.members[n], members[n]
		kind, ok := modelKinds[g.Kind]
		if !ok {
			return fmt.Errorf("#%d: the code's verdict kind %d is no kind of the model", n, g.Kind)
		}
		var holders []int
		for _, h := range g.Holders {
			if !slices.Contains(holders, h.Number) {
				holders = append(holders, h.Number)
			}
		}
		slices.Sort(holders)
		unread, err := codeUnreadCategories(g.Unread)
		if err != nil {
			return fmt.Errorf("#%d: %w", n, err)
		}
		wantUnread, err := modelUnreadCategories(w.unread)
		if err != nil {
			return fmt.Errorf("#%d: %w", n, err)
		}
		if kind != w.kind || !slices.Equal(holders, w.holders) || !slices.Equal(unread, wantUnread) {
			return fmt.Errorf("#%d: the model says %s, held by %v, unread %v; the code says %s, held by %v, unread %v (%q)",
				n, w.kind, w.holders, wantUnread, kind, holders, unread, g.Unread)
		}
		count.member(w, want.facts)
	}
	if passes := got.Conclusion == "success"; passes != want.passes {
		return fmt.Errorf("the model's verdict passes is %t, and the code's conclusion is %q", want.passes, got.Conclusion)
	}
	return nil
}

// codeUnreadCategories is the category of each unread fact the code names, each once, sorted. The
// model names facts by category (README, "Record coverage and gaps"); the code names them in the text
// its check run shows, which judge, Ready and BuildSnapshot write. A subject's own readiness fact that
// was not read is the text Ready gives it (ready.go, approvalReadiness: "the state of #n at <head>",
// "the reviews of #n", "the checks of #n at <head>"), which judge adds to the subject's own unread
// facts (window.go, judge: unread.add(w.readiness[i].Unread)); each is the category of its first
// words, as the model's own unread readiness fact is (modelUnreadCategories).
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
// so each is the category of that name in both.
func modelUnreadCategories(facts []string) ([]string, error) {
	var categories []string
	for _, fact := range facts {
		category := fact
		switch fact {
		case "stack", "state", "conflict", "issue", "reviews", "checks":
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
// which CompareRank has the first alone, and its read gap (READ_GAP), past which the window gives way (R8).
const (
	modelPriorityFirst = "priority-first"
	modelBoardAlone    = "board-alone"
	modelReadGap       = 1
)

// modelReadAt is when the replay's snapshots say GitHub was last read, and the time they are built at:
// the model leaves out the rule that makes a repository unread as a whole, so no snapshot is.
var modelReadAt = time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)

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
// the records Dispatch would hold. Only open pull requests are in it, as LoadWindowSnapshot reads them.
// A stack read the model marks refused (stackKnown false) is the row production keeps after a refused
// read (delivery/window_reconcile.go, then LoadWindowSnapshot): the earlier stack, read at the head and
// base the read did not change, with `stack` unread. A rank the model marks unread is an issue
// Dispatch holds no answer for, or a link no read has decided where the model names no issue.
func modelSnapshot(f modelFacts) (mergewindow.Snapshot, error) {
	readAt := modelReadAt
	in := mergewindow.SnapshotInput{
		Repo: "acme/widgets", ReadAt: &readAt, DefaultBranch: modelTrunk, BaseSHA: "model-base-" + strconv.Itoa(f.base),
		RequiredChecks: []string{modelRequired}, Issues: map[string]mergewindow.IssueFacts{},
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
		if len(p.carriedFrom) > 0 {
			pr.CarriedFrom = map[string]bool{}
			for _, c := range p.carriedFrom {
				pr.CarriedFrom[modelCommit(c)] = true
			}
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
			row.IssueKey, row.CheckedAt = r.issueKey, &readAt
			unheld[r.issueKey] = n
		case !r.known:
			// The head names no issue, and no read has decided its link.
		case !r.hasIssue:
			// A read decided the head names no issue.
			row.CheckedAt = &readAt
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
			row.IssueKey, row.CheckedAt = r.issueKey, &readAt
		}
	}
	for key, n := range unheld {
		if _, ok := in.Issues[key]; ok {
			return mergewindow.Snapshot{}, fmt.Errorf("#%d's rank was not read, but the rank of its issue %s was", n, key)
		}
	}
	return mergewindow.BuildSnapshot(in, readAt), nil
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

// modelUnreadKinds is every category of unread fact the replay compares (codeUnreadCategories).
var modelUnreadKinds = []string{"checks", "conflict", "issue", "reviews", "stack", "state"}

// modelReplayCount counts what the replay compared, so a run that compared nothing of a kind fails.
// states, heads and members count comparisons: a state repeats the posts of the last evaluation until
// the next one, and every trace starts with the start's posts, so the same post is compared in many
// states. distinct holds each post compared once, by its head, its facts and its verdict, and the
// distinct counts are of those posts' pull request verdicts. queueHeld counts the pull request
// verdicts compared that name a holder queued in the facts the verdict was judged on, which R25 holds
// at any rank. tiesStates and boardAloneStates count the states Verification v24 leaves out, and tiesPosts and
// boardAlonePosts their head verdicts (replayModelVerdicts).
type modelReplayCount struct {
	states, heads, members, holders, queueHeld int
	tiesStates, tiesPosts                      int
	boardAloneStates, boardAlonePosts          int
	kinds, unread                              map[string]int // pull request verdicts compared by kind, and naming each unread category
	distinct                                   map[string]bool
	distinctKinds                              map[string]int
	distinctUnread                             map[string]int
}

func newModelReplayCount() *modelReplayCount {
	return &modelReplayCount{kinds: map[string]int{}, unread: map[string]int{}, distinct: map[string]bool{},
		distinctKinds: map[string]int{}, distinctUnread: map[string]int{}}
}

// member counts one pull request verdict compared, judged on facts f, whose unread facts
// compareModelHead has already compared by category.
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

// post counts p, a post compared, once for each distinct post.
func (c *modelReplayCount) post(p modelPost) {
	key := fmt.Sprintf("%d %+v %+v %t", p.head, p.facts, p.members, p.passes)
	if c.distinct[key] {
		return
	}
	c.distinct[key] = true
	for _, n := range sortedKeys(p.members) {
		m := p.members[n]
		c.distinctKinds[m.kind]++
		categories, _ := modelUnreadCategories(m.unread)
		for _, category := range categories {
			c.distinctUnread[category]++
		}
	}
}

// require fails the test unless the replay compared a verdict of each kind, one naming a holder, one
// held by a queued entry, and one naming an unread fact of each category: a replay that compared none
// of them could not have failed on them.
func (c *modelReplayCount) require(t *testing.T) {
	t.Helper()
	t.Logf("compared %d states: %d head verdicts and %d pull request verdicts, by kind %v: %d naming a holder, %d naming a queued holder, naming each unread category %v",
		c.states, c.heads, c.members, c.kinds, c.holders, c.queueHeld, c.unread)
	t.Logf("of them, %d distinct posts, whose pull request verdicts are by kind %v, naming each unread category %v",
		len(c.distinct), c.distinctKinds, c.distinctUnread)
	t.Logf("left out, as Verification v24's c-conformance allows until INFRA-6648's change to CompareRank is on the base: "+
		"%d states (%d head verdicts) whose verdicts change when two projects' issues of one priority rank equal, and "+
		"%d states (%d head verdicts) under the board-alone rank setting",
		c.tiesStates, c.tiesPosts, c.boardAloneStates, c.boardAlonePosts)
	for _, kind := range []string{"free", "held", "not-judged", "queued"} {
		if c.kinds[kind] == 0 {
			t.Errorf("could not compare: the replay compared no %s verdict", kind)
		}
	}
	if c.holders == 0 {
		t.Error("could not compare: the replay compared no verdict that names a holder")
	}
	if c.queueHeld == 0 {
		t.Error("could not compare: the replay compared no verdict held by an entry already in the merge queue (R25)")
	}
	for _, category := range modelUnreadKinds {
		if c.unread[category] == 0 {
			t.Errorf("could not compare: the replay compared no verdict with %s unread", category)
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
		approvals    []int
		carriedFrom  []int
		failedChecks []string
		unread       []string
		rank         modelRank
	}
	modelFacts struct {
		prs             map[int]modelPull
		conflicts       map[[2]int]bool
		unreadConflicts map[[2]int]bool
		base            int
		rankOrder       string
	}
	modelMember struct {
		kind    string
		holders []int
		unread  []string
	}
	// modelPost is a verdict the model posted at head, and the facts it was computed from.
	modelPost struct {
		head    int
		facts   modelFacts
		members map[int]modelMember
		passes  bool
	}
)

// The fields of each record the replay reads, every field merge_window.qnt declares: a record with
// another field fails the replay, so a fact the model adds cannot pass unread. The explicit merge
// order fields (facts' mergeAfter, ordersKnown, complete and completionUnread; a verdict's
// orderHolders and unenforced; the state's badOrderEntry) are read and must say no order: the
// replay is conflict-only, and the window's runtime judges no explicit order yet
// (modelDecoder.noOrder). The fields of the queue cap and the read gap (facts' queueCap, readAge and everRead; a
// verdict's wait and lowerLayer) are read and must say no cap, no gap and a repository read: those states need
// the code of cybermonklabs/legion#7274 and #7256 on the base (Verification v24, c-conformance).
var (
	modelPostedFields  = []string{"present", "head", "facts", "verdict"}
	modelVerdictFields = []string{"members", "passes"}
	modelMemberFields  = []string{"number", "kind", "holders", "orderHolders", "unread", "unenforced", "wait", "lowerLayer"}
	modelWaitFields    = []string{"length", "cap", "above"}
	modelFactsFields   = []string{"prs", "conflicts", "unreadConflicts", "base", "mergeAfter", "ordersKnown", "complete", "completionUnread", "queueCap", "readAge", "everRead", "rankOrder"}
	modelPullFields    = []string{"number", "head", "factsHead", "headRef", "baseRef", "draft", "queued", "status", "approvals", "carriedFrom", "failedChecks", "checksHead", "stack", "stackKnown", "rank", "unread"}
	modelRankFields    = []string{"known", "unread", "hasIssue", "issueKey", "project", "priority", "boardRank"}
)

// modelDecoder reads the model's records out of the values modelreplay decoded, keeping the first
// value that is not the shape merge_window.qnt declares.
type modelDecoder struct{ err error }

func (d *modelDecoder) failf(format string, args ...any) {
	if d.err == nil {
		d.err = fmt.Errorf(format, args...)
	}
}

// posts is every verdict the state v posted that is present, by head. A state in which an entry
// broke an explicit order (badOrderEntry) is not conflict-only, and fails.
func (d *modelDecoder) posts(v modelreplay.Value) []modelPost {
	state, ok := v.(modelreplay.Record)
	if !ok {
		d.failf("state: want a record, got %T", v)
		return nil
	}
	if d.flag(state["badOrderEntry"], "state.badOrderEntry") {
		d.failf("state.badOrderEntry is true: an entry broke an explicit merge order, which this conflict-only replay does not judge")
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
		verdict := d.record(posted["verdict"], path+".verdict", modelVerdictFields)
		post := modelPost{head: head, facts: d.facts(posted["facts"], path+".facts"), members: map[int]modelMember{},
			passes: d.flag(verdict["passes"], path+".verdict.passes")}
		for _, m := range d.entries(verdict["members"], path+".verdict.members") {
			n := d.integer(m.Key, "a key of "+path+".verdict.members")
			mpath := path + ".verdict.members[" + strconv.Itoa(n) + "]"
			member := d.record(m.Value, mpath, modelMemberFields)
			if number := d.integer(member["number"], mpath+".number"); number != n {
				d.failf("%s.number is %d", mpath, number)
			}
			kind := d.text(member["kind"], mpath+".kind")
			switch kind {
			case "free", "held", "not-judged", "queued":
			case "waits-for-cap", "waits-for-layer", "gives-way":
				d.failf("%s.kind is %q, a verdict of the queue cap or the read gap, which needs the code of cybermonklabs/legion#7274 and #7256 on the base", mpath, kind)
			default:
				d.failf("%s.kind is %q, which the model does not declare", mpath, kind)
			}
			wait := d.record(member["wait"], mpath+".wait", modelWaitFields)
			for _, name := range modelWaitFields {
				if n := d.integer(wait[name], mpath+".wait."+name); n != 0 {
					d.failf("%s.wait.%s is %d: a wait for the queue cap, which needs the code of cybermonklabs/legion#7274 on the base", mpath, name, n)
				}
			}
			if n := d.integer(member["lowerLayer"], mpath+".lowerLayer"); n != 0 {
				d.failf("%s.lowerLayer is %d: a wait for a lower layer under the queue cap, which needs the code of cybermonklabs/legion#7274 on the base", mpath, n)
			}
			d.noOrder(mpath+".orderHolders", d.set(member["orderHolders"], mpath+".orderHolders"))
			d.noOrder(mpath+".unenforced", d.set(member["unenforced"], mpath+".unenforced"))
			post.members[n] = modelMember{kind: kind, holders: d.ints(member["holders"], mpath+".holders"), unread: d.texts(member["unread"], mpath+".unread")}
		}
		posts = append(posts, post)
	}
	slices.SortFunc(posts, func(a, b modelPost) int { return cmp.Compare(a.head, b.head) })
	return posts
}

// facts is the facts v. Their explicit merge order must be the relation read and empty, with no
// issue's completion read or unread: the facts of the window's runtime before explicit order. They must set no
// queue cap, be read within the read gap and come from a repository read: the window's runtime before
// cybermonklabs/legion#7274 and #7256. Their rank setting is one of the model's two.
func (d *modelDecoder) facts(v modelreplay.Value, path string) modelFacts {
	r := d.record(v, path, modelFactsFields)
	f := modelFacts{prs: map[int]modelPull{}, conflicts: d.pairs(r["conflicts"], path+".conflicts"),
		unreadConflicts: d.pairs(r["unreadConflicts"], path+".unreadConflicts"), base: d.integer(r["base"], path+".base"),
		rankOrder: d.text(r["rankOrder"], path+".rankOrder")}
	if f.rankOrder != modelPriorityFirst && f.rankOrder != modelBoardAlone {
		d.failf("%s.rankOrder is %q, which is no rank setting of the model", path, f.rankOrder)
	}
	if !d.flag(r["ordersKnown"], path+".ordersKnown") {
		d.failf("%s.ordersKnown is false: a read of explicit merge order failed, which this conflict-only replay does not judge", path)
	}
	for _, name := range []string{"mergeAfter", "complete", "completionUnread"} {
		d.noOrder(path+"."+name, d.set(r[name], path+"."+name))
	}
	if c := d.integer(r["queueCap"], path+".queueCap"); c != 0 {
		d.failf("%s.queueCap is %d: the queue cap's states need the code of cybermonklabs/legion#7274 on the base", path, c)
	}
	if age := d.integer(r["readAge"], path+".readAge"); age > modelReadGap {
		d.failf("%s.readAge is %d, past the read gap: the give-way's states need the code of cybermonklabs/legion#7256 on the base", path, age)
	}
	if !d.flag(r["everRead"], path+".everRead") {
		d.failf("%s.everRead is false: a repository never read needs the code of cybermonklabs/legion#7256 on the base", path)
	}
	for _, e := range d.entries(r["prs"], path+".prs") {
		n := d.integer(e.Key, "a key of "+path+".prs")
		f.prs[n] = d.pull(e.Value, path+".prs["+strconv.Itoa(n)+"]")
	}
	return f
}

// noOrder fails unless s, the explicit merge order fact at path, is empty: the replay is
// conflict-only until the window's runtime judges explicit order, so a trace with an order fails
// rather than passing on facts the code does not read.
func (d *modelDecoder) noOrder(path string, s modelreplay.Set) {
	if len(s) > 0 {
		d.failf("%s holds %v: explicit merge order, which this conflict-only replay does not judge", path, s)
	}
}

func (d *modelDecoder) pull(v modelreplay.Value, path string) modelPull {
	r := d.record(v, path, modelPullFields)
	rank := d.record(r["rank"], path+".rank", modelRankFields)
	return modelPull{
		number: d.integer(r["number"], path+".number"), head: d.integer(r["head"], path+".head"),
		factsHead: d.integer(r["factsHead"], path+".factsHead"), checksHead: d.integer(r["checksHead"], path+".checksHead"),
		stack: d.integer(r["stack"], path+".stack"), headRef: d.text(r["headRef"], path+".headRef"),
		baseRef: d.text(r["baseRef"], path+".baseRef"), status: d.text(r["status"], path+".status"),
		draft: d.flag(r["draft"], path+".draft"), queued: d.flag(r["queued"], path+".queued"),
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

// sortedKeys is m's keys, sorted.
func sortedKeys[K cmp.Ordered, V any](m map[K]V) []K {
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

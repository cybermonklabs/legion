package mergewindow_test

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/modelreplay"
)

// The Quint files the sequence replay runs, from the repository root as modelreplay.RunOptions takes
// them, and the captured run's fixture from this package's directory.
const (
	sequenceScenarioFile = "packages/envoy/internal/dispatch/mergewindow/testdata/sequence_scenarios.qnt"
	capturedTraceFile    = "packages/envoy/internal/dispatch/mergewindow/testdata/captured_trace.qnt"
	capturedTracePath    = "testdata/captured_trace.qnt"
)

var updateCaptured = flag.Bool("update-captured", false, "write "+capturedTracePath+" from the window's run, then have Quint check it (TestCapturedTraceIsAcceptedByTheModel)")

// sequenceSampled is the sampled run of every step the replay drives, a GitHub event delivered or
// lost (windowSequence): the seed of the model's simulate stage, sixteen runs of 20 steps.
var sequenceSampled = modelreplay.RunOptions{
	Main: sequenceScenarioFile, Module: "windowSequence", Seed: "6540", Traces: 16, Samples: 16, Steps: 20,
}

// sequenceScenario is one scripted module of testdata/sequence_scenarios.qnt: its steps, and the step
// it exists to reach, which the replay must drive and compare.
type sequenceScenario struct {
	module  string
	steps   int
	reaches string
	reached func(prev, next sequenceState) bool
}

var sequenceScenarios = []sequenceScenario{
	{"lostApprovalRecovered", 4, "the reconcile records #1's approval at its head, whose event was lost", func(prev, next sequenceState) bool {
		return next.taken.kind == "reconcile" && !slices.Contains(prev.recorded.prs[1].approvals, 1) && slices.Contains(next.recorded.prs[1].approvals, 1)
	}},
	{"queuedThenJudged", 3, "a pass that holds #3 by the queued #2, which ranks below it (R25)", func(_, next sequenceState) bool {
		check := postedCheck(next, 3)
		return next.taken.kind == "evaluate" && postedCheck(next, 2).kind == "queued" && check.kind == "held" && slices.Equal(check.holders, []int{2})
	}},
	{"queuedHolderJudged", 4, "a pass while #1 is queued, holding #2 and #4", func(_, next sequenceState) bool {
		return next.taken.kind == "evaluate" && postedCheck(next, 1).kind == "queued" && postedCheck(next, 2).kind == "held"
	}},
	{"failedCheckReleasesHolder", 4, "a pass that frees head 2 once #1, which held it, fails its required check", func(prev, next sequenceState) bool {
		return next.taken.kind == "evaluate" && postedCheck(prev, 2).kind == "held" && postedCheck(next, 2).kind == "free"
	}},
	{"dismissalReleasesHolder", 2, "a pass that frees head 4 once #2's approval is dismissed, with #2 out of the window", func(_, next sequenceState) bool {
		return next.taken.kind == "evaluate" && postedCheck(next, 4).kind == "free" && postedCheck(next, 2).kind == ""
	}},
	{"rankChangeReleasesHolder", 2, "a pass that frees head 4 once #4's issue rises above #2's, at P0 and an earlier board place", func(_, next sequenceState) bool {
		return next.taken.kind == "evaluate" && postedCheck(next, 4).kind == "free"
	}},
	{"crossProjectRankGap", 4, "a pass that frees #3 once #2, which an earlier pass held it by from another project at one priority, fails its required check", func(prev, next sequenceState) bool {
		held := postedCheck(prev, 3)
		return next.taken.kind == "evaluate" && held.kind == "held" && slices.Equal(held.holders, []int{2}) && postedCheck(next, 3).kind == "free" &&
			next.recorded.prs[3].rank.boardRank == "V" && next.recorded.prs[2].checkResults[modelRequired] == modelFailed
	}},
}

// TestWindowSequenceAgreesWithTheModel drives the merge window end to end in the harness
// (mergewindowtest.Harness, on a test database) through the steps of the merge-window model's
// traces, in order: GitHub's events through the intake, lost where
// the model loses them; the reconcile; the evaluator, whose conflict questions a stand-in worker
// answers from the model's conflict facts (newModelWorker); and the merge queue. A queue move that
// reaches Dispatch is driven in two parts, its event and the refresh it wakes: before the refresh,
// every other queue place Dispatch holds must be the model's records before the move, so a lost move
// stays lost; after it, Dispatch's records must be the model's after the move, whose delivered queue
// move reads the whole queue (merge_window.qnt, readQueueMembership). After each step it compares
// GitHub's merge queue, the dequeue calls the fake GitHub took, Dispatch's records and the check run
// at each head with the model's state, exactly, every assertion of the step whatever another found.
// Where the model owes no evaluation (its state's pending is empty), one more pass of the evaluator
// must post nothing: the evaluator owes none either. The traces are the scripted runs of
// testdata/sequence_scenarios.qnt, the model's saved race (its directed lostEnqueueStep), and a
// seeded sample of every step the replay drives. Each trace starts a harness of its own over one
// origin fixture (mergewindowtest.NewHarnessOn), which no step pushes
// to, since the stand-in worker answers every conflict question. It fails, never skips, without the
// pinned Quint or Postgres.
//
// Verification v33, c-sequence and c-conformance: a check run that differs from the model's verdict because of one of
// the retained old comparator's four rank gaps (it ranks two projects' issues of one
// priority equal, orders by priority first, ranks two issues at one board place equal, and ranks no blocked_by
// prerequisite up), is a known failure of the rank: the window posts there the check run of the rank control, the
// model's own rule under the code's rank (merge_window.qnt, rankControlAt). The replay counts each gap's apart
// (rankCause), never as agreement, logs each, and goes on through the step and the trace; its log states that full
// conformance stays FAIL while one remains. On a base whose CompareRank has the one board order (rankProbe) none is
// a known failure: each fails as any other difference does (classify). Any other difference fails the trace at its
// step, a step that holds a known failure too. A malformed record fails the trace.
// Each issue the replay writes is created at its place in the model's order of creation (modelCreatedAt),
// so the one board order ranks two issues at one board place as the model does.
//
// The scripted runs and the saved race run at once, beside the sample's Quint run (replayGroup), and the
// sampled traces' replays as parallel subtests; each counts on its own, and once every one has ended the
// test adds the counts up in the order a run of them one after another takes them. Each replay still
// starts a harness on a database of its own (storetest.Open). The group's slots and go test's limit on
// parallel tests both take the -parallel bound, which this package's TestMain sets to
// storetest.DefaultParallel, and the group ends before the parallel subtests start, so the replays hold
// no more databases at once than that bound.
func TestWindowSequenceAgreesWithTheModel(t *testing.T) {
	t.Parallel()
	group := newReplayGroup(t)
	defer group.wait()
	sampling := group.hold() // first, before the scripted runs take slots: the sampled replays wait for the sample alone
	defer sampling()
	quint := modelreplay.Quint(t)
	requireDatabase(t)
	origin := mergewindowtest.NewOrigin(t)
	var counts []*sequenceCount // each replay's own, in the order a run of them one after another takes them
	newCount := func() *sequenceCount {
		c := newSequenceCount()
		c.rank.keep = true
		c.entryRefusals.keep = true
		counts = append(counts, c)
		return c
	}
	for _, s := range sequenceScenarios {
		count := newCount()
		group.run(s.module, func(t *testing.T) {
			trace := scriptedTrace(t, quint, sequenceScenarioFile, s.module, s.steps)
			reached := false
			replaySequence(t, origin, trace, count, func(prev, next sequenceState) { reached = reached || s.reached(prev, next) }, nil)
			if !reached {
				t.Fatalf("the scripted run %s drove no step where %s", s.module, s.reaches)
			}
		})
	}
	race := newCount()
	group.run("accepted-race", func(t *testing.T) {
		raced := false
		// The race records no rankControl and takes no evaluation: each of its states posts on the start's facts,
		// whose control the model's start records (rankControls.of holds it to those facts).
		start := sequenceStart(t, quint, "windowSequence")
		replaySequence(t, origin, readSavedTrace(t, modelRacePath), race, func(prev, next sequenceState) {
			raced = raced || next.raceEntry && !prev.raceEntry
		}, start.control)
		if !raced {
			t.Fatal("the saved race drove no step where a pull request enters on a verdict the facts no longer give")
		}
	})
	t.Logf("Quint replay main=%s, module=%s, seed=%s, traces=%d, samples=%d, steps=%d",
		sequenceSampled.Main, sequenceSampled.Module, sequenceSampled.Seed, sequenceSampled.Traces, sequenceSampled.Samples, sequenceSampled.Steps)
	traces := sampledTraces(t, quint, sequenceSampled)
	sampling()
	for _, trace := range traces {
		count := newCount()
		t.Run(trace.Name, func(t *testing.T) {
			t.Parallel()
			replaySequence(t, origin, trace, count, nil, nil)
		})
	}
	t.Cleanup(func() {
		total := newSequenceCount()
		for _, c := range counts {
			total.merge(t, c)
		}
		total.require(t)
	})
}

// capturedSteps is the window's run TestCapturedTraceIsAcceptedByTheModel captures, from the captured
// run's start (sequence_actions.qnt, capturedStart): #1 approved at its head, a pass, #1 entering the
// queue with its event lost, the reconcile that reads it, a pass, a failed required check of #2, a pass.
var capturedSteps = []sequenceTaken{
	{kind: "approve", n: 1, delivered: true},
	{kind: "evaluate", delivered: true},
	{kind: "enter", n: 1},
	{kind: "reconcile", delivered: true},
	{kind: "evaluate", delivered: true},
	{kind: "checks", n: 2, failed: true, delivered: true},
	{kind: "evaluate", delivered: true},
}

// TestCapturedTraceIsAcceptedByTheModel is the other direction of TestWindowSequenceAgreesWithTheModel
// through the reverse comparison. The merge window runs capturedSteps in the harness, and what it
// shows before the first step and after each, the check run at each head it posted at and GitHub's
// merge queue, makes a Quint module, testdata/captured_trace.qnt, in which the model takes the same
// steps and must show the same. Quint runs the module first: the model accepts the run the module
// states. The window then runs, and the module its run makes must be that module, byte for byte.
// modelreplay runs repository files only, so the module is kept in the repository;
// -update-captured writes it from the window's run, and Quint then checks what it wrote. It fails,
// never skips, without the pinned Quint, and fails without Postgres once Quint has checked the module.
// It counts no known failure of the rank, so the run starts where no gap of the window's code's rank
// applies (sequence_actions.qnt, capturedStart), on a base with the one board order or without it.
func TestCapturedTraceIsAcceptedByTheModel(t *testing.T) {
	t.Parallel()
	quint := modelreplay.Quint(t)
	if *updateCaptured {
		requireDatabase(t)
		run := captureWindowRun(t, sequenceStart(t, quint, "capturedStartRun"))
		if err := os.WriteFile(capturedTracePath, []byte(run), 0o644); err != nil {
			t.Fatal(err)
		}
		requireCapturedAccepted(t, quint)
		return
	}
	start := requireCapturedAccepted(t, quint)
	requireDatabase(t)
	run := captureWindowRun(t, start)
	fixture, err := os.ReadFile(capturedTracePath)
	if err != nil {
		t.Fatal(err)
	}
	if run != string(fixture) {
		t.Fatalf("the window's run is not the run %s states, which the model accepts: %s\nthe window's run makes:\n%s",
			capturedTracePath, firstDifference(string(fixture), run), run)
	}
}

// requireDatabase fails t without the harness's Postgres, after the checks that need none have run:
// an approved gate runs where DISPATCH_TEST_DATABASE_URL names one, and never passes or skips
// without it.
func requireDatabase(t *testing.T) {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("model replay unavailable: the harness needs Postgres, and %s is unset; run it where Postgres and the pinned Quint both are", storetest.DatabaseURLEnv)
	}
}

// requireCapturedAccepted has Quint run testdata/captured_trace.qnt, and answers its start: the
// model's own, from which the window's run starts. A run shorter than the module's steps is one the
// model refuses: a step it cannot take, or a state that is not what the window showed.
func requireCapturedAccepted(t *testing.T, quint modelreplay.QuintRunner) sequenceState {
	t.Helper()
	steps := len(capturedSteps) + 1
	traces := quint.Run(t, modelreplay.RunOptions{Main: capturedTraceFile, Module: "capturedTrace", Seed: "6540", Traces: 1, Samples: 1, Steps: steps})
	if len(traces) != 1 {
		t.Fatalf("Quint gave %d runs of %s; want one", len(traces), capturedTraceFile)
	}
	trace := traces[0]
	if len(trace.States) != steps+1 {
		t.Fatalf("the model refuses the captured run of %s: it took %d of its %d steps, so step %d, or what the window showed before it, is no behaviour of the model",
			capturedTraceFile, len(trace.States)-1, steps, len(trace.States))
	}
	start, err := decodeSequenceState(trace.States[0], sequenceVarsOf(t, trace))
	if err != nil {
		t.Fatalf("%s state 0: read the model's state: %v", capturedTraceFile, err)
	}
	return start
}

// sequenceStart is the start of the module of testdata/sequence_scenarios.qnt named, from the first
// state of a sampled run: the model's start (windowSequence), or the captured run's (capturedStartRun).
func sequenceStart(t *testing.T, quint modelreplay.QuintRunner, module string) sequenceState {
	t.Helper()
	traces := quint.Run(t, modelreplay.RunOptions{Main: sequenceScenarioFile, Module: module, Seed: "6540", Traces: 1, Samples: 1, Steps: 1})
	if len(traces) != 1 {
		t.Fatalf("Quint gave %d runs of %s; want one", len(traces), module)
	}
	start, err := decodeSequenceState(traces[0].States[0], sequenceVarsOf(t, traces[0]))
	if err != nil {
		t.Fatalf("%s state 0: read the model's state: %v", module, err)
	}
	return start
}

// captureWindowRun runs capturedSteps in the harness from start, and answers the Quint module of what
// the window showed (renderCapturedTrace).
func captureWindowRun(t *testing.T, start sequenceState) string {
	t.Helper()
	d := newWindowDriver(t, mergewindowtest.NewOrigin(t), start)
	seen := []windowObservation{d.observe()}
	for _, s := range capturedSteps {
		if err := d.step(s); err != nil {
			t.Fatalf("captured step %+v: %v", s, err)
		}
		seen = append(seen, d.observe())
	}
	return renderCapturedTrace(capturedSteps, seen)
}

// replaySequence drives the window through trace from its start, in a harness over origin, and
// compares after each step (windowDriver.compare), against the rank control of the posts of the
// model's state (rankControls): the trace's own rankControl, or, for a trace that records none (the
// saved race), start, the control of the model's start. A known failure of the rank is logged once
// and the trace goes on at its next step (Verification v33, c-sequence); the replay stops at the first
// step with any other difference. seen, when set, is given each step compared with no difference but a
// known failure.
func replaySequence(t *testing.T, origin *mergewindowtest.Origin, trace modelreplay.Trace, count *sequenceCount, seen func(prev, next sequenceState), start *modelControl) {
	t.Helper()
	vars := sequenceVarsOf(t, trace)
	if vars.control == "" && start == nil {
		t.Fatalf("%s records no rankControl, so the replay has no rank control for its posts", trace.Name)
	}
	states := make([]sequenceState, len(trace.States))
	for i, s := range trace.States {
		state, err := decodeSequenceState(s, vars)
		if err != nil {
			t.Fatalf("%s state %d (%s): read the model's state: %v", trace.Name, s.Index, s.Action, err)
		}
		states[i] = state
	}
	if len(states) == 0 || states[0].taken.kind != "init" {
		t.Fatalf("%s does not start at the model's init", trace.Name)
	}
	d := newWindowDriver(t, origin, states[0])
	controls := rankControls{last: start}
	at := 0
	modelreplay.Replay(t, trace, func(state modelreplay.State) error {
		next := states[at]
		var prev modelFacts
		if at > 0 {
			previous := states[at-1]
			prev = previous.recorded
			where := fmt.Sprintf("%s state %d (%s)", t.Name(), state.Index, state.Action)
			if err := d.sequenceStep(next.taken, previous.posts, controls.last, count, where); err != nil {
				return err
			}
			count.taken(states[at-1], next)
		}
		var control *modelControl
		if len(next.posts) > 0 {
			c, err := controls.of(next.posts[0].facts, next.control, next.controlErr)
			if err != nil {
				return err
			}
			control = c
		}
		known, err := d.compare(prev, next, control, count)
		for _, k := range known {
			count.rank.log(t, fmt.Sprintf("%+v|%s", next.posts[0].facts, k), fmt.Sprintf("%s state %d (%s): %s", trace.Name, state.Index, state.Action, k))
		}
		if err != nil {
			// The model's step after which the window disagrees, for the check of a planted fault.
			for _, each := range modelreplay.Disagreements(err) {
				each.Facts["step"] = next.taken.kind
			}
			return err
		}
		if at > 0 && seen != nil {
			seen(states[at-1], next)
		}
		count.states++
		at++
		return nil
	})
	t.Logf("%s: completed all %d states (%d steps), including every queue, dequeue, record and verdict assertion", trace.Name, at, at-1)
}

// sequenceTaken is one step the replay drives: the taken record of testdata/sequence_actions.qnt.
// kind names the model's action, n the pull request it takes, failed a checks result, delivered
// whether GitHub's event reaches Dispatch, and priority and board a new rank.
type sequenceTaken struct {
	kind              string
	n                 int
	failed, delivered bool
	priority          int
	board             string
}

var sequenceTakenFields = []string{"kind", "n", "failed", "delivered", "priority", "board"}

// sequenceState is what the replay reads of one state of the model: GitHub's facts, Dispatch's
// records, the verdicts posted, whether an evaluation is owed (pending), whether an entry raced, the
// step that led to it, and the rank control the state records (nil for none), with the error of one
// that could not be read (readControl).
type sequenceState struct {
	facts, recorded modelFacts
	posts           []modelPost
	owed            bool
	raceEntry       bool
	taken           sequenceTaken
	control         *modelControl
	controlErr      error
}

// sequenceVars names a trace's model state and, in a run of testdata/sequence_actions.qnt, the step
// each state records and its rank control (rankControl).
type sequenceVars struct{ state, taken, control string }

func sequenceVarsOf(t *testing.T, trace modelreplay.Trace) sequenceVars {
	t.Helper()
	var v sequenceVars
	for _, name := range trace.Vars {
		switch {
		case name == "state" || strings.HasSuffix(name, "::state"):
			if v.state != "" {
				t.Fatalf("%s has two model states, %s and %s", trace.Name, v.state, name)
			}
			v.state = name
		case name == "taken" || strings.HasSuffix(name, "::taken"):
			v.taken = name
		case name == "rankControl" || strings.HasSuffix(name, "::rankControl"):
			v.control = name
		}
	}
	if v.state == "" {
		t.Fatalf("%s has no model state among its variables %v", trace.Name, trace.Vars)
	}
	return v
}

// decodeSequenceState reads one state of a trace with modelDecoder: the step from its taken record,
// or, in a trace of the model's own step (the saved race), from its action and picks; and its rank
// control. A state with a queue cap, a read gap or a repository never read (readAndUncapped) is one
// the replay cannot drive.
func decodeSequenceState(s modelreplay.State, vars sequenceVars) (sequenceState, error) {
	d := &modelDecoder{}
	state, ok := s.Vars[vars.state].(modelreplay.Record)
	if !ok {
		return sequenceState{}, fmt.Errorf("the model's state is %T, not a record", s.Vars[vars.state])
	}
	out := sequenceState{
		facts: d.facts(state["facts"], "state.facts"), recorded: d.facts(state["recorded"], "state.recorded"),
		posts: d.posts(state), owed: len(d.ints(state["pending"], "state.pending")) > 0, raceEntry: d.flag(state["raceEntry"], "state.raceEntry"),
	}
	if vars.taken != "" {
		r := d.record(s.Vars[vars.taken], "taken", sequenceTakenFields)
		out.taken = sequenceTaken{
			kind: d.text(r["kind"], "taken.kind"), n: d.integer(r["n"], "taken.n"), failed: d.flag(r["failed"], "taken.failed"),
			delivered: d.flag(r["delivered"], "taken.delivered"), priority: d.integer(r["priority"], "taken.priority"),
			board: d.text(r["board"], "taken.board"),
		}
	} else {
		out.taken = d.pickedStep(s)
	}
	if d.err != nil {
		return out, d.err
	}
	for _, f := range []modelFacts{out.facts, out.recorded} {
		if err := readAndUncapped(f); err != nil {
			return out, err
		}
	}
	for _, p := range out.posts {
		if err := readAndUncapped(p.facts); err != nil {
			return out, fmt.Errorf("head %d's post: %w", p.head, err)
		}
	}
	out.control, out.controlErr = readControl(s, vars.control)
	return out, nil
}

// readAndUncapped is an error where f holds a queue cap, a read age or a repository never read: the
// sequence replay drives no configureCap or readGap step, and its harness reads GitHub before its first
// step, so a state with one is no state it can drive. TestVerdictAgreesWithTheModel compares those states
// with Evaluate (modelSnapshot).
func readAndUncapped(f modelFacts) error {
	if f.queueCap != 0 || f.readAge != 0 || !f.everRead {
		return fmt.Errorf("the facts hold the queue cap %d, the read age %d and a repository read %t, which this replay drives no step of",
			f.queueCap, f.readAge, f.everRead)
	}
	return nil
}

// pickedStep is the step a trace of the model's own step took (merge_window_full's, as in the saved
// race), from its action and its nondeterministic picks: its init, and a merger's entry, which
// merge_window_full's enterAny and its directed lostEnqueueStep each take as W::enter(n, delivered)
// with the picks n and delivered, read as picked and never chosen by the replay.
func (d *modelDecoder) pickedStep(s modelreplay.State) sequenceTaken {
	switch s.Action {
	case "init":
		return sequenceTaken{kind: "init", delivered: true}
	case "enterAny", "lostEnqueueStep":
		return sequenceTaken{kind: "enter", n: d.integer(d.picked(s.NondetPicks, "n"), "pick n"), delivered: d.flag(d.picked(s.NondetPicks, "delivered"), "pick delivered")}
	}
	d.failf("the replay drives no step %q of the model's own step", s.Action)
	return sequenceTaken{}
}

// picked is the value a step picked for name.
func (d *modelDecoder) picked(picks modelreplay.Record, name string) modelreplay.Value {
	v, ok := picks[name].(modelreplay.Variant)
	if !ok || v.Tag != "Some" {
		d.failf("the step picked no %s", name)
		return nil
	}
	return v.Value
}

// sequenceCommit is the SHA the replay gives model commit c, a head, an approved commit or a checks
// head: 40 hex digits, as GitHub's are (the fake GitHub takes a check run at no other head), with a
// prefix no merge group's head that the fake reports begins with.
func sequenceCommit(c int) string { return fmt.Sprintf("feedface%032x", c) }

func sequenceCommitOf(sha string) (int, bool) {
	rest, ok := strings.CutPrefix(sha, "feedface")
	if !ok || len(rest) != 32 {
		return 0, false
	}
	c, err := strconv.ParseInt(rest, 16, 64)
	return int(c), err == nil && c > 0
}

// approve gives each approval record a fresh reviewer. The model keeps approvals as a set of
// commits, while GitHub keeps each reviewer's latest opinion. Replacing a review on a lost approval
// event would hide its earlier record from DismissAll even though Dispatch still holds that record.
// Distinct reviewers preserve both records, and comparePull compares their commits as a set.
func (d *windowDriver) approve(number, commit int) {
	d.t.Helper()
	d.approveAt(number, sequenceCommit(commit))
}

// approveAt gives an approval at sha by a fresh reviewer, none of whom is carryMaker.
func (d *windowDriver) approveAt(number int, sha string) {
	d.t.Helper()
	d.reviews++
	d.h.ApproveAs(number, "reviewer-"+strconv.Itoa(d.reviews), sha)
}

// modelProjectRule is a project of the model that Dispatch can key as P<project> (projects' key rule).
var modelProjectRule = regexp.MustCompile(`^[A-Z0-9]{1,9}$`)

// windowDriver runs the merge window end to end in the harness: GitHub's events through the intake
// (Deliver), its reads through the window reconcile (Reconcile, and the refresh a queue move or an
// approval wakes), and its verdicts through the evaluator (Pass), whose conflict questions the
// stand-in worker answers.
type windowDriver struct {
	t         *testing.T
	h         *mergewindowtest.Harness
	base      string            // the SHA of the model's base 0: the origin's main
	conflicts map[[2]int]bool   // the model's conflict answers the stand-in worker gives
	issues    map[string]string // each model issue key's Dispatch issue
	numbers   map[string]int    // the last issue number of each Dispatch project
	heads     map[int]int       // each pull request's model head
	ranks     map[int]modelRank // each pull request's rank, as the steps leave it
	read      int               // the check runs compared already
	reviews   int               // the last reviewer number; every approval has its own
	refreshed *queueRefresh     // the refresh the last step's queue move woke, nil for none
}

// queueRefresh is what the driver saw of a queue move that reached Dispatch: the pull request moved,
// Dispatch's queue place of each pull request before the refresh the move woke, and GitHub's whole
// queue, which that refresh read.
type queueRefresh struct {
	moved  int
	before map[int]queuePlace
	read   []int
}

// queuePlace is Dispatch's queue place of a pull request: queued, and whether a queue move waits for
// a read of the queue (mergewindow.UnreadQueue).
type queuePlace struct{ queued, unread bool }

func (r *queueRefresh) String() string {
	var places []string
	for _, n := range sortedKeys(r.before) {
		if r.before[n].unread {
			places = append(places, fmt.Sprintf("#%d's queue place unread", n))
		} else {
			places = append(places, fmt.Sprintf("#%d queued %t", n, r.before[n].queued))
		}
	}
	return fmt.Sprintf("the refresh that #%d's queue move woke read GitHub's whole queue %v; before it, Dispatch held %s",
		r.moved, r.read, strings.Join(places, ", "))
}

// preserved is an error where, before the refresh, Dispatch held a queue place other than the moved
// pull request's that is not the model's records before the move (prev), or held one unread: a move
// that did not reach Dispatch must leave its record as it was until a read of the queue. The refresh
// itself is the whole-queue read the model's delivered move makes (merge_window.qnt,
// readQueueMembership), which compare then holds Dispatch's records to.
func (r *queueRefresh) preserved(prev modelFacts) error {
	for _, n := range sortedKeys(prev.prs) {
		m := prev.prs[n]
		if n == r.moved || m.status != "open" {
			continue
		}
		if place := r.before[n]; place.unread || place.queued != m.queued {
			return fmt.Errorf("before the refresh that #%d's queue move woke, Dispatch held #%d queued %t with its queue place unread %t, and the model's records before the move hold it queued %t",
				r.moved, n, place.queued, place.unread, m.queued)
		}
	}
	return nil
}

// newWindowDriver starts the window in a new harness over origin at start, the model's state before
// a trace's first step: required checks recorded as GitHub's rules answer, each pull request opened
// with its issue's rank, its checks settled and its approvals given, a reconcile, and a pass, which
// posts the verdicts the model's start posts.
func newWindowDriver(t *testing.T, origin *mergewindowtest.Origin, start sequenceState) *windowDriver {
	t.Helper()
	h := mergewindowtest.NewHarnessOn(t, storetest.Open(t), origin)
	if start.facts.windowRequired {
		h.RequireChecks(modelRequired, mergewindow.CheckRunName)
	}
	d := &windowDriver{t: t, h: h, base: h.Origin.SHA("main"), conflicts: start.recorded.conflicts, issues: map[string]string{},
		numbers: map[string]int{}, heads: map[int]int{}, ranks: map[int]modelRank{}}
	if err := startable(start); err != nil {
		t.Fatalf("the replay cannot start the window where the trace starts: %v", err)
	}
	h.Evaluator.Worker = newModelWorker(t, start.recorded)
	for _, n := range sortedKeys(start.facts.prs) {
		p := start.facts.prs[n]
		d.heads[n], d.ranks[n] = p.head, p.rank
		issue := ""
		if p.rank.hasIssue {
			issue = d.issue(p.rank)
			d.writeRank(p.rank)
		}
		h.Open(n, issue, sequenceCommit(p.head), p.headRef, p.baseRef)
		if p.checksHead != 0 {
			h.Settle(n, sequenceCommit(p.checksHead), p.checksWith(modelFailed)...)
		}
		for _, c := range p.approvals {
			d.approve(n, c)
		}
	}
	h.Reconcile()
	h.Pass()
	return d
}

// startable is an error where the replay cannot start the window at s: Dispatch's records as GitHub's
// facts, at base 0 with every conflict answer read, and each pull request open on the default branch,
// in no stack, not queued, with nothing unread and nothing carried, its checks, if any, at its head and each
// passed or failed there, which is all a settlement in the harness writes, and its issue blocking none.
func startable(s sequenceState) error {
	f := s.facts
	if !reflect.DeepEqual(f, s.recorded) {
		return errors.New("Dispatch's records start apart from GitHub's facts")
	}
	if f.base != 0 || len(f.unreadConflicts) > 0 {
		return fmt.Errorf("it starts at base %d with conflict answers unread at %v", f.base, f.unreadConflicts)
	}
	for _, n := range sortedKeys(f.prs) {
		p := f.prs[n]
		switch {
		case p.status != "open" || p.draft || p.queued:
			return fmt.Errorf("#%d starts %s, draft %t, queued %t", n, p.status, p.draft, p.queued)
		case p.stack != 0 || !p.stackKnown || p.baseRef != modelTrunk:
			return fmt.Errorf("#%d starts in stack %d (read %t) onto %s", n, p.stack, p.stackKnown, p.baseRef)
		case p.factsHead != p.head || len(p.unread) > 0 || len(p.carriedFrom) > 0 || len(p.resolvedFrom) > 0:
			return fmt.Errorf("#%d starts with facts at %d, unread %v, carried from %v, resolutions after %v", n, p.factsHead, p.unread, p.carriedFrom, p.resolvedFrom)
		case p.checksHead != 0 && p.checksHead != p.head:
			return fmt.Errorf("#%d starts with its checks at %d, not its head %d", n, p.checksHead, p.head)
		case !settledChecks(p.checkResults):
			return fmt.Errorf("#%d starts with check results %v, of which the harness settles only passed and failed", n, p.checkResults)
		case len(p.rank.blocks) > 0 || p.rank.finished:
			return fmt.Errorf("#%d starts with its issue blocking %v, finished %t, which no step the replay drives writes", n, p.rank.blocks, p.rank.finished)
		case !writableRank(p.rank):
			return fmt.Errorf("#%d starts at a rank the replay does not write: %+v", n, p.rank)
		}
	}
	return nil
}

// settledChecks accepts only the check results a settlement in the harness writes.
func settledChecks(results map[string]string) bool {
	for _, result := range results {
		if result != modelPassed && result != modelFailed {
			return false
		}
	}
	return true
}

// writableRank is whether the replay can write the rank's issue link and project.
func writableRank(r modelRank) bool {
	return r.known && (!r.hasIssue || modelProjectRule.MatchString(r.project))
}

// issue is the Dispatch issue of r's issue key: in project P<project>, numbered in the order the
// replay meets them.
func (d *windowDriver) issue(r modelRank) string {
	if key, ok := d.issues[r.issueKey]; ok {
		return key
	}
	project := "P" + r.project
	d.numbers[project]++
	key := fmt.Sprintf("%s-%d", project, d.numbers[project])
	d.issues[r.issueKey] = key
	return key
}

// writeRank writes r to its Dispatch issue: the model's priority 5 is no priority (modelNoPriority). A new issue is
// created at the time the model's order of creation gives r's issue key (modelCreatedAt), not in the order the replay
// meets it, so two issues at one board place rank as the model ranks them, whatever their Dispatch keys.
func (d *windowDriver) writeRank(r modelRank) {
	d.t.Helper()
	priority := r.priority
	if priority == modelNoPriority {
		priority = -1
	}
	created, err := modelCreatedAt(r.issueKey)
	if err != nil {
		d.t.Fatal(err)
	}
	d.h.IssueAt(d.issue(r), "P"+r.project, priority, r.boardRank, created)
}

// newModelWorker is a conflict worker that answers from the model's conflict facts f: a question
// conflicts where the model's relation holds the pair of its head and its protected head, whatever
// is below, fails where the model holds that pair's answer unread, and is clean otherwise; a forward
// merge carries where the pull request at its To carries its From. The evaluator reads it through its
// one worker client (Evaluator.Worker), the narrow surface the conflict facts reach the window by:
// the window's own code judges every verdict, and no answer is computed with git.
func newModelWorker(t *testing.T, f modelFacts) *conflicts.Client {
	t.Helper()
	carries := map[conflicts.ForwardMergePair]bool{}
	for _, p := range f.prs {
		for _, c := range p.carriedFrom {
			carries[conflicts.ForwardMergePair{From: sequenceCommit(c), To: sequenceCommit(p.head)}] = true
		}
	}
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(v); err != nil {
			t.Errorf("the stand-in worker's answer: %v", err)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/conflicts", func(w http.ResponseWriter, r *http.Request) {
		var req conflicts.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		res := conflicts.Response{Answers: make([]conflicts.Answer, len(req.Questions))}
		for k, q := range req.Questions {
			a := conflicts.Answer{Question: q, Verdict: conflicts.VerdictClean, Files: []string{}, Method: conflicts.MethodVersion}
			head, headOK := sequenceCommitOf(q.Head)
			protected, protectedOK := sequenceCommitOf(q.Protected)
			commits := [2]int{head, protected}
			switch {
			case !headOK || !protectedOK:
				a.Verdict, a.Error = conflicts.VerdictError, "a commit the model does not have"
			case f.unreadConflicts[commits]:
				a.Verdict, a.Error = conflicts.VerdictError, "the model holds this answer unread"
			case f.conflicts[commits]:
				a.Verdict, a.Files, a.FileCount = conflicts.VerdictConflict, []string{"model.txt"}, 1
			}
			res.Answers[k] = a
		}
		reply(w, res)
	})
	mux.HandleFunc("POST /v1/forward-merges", func(w http.ResponseWriter, r *http.Request) {
		var req conflicts.ForwardMergeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		res := conflicts.ForwardMergeResponse{Answers: make([]conflicts.ForwardMergeAnswer, len(req.Pairs))}
		for k, p := range req.Pairs {
			res.Answers[k] = conflicts.ForwardMergeAnswer{Pair: p, BaseMergesOnly: carries[p], ConflictMerges: []string{}}
		}
		reply(w, res)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return conflicts.NewClient(server.URL, server.Client())
}

// step drives one step of a trace: the model's action taken, as GitHub, Dispatch and the window take
// it. A lost event changes GitHub alone (Harness.Lose).
func (d *windowDriver) step(taken sequenceTaken) error {
	d.t.Helper()
	h := d.h
	switch taken.kind {
	case "approve":
		commit := d.heads[taken.n]
		d.lose(taken.delivered, func() { d.approve(taken.n, commit) })
	case "dismiss":
		d.lose(taken.delivered, func() { h.DismissAll(taken.n) })
	case "checks":
		var failed []string
		if taken.failed {
			failed = []string{modelRequired}
		}
		head := d.heads[taken.n]
		d.lose(taken.delivered, func() { h.Settle(taken.n, sequenceCommit(head), failed...) })
	case "rank":
		r := d.ranks[taken.n]
		r.priority, r.boardRank = taken.priority, taken.board
		d.ranks[taken.n] = r
		if r.hasIssue {
			d.writeRank(r)
		}
	case "enter", "remove":
		if taken.kind == "enter" {
			run, ok := d.posted()[d.heads[taken.n]]
			if !ok || run.Conclusion != "success" {
				return fmt.Errorf("GitHub admits #%d to the merge queue only on a passing check run at its head, and the window's there is %+v", taken.n, run)
			}
		}
		return d.moveQueue(taken)
	case "evaluate":
		h.Pass()
	case "reconcile":
		h.Reconcile()
	case "idle":
	default:
		return fmt.Errorf("the replay drives no %q step", taken.kind)
	}
	return nil
}

// sequenceStep checks entry against the preceding post and its model-computed rank control.
// A matching refusal is counted separately before the trace's external queue input is delivered.
func (d *windowDriver) sequenceStep(taken sequenceTaken, posts []modelPost, control *modelControl, count *sequenceCount, where string) error {
	if taken.kind != "enter" {
		return d.step(taken)
	}
	gap, detail, err := compareSequenceEntry(taken.n, d.heads[taken.n], posts, control, d.posted(), count.entryRefusals.base)
	if err != nil {
		return err
	}
	if gap != "" {
		count.entryRefusals.count(knownRankFailure, gap)
		count.entryRefusals.log(d.t, where, where+": "+detail)
	}
	return d.moveQueue(taken)
}

// moveQueue delivers the model-directed external queue input, including a lost event. The ordinary
// step checks the real passing check first. A known rank-caused production refusal can reach this
// same input path only after compareSequenceEntry validates the preceding post and its control.
func (d *windowDriver) moveQueue(taken sequenceTaken) error {
	h := d.h
	if !taken.delivered {
		d.lose(false, func() { h.MoveQueue(taken.n, taken.kind == "enter") })
		return nil
	}
	h.MoveQueue(taken.n, taken.kind == "enter")
	before, err := d.queuePlaces()
	if err != nil {
		return err
	}
	read := h.GitHub.Queue()
	h.Refresh()
	d.refreshed = &queueRefresh{moved: taken.n, before: before, read: read}
	return nil
}

// lose runs action with its events lost unless delivered.
func (d *windowDriver) lose(delivered bool, action func()) {
	d.h.Lose = !delivered
	defer func() { d.h.Lose = false }()
	action()
}

// queuePlaces is Dispatch's queue place of each pull request the window reads now.
func (d *windowDriver) queuePlaces() (map[int]queuePlace, error) {
	s, err := d.h.Evaluator.Load(d.t.Context(), mergewindowtest.Repo, d.h.Clock.Now())
	if err != nil {
		return nil, fmt.Errorf("read Dispatch's records: %w", err)
	}
	places := map[int]queuePlace{}
	for _, p := range s.PullRequests {
		places[p.Number] = queuePlace{queued: p.Queued, unread: slices.Contains(p.Unread, mergewindow.UnreadQueue)}
	}
	return places, nil
}

// posted is the window's latest check run at each model head as GitHub shows it: the conclusion and
// title of its last create, with the title of a later patch of that same run.
func (d *windowDriver) posted() map[int]mergewindowtest.PostedCheckRun {
	latest := map[int]mergewindowtest.PostedCheckRun{}
	for _, run := range d.h.Posted() {
		head, ok := sequenceCommitOf(run.Head)
		if !ok {
			continue
		}
		if run.Method == http.MethodPost {
			latest[head] = run
			continue
		}
		if last, ok := latest[head]; ok && last.ID == run.ID {
			last.Title = run.Title
			latest[head] = last
		}
	}
	return latest
}

// The observation consumer must not apply an old run's output to a newer run at the same head.
func TestSequenceObservationIgnoresAnOlderRunsPatch(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	client := h.GitHubClient()
	token, _, err := client.RepositoryChecksToken(t.Context(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	create := func(conclusion, title string) int64 {
		t.Helper()
		id, err := client.CreateCheckRun(t.Context(), token, "o", "r", githubapp.CheckRunPost{
			Name: mergewindow.CheckRunName, HeadSHA: sequenceCommit(2), Conclusion: conclusion, Title: title,
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	older := create("success", freeTitle(2))
	newer := create("failure", "Held by #1")
	patch := func(id int64, title string) {
		t.Helper()
		if err := client.UpdateCheckRunOutput(t.Context(), token, "o", "r", id, title, ""); err != nil {
			t.Fatal(err)
		}
	}
	d := &windowDriver{t: t, h: h, heads: map[int]int{2: 2}}
	requireHeld := func() {
		t.Helper()
		want := windowObservation{heads: []windowSeen{{head: 2, check: windowCheck{kind: "held", holders: []int{3}}}}}
		if got := d.observe(); !reflect.DeepEqual(got, want) {
			t.Fatalf("the captured observation is %+v; want the newer run's %+v", got, want)
		}
		if err := d.step(sequenceTaken{kind: "enter", n: 2}); err == nil {
			t.Fatal("the newer failing run admitted a queue entry")
		}
	}
	patch(newer, "Held by #3")
	requireHeld()
	patch(older, freeTitle(2))
	requireHeld()
}

// compare runs every step assertion, including verdict comparisons after a queue or record error.
// Only a verdict matching the model's rank control can be a known rank failure.
func (d *windowDriver) compare(prev modelFacts, next sequenceState, control *modelControl, count *sequenceCount) ([]string, error) {
	refreshed := d.refreshed
	d.refreshed = nil
	var differences []error
	differences = append(differences, d.answered(next.recorded))
	if err := d.noDequeues(); err != nil {
		differences = append(differences, err)
	}
	queue := queuedNumbers(next.facts.prs)
	if got := d.h.GitHub.Queue(); !slices.Equal(got, queue) {
		differences = append(differences, fmt.Errorf("GitHub's merge queue holds %v, and the model's %v", got, queue))
	}
	if refreshed != nil {
		differences = append(differences, refreshed.preserved(prev))
	}
	snapshot, err := d.h.Evaluator.Load(d.t.Context(), mergewindowtest.Repo, d.h.Clock.Now())
	if err != nil {
		differences = append(differences, fmt.Errorf("read Dispatch's records: %w", err))
	} else if err := d.compareRecords(snapshot, next.recorded, next.facts); err != nil {
		if refreshed != nil {
			err = fmt.Errorf("Dispatch's records: %w; %s", err, refreshed)
		} else {
			err = fmt.Errorf("Dispatch's records: %w", err)
		}
		differences = append(differences, modelreplay.Disagree(err, "records"))
	}
	known, err := d.comparePosts(next, control, count)
	differences = append(differences, err)
	if !next.owed {
		differences = append(differences, d.owesNothing())
		count.owedNothing++
	}
	return known, errors.Join(differences...)
}

func queuedNumbers(prs map[int]modelPull) []int {
	var queue []int
	for _, n := range sortedKeys(prs) {
		if prs[n].queued {
			queue = append(queue, n)
		}
	}
	return queue
}

func (d *windowDriver) noDequeues() error {
	if dequeued := d.h.GitHub.Dequeues(); len(dequeued) > 0 {
		return modelreplay.Disagree(fmt.Errorf("the window took %v out of GitHub's merge queue with a dequeue call; no step of the window removes a queued pull request", dequeued),
			"dequeue")
	}
	return nil
}

// owesNothing is an error where one more pass of the evaluator posts a check run: the model's state
// owes no evaluation (pending is empty), so every verdict it posted is of the records it holds, and
// a pass of the window over those records must find each head's check run as it posted it.
func (d *windowDriver) owesNothing() error {
	before := len(d.h.Posted())
	d.h.Pass()
	if posted := d.h.Posted(); len(posted) != before {
		return fmt.Errorf("the model owes no evaluation, and one more pass of the evaluator posted %d check runs: %+v", len(posted)-before, posted[before:])
	}
	return nil
}

// answered is an error where the model's conflict facts f are not those the stand-in worker answers
// from: the replay drives no step that changes them.
func (d *windowDriver) answered(f modelFacts) error {
	if !reflect.DeepEqual(f.conflicts, d.conflicts) || len(f.unreadConflicts) > 0 {
		return fmt.Errorf("the model's conflict answers became %v, unread at %v; the replay drives no step that changes the worker's answers", f.conflicts, f.unreadConflicts)
	}
	for _, n := range sortedKeys(f.prs) {
		if p := f.prs[n]; len(p.carriedFrom) > 0 || len(p.resolvedFrom) > 0 {
			return fmt.Errorf("#%d has carry ancestors %v and resolutions after %v; the replay drives no step that changes either", n, p.carriedFrom, p.resolvedFrom)
		}
	}
	return nil
}

// compareRecords compares Dispatch's records, as the evaluator loads them (delivery.LoadWindowSnapshot),
// with the model's (recorded): the base, and each pull request the window reads, which is each open
// one approved, queued or with its reviews unread (delivery.ReadWindow). github is GitHub's facts.
func (d *windowDriver) compareRecords(s mergewindow.Snapshot, recorded, github modelFacts) error {
	if s.Unread != "" {
		return fmt.Errorf("GitHub is unread as a whole (%s), which the model leaves out", s.Unread)
	}
	if s.BaseSHA != d.base || recorded.base != 0 {
		return fmt.Errorf("the base is %s, and the model's is base %d (the replay's base 0 is %s)", s.BaseSHA, recorded.base, d.base)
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
		reviewsUnread := slices.Contains(m.unread, "reviews")
		switch {
		case m.status != "open" && ok:
			return fmt.Errorf("#%d: Dispatch reads it open, and the model's records hold it %s", n, m.status)
		case m.status != "open":
		case !ok:
			if len(m.approvals) > 0 || m.queued || reviewsUnread {
				return fmt.Errorf("#%d: Dispatch reads no row of it, and the model's records hold it approved at %v, queued %t, reviews unread %t",
					n, m.approvals, m.queued, reviewsUnread)
			}
		default:
			if err := d.comparePull(p, m, github.prs[n]); err != nil {
				return fmt.Errorf("#%d: %w", n, err)
			}
		}
	}
	return nil
}

// comparePull compares Dispatch's record p of one pull request with the model's m; g is GitHub's.
func (d *windowDriver) comparePull(p mergewindow.PullRequest, m, g modelPull) error {
	if p.Head != sequenceCommit(m.head) || p.FactsHead != sequenceCommit(m.factsHead) {
		return fmt.Errorf("head %s with facts read at %s, and the model's head %d with facts at %d", p.Head, p.FactsHead, m.head, m.factsHead)
	}
	if p.HeadRef != m.headRef || p.BaseRef != m.baseRef || p.Draft != m.draft {
		return fmt.Errorf("branch %q onto %q, draft %t; the model's %q onto %q, draft %t", p.HeadRef, p.BaseRef, p.Draft, m.headRef, m.baseRef, m.draft)
	}
	// The model holds no queue place unread: a queue move it records is read at once.
	queueUnread := slices.Contains(p.Unread, mergewindow.UnreadQueue)
	if queueUnread || p.QueueStay || p.Queued != m.queued {
		return fmt.Errorf("queued %t with its queue place unread %t and a queue stay %t, and the model's records queued %t (GitHub's queue holds it: %t)",
			p.Queued, queueUnread, p.QueueStay, m.queued, g.queued)
	}
	approvals, err := approvedCommits(p, sequenceCommitOf)
	if err != nil {
		return err
	}
	if !slices.Equal(approvals, m.approvals) {
		return fmt.Errorf("approved at %v, and the model's records at %v", approvals, m.approvals)
	}
	// Ready reads every required check's result at the head once an approval stands outside the queue.
	// The loader joins checks on that head, so a record at another head is no checks fact there,
	// as in the model's readiness predicate.
	if slices.Contains(m.approvals, m.head) && !m.queued {
		none := p.ChecksHead == "" || slices.Contains(p.Unread, mergewindow.UnreadChecks)
		modelNone := m.checksHead != m.head || slices.Contains(m.unread, "checks")
		switch {
		case none != modelNone:
			return fmt.Errorf("checks unread %t, and the model's records %t", none, modelNone)
		case !none && p.ChecksHead != sequenceCommit(m.checksHead):
			return fmt.Errorf("checks at %s; the model's at %d", p.ChecksHead, m.checksHead)
		}
		if !none {
			if err := compareCheckResults(p, m); err != nil {
				return err
			}
		}
	}
	var unread, want []string
	for _, fact := range p.Unread {
		if fact != mergewindow.UnreadChecks && fact != mergewindow.UnreadQueue {
			unread = append(unread, fact)
		}
	}
	if slices.Contains(m.unread, "reviews") {
		want = append(want, mergewindow.UnreadReviews)
	}
	if !m.stackKnown {
		want = append(want, mergewindow.UnreadStack)
	}
	slices.Sort(unread)
	slices.Sort(want)
	if !slices.Equal(unread, want) {
		return fmt.Errorf("unread %v, and the model's records %v", unread, want)
	}
	var stack *mergewindow.StackPlace
	if m.stack != 0 {
		stack = &mergewindow.StackPlace{Number: m.stack, Trunk: modelTrunk}
	}
	if !p.StackKnown || !reflect.DeepEqual(p.Stack, stack) {
		return fmt.Errorf("stack %+v (read %t), and the model's records stack %d", p.Stack, p.StackKnown, m.stack)
	}
	return d.compareRank(p.Rank, m.rank)
}

func approvedCommits(p mergewindow.PullRequest, commitOf func(string) (int, bool)) ([]int, error) {
	var approvals []int
	for _, a := range p.Approvals {
		c, ok := commitOf(a.Commit)
		if !ok {
			return nil, fmt.Errorf("an approval at %s, which is no model commit", a.Commit)
		}
		if !slices.Contains(approvals, c) {
			approvals = append(approvals, c)
		}
	}
	slices.Sort(approvals)
	return approvals, nil
}

func compareCheckResults(p mergewindow.PullRequest, m modelPull) error {
	for _, result := range []struct {
		name   string
		checks []string
	}{{modelPassed, p.PassedChecks}, {modelRunning, p.RunningChecks}, {modelFailed, p.FailedChecks}} {
		names := slices.Clone(result.checks)
		slices.Sort(names)
		if !slices.Equal(names, m.checksWith(result.name)) {
			return fmt.Errorf("checks at %s with %v %s; the model's at %d with %v",
				p.ChecksHead, names, result.name, m.checksHead, m.checkResults)
		}
	}
	return nil
}

// compareRank compares Dispatch's rank of a pull request with the model's: whether it was read,
// whether it has an issue, and that issue's project, priority and board rank.
func (d *windowDriver) compareRank(got mergewindow.DeliveryRank, want modelRank) error {
	switch {
	case got.Known != want.known || got.HasIssue != want.hasIssue:
		return fmt.Errorf("rank read %t with an issue %t; the model's read %t with an issue %t", got.Known, got.HasIssue, want.known, want.hasIssue)
	case !want.known || !want.hasIssue:
		return nil
	}
	priority := modelNoPriority
	if got.Priority != nil {
		priority = *got.Priority
	}
	if got.IssueKey != d.issues[want.issueKey] || got.Project != "P"+want.project || priority != want.priority || got.BoardRank != want.boardRank {
		return fmt.Errorf("rank %s in %s at priority %d, board %q; the model's %s (%s) in %s at priority %d, board %q",
			got.IssueKey, got.Project, priority, got.BoardRank, want.issueKey, d.issues[want.issueKey], want.project, want.priority, want.boardRank)
	}
	return nil
}

// comparePosts checks every latest check run and rejects new posts at heads absent from the model.
func (d *windowDriver) comparePosts(next sequenceState, control *modelControl, count *sequenceCount) ([]string, error) {
	posted := d.h.Posted()
	present := map[int]bool{}
	for _, p := range next.posts {
		present[p.head] = true
	}
	var differences []error
	for _, run := range posted[d.read:] {
		if head, ok := sequenceCommitOf(run.Head); ok && !present[head] {
			differences = append(differences, fmt.Errorf("the window posted a check run at head %d (%q), where the model posts no verdict", head, run.Title))
		}
	}
	d.read = len(posted)
	known, err := compareSequencePosts(next.posts, control, d.posted(), count)
	differences = append(differences, err)
	return known, errors.Join(differences...)
}

// compareSequencePosts classifies each observed check independently, then checks the remaining heads.
// A missing or malformed check is never a known rank failure.
func compareSequencePosts(posts []modelPost, control *modelControl, latest map[int]mergewindowtest.PostedCheckRun, count *sequenceCount) ([]string, error) {
	var known []string
	var differences []error
	for _, p := range posts {
		want := modelCheck(p)
		run, ok := latest[p.head]
		if !ok {
			count.rank.count(differs, "")
			differences = append(differences, fmt.Errorf("head %d: the window posted no check run, and the model posts %s", p.head, want))
			continue
		}
		got, err := codeCheck(run)
		if err != nil {
			count.rank.count(differs, "")
			differences = append(differences, fmt.Errorf("head %d: %w", p.head, err))
			continue
		}
		cv, ok := control.at(p)
		ctl, _ := answersOf(cv, func(v modelVerdict) (windowCheck, bool) {
			return modelCheck(modelPost{members: v.members, passes: v.passes}), true
		})
		outcome, gap := classify(want, got, ctl, ok, func(a, b windowCheck) bool { return reflect.DeepEqual(a, b) }, count.rank.base)
		count.rank.count(outcome, gap)
		switch outcome {
		case agreed:
			count.checks[want.kind]++
			if slices.ContainsFunc(want.holders, func(q int) bool { return p.facts.prs[q].queued }) {
				count.queueHeld++
			}
		case knownRankFailure:
			known = append(known, fmt.Sprintf("head %d: a known failure of the rank (%s): the model posts %s; the window posts %s, the rank control's verdict (%s, %q)",
				p.head, gap, want, got, run.Conclusion, run.Title))
		default:
			differences = append(differences, fmt.Errorf("head %d: the model posts %s; the window's check run is %s (%s, %q); rank control %s%s",
				p.head, want, got, run.Conclusion, run.Title, ctl.code, closedGap(gap)))
		}
	}
	return known, errors.Join(differences...)
}

// windowCheck is a head's check run as GitHub shows it: whether it passes, its title's kind (held,
// not-judged, queued or free), and the holders a held title names, in number order.
type windowCheck struct {
	passes  bool
	kind    string
	holders []int
}

func (c windowCheck) String() string {
	conclusion := "failing"
	if c.passes {
		conclusion = "passing"
	}
	if c.kind == "held" {
		return fmt.Sprintf("held by %v, %s", c.holders, conclusion)
	}
	return c.kind + ", " + conclusion
}

// modelCheck is the check run the model's verdict p gives its head, as the window's title shows a
// verdict (mergewindow.Evaluate's judgeHead, then headTitle): in the queue while a pull request at the
// head is queued, naming no holder; else held, naming the holders of every held pull request at the
// head; else Not judged; else free.
func modelCheck(p modelPost) windowCheck {
	c := windowCheck{passes: p.passes, kind: "free"}
	kinds := map[string]bool{}
	for _, n := range sortedKeys(p.members) {
		m := p.members[n]
		kinds[m.kind] = true
		if m.kind != "held" {
			continue
		}
		for _, holder := range m.holders {
			if !slices.Contains(c.holders, holder) {
				c.holders = append(c.holders, holder)
			}
		}
	}
	slices.Sort(c.holders)
	switch {
	case kinds["queued"]:
		c.kind, c.holders = "queued", nil
	case kinds["held"]:
		c.kind = "held"
	case kinds["not-judged"]:
		c.kind = "not-judged"
	}
	return c
}

// codeCheck is the check run the window posted, read from its conclusion and its title.
func codeCheck(run mergewindowtest.PostedCheckRun) (windowCheck, error) {
	c := windowCheck{passes: run.Conclusion == "success"}
	if run.Conclusion != "success" && run.Conclusion != "failure" {
		return c, fmt.Errorf("the check run's conclusion %q is none the window posts", run.Conclusion)
	}
	switch title := run.Title; {
	case strings.HasPrefix(title, "Held by "):
		c.kind = "held"
		for _, name := range strings.Split(strings.TrimPrefix(title, "Held by "), ", ") {
			number, err := strconv.Atoi(strings.TrimPrefix(name, "#"))
			if err != nil || !strings.HasPrefix(name, "#") {
				return c, fmt.Errorf("the title %q names a holder %q that is no pull request", title, name)
			}
			c.holders = append(c.holders, number)
		}
	case strings.HasPrefix(title, "Not judged: "):
		c.kind = "not-judged"
	case strings.HasPrefix(title, "In the merge queue: "):
		c.kind = "queued"
	case strings.HasPrefix(title, "No ready pull request of higher delivery rank conflicts with "):
		c.kind = "free"
	default:
		return c, fmt.Errorf("the title %q is none the window writes", title)
	}
	return c, nil
}

// compareSequenceEntry checks the actual latest check at the entry boundary against the preceding
// model post, never against facts after entry. Only an exact rank-control refusal permits continuing
// the model-directed external queue input, and only on a base whose CompareRank lacks the one board
// order (base, classify); it is not evidence that real GitHub would admit it.
func compareSequenceEntry(number, head int, posts []modelPost, control *modelControl, latest map[int]mergewindowtest.PostedCheckRun, base rankBase) (rankGap, string, error) {
	for _, p := range posts {
		if p.head != head {
			continue
		}
		want := modelCheck(p)
		if _, ok := p.members[number]; !ok || !want.passes {
			return "", "", fmt.Errorf("entry of #%d at head %d: the preceding model post does not permit entry", number, head)
		}
		cv, ok := control.at(p)
		if !ok {
			return "", "", fmt.Errorf("entry of #%d at head %d: no rank control matches the preceding post's facts", number, head)
		}
		run, ok := latest[head]
		if !ok || run.Head != sequenceCommit(head) {
			return "", "", fmt.Errorf("entry of #%d at head %d: no latest check at that exact head", number, head)
		}
		got, err := codeCheck(run)
		if err != nil {
			return "", "", fmt.Errorf("entry of #%d at head %d: %w", number, head, err)
		}
		equal := func(a, b windowCheck) bool { return reflect.DeepEqual(a, b) }
		ctl, hasControl := answersOf(cv, func(v modelVerdict) (windowCheck, bool) {
			return modelCheck(modelPost{members: v.members, passes: v.passes}), true
		})
		outcome, gap := classify(want, got, ctl, hasControl, equal, base)
		if outcome == agreed {
			return "", "", nil
		}
		if !got.passes && outcome == knownRankFailure {
			switch gap {
			case crossProjectGap, priorityGap, boardTieGap, blockedByGap:
				return gap, fmt.Sprintf("head %d: known production entry refusal (%s): preceding model post %s; actual check %s; matching rank control %s. Continuing a model-directed external enqueue, NOT evidence that real GitHub would admit it on this failing check",
					head, gap, want, got, ctl.code), nil
			}
		}
		closed := ""
		if outcome == differs {
			closed = closedGap(gap)
		}
		return "", "", fmt.Errorf("entry of #%d at head %d: preceding model post %s; actual check %s; rank control %s: not an approved rank-caused refusal%s",
			number, head, want, got, ctl.code, closed)
	}
	return "", "", fmt.Errorf("entry of #%d at head %d: no preceding model post", number, head)
}

// postedCheck is the check run the model's verdict at head gives, or none where the model posts none.
func postedCheck(s sequenceState, head int) windowCheck {
	for _, p := range s.posts {
		if p.head == head {
			return modelCheck(p)
		}
	}
	return windowCheck{}
}

// sequenceCount counts what the replay drove and compared, so a run that drove nothing of a kind
// fails: the steps by kind, the lost events, the reconciles that recorded what GitHub held, the
// entries, the races, the agreeing check runs by kind, those that name a queued holder, and the
// states at which the evaluator was held to owing nothing (owesNothing). rank counts agreements and
// known failures separately, by gap, with a denominator for all check comparisons.
// A replay that runs at once with others counts on its own, and merge adds every field of it to the test's.
type sequenceCount struct {
	states, steps, lost, recovered, entered, raced, queueHeld, owedNothing int
	checks, kinds                                                          map[string]int
	rank                                                                   rankTally
	entryRefusals                                                          rankTally
}

func newSequenceCount() *sequenceCount {
	return &sequenceCount{checks: map[string]int{}, kinds: map[string]int{}, rank: newRankTally(),
		entryRefusals: newRankTally()}
}

// merge adds o, the count of a replay that ran apart from c's, to c: every count, and the rank's
// tally, whose known failures it logs (rankTally.merge).
func (c *sequenceCount) merge(t *testing.T, o *sequenceCount) {
	t.Helper()
	c.states += o.states
	c.steps += o.steps
	c.lost += o.lost
	c.recovered += o.recovered
	c.entered += o.entered
	c.raced += o.raced
	c.queueHeld += o.queueHeld
	c.owedNothing += o.owedNothing
	for kind, n := range o.checks {
		c.checks[kind] += n
	}
	for kind, n := range o.kinds {
		c.kinds[kind] += n
	}
	c.rank.merge(t, &o.rank)
	c.entryRefusals.merge(t, &o.entryRefusals)
}

// taken counts the step from prev to next.
func (c *sequenceCount) taken(prev, next sequenceState) {
	c.steps++
	t := next.taken
	c.kinds[t.kind]++
	if !t.delivered {
		c.lost++
	}
	if t.kind == "reconcile" && !reflect.DeepEqual(prev.recorded, next.recorded) {
		c.recovered++
	}
	if t.kind == "enter" {
		c.entered++
	}
	if next.raceEntry && !prev.raceEntry {
		c.raced++
	}
}

// require fails t unless the replay compared a free, a held and a queued check run and a check run
// held by a queued entry, and drove each step the replay drives, a lost event, a reconcile that
// recorded one, an entry to the queue, a race and a state at which the evaluator owes nothing: a
// replay that drove none of them could not have failed on them.
func (c *sequenceCount) require(t *testing.T) {
	t.Helper()
	t.Logf("compared %d states; drove %d steps, by kind %v: %d lost events, %d reconciles that recorded what GitHub held, %d entries, %d races; agreed check runs by kind %v, %d naming a queued holder; held the evaluator to owing nothing at %d states",
		c.states, c.steps, c.kinds, c.lost, c.recovered, c.entered, c.raced, c.checks, c.queueHeld, c.owedNothing)
	c.rank.report(t, "the sequence replay")
	c.entryRefusals.report(t, "the sequence replay's model-directed entry continuations after known production refusals")
	t.Log("Entry continuations are counted separately, never as agreements or successful production admissions; every later queue, dequeue, record and verdict assertion still runs")
	for _, kind := range []string{"free", "held", "queued"} {
		if c.checks[kind] == 0 {
			t.Errorf("could not compare: the replay compared no %s check run", kind)
		}
	}
	for _, kind := range []string{"approve", "dismiss", "checks", "rank", "enter", "remove", "evaluate", "reconcile"} {
		if c.kinds[kind] == 0 {
			t.Errorf("could not compare: the replay drove no %s step", kind)
		}
	}
	for name, n := range map[string]int{"lost event": c.lost, "reconcile that recorded a lost event": c.recovered, "entry to the queue": c.entered,
		"race": c.raced, "check run held by an entry already in the merge queue (R25)": c.queueHeld, "state at which the evaluator owes nothing": c.owedNothing} {
		if n == 0 {
			t.Errorf("could not compare: the replay drove no %s", name)
		}
	}
}

// windowObservation is what the window shows: the check run at each head it posted at, in head order,
// and the pull requests in GitHub's merge queue.
type windowObservation struct {
	heads []windowSeen
	queue []int
}

type windowSeen struct {
	head  int
	check windowCheck
}

// observe is what the window shows now.
func (d *windowDriver) observe() windowObservation {
	d.t.Helper()
	latest := d.posted()
	o := windowObservation{queue: d.h.GitHub.Queue()}
	for _, head := range sortedKeys(latest) {
		check, err := codeCheck(latest[head])
		if err != nil {
			d.t.Fatalf("head %d: %v", head, err)
		}
		o.heads = append(o.heads, windowSeen{head: head, check: check})
	}
	return o
}

const capturedHeader = `// TestCapturedTraceIsAcceptedByTheModel (model_sequence_test.go) writes this module, with
// -update-captured, from what the merge window did in the harness, and requires on each run that the
// window still does it. Quint runs the module: the model takes the same steps and must show what the
// window showed, so the model accepts the window's run.
`

const capturedTail = `  action init = A::initAt(A::capturedStart)

  // Each step requires what the window showed of the state before it, then takes the script's next
  // step; the last requires what the window showed after the script, and stutters.
  action step = any {
    all { A::phase < SEEN.length() - 1, A::shows(SEEN.nth(A::phase)), A::scripted },
    all { A::phase == SEEN.length() - 1, A::shows(SEEN.nth(A::phase)), A::idle },
  }
}
`

// renderCapturedTrace is the Quint module of a captured run: its steps, as the model's actions of
// testdata/sequence_actions.qnt, and what the window showed before the first and after each, which
// the module requires of the model's state.
func renderCapturedTrace(steps []sequenceTaken, seen []windowObservation) string {
	var b strings.Builder
	b.WriteString(capturedHeader)
	b.WriteString("module capturedTrace {\n  import windowActions(SCRIPT = [\n")
	for k, s := range steps {
		fmt.Fprintf(&b, "    { kind: %q, n: %d, failed: %t, delivered: %t, priority: %d, board: %q }", s.kind, s.n, s.failed, s.delivered, s.priority, s.board)
		b.WriteString(listSeparator(k, len(steps)))
	}
	b.WriteString("  ]) as A from \"./sequence_actions\"\n\n")
	b.WriteString("  // What the window showed before the first step and after each: the check run at each head it had\n")
	b.WriteString("  // posted at, and the pull requests in GitHub's merge queue.\n")
	b.WriteString("  pure val SEEN = [\n")
	for k, o := range seen {
		b.WriteString("    { heads: Set(")
		for i, s := range o.heads {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "{ head: %d, passes: %t, kind: %q, holders: %s }", s.head, s.check.passes, s.check.kind, quintSet(s.check.holders))
		}
		fmt.Fprintf(&b, "), queue: %s }", quintSet(o.queue))
		b.WriteString(listSeparator(k, len(seen)))
	}
	b.WriteString("  ]\n\n")
	b.WriteString(capturedTail)
	return b.String()
}

func listSeparator(k, n int) string {
	if k < n-1 {
		return ",\n"
	}
	return "\n"
}

// quintSet is ns as a Quint set.
func quintSet(ns []int) string {
	names := make([]string, len(ns))
	for k, n := range ns {
		names[k] = strconv.Itoa(n)
	}
	return "Set(" + strings.Join(names, ", ") + ")"
}

// firstDifference names the first line where got differs from want.
func firstDifference(want, got string) string {
	wantLines, gotLines := strings.Split(want, "\n"), strings.Split(got, "\n")
	for k := range max(len(wantLines), len(gotLines)) {
		var w, g string
		if k < len(wantLines) {
			w = wantLines[k]
		}
		if k < len(gotLines) {
			g = gotLines[k]
		}
		if w != g {
			return fmt.Sprintf("line %d is %q in the module and %q in the window's run", k+1, w, g)
		}
	}
	return "they differ in no line"
}

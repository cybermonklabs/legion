package mergewindow_test

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/modelreplay"
)

const capTailScenarios = "packages/envoy/internal/dispatch/mergewindow/testdata/captail_scenarios.qnt"

type capTailState struct {
	sequenceState
	queue, exit             []int
	groups                  []capTailGroup
	result                  string
	tailPending, capStarted bool
}

type capTailGroup struct {
	members []int
	result  string
}

type capTailCount struct {
	traces, states, steps, caps, plans, removed, gaveWay, recovered         int
	noCap, building, full, waits, atBound, neverRead                        int
	waitsAfterTail                                                          int
	optionalFull, optionalFree, optionalHeld, laterEnforced, recoveryNoTrim int
	actions                                                                 map[string]int
}

// TestWindowCapTailAndNeverReadAgreeWithTheModel binds the model's cap, tail and read-gap
// actions to the real store, evaluator, reconcile, GitHub mutations and posted check runs.
// These fixtures use distinct ranks ordered alike by both rank rules; no rank-control allowance applies.
// Group results drive GitHub's queue-entry state, not a model-synthesized evaluator snapshot.
// Merge/eject effects and merge-group check verdicts are not bound by this replay.
func TestWindowCapTailAndNeverReadAgreeWithTheModel(t *testing.T) {
	quint := modelreplay.Quint(t)
	requireDatabase(t)
	origin := mergewindowtest.NewOrigin(t)
	count := &capTailCount{actions: map[string]int{}}
	t.Cleanup(func() { count.require(t) })
	for _, scenario := range []struct {
		module  string
		steps   int
		reaches string
		reached func(capTailCount, capTailCount) bool
	}{
		{"capTailBuilt", 14, "a built group protected, two tail entries dequeued and a later request waiting for the full cap", func(a, b capTailCount) bool {
			return b.caps > a.caps && b.building > a.building && b.plans > a.plans && b.removed >= a.removed+2 && b.waitsAfterTail > a.waitsAfterTail && b.full > a.full
		}},
		{"capTailReadGap", 7, "a capped repository at the read bound and giving way past it", func(a, b capTailCount) bool {
			return b.caps > a.caps && b.atBound > a.atBound && b.gaveWay > a.gaveWay
		}},
		{"capTailNeverRead", 6, "a never-read repository giving way, then recovering after its first complete read", func(a, b capTailCount) bool {
			return b.neverRead > a.neverRead && b.gaveWay > a.gaveWay && b.recovered > a.recovered
		}},
		{"capTailOptionalGate", 20, "a configured full optional queue, preserved conflict hold, later enforcement, tail-first dequeues and recovery without a second trim", func(a, b capTailCount) bool {
			return b.optionalFull > a.optionalFull && b.optionalFree > a.optionalFree && b.optionalHeld > a.optionalHeld &&
				b.laterEnforced > a.laterEnforced && b.removed >= a.removed+2 && b.recoveryNoTrim > a.recoveryNoTrim
		}},
	} {
		t.Run(scenario.module, func(t *testing.T) {
			traces := sampledTraces(t, quint, modelreplay.RunOptions{Main: capTailScenarios,
				Module: scenario.module, Seed: "6540", Traces: 1, Samples: 1, Steps: scenario.steps})
			before := *count
			replayCapTail(t, origin, traces[0], count)
			if !scenario.reached(before, *count) {
				t.Errorf("unreached state: %s (scripted coverage %s)", scenario.reaches, scenario.module)
			}
		})
	}
	t.Run("sampled", func(t *testing.T) {
		traces := sampledTraces(t, quint, modelreplay.RunOptions{Main: capTailScenarios,
			Module: "capTailSampled", Seed: "6540", Traces: 16, Samples: 16, Steps: 20})
		for _, trace := range traces {
			t.Run(trace.Name, func(t *testing.T) { replayCapTail(t, origin, trace, count) })
		}
	})
}

func (c *capTailCount) require(t *testing.T) {
	t.Helper()
	t.Logf("cap-tail coverage: traces=%d states=%d steps=%d caps-applied=%d nonempty-tail-plans=%d tail-entries-removed=%d gave-way-posts=%d never-read-starts-recovered=%d no-cap-plans=%d building-protected=%d full-cap-states=%d waits-for-cap-posts=%d at-read-bound=%d never-read-starts=%d waits-after-tail=%d actions=%v",
		c.traces, c.states, c.steps, c.caps, c.plans, c.removed, c.gaveWay, c.recovered, c.noCap, c.building, c.full, c.waits, c.atBound, c.neverRead, c.waitsAfterTail, c.actions)
	t.Logf("cap gate coverage: optional-full=%d optional-free=%d optional-held=%d later-enforced=%d recovery-without-second-trim=%d",
		c.optionalFull, c.optionalFree, c.optionalHeld, c.laterEnforced, c.recoveryNoTrim)
	for _, observation := range []struct {
		name string
		n    int
	}{
		{"cap applied", c.caps}, {"non-empty tail plan", c.plans}, {"tail entry removed", c.removed},
		{"give-way post", c.gaveWay}, {"never-read start recovered", c.recovered},
		{"queue protected without a cap", c.noCap}, {"building entry protected", c.building},
		{"full cap", c.full}, {"waits-for-cap post", c.waits}, {"read age at the bound", c.atBound},
		{"waits-for-cap post after tail removal", c.waitsAfterTail},
		{"configured full optional queue", c.optionalFull}, {"free optional head at a full queue", c.optionalFree},
		{"non-cap hold preserved while optional", c.optionalHeld}, {"later first enforcement", c.laterEnforced},
		{"recovery with an available plan but no second trim", c.recoveryNoTrim},
	} {
		if observation.n == 0 {
			t.Errorf("unreached state: %s (coverage count 0)", observation.name)
		}
	}
	for _, action := range []string{"configureCap", "changeWindowRequired", "readGap", "removeTail", "build", "groupResult", "approve", "checks", "enter", "evaluate", "reconcile", "idle"} {
		if c.actions[action] == 0 {
			t.Errorf("unreached action: %s (coverage count 0)", action)
		}
	}
}

func decodeCapTailState(s modelreplay.State, vars sequenceVars) (capTailState, error) {
	d := &modelDecoder{}
	r, ok := s.Vars[vars.state].(modelreplay.Record)
	if !ok {
		return capTailState{}, fmt.Errorf("state: want a record, got %T", s.Vars[vars.state])
	}
	taken := d.record(s.Vars[vars.taken], "taken", []string{"kind", "n", "failed", "delivered", "result"})
	out := capTailState{sequenceState: sequenceState{
		facts: d.facts(r["facts"], "state.facts"), recorded: d.facts(r["recorded"], "state.recorded"),
		posts: d.posts(r), owed: len(d.ints(r["pending"], "state.pending")) > 0,
		taken: sequenceTaken{kind: d.text(taken["kind"], "taken.kind"), n: d.integer(taken["n"], "taken.n"),
			failed: d.flag(taken["failed"], "taken.failed"), delivered: d.flag(taken["delivered"], "taken.delivered")},
	}, result: d.text(taken["result"], "taken.result")}
	out.queue = d.intList(r["queue"], "state.queue")
	out.tailPending = d.flag(r["tailPending"], "state.tailPending")
	out.capStarted = d.flag(r["capStarted"], "state.capStarted")
	groups, ok := r["groups"].(modelreplay.List)
	if !ok {
		d.failf("state.groups: want a list, got %T", r["groups"])
	}
	for k, v := range groups {
		path := fmt.Sprintf("state.groups[%d]", k)
		g := d.record(v, path, []string{"members", "result"})
		group := capTailGroup{d.intList(g["members"], path+".members"), d.text(g["result"], path+".result")}
		if k >= len(out.queue) || !slices.Equal(group.members, out.queue[:k+1]) {
			d.failf("%s is not queue prefix %d: %v", path, k+1, group.members)
		}
		switch group.result {
		case "building", "passed", "failed", "timed-out":
		default:
			d.failf("%s has unknown result %q", path, group.result)
		}
		out.groups = append(out.groups, group)
	}
	exit := d.record(r["lastExit"], "state.lastExit", []string{"members", "cause", "actor"})
	out.exit = d.ints(exit["members"], "state.lastExit.members")
	if len(out.exit) > 0 && (d.text(exit["cause"], "state.lastExit.cause") != "window-tail" || d.text(exit["actor"], "state.lastExit.actor") != "window") {
		d.failf("this replay drives no exit other than window-tail: %v", exit)
	}
	return out, d.err
}

func newCapTailDriver(t *testing.T, origin *mergewindowtest.Origin, start capTailState) *windowDriver {
	t.Helper()
	if err := startable(start.sequenceState); err != nil {
		t.Fatal(err)
	}
	h := mergewindowtest.NewHarnessOn(t, storetest.Open(t), origin)
	if start.facts.windowRequired {
		h.SetRequiredChecksForRead(modelRequired, mergewindow.CheckRunName)
	}
	h.Clock = clocktest.New(time.Now().UTC())
	h.Evaluator.Clock = h.Clock
	d := &windowDriver{t: t, h: h, base: h.Origin.SHA("main"), conflicts: start.recorded.conflicts,
		issues: map[string]string{}, numbers: map[string]int{}, heads: map[int]int{}, ranks: map[int]modelRank{}}
	if !start.facts.everRead {
		// No reconcile has run. Absence is production's representation of no completed read.
		h.Exec(`delete from merge_window_repositories where repo = $1`, mergewindowtest.Repo)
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
		h.Settle(n, sequenceCommit(p.checksHead), p.checksWith(modelFailed)...)
		for _, commit := range p.approvals {
			d.approve(n, commit)
		}
	}
	if start.facts.everRead {
		h.Reconcile()
	}
	capTailClock(t, h, start.facts)
	h.Pass()
	return d
}

// The real reconcile stamps reads with the database's clock. Anchor the evaluator's held
// clock to that observed read (or its first pass's watched_at), then let time pass without
// changing any stored timestamp. After recovery, anchor to the new complete read again.
func capTailClock(t *testing.T, h *mergewindowtest.Harness, f modelFacts) {
	t.Helper()
	var at time.Time
	var err error
	if f.everRead {
		err = capTailReadAt(t, h, &at)
	} else {
		err = h.Store.Pool.QueryRow(t.Context(), `select coalesce((select watched_at from merge_window_passes where repo = $1), clock_timestamp())`, mergewindowtest.Repo).Scan(&at)
	}
	if err != nil {
		t.Fatal(err)
	}
	h.Clock.Set(at.Add(time.Duration(f.readAge) * mergewindow.GitHubReadBound / modelReadGap))
}

// capTailReadAt scans the completed read's timestamp, or NULL if no repository row exists.
func capTailReadAt(t *testing.T, h *mergewindowtest.Harness, at any) error {
	return h.Store.Pool.QueryRow(t.Context(), `select (select read_at from merge_window_repositories where repo=$1)`, mergewindowtest.Repo).Scan(at)
}

func replayCapTail(t *testing.T, origin *mergewindowtest.Origin, trace modelreplay.Trace, count *capTailCount) {
	t.Helper()
	vars := sequenceVarsOf(t, trace)
	states := make([]capTailState, len(trace.States))
	for k, s := range trace.States {
		var err error
		states[k], err = decodeCapTailState(s, vars)
		if err != nil {
			t.Fatalf("%s state %d: %v", trace.Name, s.Index, err)
		}
	}
	if len(states) == 0 || states[0].taken.kind != "init" {
		t.Fatal("trace does not start at init")
	}
	d := newCapTailDriver(t, origin, states[0])
	count.traces++
	neverRead := !states[0].facts.everRead
	if neverRead {
		count.neverRead++
	}
	var dequeues []int
	at := 0
	modelreplay.Replay(t, trace, func(modelreplay.State) error {
		next := states[at]
		if at > 0 {
			prev := states[at-1]
			if err := stepCapTail(d, prev, next, count); err != nil {
				return err
			}
			if next.taken.kind == "removeTail" {
				for k := len(prev.queue) - 1; k >= 0; k-- {
					if slices.Contains(next.exit, prev.queue[k]) {
						dequeues = append(dequeues, prev.queue[k])
					}
				}
			}
			if neverRead && next.facts.everRead && !prev.facts.everRead {
				count.recovered++
			}
			if !prev.capStarted && next.capStarted && next.taken.kind == "changeWindowRequired" {
				count.laterEnforced++
			}
			if next.taken.kind == "reconcile" && prev.facts.readAge > modelReadGap && next.capStarted && !next.tailPending {
				plan, err := capTailPlan(d)
				if err != nil {
					return err
				}
				// The production planner is stateless. The one-time caller must not execute it again.
				// Compare the actual unchanged queue and dequeue history below, even though it offers work.
				if len(plan.Remove) > 0 && slices.Equal(prev.queue, next.queue) {
					count.recoveryNoTrim++
				}
			}
			count.steps++
			count.actions[next.taken.kind]++
		}
		if err := compareCapTail(d, next, dequeues, count); err != nil {
			// The model's step after which the window disagrees, for the check of a planted fault.
			for _, each := range modelreplay.Disagreements(err) {
				each.Facts["step"] = next.taken.kind
			}
			return fmt.Errorf("unexpected difference: %w", err)
		}
		count.states++
		at++
		return nil
	})
	t.Logf("%s: completed all %d states (%d steps), comparing queue, dequeue mutations, store records and posted checks", trace.Name, at, at-1)
}

func stepCapTail(d *windowDriver, prev, next capTailState, count *capTailCount) error {
	h, taken := d.h, next.taken
	switch taken.kind {
	case "configureCap":
		h.ConfigureQueueCap(taken.n)
		if next.recorded.enforcedCap() > 0 {
			count.caps++
		}
	case "changeWindowRequired":
		required := []string{modelRequired}
		if next.facts.windowRequired {
			required = append(required, mergewindow.CheckRunName)
		}
		h.SetRequiredChecksForRead(required...)
		h.Reconcile()
		capTailClock(d.t, h, next.facts)
	case "readGap":
		capTailClock(d.t, h, next.facts)
	case "reconcile":
		h.Reconcile()
		capTailClock(d.t, h, next.facts)
	case "enter":
		h.GitHub.SetQueueOrder(append(slices.Clone(prev.queue), taken.n))
		h.GitHub.SetQueueState(taken.n, mergewindow.QueuedState)
		return d.step(taken)
	case "build", "groupResult":
		// A new prefix builds at the next entry; a result changes only the
		// indexed group's last entry. The real refresh reads those external inputs.
		index, state := len(prev.groups), "AWAITING_CHECKS"
		if taken.kind == "groupResult" {
			index = taken.n
			var known bool
			state, known = capTailQueueState(next.result)
			if !known {
				return fmt.Errorf("unknown group result %q", next.result)
			}
		}
		number := prev.queue[index]
		h.GitHub.SetQueueState(number, state)
		h.MoveUnread(number, true)
		h.Refresh()
	case "removeTail":
		plan, err := capTailPlan(d)
		if err != nil {
			return err
		}
		if len(plan.Remove) > 0 {
			count.plans++
		}
		for _, entry := range plan.Remove {
			h.DequeueMutation(entry.Number)
			count.removed++
		}
	default:
		return d.step(taken)
	}
	return nil
}

func capTailQueueState(result string) (string, bool) {
	switch result {
	case "passed":
		return "MERGEABLE", true
	case "failed", "timed-out":
		return "UNMERGEABLE", true
	default:
		return "AWAITING_CHECKS", false
	}
}

func capTailPlan(d *windowDriver) (delivery.WindowTail, error) {
	h := d.h
	return delivery.ReadWindowTail(d.t.Context(), h.Store.Pool, mergewindowtest.Repo, h.Evaluator.QueueCaps, h.Clock.Now())
}

func compareCapTail(d *windowDriver, next capTailState, dequeues []int, count *capTailCount) error {
	h := d.h
	var differences []error
	queue := slices.Clone(next.queue)
	slices.Sort(queue) // GitHub.Queue exposes membership in number order, not queue order.
	if got := h.GitHub.Queue(); !slices.Equal(got, queue) {
		differences = append(differences, fmt.Errorf("GitHub queue %v, model queue %v", got, queue))
	}
	if got := h.GitHub.Dequeues(); !slices.Equal(got, dequeues) {
		differences = append(differences, modelreplay.Disagree(fmt.Errorf("GitHub dequeue mutations %v, model tail-first exits %v", got, dequeues), "tail-dequeue"))
	}
	snapshot, err := h.Evaluator.Load(d.t.Context(), mergewindowtest.Repo, h.Clock.Now())
	if err != nil {
		return errors.Join(append(differences, err)...)
	}
	var recordedQueue []int
	for k, entry := range snapshot.Queue {
		recordedQueue = append(recordedQueue, entry.Number)
		state := mergewindow.QueuedState
		built := k < len(next.groups)
		if built {
			state, _ = capTailQueueState(next.groups[k].result)
		}
		if entry.State != state || (entry.Group != "") != built {
			differences = append(differences, fmt.Errorf("queue entry #%d: recorded state %q, group %q; model state %q, built %t", entry.Number, entry.State, entry.Group, state, built))
		}
	}
	if !slices.Equal(recordedQueue, next.queue) {
		differences = append(differences, fmt.Errorf("recorded queue order %v, model queue %v", recordedQueue, next.queue))
	}
	var read *time.Time
	if err := capTailReadAt(d.t, h, &read); err != nil {
		return err
	}
	if (read != nil) != next.recorded.everRead {
		differences = append(differences, fmt.Errorf("repository complete read %v, model everRead=%t", read, next.recorded.everRead))
	}
	if next.recorded.everRead && slices.Contains(snapshot.RequiredChecks, mergewindow.CheckRunName) != next.recorded.windowRequired {
		differences = append(differences, fmt.Errorf("recorded required checks %v, model windowRequired=%t", snapshot.RequiredChecks, next.recorded.windowRequired))
	}
	if next.recorded.everRead && snapshot.BaseSHA != d.base {
		differences = append(differences, fmt.Errorf("stored base %s, want %s", snapshot.BaseSHA, d.base))
	}
	if len(snapshot.PullRequests) != len(next.recorded.prs) {
		differences = append(differences, fmt.Errorf("store reads %d pull requests, model records %d", len(snapshot.PullRequests), len(next.recorded.prs)))
	}
	for _, p := range snapshot.PullRequests {
		m, ok := next.recorded.prs[p.Number]
		if !ok {
			differences = append(differences, fmt.Errorf("store reads unexpected #%d", p.Number))
		} else if err := d.comparePull(p, m, next.facts.prs[p.Number]); err != nil {
			differences = append(differences, fmt.Errorf("Dispatch records #%d: %w", p.Number, err))
		}
	}
	// Inspect the real tail plan even before the cap applies: a plan without a cap
	// must not remove anything. Do not execute it except on the model's removeTail.
	plan, err := capTailPlan(d)
	if err != nil {
		differences = append(differences, err)
	} else if next.facts.readAge == 0 && next.facts.everRead {
		if plan.QueueCap != next.recorded.enforcedCap() {
			differences = append(differences, fmt.Errorf("tail plan cap %d, model enforced cap %d (configured %d, required %t)",
				plan.QueueCap, next.recorded.enforcedCap(), next.recorded.queueCap, next.recorded.windowRequired))
		}
		if next.recorded.enforcedCap() == 0 {
			if len(next.queue) > 0 {
				count.noCap++
			}
			if len(plan.Remove) != 0 {
				differences = append(differences, modelreplay.Disagree(fmt.Errorf("tail plan removes %v without a model cap", plan.Remove), "tail-without-cap"))
			}
		}
		if next.recorded.enforcedCap() > 0 && len(next.groups) > 0 && len(plan.Building) > 0 {
			count.building++
		}
	}
	if next.recorded.enforcedCap() > 0 && len(next.queue) >= next.recorded.enforcedCap() {
		count.full++
	}
	if next.recorded.queueCap > 0 && !next.recorded.windowRequired && len(next.queue) >= next.recorded.queueCap {
		count.optionalFull++
		for _, post := range next.posts {
			if post.facts.windowRequired || !reflect.DeepEqual(post.facts, next.recorded) {
				continue
			}
			check := capTailModelCheck(post)
			if check.kind == "free" && check.passes {
				count.optionalFree++
			}
			if check.kind == "held" && !check.passes {
				count.optionalHeld++
			}
		}
	}
	if next.facts.readAge == modelReadGap {
		count.atBound++
	}
	latest := d.posted()
	if len(latest) != len(next.posts) {
		differences = append(differences, fmt.Errorf("GitHub shows %d model-head checks, model posts %d", len(latest), len(next.posts)))
	}
	for _, post := range next.posts {
		want := capTailModelCheck(post)
		run, ok := latest[post.head]
		got, err := capTailCodeCheck(run)
		if !ok || err != nil || !reflect.DeepEqual(got, want) {
			difference := fmt.Errorf("head %d: model posts %s; GitHub check is %s (%s, %q): %v", post.head, want, got, run.Conclusion, run.Title, err)
			if ok && err == nil {
				difference = modelreplay.Disagree(difference, "check", "head", strconv.Itoa(post.head), "model", want.kind, "code", got.kind)
			}
			differences = append(differences, difference)
		}
	}
	// Count actual new creates, not a replayed post or a value written by this test.
	posted := h.Posted()
	for _, run := range posted[d.read:] {
		if run.Method == http.MethodPost {
			check, _ := capTailCodeCheck(run)
			if check.kind == "gives-way" {
				count.gaveWay++
			}
			if check.kind == "waits-for-cap" {
				count.waits++
				if len(dequeues) > 0 {
					count.waitsAfterTail++
				}
			}
		}
	}
	d.read = len(posted)
	if !next.owed {
		// The model posts no merge-group checks. A newly observed group can need
		// its own check, but no model head (or unknown head) may get another post.
		h.Pass()
		for _, run := range h.Posted()[len(posted):] {
			if !slices.Contains(snapshot.MergeGroups, run.Head) {
				differences = append(differences, fmt.Errorf("the model owes no evaluation, but another pass posted %+v", run))
			}
		}
	}
	return errors.Join(differences...)
}

func capTailModelCheck(p modelPost) windowCheck {
	check := modelCheck(p)
	if check.kind == "free" {
		for _, m := range p.members {
			if m.kind == "waits-for-cap" || m.kind == "gives-way" {
				check.kind = m.kind
			}
		}
	}
	return check
}

func capTailCodeCheck(run mergewindowtest.PostedCheckRun) (windowCheck, error) {
	kind := ""
	switch {
	case strings.HasPrefix(run.Title, "Waiting for the queue cap: "):
		kind = "waits-for-cap"
	case strings.HasPrefix(run.Title, gaveWayPrefix):
		kind = "gives-way"
	}
	if kind != "" {
		if run.Conclusion != "success" && run.Conclusion != "failure" {
			return windowCheck{}, fmt.Errorf("invalid conclusion %q", run.Conclusion)
		}
		return windowCheck{passes: run.Conclusion == "success", kind: kind}, nil
	}
	return codeCheck(run)
}

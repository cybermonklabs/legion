package mergewindow_test

import (
	"maps"
	"math/big"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/modelreplay"
)

func rankGapTrace(t *testing.T) modelreplay.Trace {
	t.Helper()
	traces := modelreplay.Quint(t).Run(t, modelreplay.RunOptions{
		Main: sequenceScenarioFile, Module: "crossProjectRankGap", Seed: "6540", Traces: 1, Samples: 1, Steps: 4,
	})
	if len(traces) != 1 || len(traces[0].States) != 5 {
		t.Fatalf("rank-gap script returned %d traces; want one complete five-state trace", len(traces))
	}
	return traces[0]
}

// These controls use real ITF expectations and real Needed/Evaluate results. Only the negative
// controls corrupt an observed record. They do not replace the model's rule or expected verdicts.
func TestReplayRankFailuresStaySeparate(t *testing.T) {
	trace := rankGapTrace(t)
	vars := sequenceVarsOf(t, trace)
	next, err := decodeSequenceState(trace.States[2], vars)
	if err != nil || next.control == nil {
		t.Fatalf("read rank-gap state: %v", err)
	}
	control := next.control

	t.Run("all-states-and-agreement-denominator", func(t *testing.T) {
		count := newModelReplayCount()
		later := false
		replayModelVerdicts(t, trace, count, func(p modelPost) {
			later = later || p.head == 3 && p.members[3].kind == "free" && p.facts.prs[2].checkResults[modelRequired] == modelFailed
		}, nil, nil)
		// The start's posts, which the first two states carry, hold #3 by #2 at their one board place (R1 at version 41):
		// head 3's verdict and check, two known failures of the tie in each state; the rerank's pass holds #3 by #2 of
		// another project at an earlier board place: four of the cross-project gap.
		if !later || count.states != 5 || count.rank.compared != 40 || count.rank.agreed != 32 || count.rank.knownFailures() != 8 ||
			count.rank.known[boardTieGap] != 4 || count.rank.known[crossProjectGap] != 4 || count.rank.differed != 0 {
			t.Fatalf("later=%t states=%d tally=%+v; want all five states, 40 comparisons = 32 agreements + 4 known failures of the tie at one board place + 4 of the cross-project gap", later, count.states, count.rank)
		}
		count.summary(t, "rank-gap regression, including the state after the holder fails")
	})

	t.Run("same-member-unread-error", func(t *testing.T) {
		judged, err := codeVerdicts(next.posts[0].facts)
		if err != nil {
			t.Fatal(err)
		}
		head := judged[3]
		head.PullRequests[0].Unread = append(head.PullRequests[0].Unread, "the reviews of #3")
		judged[3] = head
		count := newModelReplayCount()
		_, err = compareJudged(next.posts, control, judged, count, nil)
		if err == nil || !strings.Contains(err.Error(), "#3:") || count.rank.differed != 1 || count.rank.knownFailures() != 1 {
			t.Fatalf("unrelated unread difference disappeared: err=%v tally=%+v", err, count.rank)
		}
		t.Logf("same-member unrelated difference fails while its rank-caused conclusion remains known: %v", err)
	})

	t.Run("later-head-error", func(t *testing.T) {
		judged, err := codeVerdicts(next.posts[0].facts)
		if err != nil {
			t.Fatal(err)
		}
		head := judged[4]
		head.PullRequests[0].Kind = mergewindow.Free
		head.PullRequests[0].Holders = nil
		head.Conclusion = "success"
		judged[4] = head
		count := newModelReplayCount()
		_, err = compareJudged(next.posts, control, judged, count, nil)
		if err == nil || !strings.Contains(err.Error(), "head 4:") || count.rank.differed != 2 || count.rank.knownFailures() != 2 {
			t.Fatalf("later-head difference disappeared: err=%v tally=%+v", err, count.rank)
		}
		differences := modelreplay.Disagreements(err)
		if len(differences) != 1 || differences[0].Kind != "verdict" ||
			differences[0].Facts["head"] != "4" || differences[0].Facts["pr"] != "4" ||
			differences[0].Facts["model"] != "held" || differences[0].Facts["code"] != "free" {
			t.Fatalf("the changed verdict needs its own comparison facts: %+v", differences)
		}
		t.Logf("head 4 still fails after head 3's known rank failures: %v", err)
	})

	t.Run("conclusion-alone-is-not-a-member-verdict-disagreement", func(t *testing.T) {
		judged, err := codeVerdicts(next.posts[0].facts)
		if err != nil {
			t.Fatal(err)
		}
		head := judged[4]
		head.Conclusion = "success"
		judged[4] = head
		_, err = compareJudged(next.posts, control, judged, newModelReplayCount(), nil)
		if err == nil || len(modelreplay.Disagreements(err)) != 0 {
			t.Fatalf("a conclusion assertion must fail without naming a different member verdict: %v", err)
		}
	})

	t.Run("sequence-checks-other-heads", func(t *testing.T) {
		judged, err := codeVerdicts(next.posts[0].facts)
		if err != nil {
			t.Fatal(err)
		}
		latest := map[int]mergewindowtest.PostedCheckRun{}
		for head, v := range judged {
			latest[head] = mergewindowtest.PostedCheckRun{Title: v.Title, Conclusion: v.Conclusion}
		}
		count := newSequenceCount()
		if _, err := compareSequencePosts(next.posts, control, latest, count); err != nil || count.rank.agreed != 3 || count.rank.knownFailures() != 1 {
			t.Fatalf("sequence classification: err=%v tally=%+v", err, count.rank)
		}
		latest[4] = mergewindowtest.PostedCheckRun{Title: freeTitle(4), Conclusion: "success"}
		count = newSequenceCount()
		_, err = compareSequencePosts(next.posts, control, latest, count)
		if err == nil || !strings.Contains(err.Error(), "head 4:") || count.rank.knownFailures() != 1 || count.rank.differed != 1 {
			t.Fatalf("sequence hid unrelated check error: err=%v tally=%+v", err, count.rank)
		}
		t.Logf("sequence's unrelated same-state check still fails: %v", err)
	})

	t.Run("live-queue-and-record-errors", func(t *testing.T) {
		requireDatabase(t)
		start, err := decodeSequenceState(trace.States[0], vars)
		if err != nil {
			t.Fatal(err)
		}
		driver := newWindowDriver(t, mergewindowtest.NewOrigin(t), start)
		for _, state := range trace.States[1:3] {
			s, err := decodeSequenceState(state, vars)
			if err != nil {
				t.Fatal(err)
			}
			if err := driver.step(s.taken); err != nil {
				t.Fatal(err)
			}
		}
		// Two independent live errors beside the real head-3 rank gap: GitHub's queue changes
		// without an event, and Dispatch's rank of #4 changes without a model step.
		driver.h.GitHub.Edit(4, func(p *mergewindowtest.Pull) { p.Queued = true })
		rank := driver.ranks[4]
		driver.h.Issue(driver.issue(rank), "P"+rank.project, 0, rank.boardRank)
		count := newSequenceCount()
		known, err := driver.compare(next.recorded, next, control, count)
		if err == nil || !strings.Contains(err.Error(), "GitHub's merge queue") || !strings.Contains(err.Error(), "Dispatch's records") || len(known) == 0 || count.rank.knownFailures() != 1 || count.owedNothing != 1 {
			t.Fatalf("live unrelated assertions were hidden: known=%v err=%v tally=%+v owesNothing=%d", known, err, count.rank, count.owedNothing)
		}
		t.Logf("real queue and Dispatch record errors both fail beside the known rank failure; owesNothing still ran: %v", err)
	})
}

func TestSequenceEntryRankFailuresStaySeparate(t *testing.T) {
	traces := modelreplay.Quint(t).Run(t, modelreplay.RunOptions{
		Main: sequenceScenarioFile, Module: "priorityRankEntryRefusal", Seed: "6540", Traces: 1, Samples: 1, Steps: 4,
	})
	if len(traces) != 1 || len(traces[0].States) != 5 {
		t.Fatalf("entry regression returned %d traces; want one complete five-state trace", len(traces))
	}
	trace := traces[0]
	vars := sequenceVarsOf(t, trace)
	states := make([]sequenceState, len(trace.States))
	for i, state := range trace.States {
		decoded, err := decodeSequenceState(state, vars)
		if err != nil {
			t.Fatal(err)
		}
		states[i] = decoded
	}
	before := states[2]
	control := before.control
	judged, err := codeVerdicts(before.posts[0].facts)
	if err != nil {
		t.Fatal(err)
	}
	latest := map[int]mergewindowtest.PostedCheckRun{}
	for head, v := range judged {
		latest[head] = mergewindowtest.PostedCheckRun{Head: sequenceCommit(head), Title: v.Title, Conclusion: v.Conclusion}
	}
	t.Run("exact-model-control-refusal", func(t *testing.T) {
		got, err := codeCheck(latest[3])
		want := windowCheck{kind: "held", holders: []int{2}}
		if err != nil || !reflect.DeepEqual(got, want) || !postedCheck(before, 3).passes {
			t.Fatalf("entry boundary: actual=%+v want=%+v model=%+v err=%v", got, want, postedCheck(before, 3), err)
		}
		gap, _, err := compareSequenceEntry(3, 3, before.posts, control, latest, baseRank())
		if err != nil || gap != priorityGap {
			t.Fatalf("gap=%q err=%v; want the priority rank refusal", gap, err)
		}
	})
	for name, change := range map[string]func(map[int]mergewindowtest.PostedCheckRun){
		"missing-check": func(runs map[int]mergewindowtest.PostedCheckRun) { delete(runs, 3) },
		"wrong-head": func(runs map[int]mergewindowtest.PostedCheckRun) {
			run := runs[3]
			run.Head = sequenceCommit(4)
			runs[3] = run
		},
		"malformed-check": func(runs map[int]mergewindowtest.PostedCheckRun) {
			run := runs[3]
			run.Title = "not a window verdict"
			runs[3] = run
		},
		"unrelated-holder": func(runs map[int]mergewindowtest.PostedCheckRun) {
			run := runs[3]
			run.Title = "Held by #4"
			runs[3] = run
		},
		"unrelated-conclusion": func(runs map[int]mergewindowtest.PostedCheckRun) {
			run := runs[3]
			run.Conclusion = "success"
			runs[3] = run
		},
	} {
		t.Run(name, func(t *testing.T) {
			runs := maps.Clone(latest)
			change(runs)
			gap, _, err := compareSequenceEntry(3, 3, before.posts, control, runs, baseRank())
			if err == nil || gap != "" {
				t.Fatalf("unrelated entry error disappeared beside the priority gap: gap=%q err=%v", gap, err)
			}
		})
	}
	t.Run("missing-control", func(t *testing.T) {
		if gap, _, err := compareSequenceEntry(3, 3, before.posts, nil, latest, baseRank()); err == nil || gap != "" {
			t.Fatalf("missing control accepted: gap=%q err=%v", gap, err)
		}
	})
	t.Run("stale-control", func(t *testing.T) {
		stale := *control
		stale.facts.base++
		if gap, _, err := compareSequenceEntry(3, 3, before.posts, &stale, latest, baseRank()); err == nil || gap != "" {
			t.Fatalf("stale control accepted: gap=%q err=%v", gap, err)
		}
	})
	requireDatabase(t)
	origin := mergewindowtest.NewOrigin(t)
	t.Run("continues-all-states-without-agreement-credit", func(t *testing.T) {
		count := newSequenceCount()
		later := false
		replaySequence(t, origin, trace, count, func(_, next sequenceState) {
			later = later || next.taken.kind == "evaluate" && postedCheck(next, 3).kind == "queued"
		}, nil)
		if count.states != 5 || count.steps != 4 || count.entered != 1 || !later || count.checks["queued"] == 0 ||
			count.entryRefusals.compared != 1 || count.entryRefusals.known[priorityGap] != 1 || count.entryRefusals.agreed != 0 {
			t.Fatalf("entry continuation omitted a state, later assertion, or separate refusal count: later=%t counts=%+v", later, count)
		}
	})
	t.Run("queue-assertion-after-external-entry-still-fails", func(t *testing.T) {
		driver := newWindowDriver(t, origin, states[0])
		for _, state := range states[1:3] {
			if err := driver.step(state.taken); err != nil {
				t.Fatal(err)
			}
		}
		count := newSequenceCount()
		realCheck := driver.posted()[3]
		if err := driver.sequenceStep(states[3].taken, before.posts, control, count, t.Name()+" state 3 (enter)"); err != nil {
			t.Fatal(err)
		}
		if count.rank.agreed != 0 || count.entryRefusals.agreed != 0 || count.entryRefusals.known[priorityGap] != 1 ||
			!reflect.DeepEqual(driver.posted()[3], realCheck) || !slices.Contains(driver.h.GitHub.Queue(), 3) {
			t.Fatal("external input gained agreement credit, changed the real check, or failed to reach the queue")
		}
		if _, err := driver.compare(before.recorded, states[3], control, count); err != nil {
			t.Fatal(err)
		}
		driver.h.GitHub.Edit(3, func(p *mergewindowtest.Pull) { p.Queued = false })
		if _, err := driver.compare(before.recorded, states[3], control, count); err == nil || !strings.Contains(err.Error(), "GitHub's merge queue") {
			t.Fatalf("queue assertion after the injected entry did not fail: %v", err)
		}
	})
}

// TestKnownRankFailuresCloseOnTheOneRank holds the replays' allowance of known rank failures (Verification v33) to
// the base, with the probe's answer given (rankBase). One known failure of the rank, where the model holds a request
// that the code frees, as the rank control's code rule and every rule but the one that orders two issues at one board
// place by creation time, then key, do, passes as a known failure of that gap on a base whose CompareRank keeps the
// old rank. On a base whose CompareRank has the one board order it fails: classify gives a difference, and a tally
// that counted it as a known failure anyway fails its report (allowance). A difference the rank does not cause fails
// on both. The end-to-end one-rank control checks the probe against the code's comparator.
func TestKnownRankFailuresCloseOnTheOneRank(t *testing.T) {
	t.Parallel()
	equal := func(a, b string) bool { return a == b }
	control := rankAnswers[string]{code: "free", oneOrder: "free", ownBoard: "free", ownRank: "held by #2"}
	for _, tc := range []struct {
		name   string
		base   rankBase
		want   rankOutcome
		closed bool
	}{
		{"old-rank", rankBase{found: "a CompareRank that ranks two issues at one board place equal"}, knownRankFailure, false},
		{"one-rank", rankBase{oneRank: true, found: "a CompareRank with the one board order"}, differs, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, gap := classify("held by #2", "free", control, true, equal, tc.base)
			if o != tc.want || gap != boardTieGap {
				t.Fatalf("on %s, the known failure classifies as outcome %d of the gap %q; want outcome %d of %q", tc.base.found, o, gap, tc.want, boardTieGap)
			}
			if o, gap := classify("held by #2", "held by #3", control, true, equal, tc.base); o != differs || gap != "" {
				t.Fatalf("on %s, a difference the rank does not cause classifies as outcome %d of the gap %q; want a difference of none", tc.base.found, o, gap)
			}
			tally := newRankTallyOn(tc.base)
			tally.count(knownRankFailure, boardTieGap)
			err := tally.allowance()
			if (err != nil) != tc.closed {
				t.Fatalf("on %s, the allowance of one known failure answers %v; want it closed %t", tc.base.found, err, tc.closed)
			}
			t.Logf("on %s: classified as outcome %d; allowance: %v", tc.base.found, o, err)
		})
	}
}

// Strict record shapes and readiness mappings use actual model data, not a synthetic schema.
// Queue-cap, read-gap, per-check, approval-carry, base-conflict and blocked_by facts decode strictly.
// Checks at an older head map as the loader does: no checks fact at the current head, which Ready
// leaves unread (pushedHeadChecksUnread in modelScenarios compares it).
func TestModelDecoderBoundaries(t *testing.T) {
	trace := rankGapTrace(t)
	vars := modelVarsOf(t, trace)
	state := trace.States[0].Vars[vars.state].(modelreplay.Record)
	facts := state["facts"].(modelreplay.Record)
	withPull := func(change func(modelreplay.Record)) func(modelreplay.Record) {
		return func(r modelreplay.Record) {
			prs := append(modelreplay.Map(nil), r["prs"].(modelreplay.Map)...)
			p := maps.Clone(prs[0].Value.(modelreplay.Record))
			change(p)
			prs[0].Value = p
			r["prs"] = prs
		}
	}
	withRank := func(change func(modelreplay.Record)) func(modelreplay.Record) {
		return withPull(func(p modelreplay.Record) {
			rank := maps.Clone(p["rank"].(modelreplay.Record))
			change(rank)
			p["rank"] = rank
		})
	}
	// #1 of the start (head 1, its checks read there), approved at its head, with the check results given read at
	// checksHead.
	approvedWith := func(results modelreplay.Map, checksHead int64) func(modelreplay.Record) {
		return func(p modelreplay.Record) {
			p["approvals"] = modelreplay.Set{big.NewInt(1)}
			p["checkResults"] = results
			p["checksHead"] = big.NewInt(checksHead)
		}
	}
	// #1 of the start, open, queued or not, with its one approval at the older head 5 behind a conflict-resolving merge.
	behindResolvingMerge := func(queued bool) func(modelreplay.Record) {
		return func(p modelreplay.Record) {
			p["status"] = "open"
			p["queued"] = queued
			p["approvals"] = modelreplay.Set{big.NewInt(5)}
			p["carriedFrom"] = modelreplay.Set{big.NewInt(5)}
			p["resolvedFrom"] = modelreplay.Set{big.NewInt(5)}
		}
	}
	for name, row := range map[string]struct {
		change                  func(modelreplay.Record)
		ready, proof            bool
		passed, running, failed []string
	}{
		"passed-check-readiness": {
			change: approvedWith(modelreplay.Map{{Key: modelRequired, Value: modelPassed}}, 1),
			ready:  true, proof: true, passed: []string{modelRequired},
		},
		"running-check-readiness": {
			change: approvedWith(modelreplay.Map{{Key: modelRequired, Value: modelRunning}}, 1),
			proof:  true, running: []string{modelRequired},
		},
		"failed-check-readiness": {
			change: approvedWith(modelreplay.Map{{Key: modelRequired, Value: modelFailed}}, 1),
			proof:  true, failed: []string{modelRequired},
		},
		"missing-check-readiness": {
			change: approvedWith(modelreplay.Map{{Key: modelRequired, Value: modelMissing}}, 1),
			proof:  true,
		},
		"unnamed-check-readiness": {change: approvedWith(modelreplay.Map{}, 1), proof: true},
		"clean-carry-readiness": {
			change: func(p modelreplay.Record) {
				behindResolvingMerge(false)(p)
				p["resolvedFrom"] = modelreplay.Set{}
			},
			ready: true, proof: true, passed: []string{modelRequired},
		},
		"resolved-carry-readiness": {
			change: behindResolvingMerge(false), ready: true, proof: true, passed: []string{modelRequired},
		},
		"uncarried-approval-readiness": {
			change: func(p modelreplay.Record) { p["approvals"] = modelreplay.Set{big.NewInt(5)} },
			passed: []string{modelRequired},
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := maps.Clone(facts)
			withPull(row.change)(r)
			d := &modelDecoder{}
			f := d.facts(r, "facts")
			if d.err != nil {
				t.Fatalf("valid readiness facts did not decode: %v", d.err)
			}
			s, err := modelSnapshot(f)
			if err != nil {
				t.Fatal(err)
			}
			for _, pr := range s.PullRequests {
				if pr.Number != 1 {
					continue
				}
				if pr.ChecksHead != modelCommit(1) || !slices.Equal(pr.PassedChecks, row.passed) ||
					!slices.Equal(pr.RunningChecks, row.running) || !slices.Equal(pr.FailedChecks, row.failed) {
					t.Fatalf("checks were not mapped: %+v", pr)
				}
				if len(pr.Approvals) != 1 || pr.Approvals[0].Proof.Ready != row.proof {
					t.Fatalf("approval proof was not mapped: %+v", pr.Approvals)
				}
				got := mergewindow.Ready(pr, s.RequiredChecks, mergewindow.ApprovalCheck{})
				if got.Ready != row.ready || got.Unread != "" {
					t.Fatalf("Ready = %+v, want ready=%t with no unread fact", got, row.ready)
				}
				return
			}
			t.Fatal("snapshot omitted #1")
		})
	}
	for _, required := range []bool{false, true} {
		t.Run("configured-cap-required-"+map[bool]string{false: "false", true: "true"}[required], func(t *testing.T) {
			r := maps.Clone(facts)
			r["queueCap"], r["windowRequired"] = big.NewInt(1), required
			d := &modelDecoder{}
			f := d.facts(r, "facts")
			if d.err != nil {
				t.Fatal(d.err)
			}
			s, err := modelSnapshot(f)
			want := 0
			if required {
				want = 1
			}
			if err != nil || f.queueCap != 1 || f.windowRequired != required || s.QueueCap != want ||
				slices.Contains(s.RequiredChecks, mergewindow.CheckRunName) != required {
				t.Fatalf("configured cap 1, required %t: decoded %+v, snapshot %+v, error %v", required, f, s, err)
			}
		})
	}
	for name, change := range map[string]func(modelreplay.Record){
		"unknown-field":                func(r modelreplay.Record) { r["newFact"] = true },
		"missing-field":                func(r modelreplay.Record) { delete(r, "conflicts") },
		"removed-rank-setting":         func(r modelreplay.Record) { r["rankOrder"] = "priority-first" },
		"malformed-queue-cap":          func(r modelreplay.Record) { r["queueCap"] = "1" },
		"missing-queue-cap":            func(r modelreplay.Record) { delete(r, "queueCap") },
		"missing-window-required":      func(r modelreplay.Record) { delete(r, "windowRequired") },
		"malformed-window-required":    func(r modelreplay.Record) { r["windowRequired"] = "false" },
		"malformed-read-age":           func(r modelreplay.Record) { r["readAge"] = true },
		"missing-read-age":             func(r modelreplay.Record) { delete(r, "readAge") },
		"malformed-ever-read":          func(r modelreplay.Record) { r["everRead"] = big.NewInt(0) },
		"missing-ever-read":            func(r modelreplay.Record) { delete(r, "everRead") },
		"missing-base-conflict":        withPull(func(p modelreplay.Record) { delete(p, "baseConflict") }),
		"malformed-base-conflict":      withPull(func(p modelreplay.Record) { p["baseConflict"] = "false" }),
		"missing-resolution-history":   withPull(func(p modelreplay.Record) { delete(p, "resolvedFrom") }),
		"malformed-resolution-history": withPull(func(p modelreplay.Record) { p["resolvedFrom"] = true }),
		"missing-check-results":        withPull(func(p modelreplay.Record) { delete(p, "checkResults") }),
		"removed-failed-checks":        withPull(func(p modelreplay.Record) { p["failedChecks"] = modelreplay.Set{} }),
		"malformed-check-results":      withPull(func(p modelreplay.Record) { p["checkResults"] = modelreplay.Set{"ci-ok"} }),
		"unknown-check-result":         withPull(func(p modelreplay.Record) { p["checkResults"] = modelreplay.Map{{Key: "ci-ok", Value: "pending"}} }),
		"missing-blocks":               withRank(func(r modelreplay.Record) { delete(r, "blocks") }),
		"malformed-blocks":             withRank(func(r modelreplay.Record) { r["blocks"] = "ACME-1" }),
		"missing-finished":             withRank(func(r modelreplay.Record) { delete(r, "finished") }),
		"malformed-finished":           withRank(func(r modelreplay.Record) { r["finished"] = "false" }),
	} {
		t.Run(name, func(t *testing.T) {
			r := maps.Clone(facts)
			change(r)
			d := &modelDecoder{}
			d.facts(r, "facts")
			if d.err == nil {
				t.Fatal("malformed model input was accepted")
			}
			t.Log(d.err)
		})
	}
	for name, c := range map[string]struct {
		change func(modelreplay.Record)
		read   func(modelFacts) bool
	}{
		"queue-cap": {
			func(r modelreplay.Record) { r["queueCap"] = big.NewInt(1) },
			func(f modelFacts) bool { return f.queueCap == 1 },
		},
		"read-age-past-the-gap": {
			func(r modelreplay.Record) { r["readAge"] = big.NewInt(modelReadGap + 1) },
			func(f modelFacts) bool { return f.readAge == modelReadGap+1 },
		},
		"never-read": {
			func(r modelreplay.Record) { r["everRead"] = false },
			func(f modelFacts) bool { return !f.everRead },
		},
		"blocked-by-facts": {
			withRank(func(r modelreplay.Record) {
				r["blocks"] = modelreplay.Set{"ACME-2", "EXAMPLE-1"}
				r["finished"] = true
			}),
			func(f modelFacts) bool {
				return slices.Equal(f.prs[1].rank.blocks, []string{"ACME-2", "EXAMPLE-1"}) && f.prs[1].rank.finished
			},
		},
		"blocked-by-unread": {
			withRank(func(r modelreplay.Record) {
				r["known"] = false
				r["unread"] = "blocked-by"
			}),
			func(f modelFacts) bool { return !f.prs[1].rank.known && f.prs[1].rank.unread == "blocked-by" },
		},
		// A running check where no approval stands needs no readiness of version 41: the code and the model alike
		// count the pull request not ready.
		"running-check-without-approval": {
			withPull(func(p modelreplay.Record) { p["checkResults"] = modelreplay.Map{{Key: "ci-ok", Value: "running"}} }),
			func(f modelFacts) bool { return f.prs[1].checkResult(modelRequired) == modelRunning },
		},
		"failed-check-at-the-head": {
			withPull(approvedWith(modelreplay.Map{{Key: "ci-ok", Value: "failed"}}, 1)),
			func(f modelFacts) bool {
				return slices.Equal(f.prs[1].checksWith(modelFailed), []string{modelRequired})
			},
		},
		// Checks read only at the older head 5, a failure among them, are no checks fact at #1's head 1: the loader
		// joins the checks record on the head (delivery/window_facts.go), so the code gets no ChecksHead and no failed
		// check, and Ready leaves the checks unread, as the model's readiness does.
		"older-checks": {
			withPull(approvedWith(modelreplay.Map{{Key: "ci-ok", Value: "failed"}}, 5)),
			func(f modelFacts) bool {
				s, err := modelSnapshot(f)
				if err != nil || f.prs[1].checksHead != 5 {
					return false
				}
				for _, pr := range s.PullRequests {
					if pr.Number == 1 {
						return pr.ChecksHead == "" && len(pr.FailedChecks) == 0 && len(pr.PassedChecks) == 0 && len(pr.RunningChecks) == 0 &&
							strings.HasPrefix(mergewindow.Ready(pr, s.RequiredChecks, mergewindow.ApprovalCheck{}).Unread, "the checks of #1 at ")
					}
				}
				return false
			},
		},
		// A queued pull request is ready on its queue place, in the model's readiness and the code's Ready alike, so
		// its approval behind a conflict-resolving merge decides nothing, but is still decoded.
		"queued-resolution-history": {
			withPull(behindResolvingMerge(true)),
			func(f modelFacts) bool {
				p := f.prs[1]
				return p.status == "open" && p.queued && slices.Equal(p.approvals, []int{5}) && slices.Equal(p.carriedFrom, []int{5}) &&
					slices.Equal(p.resolvedFrom, []int{5})
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := maps.Clone(facts)
			c.change(r)
			d := &modelDecoder{}
			f := d.facts(r, "facts")
			if d.err != nil || !c.read(f) {
				t.Fatalf("the model's facts did not decode as the model wrote them: %v; read %+v", d.err, f)
			}
		})
	}

	var verdict modelreplay.Record
	for _, e := range state["posted"].(modelreplay.Map) {
		if posted := e.Value.(modelreplay.Record); posted["present"] == true {
			verdict = posted["verdict"].(modelreplay.Record)
			break
		}
	}
	if verdict == nil {
		t.Fatal("the rank-gap run's start posts no verdict")
	}
	first := verdict["members"].(modelreplay.Map)[0]
	number := int(first.Key.(*big.Int).Int64())
	withMember := func(change func(modelreplay.Record)) modelreplay.Record {
		r := maps.Clone(verdict)
		members := append(modelreplay.Map(nil), r["members"].(modelreplay.Map)...)
		m := maps.Clone(members[0].Value.(modelreplay.Record))
		change(m)
		members[0].Value = m
		r["members"] = members
		return r
	}
	withWait := func(change func(modelreplay.Record)) func(modelreplay.Record) {
		return func(m modelreplay.Record) {
			w := maps.Clone(m["wait"].(modelreplay.Record))
			change(w)
			m["wait"] = w
		}
	}
	for name, change := range map[string]func(modelreplay.Record){
		"unknown-kind":          func(m modelreplay.Record) { m["kind"] = "waits-for-queue" },
		"missing-wait":          func(m modelreplay.Record) { delete(m, "wait") },
		"malformed-wait":        func(m modelreplay.Record) { m["wait"] = big.NewInt(1) },
		"missing-wait-field":    withWait(func(w modelreplay.Record) { delete(w, "above") }),
		"malformed-wait-field":  withWait(func(w modelreplay.Record) { w["cap"] = "1" }),
		"missing-lower-layer":   func(m modelreplay.Record) { delete(m, "lowerLayer") },
		"malformed-lower-layer": func(m modelreplay.Record) { m["lowerLayer"] = "2" },
	} {
		t.Run(name, func(t *testing.T) {
			d := &modelDecoder{}
			d.verdict(withMember(change), "verdict")
			if d.err == nil {
				t.Fatal("a malformed model verdict was accepted")
			}
			t.Log(d.err)
		})
	}
	for name, c := range map[string]struct {
		change func(modelreplay.Record)
		read   func(modelMember) bool
	}{
		"waits-for-cap": {
			func(m modelreplay.Record) {
				m["kind"] = "waits-for-cap"
				m["wait"] = modelreplay.Record{"length": big.NewInt(1), "cap": big.NewInt(1), "above": big.NewInt(2)}
			},
			func(m modelMember) bool {
				return m.kind == "waits-for-cap" && reflect.DeepEqual(m.wait, mergewindow.CapWait{Length: 1, Cap: 1, Above: 2})
			},
		},
		"waits-for-layer": {
			func(m modelreplay.Record) {
				m["kind"] = "waits-for-layer"
				m["lowerLayer"] = big.NewInt(1)
			},
			func(m modelMember) bool { return m.kind == "waits-for-layer" && m.lowerLayer == 1 },
		},
		"gives-way": {
			func(m modelreplay.Record) {
				m["kind"] = "gives-way"
				m["unread"] = modelreplay.Set{"repository"}
			},
			func(m modelMember) bool {
				return m.kind == "gives-way" && slices.Equal(m.unread, []string{"repository"})
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := &modelDecoder{}
			v := d.verdict(withMember(c.change), "verdict")
			if d.err != nil || !c.read(v.members[number]) {
				t.Fatalf("the model's verdict did not decode as the model wrote it: %v; read %+v", d.err, v.members[number])
			}
		})
	}
}

// The schema migration must keep the saved two-transition lost-enqueue execution intact.
func TestModelSavedRaceSchema(t *testing.T) {
	trace := readSavedTrace(t, modelRacePath)
	if len(trace.States) != 3 {
		t.Fatalf("the saved race has %d states; want its start and two entries", len(trace.States))
	}
	vars := sequenceVarsOf(t, trace)
	want := []sequenceTaken{
		{kind: "init", delivered: true},
		{kind: "enter", n: 1, delivered: false},
		{kind: "enter", n: 2, delivered: true},
	}
	var posts []modelPost
	for i, raw := range trace.States {
		s, err := decodeSequenceState(raw, vars)
		if err != nil {
			t.Fatalf("saved race state %d: %v", i, err)
		}
		if s.taken != want[i] || s.raceEntry != (i == 2) {
			t.Fatalf("saved race state %d: step %+v, race %t", i, s.taken, s.raceEntry)
		}
		if !s.facts.windowRequired || !s.recorded.windowRequired || s.facts.queueCap != 0 || s.recorded.queueCap != 0 {
			t.Errorf("saved race state %d changed its required, uncapped configuration", i)
		}
		if i == 0 {
			posts = s.posts
		} else if !reflect.DeepEqual(posts, s.posts) {
			t.Fatalf("saved race state %d changed a posted verdict or its original facts", i)
		}
		for n := 1; n <= 4; n++ {
			p, r := s.facts.prs[n], s.recorded.prs[n]
			if p.head != n || r.head != n || p.queued != (n <= i) || r.queued != (i == 2 && n <= 2) {
				t.Errorf("saved race state %d, #%d: head/queue changed: facts %+v, recorded %+v", i, n, p, r)
			}
		}
		d := &modelDecoder{}
		state := raw.Vars[vars.state].(modelreplay.Record)
		if d.flag(state["badEntry"], "badEntry") {
			t.Errorf("saved race state %d reports a current-post violation", i)
		}
		if d.flag(state["capStarted"], "capStarted") || d.flag(state["tailPending"], "tailPending") {
			t.Errorf("saved race state %d acquired an enforcement or tail operation", i)
		}
		gateCount := -1
		for _, entry := range d.entries(state["counts"], "counts") {
			if d.text(entry.Key, "counts key") == "window-required" {
				gateCount = d.integer(entry.Value, "counts.window-required")
			}
		}
		if gateCount != 0 {
			t.Errorf("saved race state %d has window-required count %d, want 0", i, gateCount)
		}
		if tcount := d.integer(raw.Vars["transitions"], "transitions"); tcount != i {
			t.Errorf("saved race state %d has %d transitions", i, tcount)
		}
		if d.err != nil {
			t.Fatal(d.err)
		}
	}
}

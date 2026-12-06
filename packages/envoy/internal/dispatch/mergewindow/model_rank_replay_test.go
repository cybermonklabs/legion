package mergewindow_test

//ci:reads tests/models/merge-window/merge_window.qnt TestReplayRankFailuresStaySeparate and TestModelDecoderBoundaries use the model's actual verdicts and rank controls
//ci:reads packages/envoy/internal/dispatch/mergewindow/testdata/sequence_actions.qnt The rank replay regression uses the real window actions and their posted-facts rank control
//ci:reads packages/envoy/internal/dispatch/mergewindow/testdata/sequence_scenarios.qnt The rank replay regression runs crossProjectRankGap without changing its expectations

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
			later = later || p.head == 3 && p.members[3].kind == "free" && len(p.facts.prs[2].failedChecks) > 0
		}, nil)
		if !later || count.states != 5 || count.rank.compared != 40 || count.rank.agreed != 36 || count.rank.knownFailures() != 4 || count.rank.differed != 0 {
			t.Fatalf("later=%t states=%d tally=%+v; want all five states, 40 comparisons = 36 agreements + 4 known failures", later, count.states, count.rank)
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
		t.Logf("head 4 still fails after head 3's known rank failures: %v", err)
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
		count := &sequenceCount{checks: map[string]int{}, rank: newRankTally()}
		if _, err := compareSequencePosts(next.posts, control, latest, count); err != nil || count.rank.agreed != 3 || count.rank.knownFailures() != 1 {
			t.Fatalf("sequence classification: err=%v tally=%+v", err, count.rank)
		}
		latest[4] = mergewindowtest.PostedCheckRun{Title: freeTitle(4), Conclusion: "success"}
		count = &sequenceCount{checks: map[string]int{}, rank: newRankTally()}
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
		count := &sequenceCount{checks: map[string]int{}, rank: newRankTally()}
		known, err := driver.compare(next.recorded, next, control, count)
		if err == nil || !strings.Contains(err.Error(), "GitHub's merge queue") || !strings.Contains(err.Error(), "Dispatch's records") || len(known) == 0 || count.rank.knownFailures() != 1 || count.owedNothing != 1 {
			t.Fatalf("live unrelated assertions were hidden: known=%v err=%v tally=%+v owesNothing=%d", known, err, count.rank, count.owedNothing)
		}
		t.Logf("real queue and Dispatch record errors both fail beside the known rank failure; owesNothing still ran: %v", err)
	})
}

// Strict record shapes and unsupported-producer refusals use actual model data, not a synthetic schema. The
// queue cap's and the read gap's facts and verdicts decode, into the code's terms where the two name them
// apart; a malformed one still fails.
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
	for name, change := range map[string]func(modelreplay.Record){
		"unknown-field":                         func(r modelreplay.Record) { r["newFact"] = true },
		"missing-field":                         func(r modelreplay.Record) { delete(r, "ordersKnown") },
		"malformed-order-pair":                  func(r modelreplay.Record) { r["mergeAfter"] = modelreplay.Set{modelreplay.Tuple{"ACME-1"}} },
		"malformed-queue-cap":                   func(r modelreplay.Record) { r["queueCap"] = "1" },
		"missing-queue-cap":                     func(r modelreplay.Record) { delete(r, "queueCap") },
		"malformed-read-age":                    func(r modelreplay.Record) { r["readAge"] = true },
		"missing-read-age":                      func(r modelreplay.Record) { delete(r, "readAge") },
		"malformed-ever-read":                   func(r modelreplay.Record) { r["everRead"] = big.NewInt(0) },
		"missing-ever-read":                     func(r modelreplay.Record) { delete(r, "everRead") },
		"missing-base-conflict":                 withPull(func(p modelreplay.Record) { delete(p, "baseConflict") }),
		"malformed-base-conflict":               withPull(func(p modelreplay.Record) { p["baseConflict"] = "false" }),
		"missing-resolution-history":            withPull(func(p modelreplay.Record) { delete(p, "resolvedFrom") }),
		"malformed-resolution-history":          withPull(func(p modelreplay.Record) { p["resolvedFrom"] = true }),
		"base-conflict-producer-still-required": withPull(func(p modelreplay.Record) { p["baseConflict"] = true }),
		"resolution-producer-still-required": withPull(func(p modelreplay.Record) {
			p["approvals"] = modelreplay.Set{big.NewInt(5)}
			p["carriedFrom"] = modelreplay.Set{big.NewInt(5)}
			p["resolvedFrom"] = modelreplay.Set{big.NewInt(5)}
		}),
	} {
		t.Run(name, func(t *testing.T) {
			r := maps.Clone(facts)
			change(r)
			d := &modelDecoder{}
			d.facts(r, "facts")
			if d.err == nil {
				t.Fatal("malformed or unsupported model input was accepted")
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
				return m.kind == "waits-for-cap" && m.wait == mergewindow.CapWait{Length: 1, Cap: 1, Above: 2}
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
		if d.flag(state["badEntry"], "badEntry") || d.flag(state["badOrderEntry"], "badOrderEntry") {
			t.Errorf("saved race state %d reports a current-post violation", i)
		}
		if tcount := d.integer(raw.Vars["transitions"], "transitions"); tcount != i {
			t.Errorf("saved race state %d has %d transitions", i, tcount)
		}
		if d.err != nil {
			t.Fatal(d.err)
		}
	}
}

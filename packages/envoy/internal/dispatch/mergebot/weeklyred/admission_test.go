package weeklyred

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

var (
	candidate   = Candidate{Repo: "example/service", Base: "base", Tree: "tree"}
	observedRed = Red{Key: redCase, RunID: "week-1"}
)

func healthyState() State {
	return State{Version: 1, Latest: fixtureTime, Reds: map[Key]Red{redCase: observedRed}}
}

const passingXML = `<testsuite><testcase classname="service" name="TestRed"/></testsuite>`
const failingXML = `<testsuite><testcase classname="service" name="TestRed"><failure/></testcase></testsuite>`

func verifiedFix() Proof {
	return Proof{Candidate: candidate, Version: 1, Complete: true, Fixes: []Fix{{
		Red: observedRed, At: redCase,
		Tree: []Execution{
			{Run: 1, Uncached: true, Executed: true, Status: "PASSED", TestXML: passingXML},
			{Run: 2, Uncached: true, Executed: true, Status: "PASSED", TestXML: passingXML},
			{Run: 3, Uncached: true, Executed: true, Status: "PASSED", TestXML: passingXML},
		},
	}}}
}

func TestAdmissionRequiresThreeDistinctUncachedCandidateRuns(t *testing.T) {
	const passing = `,"uncached":true,"executed":true,"status":"PASSED","test_xml":"<testsuite><testcase classname=\"service\" name=\"TestRed\"/></testsuite>"}`
	const oldBase = `,"base_attempts":[{"uncached":true,"executed":true,"status":"FAILED","test_xml":"<testsuite><testcase classname=\"service\" name=\"TestRed\"><failure/></testcase></testsuite>"}]`
	r1 := `{"run":1` + passing
	r2 := `{"run":2` + passing
	r3 := `{"run":3` + passing
	for _, tc := range []struct {
		name, runs, extra, runID string
		allow                    bool
	}{
		{name: "weekly receipt and three passes", runs: strings.Join([]string{r1, r2, r3}, ","), allow: true},
		{name: "old one pass proof", runs: r1, extra: oldBase},
		{name: "two runs", runs: r1 + "," + r2, extra: oldBase},
		{name: "duplicated run", runs: r1 + "," + r2 + "," + r2, extra: oldBase},
		{name: "cached run", runs: r1 + "," + r2 + "," + strings.Replace(r3, `"uncached":true`, `"uncached":false`, 1), extra: oldBase},
		{name: "failed run", runs: r1 + "," + r2 + "," + strings.Replace(r3, `"status":"PASSED"`, `"status":"FAILED"`, 1), extra: oldBase},
		{name: "skipped case", runs: r1 + "," + r2 + "," + strings.Replace(r3, `name=\"TestRed\"/>`, `name=\"TestRed\"><skipped/></testcase>`, 1), extra: oldBase},
		{name: "different weekly receipt", runs: r1 + "," + r2 + "," + r3, runID: "week-0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const fields = `"Target":"//service:service_test","Configuration":"linux-amd64","Shard":1,"Classname":"service","Name":"TestRed"`
			runID := tc.runID
			if runID == "" {
				runID = "week-1"
			}
			wire := `{"Repo":"example/service","Base":"base","Tree":"tree","set_version":1,"complete":true,"fixes":[{"red":{"RunID":"` +
				runID + `","Key":{` + fields + `}},"at":{` + fields + `},"tree_attempts":[` + tc.runs + `]` + tc.extra + `}]}`
			proof, err := ReadProof(strings.NewReader(wire))
			if err != nil {
				t.Fatal(err)
			}
			permit, err := Admit(t.Context(), healthyState(), candidate, fixtureTime, 8*24*time.Hour,
				func(context.Context, Candidate, int64) (Proof, error) { return proof, nil })
			if tc.allow {
				if err != nil || len(permit.Fixes) != 1 || permit.Fixes[0] != observedRed {
					t.Fatalf("three candidate passes should select the original weekly red, got %+v, %v", permit, err)
				}
			} else if err == nil {
				t.Fatal("admission accepted insufficient candidate runs")
			}
		})
	}
}

func TestAdmissionHoldsWithoutVerifiedFix(t *testing.T) {
	for _, name := range []string{"missing", "skipped", "no case XML", "incomplete attempt list", "retry passed after failure", "wrong base", "wrong tree", "new red"} {
		t.Run(name, func(t *testing.T) {
			state, proof := healthyState(), verifiedFix()
			switch name {
			case "missing":
				proof.Fixes = nil
			case "skipped":
				proof.Fixes[0].Tree[0].TestXML = `<testsuite><testcase classname="service" name="TestRed"><skipped/></testcase></testsuite>`
			case "no case XML":
				proof.Fixes[0].Tree[0].TestXML = ""
			case "incomplete attempt list":
				proof.Complete = false
			case "retry passed after failure":
				proof.Fixes[0].Tree[0].Status = "FAILED"
				proof.Fixes[0].Tree[0].TestXML = failingXML
			case "wrong base":
				proof.Base = "other-base"
			case "wrong tree":
				proof.Tree = "other-tree"
			case "new red":
				state.Version++
			}
			_, err := Admit(t.Context(), state, candidate, fixtureTime, 8*24*time.Hour, func(context.Context, Candidate, int64) (Proof, error) { return proof, nil })
			if err == nil {
				t.Fatal("admission permitted a write without current executed fix evidence")
			}
		})
	}
}

func TestAdmissionCannotInferAHealthyStateFromMissingOrOverdueReceipts(t *testing.T) {
	for _, input := range []struct {
		state State
		now   time.Time
	}{
		{State{}, fixtureTime},
		{State{Latest: fixtureTime, Problem: "unreadable receipt"}, fixtureTime},
		{State{Latest: fixtureTime}, fixtureTime.Add(9 * 24 * time.Hour)},
	} {
		_, err := Admit(t.Context(), input.state, candidate, input.now, 8*24*time.Hour, nil)
		if err == nil {
			t.Fatalf("admission permitted a write with state %+v at %s", input.state, input.now)
		}
	}
}

func TestAdmissionPermitsOneVerifiedFixAndKeepsOtherReds(t *testing.T) {
	state := healthyState()
	other := Key{Target: label, Configuration: configuration, Shard: 1, Classname: "service", Name: "TestOther"}
	state.Reds[other] = Red{Key: other, RunID: "week-1"}
	permit, err := Admit(t.Context(), state, candidate, fixtureTime, 8*24*time.Hour, func(context.Context, Candidate, int64) (Proof, error) { return verifiedFix(), nil })
	if err != nil || len(permit.Fixes) != 1 || permit.Fixes[0] != observedRed {
		t.Fatalf("admission for one fix = %+v, %v", permit, err)
	}
}

func TestEmptyWeeklyAdmissionStartsNoExtraTestWork(t *testing.T) {
	state := State{Version: 1, Latest: fixtureTime}
	_, err := Admit(t.Context(), state, candidate, fixtureTime, 8*24*time.Hour, func(context.Context, Candidate, int64) (Proof, error) {
		t.Error("admission looked up fix evidence with an empty unresolved set")
		return Proof{}, errors.New("no evidence")
	})
	if err != nil {
		t.Fatalf("empty healthy state held a candidate: %v", err)
	}
}

func BenchmarkEmptyWeeklyAdmission(b *testing.B) {
	state := State{Version: 1, Latest: fixtureTime}
	for b.Loop() {
		if _, err := Admit(b.Context(), state, candidate, fixtureTime, 8*24*time.Hour, nil); err != nil {
			b.Fatal(err)
		}
	}
}

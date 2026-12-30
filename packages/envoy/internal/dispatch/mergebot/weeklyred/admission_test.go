package weeklyred

import (
	"context"
	"errors"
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
		Base: []Execution{{Uncached: true, Executed: true, Status: "FAILED", TestXML: failingXML}},
		Tree: []Execution{{Uncached: true, Executed: true, Status: "PASSED", TestXML: passingXML}},
	}}}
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
				proof.Fixes[0].Tree = append([]Execution{{Uncached: true, Executed: true, Status: "FAILED", TestXML: failingXML}}, proof.Fixes[0].Tree...)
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

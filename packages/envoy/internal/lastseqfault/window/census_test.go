package window

import (
	"slices"
	"strings"
	"testing"
)

const censusTest = "TestLastSeqFaultTheCase"

// afterLanding is an after-landing case of A4's form: its trials by their paths under its test,
// each planted control with the kinds of harm it states, and two holders the harm its controls
// must show together. Only the control the outside script runs states two holders.
func afterLanding() CensusCase {
	return CensusCase{Test: censusTest, ControlsShow: "two_holders", Trials: []CensusTrial{
		{Path: "leader-copy/before-reads/envoy"},
		{Path: "leader-copy/before-reads/planted-success", Control: true, States: []string{"lost"}},
		{Path: "leader-copy/after-reads/envoy"},
		{Path: "leader-copy/after-reads/planted-success", Control: true, States: []string{"lost"}},
		{Path: "every-copy/before-reads/envoy"},
		{Path: "every-copy/before-reads/planted-success", Control: true, States: []string{"lost", "two_holders"}},
		{Path: "every-copy/after-reads/envoy"},
		{Path: "every-copy/after-reads/planted-success", Control: true, States: []string{"lost"}},
		{Path: "transient/envoy"},
		{Path: "transient/planted-no-gate", Control: true, States: []string{"skipped"}},
		{Path: "transient/faulted-read"},
	}}
}

// outsideTrials are the trials of afterLanding the outside script runs, a line each.
var outsideTrials = []string{censusTest + "/every-copy/before-reads/envoy", censusTest + "/every-copy/before-reads/planted-success"}

// sliceTargets are one target for each trial of c but those the outside script runs.
func sliceTargets(c CensusCase) []string {
	var targets []string
	for _, trial := range c.Trials {
		if name := c.Test + "/" + trial.Path; !slices.Contains(outsideTrials, name) {
			targets = append(targets, name)
		}
	}
	return targets
}

func without(all []string, drop ...string) []string {
	return slices.DeleteFunc(slices.Clone(all), func(s string) bool { return slices.Contains(drop, s) })
}

// stating is c with the control at path stating states.
func stating(c CensusCase, path string, states ...string) CensusCase {
	for i, trial := range c.Trials {
		if trial.Path == path {
			c.Trials[i].States = states
		}
	}
	return c
}

// The census holds each trial of a case exactly once, in a fault target or a line of the outside
// script, and holds the case's planted controls, by the kinds each states, to the harm its
// controls must show together: a case whose controls, taken together, state no such harm fails,
// whichever holder runs them. The layouts and cases are planted. The build (2) layouts are the
// static plants of a fixed set run incomplete: a trial that no target holds never runs, and a
// layout of no target runs no trial.
func TestTheCensusHoldsEachTrialOnceAndTheControlsToTheirCasesHarm(t *testing.T) {
	t.Parallel()
	base := sliceTargets(afterLanding())
	with := func(all []string, extra ...string) []string { return append(slices.Clone(all), extra...) }
	before := censusTest + "/every-copy/before-reads"
	stateNone := func(c CensusCase) CensusCase {
		for i := range c.Trials {
			c.Trials[i].States = nil
		}
		return c
	}
	for _, row := range []struct {
		name             string
		c                CensusCase
		targets, outside []string
		fails            []string
	}{
		{"a slice for each trial, and the outside script's trials a line each, passes",
			afterLanding(), base, outsideTrials, nil},
		{"targets of another case are not this case's",
			afterLanding(), with(base, "TestLastSeqFaultTheCaseBefore/transient/envoy"), outsideTrials, nil},
		{"a case whose controls state its harm, though no one control states only it, passes",
			stating(stating(afterLanding(), "every-copy/before-reads/planted-success", "lost"), "transient/planted-no-gate", "skipped", "two_holders"), base, outsideTrials, nil},
		{"a case that names no harm for its controls, each stating none, passes",
			func() CensusCase {
				c := stateNone(afterLanding())
				c.ControlsShow = ""
				return c
			}(), base, outsideTrials, nil},

		{"a trial no target holds never runs, and fails",
			afterLanding(), without(base, censusTest+"/transient/faulted-read"), outsideTrials,
			[]string{"no fault target runs " + censusTest + "/transient/faulted-read, nor a line of the outside script"}},
		{"a layout of no target runs no trial, and fails for each",
			afterLanding(), nil, nil,
			[]string{"no fault target runs " + censusTest + "/leader-copy/before-reads/envoy", "no fault target runs " + censusTest + "/transient/planted-no-gate"}},
		{"the outside script's trials left out of its list never run, and fail",
			afterLanding(), base, nil,
			[]string{"no fault target runs " + before + "/planted-success, nor a line of the outside script"}},
		{"a trial two slices hold fails",
			afterLanding(), with(base, censusTest+"/transient"), outsideTrials,
			[]string{"2 holders run " + censusTest + "/transient/envoy, and one must"}},
		{"a control that a slice and a line of the outside script both hold fails",
			afterLanding(), with(base, before+"/planted-success"), outsideTrials,
			[]string{"2 holders run " + before + "/planted-success, and one must: the fault target of " + before + "/planted-success, the outside script's line " + before + "/planted-success"}},
		{"a target whose path holds no trial fails",
			afterLanding(), with(base, censusTest+"/leader-copy/sideways"), outsideTrials,
			[]string{"the fault target of " + censusTest + "/leader-copy/sideways holds no trial of " + censusTest}},
		{"a line of the outside script that holds no trial fails",
			afterLanding(), base, with(outsideTrials, censusTest+"/transient/no-such"),
			[]string{"the outside script's line " + censusTest + "/transient/no-such holds no trial of " + censusTest}},
		{"an A4 case whose controls never state two holders, though each states a kind, fails",
			stating(afterLanding(), "every-copy/before-reads/planted-success", "lost"), base, outsideTrials,
			[]string{"the planted controls of " + censusTest + " state lost, skipped, taken together, and not two_holders"}},
		{"a case whose every control states none while it names a harm fails",
			stateNone(afterLanding()), base, outsideTrials,
			[]string{"the planted controls of " + censusTest + " state no harm, taken together, and not two_holders"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			found := Census(row.c, row.targets, row.outside)
			text := strings.Join(found, "\n")
			if len(row.fails) == 0 && len(found) > 0 {
				t.Fatalf("the census fails the layout:\n%s", text)
			}
			if len(row.fails) > 0 && len(found) == 0 {
				t.Fatalf("the census passes the layout, which must fail naming %q", row.fails)
			}
			for _, want := range row.fails {
				if !strings.Contains(text, want) {
					t.Errorf("the census's findings do not name %q:\n%s", want, text)
				}
			}
		})
	}
}

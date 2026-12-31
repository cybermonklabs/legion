package window

import (
	"slices"
	"strings"
	"testing"
)

const censusTest = "TestLastSeqFaultTheCase"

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

func trialTargets(c CensusCase) []string {
	var targets []string
	for _, trial := range c.Trials {
		targets = append(targets, c.Test+"/"+trial.Path)
	}
	return targets
}

func without(all []string, drop ...string) []string {
	return slices.DeleteFunc(slices.Clone(all), func(s string) bool { return slices.Contains(drop, s) })
}

func stating(c CensusCase, path string, states ...string) CensusCase {
	for i, trial := range c.Trials {
		if trial.Path == path {
			c.Trials[i].States = states
		}
	}
	return c
}

// The census holds each trial of a case exactly once, in one fault target, and holds the case's
// planted controls, by the kinds each states, to the harm its controls must show together: a case
// whose controls, taken together, state no such harm fails, whichever target runs them. The
// layouts and cases are planted. The build (2) layouts are the static plants of a fixed set run
// incomplete: a trial that no target holds never runs, and a layout of no target runs no trial.
func TestTheCensusHoldsEachTrialOnceAndTheControlsToTheirCasesHarm(t *testing.T) {
	t.Parallel()
	base := trialTargets(afterLanding())
	with := func(all []string, extra ...string) []string { return append(slices.Clone(all), extra...) }
	before := censusTest + "/every-copy/before-reads"
	stateNone := func(c CensusCase) CensusCase {
		for i := range c.Trials {
			c.Trials[i].States = nil
		}
		return c
	}
	for _, row := range []struct {
		name    string
		c       CensusCase
		targets []string
		fails   []string
	}{
		{"a target for each trial passes",
			afterLanding(), base, nil},
		{"targets of another case are not this case's",
			afterLanding(), with(base, "TestLastSeqFaultTheCaseBefore/transient/envoy"), nil},
		{"a case whose controls state its harm, though no one control states only it, passes",
			stating(stating(afterLanding(), "every-copy/before-reads/planted-success", "lost"), "transient/planted-no-gate", "skipped", "two_holders"), base, nil},
		{"a case that names no harm for its controls, each stating none, passes",
			func() CensusCase {
				c := stateNone(afterLanding())
				c.ControlsShow = ""
				return c
			}(), base, nil},

		{"a trial no target holds never runs, and fails",
			afterLanding(), without(base, censusTest+"/transient/faulted-read"),
			[]string{"no fault target runs " + censusTest + "/transient/faulted-read"}},
		{"a layout of no target runs no trial, and fails for each",
			afterLanding(), nil,
			[]string{"no fault target runs " + censusTest + "/leader-copy/before-reads/envoy", "no fault target runs " + censusTest + "/transient/planted-no-gate"}},
		{"an every-copy pair that no target holds never runs, and fails for each",
			afterLanding(), without(base, before+"/envoy", before+"/planted-success"),
			[]string{"no fault target runs " + before + "/envoy", "no fault target runs " + before + "/planted-success"}},
		{"a trial two targets hold fails",
			afterLanding(), with(base, censusTest+"/transient"),
			[]string{"2 fault targets run " + censusTest + "/transient/envoy, and one must"}},
		{"a control that two targets name alike fails",
			afterLanding(), with(base, before+"/planted-success"),
			[]string{"2 fault targets run " + before + "/planted-success, and one must: " + before + "/planted-success, " + before + "/planted-success"}},
		{"a target whose path holds no trial fails",
			afterLanding(), with(base, censusTest+"/leader-copy/sideways"),
			[]string{"the fault target of " + censusTest + "/leader-copy/sideways holds no trial of " + censusTest}},
		{"a transient target whose path holds no trial fails",
			afterLanding(), with(base, censusTest+"/transient/no-such"),
			[]string{"the fault target of " + censusTest + "/transient/no-such holds no trial of " + censusTest}},
		{"an A4 case whose controls never state two holders, though each states a kind, fails",
			stating(afterLanding(), "every-copy/before-reads/planted-success", "lost"), base,
			[]string{"the planted controls of " + censusTest + " state lost, skipped, taken together, and not two_holders"}},
		{"an A4 case whose own-code trial states two holders but whose controls never do fails",
			stating(stating(afterLanding(), "every-copy/before-reads/planted-success", "lost"), "transient/envoy", "two_holders"), base,
			[]string{"the planted controls of " + censusTest + " state lost, skipped, taken together, and not two_holders"}},
		{"a case whose every control states none while it names a harm fails",
			stateNone(afterLanding()), base,
			[]string{"the planted controls of " + censusTest + " state no harm, taken together, and not two_holders"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			found := Census(row.c, row.targets)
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

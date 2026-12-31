package window

import (
	"fmt"
	"slices"
	"strings"
)

// A CensusCase is a fault case as the census reads it: Test, the name of its test, its trials
// (lastseqfault's Case.Trials) and ControlsShow, the harm its planted controls must show together,
// "" for a case whose every control shows none.
type CensusCase struct {
	Test         string
	ControlsShow string
	Trials       []CensusTrial
}

// A CensusTrial is one trial of a case: its path under the case's test (fault[/placement]/variant),
// whether it is a planted control, and the kinds of harm a control states its plant produces,
// none for one that states it shows none.
type CensusTrial struct {
	Path    string
	Control bool
	States  []string
}

// Census is each way the fault targets of one build fail c. targets are the trials each fault
// target runs, by its forced-order.sh -tests selection, a test or a subtest path under one. Each
// trial of c is held by exactly one of them, each of them that names c's test holds a trial of it,
// and c's planted controls, whichever target runs each, state together the harm c names for them,
// since each control's own run checks only the kind that control states: a case whose controls
// never state that harm could pass every run without its harm shown.
func Census(c CensusCase, targets []string) []string {
	held := map[string]bool{}
	var found []string
	var stated []string
	for _, trial := range c.Trials {
		name := c.Test + "/" + trial.Path
		var holders []string
		for _, target := range targets {
			if name == target || strings.HasPrefix(name, target+"/") {
				held[target] = true
				holders = append(holders, target)
			}
		}
		switch len(holders) {
		case 0:
			found = append(found, fmt.Sprintf("no fault target runs %s", name))
		case 1:
		default:
			found = append(found, fmt.Sprintf("%d fault targets run %s, and one must: %s", len(holders), name, strings.Join(holders, ", ")))
		}
		if trial.Control {
			for _, kind := range trial.States {
				if !slices.Contains(stated, kind) {
					stated = append(stated, kind)
				}
			}
		}
	}
	for _, target := range targets {
		if !held[target] && (target == c.Test || strings.HasPrefix(target, c.Test+"/")) {
			found = append(found, fmt.Sprintf("the fault target of %s holds no trial of %s", target, c.Test))
		}
	}
	if c.ControlsShow != "" && !slices.Contains(stated, c.ControlsShow) {
		slices.Sort(stated)
		kinds := strings.Join(stated, ", ")
		if kinds == "" {
			kinds = "no harm"
		}
		found = append(found, fmt.Sprintf("the planted controls of %s state %s, taken together, and not %s, the harm they must show together: each control's run checks only the kind it states", c.Test, kinds, c.ControlsShow))
	}
	return found
}

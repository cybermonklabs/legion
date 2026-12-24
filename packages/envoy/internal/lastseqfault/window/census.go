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

// Census is each way the merge group's fault targets and the outside script fail c. targets are
// the trials each fault target runs, by its forced-order.sh -tests selection, a test or a
// subtest path under one, and outside the lines of the list lastseqfault-outside.sh runs, one
// selection a line. Each trial of c is held by exactly one of them, each of them that names c's
// test holds a trial of it, and c's planted controls, whichever holder runs each, state together
// the harm c names for them, since each control's own run checks only the kind that control
// states: a case whose controls never state that harm could pass every run without its harm
// shown.
func Census(c CensusCase, targets, outside []string) []string {
	type holder struct {
		name, selection string
		held            bool
	}
	var holders []*holder
	for _, s := range targets {
		holders = append(holders, &holder{name: "the fault target of " + s, selection: s})
	}
	for _, s := range outside {
		holders = append(holders, &holder{name: "the outside script's line " + s, selection: s})
	}
	var found []string
	var stated []string
	for _, trial := range c.Trials {
		name := c.Test + "/" + trial.Path
		var by []string
		for _, h := range holders {
			if name == h.selection || strings.HasPrefix(name, h.selection+"/") {
				h.held = true
				by = append(by, h.name)
			}
		}
		switch len(by) {
		case 0:
			found = append(found, fmt.Sprintf("no fault target runs %s, nor a line of the outside script", name))
		case 1:
		default:
			found = append(found, fmt.Sprintf("%d holders run %s, and one must: %s", len(by), name, strings.Join(by, ", ")))
		}
		if trial.Control {
			for _, kind := range trial.States {
				if !slices.Contains(stated, kind) {
					stated = append(stated, kind)
				}
			}
		}
	}
	for _, h := range holders {
		if !h.held && (h.selection == c.Test || strings.HasPrefix(h.selection, c.Test+"/")) {
			found = append(found, fmt.Sprintf("%s holds no trial of %s", h.name, c.Test))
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

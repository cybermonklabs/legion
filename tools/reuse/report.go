package reuse

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Report is the structured result of one run's decisions, which the renderers of the pull-request
// table and the run's log read.
type Report struct {
	Run       string
	Commit    string
	Decisions []Decision
	Audited   []Unit
}

const noDecisionText = "this run examined no unit"

// Counts returns how many decisions each reason gave.
func (r Report) Counts() map[Reason]int {
	counts := map[Reason]int{}
	for _, decision := range r.Decisions {
		counts[decision.Reason]++
	}
	return counts
}

func (r Report) reused() int {
	reused := 0
	for _, decision := range r.Decisions {
		if decision.Reuse {
			reused++
		}
	}
	return reused
}

type reportJSON struct {
	Run       string         `json:"run"`
	Commit    string         `json:"commit"`
	Examined  int            `json:"examined"`
	Reused    int            `json:"reused"`
	Ran       int            `json:"ran"`
	Counts    map[Reason]int `json:"counts"`
	Decisions []Decision     `json:"decisions"`
	Audited   []Unit         `json:"audited"`
	Note      string         `json:"note,omitempty"`
}

// JSON renders the report with its fields in one order and its counts by reason, and says when it
// examined no unit rather than holding an empty list that reads as a clean run.
func (r Report) JSON() ([]byte, error) {
	reused := r.reused()
	out := reportJSON{
		Run:       r.Run,
		Commit:    r.Commit,
		Examined:  len(r.Decisions),
		Reused:    reused,
		Ran:       len(r.Decisions) - reused,
		Counts:    r.Counts(),
		Decisions: r.Decisions,
		Audited:   r.Audited,
	}
	if len(r.Decisions) == 0 {
		out.Note = noDecisionText
	}
	return json.Marshal(out)
}

// reasonOrder is the order a report lists reasons in, from the reuse to the gates that refuse one.
var reasonOrder = []Reason{
	ReasonReused,
	ReasonNoRecord,
	ReasonIncomplete,
	ReasonAnswerDiffers,
	ReasonUntrusted,
	ReasonInvalidated,
	ReasonUnreadable,
	ReasonNoFullRun,
}

// Text renders the report for a reader: the run, how many units reused and ran, a line for each
// reason that decided a unit, and a line for each unit that ran with the reason it ran.
func (r Report) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "run %s at commit %s\n", r.Run, r.Commit)
	if len(r.Decisions) == 0 {
		fmt.Fprintf(&b, "%s\n", noDecisionText)
		return b.String()
	}
	reused := r.reused()
	fmt.Fprintf(&b, "%d unit%s reused, %d ran\n", reused, plural(reused), len(r.Decisions)-reused)
	counts := r.Counts()
	for _, reason := range reasonOrder {
		if counts[reason] > 0 {
			fmt.Fprintf(&b, "%s: %d\n", reason, counts[reason])
		}
	}
	for _, decision := range r.Decisions {
		if !decision.Reuse {
			fmt.Fprintf(&b, "  %s: %s\n", decision.Unit, decision.Reason)
		}
	}
	fmt.Fprintf(&b, "audited: %d\n", len(r.Audited))
	for _, unit := range r.Audited {
		fmt.Fprintf(&b, "  %s\n", unit)
	}
	return b.String()
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

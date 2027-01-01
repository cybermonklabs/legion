package goingplan

import (
	"errors"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/going/agentwire"
)

// Carry is the proposal that carries on plan, the plan of an ended run: the rows its person
// approved there that did not run, each with its approved call. Rows whose call was sent there
// with no outcome kept come first, then the rest, each group in plan order. A reference to an
// earlier row takes the record that row made where it ran (created), and the carried row's new
// place where it did not. From gives, for each change of the proposal, its row's number in plan.
// A plan that is not approved, whose rows all ran, or that holds a row other than a call, carries
// nothing: its proposal has no changes.
func Carry(plan Plan, created map[int]string) (proposal agentwire.PlanProposal, from []int, err error) {
	if plan.State != "approved" {
		return agentwire.PlanProposal{}, nil, nil
	}
	rows := make(map[int]Row, len(plan.Rows))
	left := make(map[int]bool)
	for _, row := range plan.Rows {
		rows[row.Number] = row
		if row.State == "approved" || row.State == "unknown" {
			if !IsCall(row.Tool) {
				return agentwire.PlanProposal{}, nil, nil
			}
			left[row.Number] = true
		}
	}
	var unsure, rest []int
	for _, row := range plan.Rows {
		switch {
		case !left[row.Number]:
		case row.State == "unknown" && !slices.ContainsFunc(row.Needs, func(need int) bool { return left[need] }):
			unsure = append(unsure, row.Number)
		default:
			rest = append(rest, row.Number)
		}
	}
	from = append(unsure, rest...)
	if len(from) == 0 {
		return agentwire.PlanProposal{}, nil, nil
	}
	place := make(map[int]int, len(from))
	for at, number := range from {
		place[number] = at
	}
	if len(from) == len(plan.Rows) {
		proposal.Summary = plan.Summary
	}
	for _, number := range from {
		row := rows[number]
		carried, err := rewriteCallRefs(row, func(index int) (string, error) {
			if at, carried := place[index]; carried {
				return "$" + strconv.Itoa(at), nil
			}
			if key := created[index]; key != "" {
				return key, nil
			}
			return "", refusal("required change %d made no record", index)
		})
		if err != nil {
			return agentwire.PlanProposal{}, nil, changeError(number, row.Tool, err)
		}
		var needs []int
		for _, need := range row.Needs {
			if at, carried := place[need]; carried {
				needs = append(needs, at)
			}
		}
		slices.Sort(needs)
		proposal.Changes = append(proposal.Changes, agentwire.PlanChange{Tool: row.Tool, Arguments: carried.Arguments, Needs: needs})
	}
	return proposal, from, nil
}

// MarkCarried marks each row of built, the plan Build made of Carry's proposal of plan, with what
// became of it in plan: OutcomeUnknown where its call was sent there with no outcome kept, and
// ChangedSinceApproval where its item no longer holds what its person approved there, beside what
// that plan's own earlier rows wrote (landings). A row that names a record an earlier row makes is
// never changed: that record did not exist when its person approved it. Built takes its version
// again.
func MarkCarried(built *Plan, plan Plan, from []int, landings []Landing) error {
	if len(from) != len(built.Rows) {
		return errors.New("the carried plan and its proposal hold different rows")
	}
	rows := make(map[int]Row, len(plan.Rows))
	for _, row := range plan.Rows {
		rows[row.Number] = row
	}
	for at := range built.Rows {
		approved, held := rows[from[at]]
		if !held {
			return errors.New("the carried plan names a row its plan does not hold")
		}
		call, err := parseCall(approved.Arguments)
		if err != nil {
			return err
		}
		row := &built.Rows[at]
		row.OutcomeUnknown = approved.State == "unknown"
		row.ChangedSinceApproval = len(callRefs(call, approved.Needs)) == 0 && !SameSinceShown(approved, row.Observation, plan, landings)
	}
	built.Version = ""
	var err error
	built.Version, err = Version(*built)
	return err
}

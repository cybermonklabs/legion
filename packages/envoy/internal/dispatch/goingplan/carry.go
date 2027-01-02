package goingplan

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

// Carry is the proposal that carries on plan, the plan of an ended run: the rows its person
// approved there that did not run, each with its approved call. Rows whose call was sent there
// with no outcome kept come first, then the rest, each group in plan order. A reference to an
// earlier row takes the record that row made where it ran (created), and the carried row's new
// place where it did not. From gives, for each change of the proposal, its row's number in plan.
// A row that names the record of an earlier row that did not make one there, as a row that failed,
// is not carried, nor is a row that needs a row that failed or was skipped there or a row not
// carried so; the other rows are. A plan that is not approved, whose rows all ran, or that holds a
// row other than a call, carries nothing: its proposal has no changes.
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
	lost := make(map[int]bool)
	for _, row := range plan.Rows {
		if !left[row.Number] {
			lost[row.Number] = row.State == "failed" || row.State == "skipped"
			continue
		}
		call, err := parseCall(row.Arguments)
		if err != nil {
			return agentwire.PlanProposal{}, nil, changeError(row.Number, row.Tool, err)
		}
		if slices.ContainsFunc(row.Needs, func(need int) bool { return lost[need] }) ||
			slices.ContainsFunc(callRefs(call, row.Needs), func(index int) bool { return !left[index] && created[index] == "" }) {
			lost[row.Number], left[row.Number] = true, false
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

// CarriedCall is what became, in the plan a Continue carries from, of the call of a row it
// carries: Key is the request key the call was sent under there, or would have been, Arguments is
// that call's arguments with its references to earlier rows filled in, and Unsure says a call under
// Key may have made the change.
type CarriedCall struct {
	Key       string
	Arguments json.RawMessage
	Unsure    bool
}

// MarkCarried marks each row of built, the plan Build made of Carry's proposal of plan, with what
// became of it in plan: OutcomeUnknown where its call was sent there with no outcome kept, as its
// row's state or its call (calls) says, or where that row was itself carried so, and
// ChangedSinceApproval where its item no longer holds what its person approved there, beside what
// that plan's own earlier rows wrote (landings). A row that names a record an earlier row makes is
// never changed: that record did not exist when its person approved it. A row that sends the call
// its row sent there takes that call's key. Built takes its version again.
func MarkCarried(catalogue *goingapi.Catalogue, built *Plan, plan Plan, from []int, landings []Landing, calls map[int]CarriedCall) error {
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
		row, sent := &built.Rows[at], calls[from[at]]
		row.OutcomeUnknown = approved.State == "unknown" || approved.OutcomeUnknown || sent.Unsure
		row.ChangedSinceApproval = len(callRefs(call, approved.Needs)) == 0 && !SameSinceShown(catalogue, approved, row.Observation, plan, landings)
		if sent.Key != "" && SameValue(row.Arguments, sent.Arguments) {
			row.CallKey = sent.Key
		}
	}
	built.Version = ""
	var err error
	built.Version, err = Version(*built)
	return err
}

// CallKey is the request key a call row of plan in run sends its call under: the key of the call
// that its row was carried from, where the row still sends that call, else its own, which its
// arguments and the values it sends beside them (Since.Sends) name.
func CallKey(run string, plan int, row Row) string {
	if row.CallKey != "" {
		return row.CallKey
	}
	named := slices.Clone(row.Arguments)
	if call, err := parseCall(row.Arguments); err == nil {
		for _, value := range row.Values {
			if _, given := call.Body[value.Name]; value.In == "body" && !given {
				named = append(append(named, value.Name...), value.Value...)
			}
		}
	}
	digest := sha256.Sum256(named)
	return fmt.Sprintf("going.%s.%d.%d.%s", run, plan, row.Number, hex.EncodeToString(digest[:8]))
}

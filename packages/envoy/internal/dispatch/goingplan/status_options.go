package goingplan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingtools"
)

// StatusOptions names the ordinary status plan to read as the person.
type StatusOptions struct {
	Issue, Status                   string
	IncludeChildren, UnlinkChildren bool
}

// StatusStep is one ordinary status plan step. An empty Status identifies an
// unlink; ParentBefore names the parent used to order this change with its neighbours.
type StatusStep struct{ Issue, ParentBefore, Status string }

func statusOptionsOf(args goingtools.Arguments) StatusOptions {
	return StatusOptions{
		Issue: args.Text("issue"), Status: args.Text("status"),
		IncludeChildren: args.Picks("include_children", goingtools.GuardTrue{}),
		UnlinkChildren:  args.Picks("unlink_children", goingtools.GuardTrue{}),
	}
}

func (opts StatusOptions) active() bool {
	return opts.IncludeChildren || opts.UnlinkChildren
}

// The range of output rows an input change became. A create has one row.
type rowSpan struct{ first, count int }

func expandStatusOptions(ctx context.Context, inputs []proposalInput, backend Backend) ([]agentwire.PlanChange, error) {
	out := make([]agentwire.PlanChange, 0, len(inputs))
	spans := make([]rowSpan, len(inputs))
	for index, input := range inputs {
		first := len(out)
		needs := []int{}
		for _, need := range input.need {
			span := spans[need]
			for offset := range span.count {
				needs = append(needs, span.first+offset)
			}
		}
		options := statusOptionsOf(input.args)
		if input.tool == issueUpdate && options.active() {
			steps, err := backend.StatusSteps(ctx, options)
			if err != nil {
				return nil, changeError(index, input.tool, err)
			}
			if len(steps) == 0 {
				return nil, changeError(index, input.tool, errors.New("status planner returned no steps for the named issue"))
			}
			if first+len(steps)+len(inputs)-index-1 > MaxRows {
				return nil, changeError(index, input.tool, refusal("status options would give this plan more than %d rows", MaxRows))
			}
			out, err = addStatusRows(out, steps, needs)
			if err != nil {
				return nil, changeError(index, input.tool, err)
			}
		} else {
			err := rewriteIssueRefs(input.args, input.tool, func(need int) (string, error) {
				return "$" + strconv.Itoa(spans[need].first), nil
			})
			if err != nil {
				return nil, changeError(index, input.tool, err)
			}
			arguments, err := json.Marshal(input.args)
			if err != nil {
				return nil, changeError(index, input.tool, err)
			}
			out = append(out, agentwire.PlanChange{Tool: input.tool, Arguments: arguments, Needs: needs})
		}
		spans[index] = rowSpan{first: first, count: len(out) - first}
	}
	return out, nil
}

// These rows keep the ordinary planner's order. A parent/child pair also carries
// an explicit dependency so a failed or unticked neighbour cannot be skipped over.
func addStatusRows(rows []agentwire.PlanChange, steps []StatusStep, inherited []int) ([]agentwire.PlanChange, error) {
	first := len(rows)
	for index, step := range steps {
		args := goingtools.Arguments{"issue": goingtools.ArgumentString(step.Issue)}
		if step.Status == "" {
			if step.ParentBefore == "" {
				return nil, fmt.Errorf("status planner returned an unlink with no parent at step %d", index)
			}
			args["parent"] = json.RawMessage("null")
		} else {
			args["status"] = goingtools.ArgumentString(step.Status)
		}
		if err := checkArguments(registeredWrites[issueUpdate], args); err != nil {
			return nil, fmt.Errorf("invalid status step %d: %v", index, err)
		}
		arguments, err := json.Marshal(args)
		if err != nil {
			return nil, err
		}
		needs := append([]int{}, inherited...)
		for earlier, previous := range steps[:index] {
			if previous.Issue == step.ParentBefore || previous.ParentBefore == step.Issue {
				needs = append(needs, first+earlier)
			}
		}
		rows = append(rows, agentwire.PlanChange{Tool: issueUpdate, Arguments: arguments, Needs: needs})
	}
	return rows, nil
}

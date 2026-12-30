package goingplan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/going/agentwire"
)

// StatusOptions names the ordinary status plan to read as the person.
type StatusOptions struct {
	Issue, Status                   string
	IncludeChildren, UnlinkChildren bool
}

// StatusStep is one ordinary status plan step. An empty Status identifies an
// unlink; ParentBefore names the parent used to order this change with its neighbours.
type StatusStep struct{ Issue, ParentBefore, Status string }

func statusOptionsOf(args map[string]any) StatusOptions {
	issue, _ := args["issue"].(string)
	status, _ := args["status"].(string)
	return StatusOptions{
		Issue: issue, Status: status, IncludeChildren: args["include_children"] == true,
		UnlinkChildren: args["unlink_children"] == true,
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
			if IsCall(input.tool) {
				renumberCallRefs(input.args, spans)
			} else {
				renumberRefs(input, spans)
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

func renumberRefs(input proposalInput, spans []rowSpan) {
	move := func(value any) any {
		if index, ref := issueRef(value); ref {
			return "$" + strconv.Itoa(spans[index].first)
		}
		return value
	}
	for _, name := range issueRefArguments(input.tool) {
		value, given := input.args[name]
		if !given {
			continue
		}
		if items, list := value.([]any); list {
			for i, item := range items {
				items[i] = move(item)
			}
		} else {
			input.args[name] = move(value)
		}
	}
}

func renumberCallRefs(args map[string]any, spans []rowSpan) {
	move := func(value any) any {
		if index, ref := issueRef(value); ref && index < len(spans) {
			return "$" + strconv.Itoa(spans[index].first)
		}
		return value
	}
	if path, held := args["path"].(string); held {
		segments := strings.Split(path, "/")
		for at, segment := range segments {
			segments[at] = move(segment).(string)
		}
		args["path"] = strings.Join(segments, "/")
	}
	body, held := args["body"].(map[string]any)
	if !held {
		return
	}
	for name, value := range body {
		if items, list := value.([]any); list {
			for at, item := range items {
				items[at] = move(item)
			}
			continue
		}
		body[name] = move(value)
	}
}

// These rows keep the ordinary planner's order. A parent/child pair also carries
// an explicit dependency so a failed or unticked neighbour cannot be skipped over.
func addStatusRows(rows []agentwire.PlanChange, steps []StatusStep, inherited []int) ([]agentwire.PlanChange, error) {
	first := len(rows)
	for index, step := range steps {
		args := map[string]any{"issue": step.Issue}
		if step.Status == "" {
			if step.ParentBefore == "" {
				return nil, fmt.Errorf("status planner returned an unlink with no parent at step %d", index)
			}
			args["parent"] = nil
		} else {
			args["status"] = step.Status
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

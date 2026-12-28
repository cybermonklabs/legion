package goingplan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

type Tick struct {
	Row    int                        `json:"row" required:"true"`
	Tick   *bool                      `json:"tick" required:"true" nullable:"false"`
	Values map[string]json.RawMessage `json:"values,omitempty"`
}

// SameValue compares JSON without depending on Postgres's object key order.
func SameValue(a, b json.RawMessage) bool {
	if string(a) == string(b) {
		return true
	}
	var x, y any
	left := json.NewDecoder(bytes.NewReader(a))
	left.UseNumber()
	right := json.NewDecoder(bytes.NewReader(b))
	right.UseNumber()
	return left.Decode(&x) == nil && right.Decode(&y) == nil && reflect.DeepEqual(x, y)
}

func SameBefore(a, b Observation) bool {
	if a.Item != b.Item || a.Issue != b.Issue || b.Deleted || !reflect.DeepEqual(a.Claim, b.Claim) {
		return false
	}
	if len(a.Fields) == 1 && a.Fields[0] == string(goingtools.DocumentEdit) && reflect.DeepEqual(a.Fields, b.Fields) {
		// The version can advance when already-reviewed live text settles.
		var left, right struct {
			Token string `json:"token"`
		}
		return json.Unmarshal(a.Before, &left) == nil && json.Unmarshal(b.Before, &right) == nil &&
			left.Token != "" && left.Token == right.Token
	}
	return SameValue(a.Before, b.Before)
}

func (r Row) Change() agentwire.PlanChange {
	return agentwire.PlanChange{Tool: r.Tool, Arguments: r.Arguments, Needs: r.Needs}
}

// Review checks exactly the reviewed plan, keeping dependency and target identity
// fixed. If an observation changed, it returns a fresh waiting plan without any
// edits from the refused approval.
func Review(ctx context.Context, plan Plan, ticks []Tick, backend Backend) (Plan, bool, error) {
	selected := make(map[int]Tick, len(ticks))
	for _, tick := range ticks {
		_, duplicate := selected[tick.Row]
		if tick.Row < 0 || tick.Row >= len(plan.Rows) || tick.Tick == nil || duplicate ||
			(plan.Rows[tick.Row].State != "waiting" && plan.Rows[tick.Row].State != "approved") {
			return Plan{}, false, refusal("each review tick must name one pending row and must occur only once")
		}
		selected[tick.Row] = tick
	}
	fresh, next := plan, plan
	fresh.Rows = append([]Row(nil), plan.Rows...)
	next.Rows = append([]Row(nil), plan.Rows...)
	next.State = "approved"
	changed := false
	for i, row := range plan.Rows {
		if row.State != "waiting" && row.State != "approved" {
			continue
		}
		tick, explicit := selected[i]
		if !explicit || !*tick.Tick || blockedByOmitted(row, next.Rows) {
			next.Rows[i].State = "skipped"
			continue
		}
		shown, err := backend.Observe(ctx, row.Change())
		if err != nil {
			return Plan{}, false, changeError(i, row.Tool, err)
		}
		if !SameBefore(row.Observation, shown) {
			fresh.Rows[i].Observation = shown
			changed = true
		}
		edited, err := editRow(row, tick.Values, next.Rows[:i])
		if err != nil {
			return Plan{}, false, changeError(i, row.Tool, err)
		}
		if err := backend.Authorize(ctx, edited.Change(), next.Rows[:i]); err != nil {
			return Plan{}, false, changeError(i, row.Tool, err)
		}
		if len(tick.Values) != 0 {
			shown, err = backend.Observe(ctx, edited.Change())
			if err != nil {
				return Plan{}, false, changeError(i, row.Tool, err)
			}
		}
		edited.State, edited.Observation, edited.Automatic = "approved", shown, false
		next.Rows[i] = edited
	}
	if changed {
		next = fresh
	}
	if !changed {
		next.State = "done"
		for _, row := range next.Rows {
			if row.State == "approved" {
				next.State = "approved"
				break
			}
		}
	}
	var err error
	next.Version, err = Version(next)
	return next, changed, err
}

var ErrDraftChanged = errors.New("the document changed after this draft was shown")

// ReviseSuggestion changes the wording of one waiting draft and recomputes
// its diff. Its target, quote and dependencies stay bound to the proposal.
func ReviseSuggestion(ctx context.Context, plan Plan, index int, replacement string, backend Backend) (Plan, error) {
	if plan.State != agentwire.StateWaiting || index < 0 || index >= len(plan.Rows) {
		return Plan{}, refusal("choose a waiting document suggestion")
	}
	row := plan.Rows[index]
	if row.State != agentwire.StateWaiting || row.Tool != "dispatch_suggest" {
		return Plan{}, refusal("choose a waiting document suggestion")
	}
	tool, args, err := fieldArguments(row)
	if err != nil {
		return Plan{}, err
	}
	if args["replace_with"] == replacement {
		return Plan{}, refusal("change the proposed replacement before saving it")
	}
	args["replace_with"] = replacement
	if err := checkArguments(tool, args); err != nil {
		return Plan{}, err
	}
	row.Arguments, err = json.Marshal(args)
	if err != nil {
		return Plan{}, err
	}
	if err := backend.Authorize(ctx, row.Change(), plan.Rows[:index]); err != nil {
		return Plan{}, err
	}
	shown, err := backend.Observe(ctx, row.Change())
	if err != nil {
		return Plan{}, err
	}
	if !SameBefore(row.Observation, shown) {
		return Plan{}, ErrDraftChanged
	}
	row.Observation = shown
	plan.Rows = append([]Row(nil), plan.Rows...)
	plan.Rows[index] = row
	plan.Version, err = Version(plan)
	return plan, err
}

func blockedByOmitted(row Row, earlier []Row) bool {
	for _, need := range row.Needs {
		if earlier[need].State == "skipped" || earlier[need].State == "failed" {
			return true
		}
	}
	return false
}

func editRow(row Row, values map[string]json.RawMessage, earlier []Row) (Row, error) {
	if len(values) == 0 {
		return row, nil
	}
	if row.Class == goingtools.DocumentEdit {
		return Row{}, refusal("a changed document operation needs a new proposal and review")
	}
	tool, args, err := fieldArguments(row)
	if err != nil {
		return Row{}, err
	}
	for key, raw := range values {
		if _, known := args[key]; !known {
			return Row{}, refusal("%q is not shown on this row", key)
		}
		switch key {
		case "issue", "ask", "project", "release", "force", "expected_sequence", "advances_revision":
			return Row{}, refusal("%q cannot be changed in a review", key)
		}
		before, _ := json.Marshal(args[key])
		if SameValue(before, raw) {
			continue
		}
		if hasSymbolicIssue(args[key]) {
			return Row{}, refusal("%q is bound to a create in this plan", key)
		}
		value, err := decodeArguments(append(append([]byte(`{"value":`), raw...), '}'))
		if err != nil || hasSymbolicIssue(value["value"]) {
			return Row{}, refusal("%q cannot set a new symbolic dependency in a review", key)
		}
		args[key] = value["value"]
	}
	if err := checkArguments(tool, args); err != nil {
		return Row{}, err
	}
	changes := make([]agentwire.PlanChange, len(earlier))
	for i := range earlier {
		changes[i] = earlier[i].Change()
	}
	if err := checkIssueRefs(tool, args, row.Needs, changes); err != nil {
		return Row{}, err
	}
	row.Arguments, err = json.Marshal(args)
	return row, err
}

func hasSymbolicIssue(value any) bool {
	if values, ok := value.([]any); ok {
		for _, v := range values {
			if hasSymbolicIssue(v) {
				return true
			}
		}
	}
	_, found := issueRef(value)
	return found
}

// ResolveCreates uses only keys attached to committed creates of this plan.
func ResolveCreates(row Row, created map[int]string) (Row, error) {
	_, args, err := fieldArguments(row)
	if err != nil {
		return Row{}, err
	}
	resolve := func(v any) (any, error) {
		if n, symbolic := issueRef(v); symbolic {
			if key := created[n]; key != "" {
				return key, nil
			}
			return nil, fmt.Errorf("required create row %d did not create an issue", n)
		}
		return v, nil
	}
	for _, field := range issueRefArguments(row.Tool) {
		if list, ok := args[field].([]any); ok {
			for i, item := range list {
				list[i], err = resolve(item)
				if err != nil {
					return Row{}, err
				}
			}
		} else if value, exists := args[field]; exists {
			args[field], err = resolve(value)
			if err != nil {
				return Row{}, err
			}
		}
	}
	row.Arguments, err = json.Marshal(args)
	return row, err
}

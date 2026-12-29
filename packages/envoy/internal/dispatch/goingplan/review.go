package goingplan

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"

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
	return a.Item == b.Item && a.Issue == b.Issue && !b.Deleted &&
		reflect.DeepEqual(a.Claim, b.Claim) && SameValue(a.Before, b.Before)
}

// SameSinceShown says whether a row's item still holds what its person approved. What the plan's
// own earlier rows wrote is no change to it.
func SameSinceShown(row Row, now Observation, plan Plan, landings []Landing) bool {
	shown := row.Observation
	if SameBefore(shown, now) {
		return true
	}
	var before, live map[string]json.RawMessage
	_ = json.Unmarshal(shown.Before, &before)
	_ = json.Unmarshal(now.Before, &live)
	for _, landing := range landings {
		effect := landing.Effect
		if landing.Plan != plan.Number || landing.Row >= row.Number || effect == nil {
			continue
		}
		if slices.Contains(effect.Fields, "priority") || slices.Contains(effect.Fields, "parent") {
			for _, derived := range []string{"resolved_priority", "priority_from"} {
				if _, holds := before[derived]; holds {
					before[derived] = live[derived]
				}
			}
		}
		if effect.Item != row.Item {
			continue
		}
		for _, field := range effect.Fields {
			if _, holds := before[field]; holds {
				before[field] = effect.After[field]
			}
			switch {
			case field == "claim":
				shown.Claim = nil
				_ = json.Unmarshal(effect.After[field], &shown.Claim)
			case field == "status" && now.Claim == nil:
				shown.Claim = nil
			}
		}
	}
	if row.Class == goingtools.Claim {
		shown.Before, _ = json.Marshal(shown.Claim)
	}
	if row.Class == goingtools.Field && before != nil {
		shown.Before, _ = json.Marshal(before)
	}
	return SameBefore(shown, now)
}

func (r Row) Change() agentwire.PlanChange {
	return agentwire.PlanChange{Tool: r.Tool, Arguments: r.Arguments, Needs: r.Needs}
}

// Review checks exactly the reviewed plan, keeping dependency and target identity
// fixed. If an observation changed, it returns a fresh waiting plan without any
// edits from the refused approval. If the review changed a row that a comment or a
// message needs, and left the words as they were, it returns the plan waiting with
// the review's edits and marks those words, since they were written for the old value.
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
	reviewed := map[int]string{}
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
		edited.State, edited.Observation = "approved", shown
		next.Rows[i] = edited
		if !SameValue(row.Arguments, edited.Arguments) {
			reviewed[i] = reviewedWhat(row, tick.Values)
		}
	}
	if changed {
		next = fresh
	} else if stalePosts(plan, &next, selected, reviewed) {
		changed = true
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

// stalePosts marks each approved comment or message that needs a row the review changed, unless the
// review also rewrote its words, and then puts every row the review weighed back to waiting, with
// the review's edits. It says whether it marked any.
func stalePosts(plan Plan, next *Plan, selected map[int]Tick, reviewed map[int]string) bool {
	marked := map[int]string{}
	for i, row := range next.Rows {
		if _, rewrote := selected[i].Values["body"]; row.State != "approved" || rewrote ||
			row.Class != goingtools.Text && row.Class != goingtools.Send {
			continue
		}
		for _, need := range row.Needs {
			if what, changed := reviewed[need]; changed {
				marked[i] = "its words were written before you changed " + what + "; approve it again if they still hold"
				break
			}
		}
	}
	if len(marked) == 0 {
		return false
	}
	next.State = "waiting"
	for i := range next.Rows {
		if was := plan.Rows[i].State; was == "waiting" || was == "approved" {
			next.Rows[i].State = "waiting"
		}
		next.Rows[i].Changed = marked[i]
	}
	return true
}

// reviewedWhat names what a review changed on a row, such as "the priority of DSP-5".
func reviewedWhat(row Row, values map[string]json.RawMessage) string {
	var fields []string
	for _, name := range slices.Sorted(maps.Keys(values)) {
		if name = strings.TrimSuffix(strings.ReplaceAll(name, "_", " "), " add"); !slices.Contains(fields, name) {
			fields = append(fields, name)
		}
	}
	what := strings.Join(fields, " and ")
	if row.Item == "" || row.Tool == "dispatch_issue" {
		return "the " + what + " of the new issue"
	}
	return "the " + what + " of " + row.Item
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
		case "issue", "ask", "project", "release", "force", "expected_sequence", "advances_revision",
			"comment", "session", "sessions", "artifact", "reply_to", "reply_to_ask", "in_reply_to":
			return Row{}, refusal("%q cannot be changed in a review", key)
		}
		before, _ := json.Marshal(args[key])
		if SameValue(before, raw) {
			continue
		}
		// Only an issue argument can name a new issue of the plan; a person's text, such as a
		// comment that reads "$20", is never read as one.
		names := slices.Contains(issueRefArguments(row.Tool), key)
		if names && hasSymbolicIssue(args[key]) {
			return Row{}, refusal("%q is bound to a create in this plan", key)
		}
		value, err := decodeArguments(append(append([]byte(`{"value":`), raw...), '}'))
		if err != nil {
			return Row{}, refusal("%q is not a value: %v", key, err)
		}
		if names && hasSymbolicIssue(value["value"]) {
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
			return nil, refusal("required create row %d did not create an issue", n)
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

package goingplan

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"reflect"
	"slices"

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
		followInheritedPriority(before, live, row.Item, effect)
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

func followInheritedPriority(before, live map[string]json.RawMessage, item string, effect *Effect) {
	if _, holds := before["resolved_priority"]; !holds {
		return
	}
	var source, now *string
	_ = json.Unmarshal(before["priority_from"], &source)
	_ = json.Unmarshal(live["priority_from"], &now)
	var written *int
	wrote := slices.Contains(effect.Fields, "priority") && json.Unmarshal(effect.After["priority"], &written) == nil
	from := func(key *string) bool { return key != nil && *key == effect.Item }
	follow := func(resolved, origin json.RawMessage) {
		before["resolved_priority"], before["priority_from"] = resolved, origin
	}
	switch {
	case effect.Item == item && slices.Contains(effect.Fields, "parent"),
		wrote && written == nil && (effect.Item == item || from(source)):
		follow(live["resolved_priority"], live["priority_from"])
	case slices.Contains(effect.Fields, "parent") && source != nil && (now == nil || *now != *source):
		follow(live["resolved_priority"], live["priority_from"])
	case wrote && effect.Item == item:
		follow(effect.After["priority"], json.RawMessage("null"))
	case wrote && (from(source) || from(now)):
		origin, _ := json.Marshal(effect.Item)
		follow(effect.After["priority"], origin)
	}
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
		edited.State, edited.Observation = "approved", shown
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
		if SameValue(args[key], raw) {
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

func hasSymbolicIssue(value json.RawMessage) bool {
	decoder := jsontext.NewDecoder(bytes.NewBuffer(value))
	for {
		if decoder.PeekKind() == jsontext.KindBeginObject {
			if decoder.SkipValue() != nil {
				return false
			}
			continue
		}
		token, err := decoder.ReadToken()
		if err != nil {
			return false
		}
		if token.Kind() == jsontext.KindString {
			if _, found := issueRef(token.String()); found {
				return true
			}
		}
	}
}

// ResolveCreates uses only keys attached to committed creates of this plan.
func ResolveCreates(row Row, created map[int]string) (Row, error) {
	_, args, err := fieldArguments(row)
	if err != nil {
		return Row{}, err
	}
	err = rewriteIssueRefs(args, row.Tool, func(create int) (string, error) {
		if key := created[create]; key != "" {
			return key, nil
		}
		return "", refusal("required create row %d did not create an issue", create)
	})
	if err != nil {
		return Row{}, err
	}
	row.Arguments, err = json.Marshal(args)
	return row, err
}

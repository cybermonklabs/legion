package goingplan

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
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
	return a.Item == b.Item && a.Issue == b.Issue && !b.Deleted && sameDocument(a.Document, b.Document) &&
		reflect.DeepEqual(a.Claim, b.Claim) && SameValue(inIssueFields(a.Before), inIssueFields(b.Before))
}

// SameSinceShown says whether a row's item still holds what its person approved. What the plan's
// own earlier rows wrote is no change to it, under each name its record holds a member by, whichever
// route of catalogue wrote it (wroteBefore). What else the row's change does (Also) is compared
// unless an earlier row of its plan that can change it (movesAlso) landed.
func SameSinceShown(catalogue *goingapi.Catalogue, row Row, now Observation, plan Plan, landings []Landing) bool {
	if row.Also != now.Also && !slices.ContainsFunc(landings, func(landing Landing) bool {
		return landing.Plan == plan.Number && landing.Row < row.Number && landing.Row < len(plan.Rows) && movesAlso(plan.Rows[landing.Row])
	}) {
		return false
	}
	if IsCall(row.Tool) && !row.Kept() {
		return sameCallSinceShown(catalogue, row, now, plan, landings)
	}
	shown := row.Observation
	if SameBefore(shown, now) {
		return true
	}
	var before, live map[string]json.RawMessage
	_ = json.Unmarshal(inIssueFields(shown.Before), &before)
	_ = json.Unmarshal(inIssueFields(now.Before), &live)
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
			if _, holds := before[IssueField(field)]; holds {
				before[IssueField(field)] = effect.After[field]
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
	for field, value := range wroteBefore(catalogue, row, plan, landings) {
		if _, holds := before[field]; holds {
			before[field] = value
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
		if !SameBefore(row.Observation, shown) || row.Also != shown.Also {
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
		edited.Was = row.Was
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
	if !IsCall(row.Tool) {
		return Row{}, boundRowRefusal(row)
	}
	return editCall(row, values)
}

// ResolveCreates uses only keys attached to committed creates of this plan.
func ResolveCreates(row Row, created map[int]string) (Row, error) {
	if !IsCall(row.Tool) {
		return row, boundRowRefusal(row)
	}
	return resolveCallCreates(row, created)
}

// movesAlso says whether a row, where it landed, can change what else a later row of its plan does
// (Also): the open questions, the claim and the open issues under an issue that a change of the
// issue counts, and the thread or the comments and questions anchored in the blocks that a comment
// or a block edit counts. A row can that writes an ask, a claim, a comment that stands, a document,
// the state, status, labels or parent of an issue, or a new issue, or that writes a new comment in a
// thread, under an ask or on a quote. Another row, such as a new comment on an issue or a message,
// cannot.
func movesAlso(row Row) bool {
	call, err := parseCall(row.Arguments)
	if err != nil {
		return false
	}
	segments := strings.Split(strings.TrimPrefix(call.Path, "/api/v2/"), "/")
	switch {
	case slices.Contains(segments, "asks"), slices.Contains(segments, "claim"), segments[0] == "comments":
		return true
	case slices.Contains(segments, "comments"):
		return call.Body["reply_to"] != nil || call.Body["ask_id"] != nil || call.Body["anchor"] != nil
	case segments[0] == "artifacts", segments[0] == "issues" && len(segments) == 1:
		return true
	case segments[0] == "issues" && len(segments) == 3:
		return segments[2] == "state" || segments[2] == "close"
	case segments[0] == "issues" && len(segments) == 2:
		return slices.ContainsFunc([]string{"status", "labels", "labels_add", "labels_remove", "parent"}, func(member string) bool {
			_, set := call.Body[member]
			return set
		})
	}
	return false
}

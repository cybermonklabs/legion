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
// part by part, and each part that differs needs an earlier row of its plan that landed, can change
// it (movesAlso) and writes what that part counts; different rows may explain different parts. For
// a change of an issue: the questions it withdraws, a row that writes one of them (now.Asks) or a
// question of the issue; the claim it releases, a row that writes the issue's claim; the open issues
// under it that stop, a row that closes, reopens or makes an issue under it (now.Under) or moves
// one into or out of it; the closed issues above it that a reopen reopens, only fewer of them, each
// one reopened by such a row (Effect.Beside.Reopened). For a reply, a row that writes its thread;
// for an edit of a document's blocks, a row that writes the document. A row that names a comment or
// a question by its id alone names its issue only through now.Asks and never its document, so the
// row waits for its person again: a second approval costs less than a write that does beside its
// change what its person never saw.
func SameSinceShown(catalogue *goingapi.Catalogue, row Row, now Observation, plan Plan, landings []Landing) bool {
	if row.Also != now.Also && !movedAlso(row, now, plan, landings) {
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
// the state, status or parent of an issue, or a new issue, or that writes a new comment in a thread,
// under an ask or on a quote. Another row, such as a label, a new comment on an issue or a message,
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
		return RepliesTo(call.Path, call.Body) != "" || call.Body["ask_id"] != nil || call.Body["anchor"] != nil
	case segments[0] == "artifacts", segments[0] == "issues" && len(segments) == 1:
		return true
	case segments[0] == "issues" && len(segments) == 3:
		return segments[2] == "state" || segments[2] == "close"
	case segments[0] == "issues" && len(segments) == 2:
		return slices.ContainsFunc([]string{"status", "parent"}, func(member string) bool {
			_, set := call.Body[member]
			return set
		})
	}
	return false
}

func movedAlso(row Row, now Observation, plan Plan, landings []Landing) bool {
	later, _ := parseCall(row.Arguments)
	root := RepliesTo(later.Path, later.Body)
	document := pathID(later.Path, "artifacts")
	landed := func(writes func(earlier Row, landing Landing) bool) bool {
		return slices.ContainsFunc(landings, func(landing Landing) bool {
			return landing.Plan == plan.Number && landing.Row < row.Number && landing.Row < len(plan.Rows) &&
				movesAlso(plan.Rows[landing.Row]) && writes(plan.Rows[landing.Row], landing)
		})
	}
	if row.Class != goingtools.Field && (root != "" || document != "") {
		return landed(func(earlier Row, _ Landing) bool {
			call, _ := parseCall(earlier.Arguments)
			if root != "" {
				return pathID(call.Path, "comments") == root || RepliesTo(call.Path, call.Body) == root
			}
			anchor, _ := call.Body["anchor"].(map[string]any)
			return pathID(call.Path, "artifacts") == document || anchor["artifact"] == document || anchor["artifact_id"] == document
		})
	}
	was, rest := besideReopens(row.Also)
	is, still := besideReopens(now.Also)
	if slices.ContainsFunc(is, func(key string) bool { return !slices.Contains(was, key) }) || slices.ContainsFunc(was, func(key string) bool {
		return !slices.Contains(is, key) && !slices.ContainsFunc(landings, func(landing Landing) bool {
			return landing.Plan == plan.Number && landing.Row < row.Number && landing.Effect != nil && landing.Effect.Beside != nil &&
				slices.Contains(landing.Effect.Beside.Reopened, key)
		})
	}) {
		return false
	}
	shown, live := besideParts(rest), besideParts(still)
	differ := append(slices.DeleteFunc(slices.Clone(shown), func(part string) bool { return slices.Contains(live, part) }),
		slices.DeleteFunc(slices.Clone(live), func(part string) bool { return slices.Contains(shown, part) })...)
	return !slices.ContainsFunc(differ, func(part string) bool {
		return !landed(func(earlier Row, landing Landing) bool { return besideWrites(part, row.Issue, now, earlier, landing) })
	})
}

func besideWrites(part, issue string, now Observation, earlier Row, landing Landing) bool {
	call, _ := parseCall(earlier.Arguments)
	issues := []string{earlier.Issue}
	if landing.Effect != nil {
		issues = append(issues, landing.Effect.Item)
	}
	segments := strings.Split(strings.TrimPrefix(call.Path, "/api/v2/"), "/")
	question, comment := pathID(call.Path, "asks"), slices.Contains(segments, "comments")
	if comment {
		question, _ = call.Body["ask_id"].(string)
	}
	on := !comment && slices.Contains(issues, issue)
	var was struct {
		Parent *string `json:"parent"`
		Status string  `json:"status"`
	}
	_ = json.Unmarshal(earlier.Before, &was)
	parent, _ := call.Body["parent"].(string)
	_, moves := call.Body["parent"]
	_, sets := call.Body["status"]
	_, states := call.Body["state"]
	ends := call.Body["status"] == "done" || call.Body["state"] == "done" || slices.Contains(segments, "close") || was.Status == "done" && (sets || states)
	tree := append([]string{issue}, now.Under...)
	in := func(key string) bool { return key != "" && slices.Contains(tree, key) }
	below := slices.ContainsFunc(issues, func(key string) bool { return key != issue && in(key) })
	switch {
	case strings.HasPrefix(part, "withdraws "):
		return question != "" && slices.Contains(now.Asks, question) || on && slices.Contains(segments, "asks")
	case part == "releases the claim":
		return on && slices.Contains(segments, "claim")
	case strings.HasPrefix(part, "stops "):
		return segments[0] == "issues" && (below && ends || (moves || len(segments) == 1) && (in(parent) || was.Parent != nil && in(*was.Parent)))
	}
	return false
}

func besideParts(also string) []string {
	return slices.DeleteFunc(strings.Split(strings.TrimSuffix(strings.TrimPrefix(also, "Also "), "."), " and "), func(part string) bool { return part == "" })
}

func besideReopens(also string) ([]string, string) {
	words := strings.TrimSuffix(strings.TrimPrefix(also, "Also "), ".")
	named, rest, found := strings.Cut(strings.TrimPrefix(words, "reopens "), " above it")
	if !found || !strings.HasPrefix(words, "reopens ") {
		return nil, words
	}
	return strings.FieldsFunc(strings.ReplaceAll(named, " and ", ","), func(r rune) bool { return r == ',' || r == ' ' }), strings.TrimPrefix(rest, " and ")
}

func pathID(path, kind string) string {
	segments := strings.Split(strings.TrimPrefix(path, "/api/v2/"), "/")
	if at := slices.Index(segments, kind); at >= 0 && at+1 < len(segments) {
		return segments[at+1]
	}
	return ""
}

// RepliesTo gives the comment that a new comment with body, written at path, replies to, where the
// comment route reads it: reply_to, or under when it names a comment of the issue at path
// (dispatch://<issue>/comment/<id>). An under that names another issue or no comment names none.
func RepliesTo(path string, body map[string]any) string {
	if root, _ := body["reply_to"].(string); root != "" {
		return root
	}
	under, _ := body["under"].(string)
	if rest, addressed := strings.CutPrefix(under, "dispatch://"); addressed {
		if parts, issue := strings.Split(rest, "/"), pathID(path, "issues"); len(parts) == 3 && issue != "" && parts[0] == issue && parts[1] == "comment" {
			return parts[2]
		}
	}
	return ""
}

package changeplan

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const (
	lostID     = "lost"
	shortValue = 40
)

const lostQuestion = "%s`request` holds what a person typed, and `rows` the writes in Dispatch that the assistant " +
	"planned for it, as the person sees them: each row names the kind of write, the record it is on and its short " +
	"values. Does `request` ask the assistant for a write that no row has: a message or an ask to an agent session or " +
	"a person, a comment, a suggestion in a document, a new issue or a change of an issue, on a record or to someone " +
	"that no row of that kind is on? A row of that kind on that record makes the write, whatever values it holds. A " +
	"question or a request for information that `request` puts to the assistant itself is answered in words and asks " +
	"for no write. Words that say why, or name what the rows do together, ask for no write of their own."

const lostQuote = "`request` holds the words a person typed, and `rows` the rows of the plan built for them. One part of " +
	"`request` asks for a write that no row makes. Answer with the words of that part alone, copied exactly as they " +
	"stand in `request`: one piece of it, with nothing added and no quotation marks."

type builtFrom struct {
	request   Request
	catalogue goingapi.Catalogue
}

// NoteLost shows the person, in one Note, a part of the request that asks for a write that no row
// of the plan makes, in the words they typed, so that they can ask for it again. A typed judgment
// sees the plan's summary and each row as the person sees them; when it finds such a part, the
// writer copies the part from the request, and a copy the request does not hold is noted as a part
// of the request without its words. Only a plan PlanChosen built is judged. The bar calls it once
// the plan is shown, so the judgment adds nothing to the time to the first row.
func (o Outcome) NoteLost(ctx context.Context, source Source) error {
	if o.builtFrom == nil || o.Proposal == nil {
		return nil
	}
	return noteLost(ctx, source, o.builtFrom.request, o.builtFrom.catalogue, *o.Proposal)
}

func noteLost(ctx context.Context, source Source, request Request, catalogue goingapi.Catalogue, proposal agentwire.PlanProposal) error {
	words, _, _ := request.whole()
	rows := make([]string, 0, len(proposal.Changes))
	for _, change := range proposal.Changes {
		rows = append(rows, shownRow(catalogue, change))
	}
	state, err := json.Marshal(map[string]any{"request": words, "page": request.Page.Words(), "plan": proposal.Summary, "rows": rows})
	if err != nil {
		return err
	}
	found, err := decided(ctx, source, state, map[string]agentloop.Question{lostID: noul(lostQuestion, askedOn)})
	if err != nil || !found.yes(lostID) {
		return err
	}
	said, err := source.Write(ctx, lostQuote, string(state))
	if err != nil {
		return err
	}
	part := strings.Trim(strings.TrimSpace(said), "\"'“”‘’.,;: ")
	if part == "" || !strings.Contains(strings.ToLower(words), strings.ToLower(part)) {
		return source.Note(ctx, "Not in this plan: a part of what you asked. Say it again to add it.")
	}
	return source.Note(ctx, "Not in this plan: “"+part+"”. Say it again to add it.")
}

func shownRow(catalogue goingapi.Catalogue, change agentwire.PlanChange) string {
	var call goingapi.Call
	if err := json.Unmarshal(change.Arguments, &call); err != nil || call.Method == "" {
		return change.Tool + " " + string(change.Arguments)
	}
	operation, path, found := catalogue.Match(call.Method, call.Path, call.Body)
	if !found {
		return call.Method + " " + call.Path
	}
	var shown []string
	for _, segment := range strings.Split(operation.Pattern, "/") {
		if name, placeholder := strings.CutPrefix(segment, "{"); placeholder {
			shown = append(shown, path[strings.TrimSuffix(name, "}")])
		}
	}
	row := strings.TrimSpace(operation.Head() + " " + strings.Join(shown, ", "))
	for _, value := range catalogue.Values(operation, call, path, change.Needs) {
		if shown := cmp.Or(value.Shown, string(value.Value)); value.In != "path" && utf8.RuneCountInString(shown) <= shortValue {
			row += "; " + cmp.Or(value.Label, value.Name) + ": " + shown
		}
	}
	return row
}

package changeplan

import (
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const (
	editPlace    = "edit:place"
	editText     = "edit:text"
	placeStart   = "start"
	placeEnd     = "end"
	placeHeading = "heading:"
	placeQuote   = "quote:"
	editWritten  = "written"
)

var batchMembers = map[goingapi.Edits][]string{
	goingapi.EditOps:    {"ops", "precondition", "delete_count"},
	goingapi.EditBlocks: {"edits", "version"},
}

type document struct {
	Markdown    string `json:"markdown"`
	DeleteCount int    `json:"delete_count"`
}

func (f *filler) byOps() {
	if f.operation.Edits != goingapi.EditBlocks {
		return
	}
	record := documentPattern(f.operation.Pattern)
	for _, operation := range f.catalogue.Operations() {
		if operation.Edits == goingapi.EditOps && documentPattern(operation.Pattern) == record {
			f.operation = operation
			return
		}
	}
}

func documentPattern(pattern string) string {
	return pattern[:strings.LastIndex(pattern, "/")]
}

func (f *filler) fillable(fields []field) []field {
	batch := batchMembers[f.operation.Edits]
	return slices.DeleteFunc(fields, func(field field) bool {
		return codeSet(field) && f.operation.Writes() || !field.query && slices.Contains(batch, field.name)
	})
}

func (f *filler) edit() error {
	if f.operation.Edits != goingapi.EditOps {
		return nil
	}
	record := documentPattern(f.operation.Pattern)
	name := lastPlaceholder(record)
	at, err := goingapi.Path(record, f.escapedPath())
	if err != nil {
		return err
	}
	raw, found, err := f.source.Read(f.ctx, at, url.Values{"include": {"text"}})
	if err != nil {
		return err
	}
	var doc document
	if !found || json.Unmarshal(raw, &doc) != nil {
		return ask("I could not read %s. Which document do you mean?", f.shownOr(name, "that document"))
	}
	if err := f.note("Read " + at); err != nil {
		return err
	}
	headings := headingsOf(doc.Markdown)
	spans := quoted(f.said)
	place := map[string]string{
		placeStart: "At the start of the document, before all of its text.",
		placeEnd:   "At the end of the document, after all of its text.",
		none:       "None of these: `request` names no place in the document.",
	}
	text := map[string]string{
		editWritten: "Words that `request` asks to add but does not quote, which a writer is to write from it.",
		none:        "None: `request` gives no words to add or to put in.",
	}
	for _, heading := range headings {
		place[placeHeading+heading] = "Right after the document's heading “" + heading + "”."
	}
	for _, span := range spans {
		if strings.Contains(doc.Markdown, span) {
			place[placeQuote+span] = "In place of the words “" + span + "”, which the document holds now."
			continue
		}
		text[span] = "The words “" + span + "”, which `request` quotes."
	}
	answers, err := f.decide(map[string]agentloop.Question{
		editPlace: choice(place, "%sThe person changes the text of the document %s. Where in it does `request` ask for the change?", askedOn, f.shownOr(name, "they name")),
		editText:  choice(text, "%sThe person changes the text of the document %s. Which words does `request` ask to add or to put in?", askedOn, f.shownOr(name, "they name")),
	})
	if err != nil {
		return err
	}
	where := settledChoice(answers, editPlace, place)
	if where == "" {
		return askError{question: f.whereAsk(name, headings)}
	}
	words := settledChoice(answers, editText, text)
	if words == editWritten {
		if words, err = f.writeEdit(); err != nil {
			return err
		}
	}
	if words == "" {
		return ask("What should I put in %s?", f.shownOr(name, "the document"))
	}
	f.body["ops"] = []any{editOp(where, words)}
	if doc.DeleteCount != 0 {
		f.body["delete_count"] = doc.DeleteCount
	}
	return nil
}

func settledChoice(found answers, id string, offered map[string]string) string {
	answer := found[id]
	if _, held := offered[answer.Choice]; !held || answer.Choice == none || chosenLikelihood(answer) <= likely {
		return ""
	}
	return answer.Choice
}

func editOp(where, words string) map[string]any {
	switch {
	case where == placeStart:
		return map[string]any{"op": "insert", "before": "start", "markdown": words}
	case strings.HasPrefix(where, placeHeading):
		return map[string]any{"op": "insert", "after": where, "markdown": words}
	case strings.HasPrefix(where, placeQuote):
		return map[string]any{"op": "replace", "find": strings.TrimPrefix(where, placeQuote), "with": words}
	}
	return map[string]any{"op": "insert", "after": "end", "markdown": words}
}

func headingsOf(markdown string) []string {
	var headings []string
	fenced := false
	for _, line := range strings.Split(markdown, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenced = !fenced
		}
		marks := len(line) - len(strings.TrimLeft(line, "#"))
		if fenced || marks == 0 || marks > 6 || !strings.HasPrefix(line[marks:], " ") {
			continue
		}
		if heading := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(line[marks:]), "#")); heading != "" && !slices.Contains(headings, heading) {
			headings = append(headings, heading)
		}
	}
	return headings
}

func (f *filler) writeEdit() (string, error) {
	values := maps.Clone(f.path)
	input := map[string]any{"request": f.request.Words, "page": f.page.Words(), "write": f.operation.Description, "values": values,
		"members": map[string]string{"text": "Text. The words to put in the document, as markdown."}}
	written, err := f.writes.Write(f.ctx, fillRules, string(encoded(input)))
	if err != nil {
		return "", err
	}
	var members map[string]any
	from, to := strings.Index(written, "{"), strings.LastIndex(written, "}")
	if from < 0 || to < from || json.Unmarshal([]byte(written[from:to+1]), &members) != nil {
		return "", nil
	}
	words, _ := members["text"].(string)
	if words = strings.TrimSpace(words); words != "" {
		return words, f.note("Wrote the words to put in")
	}
	return "", nil
}

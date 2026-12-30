package sidebyside

import (
	"encoding/json"
	"regexp"
	"slices"
)

// Generated matches the times, the page tokens and the generated ids a text names, in its groups time,
// page and id: an id is a UUID, a token <prefix>_<20 or more characters>, or 32 or more hex digits. A
// page token matches with the key before it, since nothing in the token itself tells it from other text.
var Generated = regexp.MustCompile(
	`(?P<time>\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}(?::?\d{2})?))` +
		`|(?P<page>\bpage_token=[A-Za-z0-9_-]{39}\b)` +
		`|(?P<id>[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}` +
		`|\b[a-z][a-z0-9]{1,15}_[A-Za-z0-9_-]{20,}\b` +
		`|\b[0-9a-f]{32,}\b)`)

// NumberMember is a member of a request's body that names a row of Table by its sequence's number.
// Written matches it in the body's text, the number in the second group.
type NumberMember struct {
	Table   string
	Written *regexp.Regexp
}

var NumberMembers = []NumberMember{{Table: "events", Written: regexp.MustCompile(`("answer_event_id"\s*:\s*)(\d+)`)}}

// Name is an id, or a sequence's number, that a line of the stream names and no line before it did.
// Row is the recorder's row of Table whose id it is: where no answer taught a side its own id in that
// place, as where a drive read the id from the recorder's store, the run finds by it the row the side
// wrote.
type Name struct {
	Value string          `json:"value"`
	Table string          `json:"table"`
	Row   json.RawMessage `json:"row"`
}

// Namer finds the names of each request the recorder records.
type Namer struct {
	rows  map[string]Change
	named map[string]bool
}

// Wrote reads the rows a request wrote, whose ids a later request can name. A row that a trigger
// writes can hold the id of the row that fired it, as a queue's does, and the change log can hold it
// first; such rows are alike but for the id, so an id names the row that a statement wrote itself.
func (n *Namer) Wrote(rows []Change) {
	if n.rows == nil {
		n.rows = map[string]Change{}
	}
	for _, row := range rows {
		key, held := idOf(row)
		if !held {
			continue
		}
		if made, known := n.rows[key]; !known || row.Depth < made.Depth {
			n.rows[key] = row
		}
	}
}

// idOf is the id of an inserted row: a generated id, or its table and number where a request can name
// a row of the table by its number (NumberMembers).
func idOf(row Change) (string, bool) {
	if row.Op != "INSERT" {
		return "", false
	}
	var held struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(row.New, &held) != nil {
		return "", false
	}
	var text string
	if json.Unmarshal(held.ID, &text) == nil {
		return text, Generated.FindString(text) == text && text != ""
	}
	named := slices.ContainsFunc(NumberMembers, func(member NumberMember) bool { return member.Table == row.Table })
	return numbered(row.Table, string(held.ID)), named
}

func numbered(table, number string) string { return table + "#" + number }

// Names answers the name of each row whose id the line names and no line before it did. A
// replay's own rows hold their ids on every side, so it names none of them.
func (n *Namer) Names(request Request) []Name {
	if n.named == nil {
		n.named = map[string]bool{}
	}
	for _, row := range request.Replay {
		if key, held := idOf(row); held && row.Depth == 1 {
			n.named[key] = true
		}
	}
	var names []Name
	name := func(key, value string) {
		if row, held := n.rows[key]; held && !n.named[key] {
			n.named[key] = true
			names = append(names, Name{Value: value, Table: row.Table, Row: row.New})
		}
	}
	read := func(text string) {
		for _, id := range Generated.FindAllString(text, -1) {
			name(id, id)
		}
	}
	read(request.Target)
	for _, values := range request.Header {
		for _, value := range values {
			read(value)
		}
	}
	read(string(request.Body))
	for _, row := range request.Replay {
		read(string(row.Old))
		read(string(row.New))
	}
	if request.State != nil {
		if state, err := json.Marshal(request.State); err == nil {
			read(string(state))
		}
	}
	for _, member := range NumberMembers {
		for _, found := range member.Written.FindAllSubmatch(request.Body, -1) {
			name(numbered(member.Table, string(found[2])), string(found[2]))
		}
	}
	return names
}

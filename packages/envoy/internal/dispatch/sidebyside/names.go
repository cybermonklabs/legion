package sidebyside

import (
	"encoding/json"
	"regexp"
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
// wrote. Alike counts the rows the recorder had written to Table by then that differ from Row in no more
// than their ids and times, Row among them, and Place is Row's place in the order it wrote those, from 0.
type Name struct {
	Value string          `json:"value"`
	Table string          `json:"table"`
	Row   json.RawMessage `json:"row"`
	Place int             `json:"place,omitempty"`
	Alike int             `json:"alike,omitempty"`
}

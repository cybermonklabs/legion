package goingplan

import "encoding/json"

const (
	blockersField     = "blocked_by"
	keptBlockersField = "needs"
)

var blockersWords = [...]string{blockersField, keptBlockersField}

// IssueField is the field of an issue that a kept plan names by word. A later build keeps needs for
// blocked_by in the plans it stores, and this one reads and answers them as they stand.
func IssueField(word string) string {
	if word == keptBlockersField {
		return blockersField
	}
	return word
}

func nameIssueFields(held map[string]json.RawMessage) (renamed bool) {
	value, kept := held[keptBlockersField]
	if _, both := held[blockersField]; !kept || both {
		return false
	}
	held[blockersField] = value
	delete(held, keptBlockersField)
	return true
}

func inIssueFields(observed json.RawMessage) json.RawMessage {
	var held map[string]json.RawMessage
	if json.Unmarshal(observed, &held) != nil || !nameIssueFields(held) {
		return observed
	}
	named, err := json.Marshal(held)
	if err != nil {
		return observed
	}
	return named
}

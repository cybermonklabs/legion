package goingplan

import "encoding/json"

const (
	needsField     = "needs"
	keptNeedsField = "blocked_by"
)

var needsWords = [...]string{needsField, keptNeedsField}

// IssueField is the field of an issue that word names in a plan. A plan that an earlier build kept
// holds blocked_by where a new one holds needs, and each read takes it as it stands.
func IssueField(word string) string {
	if word == keptNeedsField {
		return needsField
	}
	return word
}

// EventField is the name that an issue's events give field: they keep blocked_by for needs.
func EventField(field string) string {
	if field == needsField {
		return keptNeedsField
	}
	return field
}

func inIssueFields(observed json.RawMessage) json.RawMessage {
	var held map[string]json.RawMessage
	if json.Unmarshal(observed, &held) != nil {
		return observed
	}
	value, kept := held[keptNeedsField]
	if _, both := held[needsField]; !kept || both {
		return observed
	}
	held[needsField] = value
	delete(held, keptNeedsField)
	named, err := json.Marshal(held)
	if err != nil {
		return observed
	}
	return named
}

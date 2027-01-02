package goingplan

import "encoding/json"

const (
	blockersField     = "blocked_by"
	keptBlockersField = "needs"

	externalLinksField = "external_links"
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

// SameField says whether a field of an issue has the same value in a and in b, of which either can come from a stored run.
// An earlier build can have stored another kind beside an address, so external links compare by their addresses alone.
func SameField(word string, a, b json.RawMessage) bool {
	if word == externalLinksField {
		a, b = addressesOf(a), addressesOf(b)
	}
	return SameValue(a, b)
}

func addressesOf(links json.RawMessage) json.RawMessage {
	var held []struct {
		URL string `json:"url"`
	}
	if json.Unmarshal(links, &held) != nil {
		return links
	}
	addresses, err := json.Marshal(held)
	if err != nil {
		return links
	}
	return addresses
}

func inIssueFields(observed json.RawMessage) json.RawMessage {
	var held map[string]json.RawMessage
	if json.Unmarshal(observed, &held) != nil {
		return observed
	}
	renamed := nameIssueFields(held)
	links, linked := held[externalLinksField]
	if linked {
		held[externalLinksField] = addressesOf(links)
	}
	if !renamed && !linked {
		return observed
	}
	named, err := json.Marshal(held)
	if err != nil {
		return observed
	}
	return named
}

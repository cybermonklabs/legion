package goingapi

import (
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"strings"
	"unicode"
)

// RecordPlace is where RecordsOf found a record that an answer holds in a list of another record:
// Kind is what the record is, by its address or else by the list that holds it ("lens",
// "finding"), and Of is the address of the record that holds it, "" for none.
type RecordPlace struct{ Kind, Of string }

// RecordsOf is each record an answer of a read lists: the items of a page, the items of a bare
// list, or else each object with an address that is an item of a list in it, with the place of
// each of those by its address.
func RecordsOf(raw json.RawMessage) ([]map[string]any, map[string]RecordPlace) {
	var page struct {
		Items []map[string]any `json:"items"`
	}
	if json.Unmarshal(raw, &page) == nil && page.Items != nil {
		return page.Items, nil
	}
	var bare []map[string]any
	if json.Unmarshal(raw, &bare) == nil {
		return bare, nil
	}
	var whole any
	if json.Unmarshal(raw, &whole) != nil {
		return nil, nil
	}
	var addressed []map[string]any
	places := map[string]RecordPlace{}
	var walk func(value any, list, parent string)
	walk = func(value any, list, parent string) {
		switch typed := value.(type) {
		case map[string]any:
			if address, held := typed["address"].(string); list != "" && held && address != "" {
				if _, seen := places[address]; !seen {
					addressed = append(addressed, typed)
					places[address] = RecordPlace{Kind: recordKind(address, list), Of: parent}
				}
				parent = address
			}
			for _, key := range slices.Sorted(maps.Keys(typed)) {
				if _, listed := typed[key].([]any); listed {
					walk(typed[key], key, parent)
				} else {
					walk(typed[key], "", parent)
				}
			}
		case []any:
			for _, item := range typed {
				walk(item, list, parent)
			}
		}
	}
	walk(whole, "", "")
	return addressed, places
}

func recordKind(address, list string) string {
	if rest, held := strings.CutPrefix(address, "dispatch://"); held && !strings.Contains(rest, "#") {
		if kind, _, nested := strings.Cut(rest, "/"); nested && kind == strings.ToLower(kind) {
			return kind
		}
	}
	switch {
	case strings.HasSuffix(list, "ies"):
		return strings.TrimSuffix(list, "ies") + "y"
	case strings.HasSuffix(list, "s"):
		return strings.TrimSuffix(list, "s")
	}
	return list
}

// RecordCalled is what a person calls a record of the noun by its label: "the threat-model lens",
// or "the finding “…”" where the label is words, cut after most runes.
func RecordCalled(noun, label string, most int) string {
	if strings.ContainsFunc(label, unicode.IsSpace) {
		return "the " + noun + " “" + Cut(label, most) + "”"
	}
	return "the " + label + " " + noun
}

// RecordNamed is what a person calls the record of records, a read of list, whose id is id, as the
// row of a write that names it shows it; "" where records hold no such record. A record is found
// by the member of the last placeholder of list's Of, its id, its key or its address, and labelled
// by the list's Label, else by the first of its title, name, text, heading, question or body that
// it holds. One that an answer holds in a list of another record is called by its label and its
// kind, with the record that holds it, else with the issue of: "the finding “…” of the
// threat-model lens", "the threat-model lens of DEMO-7". Another with a label is called as Called
// calls it, of its issue or its project, and one with none by its role and the first part of its
// id: "the tester agent session 7c1e4a2b".
func RecordNamed(list Operation, records []map[string]any, places map[string]RecordPlace, id, of string) string {
	record, held := RecordOf(list, records, id)
	if !held {
		return ""
	}
	if called := placedCalled(list, records, places, record); called != "" {
		address, _ := record["address"].(string)
		if places[address].Of == "" && of != "" {
			called += " of " + of
		}
		return called
	}
	return RecordCalledBy(list, record, id)
}

// RecordCalledBy is what a person calls record, one that list lists, whose id is id, where it
// is no record an answer holds in a list of another: as RecordNamed calls it.
func RecordCalledBy(list Operation, record map[string]any, id string) string {
	holder, _ := record["issue_key"].(string)
	if holder == "" {
		holder, _ = record["project"].(string)
	}
	if name := called(Operation{Label: LabelOf(list, record)}, record, holder, calledRunes); name != "" {
		return name
	}
	role, _ := record["role"].(string)
	if roles, listed := record["roles"].([]any); listed && len(roles) != 0 && role == "" {
		role, _ = roles[0].(string)
	}
	if strings.TrimSpace(role) == "" {
		return ""
	}
	short := id
	if before, _, cut := strings.Cut(id, "-"); cut && len(before) == 8 {
		short = before
	}
	return strings.Join(strings.Fields("the "+role+" "+list.Noun+" "+short), " ")
}

// LabelOf is the member of record that a person knows it by: the list's Label, else the first of its
// title, name, text, heading, question or body that holds words.
func LabelOf(list Operation, record map[string]any) string {
	for _, member := range []string{list.Label, "title", "name", "text", "heading", "question", "body"} {
		if label, isText := MemberAt(record, member).(string); member != "" && isText && strings.TrimSpace(label) != "" {
			return member
		}
	}
	return list.Label
}

func placedCalled(list Operation, records []map[string]any, places map[string]RecordPlace, record map[string]any) string {
	address, _ := record["address"].(string)
	place, placed := places[address]
	label, _ := MemberAt(record, LabelOf(list, record)).(string)
	if label = strings.TrimSpace(label); !placed || label == "" {
		return ""
	}
	called := RecordCalled(place.Kind, label, calledRunes)
	if holder, held := RecordOf(Operation{}, records, place.Of); held && place.Of != "" {
		if holderCalled := placedCalled(list, records, places, holder); holderCalled != "" {
			called += " of " + holderCalled
		}
	}
	return called
}

// RecordOf is the record of records, a read of list, whose id is id: the one whose member of the
// last placeholder of list's Of, else its id, its key or its address, holds id.
func RecordOf(list Operation, records []map[string]any, id string) (map[string]any, bool) {
	members := []string{"id", "key", "address"}
	if list.Of != "" {
		members = append([]string{strings.Trim(list.Of[strings.LastIndex(list.Of, "/")+1:], "{}")}, members...)
	}
	for _, record := range records {
		for _, member := range members {
			if value, isText := record[member].(string); isText && value == id && id != "" {
				return record, true
			}
		}
	}
	return nil, false
}

// PagedList is a list that a plan reads page by page, as an answer reads one: at Path with Values,
// Limit rows a page and Pages pages at most, each row known by Key. After, where the list takes it, is
// the query key that starts a page above a Key in byte order, in the order that Values give.
type PagedList[T any] struct {
	Path   string
	Values url.Values
	Limit  int
	Pages  int
	Key    func(T) string
	After  string
}

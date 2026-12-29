package sidebyside

import (
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

const listMember = "items"

// listOf answers the rows an answer lists, and its other members.
func listOf(got answer) (items []any, rest map[string]any, listed bool) {
	if got.Status != http.StatusOK {
		return nil, nil, false
	}
	body, err := decodeJSON(got.Body)
	if err != nil {
		return nil, nil, false
	}
	members, _ := body.(map[string]any)
	if items, listed = members[listMember].([]any); !listed {
		return nil, nil, false
	}
	rest = maps.Clone(members)
	delete(rest, listMember)
	return items, rest, true
}

// lists compares two answers of a route of idOrdered by the whole list each side read.
func (c *ComparisonContext) lists(at int, left, right comparisonList) []ComparisonDifference {
	lpage, lrest, lok := listOf(left.answer)
	rpage, rrest, rok := listOf(right.answer)
	if !lok || !rok {
		return c.answers(at, left.answer, right.answer)
	}
	found := c.heads(at, left.answer, right.answer)
	differ := func(where, l, r string) {
		found = append(found, ComparisonDifference{Request: at, Where: where, Base: l, Head: r})
	}
	c.readFrom(left.answer.asked, right.answer.asked, lrest, rrest)
	c.values("body ", "", lrest, rrest, LeftOutAnswerMembers, differ)
	if l, r := orderOf(left.list), orderOf(right.list); l != r {
		differ("body /items (their order by id)", l, r)
	}
	if l, r := startsWith(left.list, lpage), startsWith(right.list, rpage); l != r {
		differ("body /items (the page of the whole list)", strconv.FormatBool(l), strconv.FormatBool(r))
	}
	others := map[string]any{}
	for _, item := range right.list {
		others[rowName(item, nil)] = item
	}
	for k, item := range left.list {
		pointer, name := "/"+listMember+"/"+strconv.Itoa(k), rowName(item, c.ids)
		other, held := others[name]
		if !held {
			differ("body "+pointer, render(item), absent)
			continue
		}
		delete(others, name)
		c.values("body ", pointer, item, other, LeftOutAnswerMembers, differ)
	}
	for _, name := range slices.Sorted(maps.Keys(others)) {
		differ("body /"+listMember, absent, render(others[name]))
	}
	return found
}

func startsWith(list, page []any) bool {
	return len(page) <= len(list) && render(page) == render(list[:len(page)])
}

func kindAndID(item any) (kind, id string) {
	members, _ := item.(map[string]any)
	return plain(members["kind"]), plain(members["id"])
}

// rowName names a listed row by its kind and its id, or the id ids holds for it.
func rowName(item any, ids map[string]string) string {
	kind, id := kindAndID(item)
	if own, known := ids[id]; known {
		id = own
	}
	return kind + " " + id
}

// orderOf says in which order a list holds its kinds, and whether the ids of each ascend.
func orderOf(list []any) string {
	var kinds []string
	last := ""
	for _, item := range list {
		kind, id := kindAndID(item)
		if len(kinds) == 0 || strings.Fields(kinds[len(kinds)-1])[0] != kind {
			kinds = append(kinds, kind+" ascending")
		} else if id < last {
			kinds[len(kinds)-1] = kind + " unordered"
		}
		last = id
	}
	return strings.Join(kinds, ", ")
}

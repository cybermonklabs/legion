package comparison

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

const listMember = "items"

// List is one side's whole list: its items as each page wrote them. Offset is where in it the answered page
// starts, and Broken says why the reading of it stopped before its end.
type List struct {
	Items  []json.RawMessage
	Offset int
	Broken string
}

// ItemsOf answers the items of a list's page, as its body writes them.
func ItemsOf(got Answer) ([]json.RawMessage, bool) {
	var page struct {
		Items *[]json.RawMessage `json:"items"`
	}
	if got.Status != http.StatusOK || json.Unmarshal(got.Body, &page) != nil || page.Items == nil {
		return nil, false
	}
	return *page.Items, true
}

// Lists compares two pages of a list that goes by generated ids, so that each side has an order of its own:
// each page is held to its side's whole list, each whole list to its order, and the two whole lists to each
// other item by item, by the map of the ids.
func (c *Context) Lists(left, right Answer, leftList, rightList List) ([]Difference, error) {
	lpage, lok := ItemsOf(left)
	rpage, rok := ItemsOf(right)
	if !lok || !rok {
		return c.Answers(left, right)
	}
	l, r, err := readReplies(left, right)
	if err != nil {
		return nil, err
	}
	into, differ := c.collect()
	c.heads(l, r, differ)
	lrest, rrest := withoutItems(left.Body), withoutItems(right.Body)
	c.readFrom(left.Asked, right.Asked, lrest, rrest)
	of := fields{prefix: bodyPrefix, leftOut: leftOutMembers, differ: differ}
	c.values(of, "", lrest, rrest)
	if len(lpage) != len(rpage) {
		differ("body /items (how many the page holds)", strconv.Itoa(len(lpage)), strconv.Itoa(len(rpage)))
	}
	if !leftList.holds(lpage) || !rightList.holds(rpage) {
		differ("body /items (the page of the whole list)", leftList.says(lpage), rightList.says(rpage))
	}
	if leftList.Broken != "" || rightList.Broken != "" {
		differ("body /items (the whole list)", orWhole(leftList.Broken), orWhole(rightList.Broken))
	}
	into.named["body /items"] = true
	c.writing(bodyPrefix, left.Body, right.Body, into.named, differ)

	mine, theirs := decodeItems(leftList.Items), decodeItems(rightList.Items)
	if l, r := orderOf(mine), orderOf(theirs); l != r {
		differ("body /items (their order by id)", l, r)
	}
	others := map[string][]int{}
	for k, item := range theirs {
		name := rowName(item, nil)
		others[name] = append(others[name], k)
	}
	for k, item := range mine {
		pointer, name := "/"+listMember+"/"+strconv.Itoa(k), rowName(item, c.ids)
		if len(others[name]) == 0 {
			differ(bodyPrefix+pointer, Render(item), Absent)
			continue
		}
		other := others[name][0]
		others[name] = others[name][1:]
		c.values(of, pointer, item, theirs[other])
		c.writing(bodyPrefix+pointer, leftList.Items[k], rightList.Items[other], into.named, differ)
	}
	for _, name := range slices.Sorted(maps.Keys(others)) {
		for _, k := range others[name] {
			differ("body /"+listMember, Absent, Render(theirs[k]))
		}
	}
	return into.differences, nil
}

func withoutItems(body []byte) any {
	value, _ := DecodeJSON(body)
	members, _ := value.(map[string]any)
	rest := maps.Clone(members)
	delete(rest, listMember)
	return rest
}

func decodeItems(items []json.RawMessage) []any {
	decoded := make([]any, len(items))
	for k, item := range items {
		decoded[k], _ = DecodeJSON(item)
	}
	return decoded
}

func (list List) holds(page []json.RawMessage) bool {
	from := min(list.Offset, len(list.Items))
	return len(page) <= len(list.Items)-from &&
		slices.EqualFunc(page, list.Items[from:from+len(page)], func(item, other json.RawMessage) bool { return bytes.Equal(item, other) })
}

func (list List) says(page []json.RawMessage) string {
	if list.holds(page) {
		return fmt.Sprintf("the %d items at %d", len(page), list.Offset)
	}
	return fmt.Sprintf("not the %d items at %d", len(page), list.Offset)
}

func orWhole(broken string) string {
	if broken == "" {
		return "read to its end"
	}
	return broken
}

func kindAndID(item any) (kind, id string) {
	members, _ := item.(map[string]any)
	return Plain(members["kind"]), Plain(members["id"])
}

func rowName(item any, ids map[string]string) string {
	kind, id := kindAndID(item)
	if own, known := ids[id]; known {
		id = own
	}
	return kind + " " + id
}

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

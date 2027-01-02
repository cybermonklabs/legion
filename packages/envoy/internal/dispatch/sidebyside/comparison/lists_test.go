package comparison

import (
	"encoding/json"
	"strings"
	"testing"
)

const firstID, secondID, thirdID = "11b62dac-039d-4140-b0f0-7d8f0729c4c8", "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", "9cd44c6f-1b00-4630-a138-d1ccf716880a"

func listed(offset int, items ...string) List {
	list := List{Offset: offset}
	for _, item := range items {
		list.Items = append(list.Items, json.RawMessage(item))
	}
	return list
}

func item(id, title string) string { return `{"kind":"ask","id":"` + id + `","title":"` + title + `"}` }

func pageOf(rest string, items ...string) Answer {
	return jsonAnswer(200, `{"items":[`+strings.Join(items, ",")+`],`+rest+`}`)
}

// Each side orders the list by its own random ids, so a page of two shows other items on each: what is held
// is that each page is its own list's, that each list has its order, and that the two lists are one.
func TestAPageOfAListByIDIsHeldToItsOwnListAndTheListsToEachOther(t *testing.T) {
	t.Parallel()
	const headFirst, headSecond, headThird = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d", "6c123686-4aae-4ba9-af6a-c4e8465e3a5f", "d90d9ccc-31cf-42e2-99e9-0051eda78a87"
	one, two, three := item(firstID, "one"), item(secondID, "two"), item(thirdID, "three")
	atThree, atOne, atTwo := item(headFirst, "three"), item(headSecond, "one"), item(headThird, "two")
	paired := func() *Context {
		c := onePlainRequest()
		for left, right := range map[string]string{firstID: headSecond, secondID: headThird, thirdID: headFirst} {
			if !c.match(left, right) {
				t.Fatal("the ids do not pair")
			}
		}
		return c
	}
	left, base := pageOf(`"total":3`, two, three), listed(1, one, two, three)
	right, head := pageOf(`"total":3`, atOne, atTwo), listed(1, atThree, atOne, atTwo)
	broken := head
	broken.Broken = "its page at 3 repeats an item"
	for name, tc := range map[string]struct {
		right Answer
		head  List
		want  []string
	}{
		"each page its own list's":        {right, head, nil},
		"a page of another part":          {pageOf(`"total":3`, atThree, atOne), head, []string{"body /items (the page of the whole list)"}},
		"a page one item short":           {pageOf(`"total":3`, atOne), head, []string{"body /items (how many the page holds)"}},
		"another total":                   {pageOf(`"total":4`, atOne, atTwo), head, []string{"body /total"}},
		"a list that did not end":         {right, broken, []string{"body /items (the whole list)"}},
		"a list out of its order":         {right, listed(1, atThree, atOne, atTwo, item("1a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d", "four")), []string{"body /items (their order by id)", "body /items"}},
		"an item the list does not hold":  {right, listed(1, atThree, atOne, atTwo, item("ea1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d", "four")), []string{"body /items"}},
		"an item the list holds twice":    {right, listed(1, atThree, atOne, atTwo, atTwo), []string{"body /items"}},
		"an item that says another thing": {right, listed(1, item(headFirst, "other"), atOne, atTwo), []string{"body /items/2/title"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := paired().Lists(left, tc.right, base, tc.head)
			if err != nil {
				t.Fatal(err)
			}
			namedOnly(t, got, tc.want...)
		})
	}
}

package sidebyside

import (
	"encoding/json"
	"maps"
	"strconv"
)

// movedText is a text of the base in which a time is written longer or shorter than in the head's text
// that says the same. steps holds, for each such time, where it ends in the base's text and how far what
// follows lies further on in the head's.
type movedText struct {
	size  int
	steps [][2]int
}

// learnTexts notes the sizes of two texts that say the same, and where a time in them moves the rest.
func (c *ComparisonContext) learnTexts(left, right string) {
	c.textSizes[[2]string{strconv.Itoa(len(left)), strconv.Itoa(len(right))}] = true
	l, r := segments(left), segments(right)
	if len(l) != len(r) {
		return
	}
	at, further, text := 0, 0, movedText{size: len(left)}
	for k := range l {
		at += len(l[k].text)
		if step := len(r[k].text) - len(l[k].text); step != 0 {
			further += step
			text.steps = append(text.steps, [2]int{at, further})
		}
	}
	if len(text.steps) > 0 {
		c.movedTexts = append(c.movedTexts, text)
	}
}

func (text movedText) place(at int) int {
	further := 0
	for _, step := range text.steps {
		if at >= step[0] {
			further = step[1]
		}
	}
	return at + further
}

// placedBlocks answers right with the places of left where both are the blocks of one document
// (model.ArtifactBlock), whose from and to are bytes of its text, and one moved text accounts for every
// place of the answer. Otherwise it answers right as it is.
func (c *ComparisonContext) placedBlocks(left, right []any) []any {
	if len(c.movedTexts) == 0 || len(left) != len(right) {
		return right
	}
	places := make([][4]int, len(left))
	moved := false
	for k := range left {
		from, to, ok := blockPlace(left[k])
		otherFrom, otherTo, otherOK := blockPlace(right[k])
		if !ok || !otherOK {
			return right
		}
		places[k] = [4]int{from, to, otherFrom, otherTo}
		moved = moved || from != otherFrom || to != otherTo
	}
	if !moved {
		return right
	}
	for _, text := range c.movedTexts {
		if !text.accountsFor(places) {
			continue
		}
		placed := make([]any, len(right))
		for k := range right {
			block := maps.Clone(right[k].(map[string]any))
			of := left[k].(map[string]any)
			block["from"], block["to"] = of["from"], of["to"]
			placed[k] = block
		}
		return placed
	}
	return right
}

func (text movedText) accountsFor(places [][4]int) bool {
	for _, place := range places {
		if place[1] > text.size || text.place(place[0]) != place[2] || text.place(place[1]) != place[3] {
			return false
		}
	}
	return true
}

func blockPlace(value any) (from, to int, ok bool) {
	block, _ := value.(map[string]any)
	first, isFrom := block["from"].(json.Number)
	last, isTo := block["to"].(json.Number)
	if !isFrom || !isTo {
		return 0, 0, false
	}
	begins, beginErr := first.Int64()
	ends, endErr := last.Int64()
	return int(begins), int(ends), beginErr == nil && endErr == nil
}

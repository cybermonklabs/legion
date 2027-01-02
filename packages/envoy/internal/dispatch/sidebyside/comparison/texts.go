package comparison

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

const (
	personalToken       = "dsp_"
	personalTokenPrefix = 8
)

var personalTokens = regexp.MustCompile(`\bdsp_[A-Za-z0-9_-]{43}`)

var tokenParts = map[string]string{
	"prefix":     "the first characters of a random personal token",
	"token_hash": "the SHA-256 of a random personal token",
}

// PairTokens learns which prefix and hash of a personal token stand for which, from the tokens the two
// answers show.
func (c *Context) PairTokens(left, right Answer) {
	l, r := personalTokens.FindAll(left.Body, -1), personalTokens.FindAll(right.Body, -1)
	if len(l) != len(r) {
		return
	}
	for k := range l {
		from, to := partsOf(l[k]), partsOf(r[k])
		for part, value := range from {
			c.tokens[part+" "+value] = to[part]
		}
	}
}

func partsOf(token []byte) map[string]string {
	sum := sha256.Sum256(token)
	return map[string]string{
		"prefix":     string(token[len(personalToken) : len(personalToken)+personalTokenPrefix]),
		"token_hash": `\x` + hex.EncodeToString(sum[:]),
	}
}

func (c *Context) sameTokenPart(name string, left, right any) bool {
	if tokenParts[name] == "" {
		return false
	}
	l, lok := left.(string)
	r, rok := right.(string)
	if !lok || !rok || l == r {
		return false
	}
	paired, known := c.tokens[name+" "+l]
	return known && paired == r && c.take(aTokenPart)
}

var writtenSize = regexp.MustCompile(`"size": ?(\d+)`)

func (c *Context) withoutSizes(left, right string) (string, string) {
	l, r := writtenSize.FindAllStringSubmatch(left, -1), writtenSize.FindAllStringSubmatch(right, -1)
	if len(l) == 0 || len(l) != len(r) {
		return left, right
	}
	moved := false
	for k := range l {
		if l[k][1] == r[k][1] {
			continue
		}
		if !c.textSizes[[2]string{l[k][1], r[k][1]}] {
			return left, right
		}
		moved = true
	}
	if !moved {
		return left, right
	}
	c.take(aSize)
	return writtenSize.ReplaceAllString(left, `"size":`), writtenSize.ReplaceAllString(right, `"size":`)
}

func (c *Context) sameSize(name string, left, right any) bool {
	if name != "size" {
		return false
	}
	l, r := Render(left), Render(right)
	return l != r && c.textSizes[[2]string{l, r}] && c.take(aSize)
}

type movedText struct {
	size  int
	steps [][2]int
}

func (c *Context) learnTexts(left, right string) {
	c.textSizes[[2]string{strconv.Itoa(len(left)), strconv.Itoa(len(right))}] = true
	l, r := Segments(left), Segments(right)
	if len(l) != len(r) {
		return
	}
	at, further, text := 0, 0, movedText{size: len(left)}
	for k := range l {
		at += len(l[k].Text)
		if step := len(r[k].Text) - len(l[k].Text); step != 0 {
			further += step
			text.steps = append(text.steps, [2]int{at, further})
		}
	}
	known := slices.ContainsFunc(c.movedTexts, func(other movedText) bool { return other.size == text.size && slices.Equal(other.steps, text.steps) })
	if len(text.steps) > 0 && !known {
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

func (c *Context) placedBlocks(place string, left, right []any) []any {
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
		c.note(aPlace, "", place)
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

var idText = regexp.MustCompile(`[0-9A-Za-z_-]{8,}`)

// SetPathValues gives the value of a path form (sidebyside.PathForm) that each side was sent, until the next
// SetRequest. The ids in the two values are a pair for the rest of the run. Of the other text only the long
// runs of an id's characters are paired: a short one stands in other texts too, and an answer may write the
// character between two runs as it is, as %2F, as \x00 or as U+FFFD.
func (c *Context) SetPathValues(left, right string) {
	if ids, heads := Segments(left), Segments(right); len(ids) == len(heads) {
		for k := range ids {
			if ids[k].Kind == idKind && heads[k].Kind == idKind && formOf(ids[k].Text) == formOf(heads[k].Text) {
				c.match(ids[k].Text, heads[k].Text)
			}
		}
	}
	l, r := idText.FindAllString(left, -1), idText.FindAllString(right, -1)
	if len(l) != len(r) {
		return
	}
	for k := range l {
		if l[k] != r[k] && !sidebyside.Generated.MatchString(l[k]) {
			c.pathValues = append(c.pathValues, l[k], r[k])
		}
	}
}

func (c *Context) withHeadsPathValue(left string) string {
	if len(c.pathValues) == 0 {
		return left
	}
	return strings.NewReplacer(c.pathValues...).Replace(left)
}

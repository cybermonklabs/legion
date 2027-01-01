package pmdoc

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// MaxTornParts is the number of blocks that the record of torn words names.
const MaxTornParts = 500

// TornPart is a textblock in which words of a row stood when its record was written, and those words.
// The record of words in more than MaxTornParts blocks is one TornPart without a block and without words, which no text is.
type TornPart struct {
	BlockID string `json:"block_id"`
	Words   string `json:"words"`
}

type tornWords struct {
	others   otherRows
	recorded []TornPart
	gone     []TornPart
	texts    []string
	own      []bool
}

const cutOut = "\x00"

func unspaced(text string) string { return strings.Join(strings.Fields(text), "") }

func (t *tornWords) unnamed() bool { return slices.Contains(t.recorded, TornPart{}) }

func (t *tornWords) hold(parts []markedPart, within Range) bool {
	for index, own := range t.own {
		if own && overlap(parts[index].Range, within) {
			return true
		}
	}
	return false
}

func (t *tornWords) wordsIn(block string) string {
	at := slices.IndexFunc(t.recorded, func(part TornPart) bool { return part.BlockID == block })
	if block == "" || at < 0 {
		return ""
	}
	return unspaced(t.recorded[at].Words)
}

func (f *PlaceFinder) tornWordsOf(row PlaceRow, parts []markedPart, others otherRows) (*tornWords, error) {
	torn := &tornWords{others: others}
	if row.TornParts == "" {
		return torn, nil
	}
	if err := json.Unmarshal([]byte(row.TornParts), &torn.recorded); err != nil {
		return nil, fmt.Errorf("pmdoc: decode the torn parts of %s %s: %w", row.Mark.Type, row.Mark.ID, err)
	}
	torn.read(parts)
	now := f.wordsByBlock(parts, torn.texts)
	recorded := make(map[string]struct{}, len(torn.recorded))
	for _, part := range torn.recorded {
		if now[part.BlockID] != "" {
			recorded[part.BlockID] = struct{}{}
		}
	}
	for index, part := range parts {
		_, known := recorded[f.blockIDOf(part)]
		torn.own[index] = known && torn.texts[index] != ""
	}
	for _, part := range torn.recorded {
		words := unspaced(part.Words)
		if standing := now[part.BlockID]; words != "" && !strings.Contains(standing, words) && !torn.take(words, standing) && standing == "" {
			torn.gone = append(torn.gone, part)
		}
	}
	return torn, nil
}

func (t *tornWords) read(parts []markedPart) {
	t.texts, t.own = make([]string, len(parts)), make([]bool, len(parts))
	for index, part := range parts {
		if !t.others.hold(part) {
			t.texts[index] = unspaced(part.text)
		}
	}
}

func (f *PlaceFinder) blockIDOf(part markedPart) string {
	if outsideTextblocks := part.block == 0; outsideTextblocks {
		return ""
	}
	return f.textblocks[part.block-1]
}

func (f *PlaceFinder) wordsByBlock(parts []markedPart, texts []string) map[string]string {
	holders := map[string]int{}
	for index, part := range parts {
		id := f.blockIDOf(part)
		if block, held := holders[id]; held && block != part.block {
			holders[id] = 0
		} else if texts[index] != "" {
			holders[id] = part.block
		}
	}
	delete(holders, "")
	words := make(map[string]string, len(holders))
	for index, part := range parts {
		if id := f.blockIDOf(part); holders[id] == part.block {
			words[id] += texts[index]
		}
	}
	return words
}

func (t *tornWords) take(words, standing string) bool {
	if standing == "" {
		for index, text := range t.texts {
			if text == words && !t.own[index] {
				t.own[index] = true
				return true
			}
		}
	}
	left, taken, cut := words, false, standing != "" && strings.Contains(words, standing)
	if cut {
		left = strings.Replace(words, standing, cutOut, 1)
	}
	for index, text := range t.texts {
		if text != "" && text != words && !t.own[index] && strings.Contains(left, text) && (cut || !strings.Contains(standing, text)) {
			left, taken, t.own[index] = strings.Replace(left, text, cutOut, 1), true, true
		}
	}
	return taken
}

func (t *tornWords) tear(quote string, place OwnPlace, parts []markedPart) bool {
	t.read(parts)
	whole, own := unspaced(quote), unspaced(place.Quote)
	isPart := own != "" && strings.Contains(whole, own)
	torn, found := isPart, len(own)
	for index, text := range t.texts {
		if text != "" && !withinOne(parts[index].Range, []Range{place.Range}) && strings.Contains(whole, text) {
			t.own[index], found = true, found+len(text)
			torn = torn || !strings.Contains(own, text)
		}
	}
	if isPart && found < len(whole) {
		for index, text := range t.texts {
			t.own[index] = text != ""
		}
	}
	return torn
}

func (f *PlaceFinder) recordOf(row PlaceRow, place OwnPlace, parts []markedPart, torn *tornWords) (string, error) {
	if row.TornParts == "" && (len(place.Beside) == 0 || place.Stays || !torn.tear(row.Quote, place, parts)) {
		return "", nil
	}
	var standing []TornPart
	var added strings.Builder
	apart := false
	for from := 0; from < len(parts); {
		to := from
		var words, placed []string
		for ; to < len(parts) && parts[to].block == parts[from].block; to++ {
			inside := withinOne(parts[to].Range, []Range{place.Range})
			if torn.texts[to] == "" || !inside && !torn.own[to] && !torn.unnamed() {
				continue
			}
			words = append(words, strings.Fields(parts[to].text)...)
			if inside {
				placed = append(placed, torn.texts[to])
			}
			apart = apart || !inside
		}
		if len(words) > 0 {
			id := f.blockIDOf(parts[from])
			standing = append(standing, TornPart{BlockID: id, Words: strings.Join(words, " ")})
			if now, before := strings.Join(placed, ""), torn.wordsIn(id); !strings.Contains(before, now) {
				added.WriteString(strings.Replace(now, before, cutOut, 1) + cutOut)
			}
		}
		from = to
	}
	gone := slices.DeleteFunc(torn.gone, func(part TornPart) bool { return strings.Contains(added.String(), unspaced(part.Words)) })
	switch {
	case !apart && len(gone) == 0 && !place.Stays:
		return "", nil
	case len(standing) > MaxTornParts || torn.unnamed():
		standing = []TornPart{{}}
	default:
		standing = append(standing, gone[:min(len(gone), MaxTornParts-len(standing))]...)
	}
	if slices.Equal(standing, torn.recorded) {
		return row.TornParts, nil
	}
	record, err := json.Marshal(standing)
	if err != nil {
		return "", fmt.Errorf("pmdoc: encode the torn parts of %s %s: %w", row.Mark.Type, row.Mark.ID, err)
	}
	return string(record), nil
}

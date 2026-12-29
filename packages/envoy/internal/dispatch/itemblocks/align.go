package itemblocks

import (
	"fmt"
	"math"
	"slices"
	"strconv"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

type Stored struct {
	ID, Type, Hash string
	Position       int
}

func Align(stored []Stored, next []Block, counter int, replaced []string) ([]string, int) {
	ids := make([]string, len(next))
	taken := make([]bool, len(stored))
	untaken := indexUntaken(stored, taken)
	kept := make([]int, len(next))
	for index, block := range next {
		kept[index] = -1
		if match := untaken.take(true, block.Hash); match >= 0 {
			taken[match] = true
			ids[index] = stored[match].ID
			kept[index] = stored[match].Position
		}
	}
	live := liveStored(stored)
	allowReword := len(live) <= contracts.DispatchItemBlocks && len(next) <= contracts.DispatchItemBlocks
	var lower, upper []int
	if allowReword {
		lower, upper = keptBounds(kept)
	}
	for index, block := range next {
		if ids[index] != "" {
			continue
		}
		match := untaken.take(false, block.Hash)
		if match < 0 && allowReword && !slices.Contains(replaced, block.Type) {
			match = reworded(live, taken, block.Type, lower[index], upper[index])
		}
		if match >= 0 {
			taken[match] = true
			ids[index] = stored[match].ID
			continue
		}
		ids[index], counter = mint(counter)
	}
	return ids, counter
}

func keptBounds(kept []int) (lower, upper []int) {
	lower, upper = make([]int, len(kept)), make([]int, len(kept))
	bound := -1
	for index, position := range kept {
		lower[index] = bound
		if position >= 0 {
			bound = position
		}
	}
	bound = math.MaxInt
	for index := len(kept) - 1; index >= 0; index-- {
		upper[index] = bound
		if kept[index] >= 0 {
			bound = kept[index]
		}
	}
	return lower, upper
}

type liveBlock struct {
	index    int
	nodeType string
	position int
}

func liveStored(stored []Stored) []liveBlock {
	live := make([]liveBlock, 0, min(len(stored), contracts.DispatchItemBlocks))
	for index, block := range stored {
		if block.Position >= 0 {
			live = append(live, liveBlock{index: index, nodeType: block.Type, position: block.Position})
		}
	}
	return live
}

func reworded(live []liveBlock, taken []bool, nodeType string, lower, upper int) int {
	match := -1
	bestPos := 0
	for _, block := range live {
		if taken[block.index] || block.nodeType != nodeType || block.position <= lower || block.position >= upper {
			continue
		}
		if match < 0 || block.position < bestPos {
			match = block.index
			bestPos = block.position
		}
	}
	return match
}

type matchKey struct {
	live bool
	hash string
}

type untakenMatches map[matchKey][]int

func indexUntaken(stored []Stored, taken []bool) untakenMatches {
	matches := make(untakenMatches, len(stored))
	for index, block := range stored {
		if !taken[index] {
			key := matchKey{live: block.Position >= 0, hash: block.Hash}
			matches[key] = append(matches[key], index)
		}
	}
	return matches
}

func (matches untakenMatches) take(live bool, hash string) int {
	key := matchKey{live: live, hash: hash}
	list := matches[key]
	if len(list) == 0 {
		return -1
	}
	matches[key] = list[1:]
	return list[0]
}

func mint(counter int) (string, int) {
	return "b" + strconv.Itoa(counter), counter + 1
}

type Carried struct {
	ID   string `json:"id" required:"true"`
	From int    `json:"from"`
}

func Carry(stored []Stored, next []Block, carried []Carried, counter int) ([]string, int) {
	ids := make([]string, len(next))
	taken := make([]bool, len(stored))
	named := make(map[string]bool, len(carried))
	block := 0
	for _, span := range carried {
		named[span.ID] = true
		for block+1 < len(next) && next[block+1].From <= span.From {
			block++
		}
		if block < len(next) && ids[block] == "" {
			ids[block] = span.ID
		}
	}
	for index, block := range stored {
		taken[index] = named[block.ID]
	}
	untaken := indexUntaken(stored, taken)
	for index, block := range next {
		if ids[index] != "" {
			continue
		}
		match := untaken.take(true, block.Hash)
		if match < 0 {
			match = untaken.take(false, block.Hash)
		}
		if match >= 0 {
			taken[match] = true
			ids[index] = stored[match].ID
			continue
		}
		ids[index], counter = mint(counter)
	}
	return ids, counter
}

type CarriedError struct {
	Field  string
	Reason string
}

func (e *CarriedError) Error() string { return e.Field + ": " + e.Reason }

func ReadCarried(stored []Stored, body string, carried []Carried) ([]Carried, error) {
	live := make(map[string]bool, len(stored))
	for _, block := range stored {
		if block.Position >= 0 {
			live[block.ID] = true
		}
	}
	seen := make(map[string]bool, len(carried))
	out := make([]Carried, len(carried))
	for index, span := range carried {
		switch {
		case !live[span.ID]:
			return nil, &CarriedError{Field: fmt.Sprintf("blocks[%d].id", index), Reason: fmt.Sprintf("%q is not a block of the item at base_revision", span.ID)}
		case seen[span.ID]:
			return nil, &CarriedError{Field: fmt.Sprintf("blocks[%d].id", index), Reason: fmt.Sprintf("%q is named twice", span.ID)}
		}
		seen[span.ID] = true
		from, err := text.WriteByte16(body, span.From)
		if err != nil {
			return nil, &CarriedError{Field: fmt.Sprintf("blocks[%d].from", index), Reason: err.Error()}
		}
		if index > 0 && from < out[index-1].From {
			return nil, &CarriedError{Field: fmt.Sprintf("blocks[%d].from", index), Reason: fmt.Sprintf("%d comes before blocks[%d].from %d", span.From, index-1, carried[index-1].From)}
		}
		out[index] = Carried{ID: span.ID, From: from}
	}
	return out, nil
}

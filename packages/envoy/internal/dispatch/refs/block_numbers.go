package refs

import (
	"sort"
	"time"
)

// lastBlockNumber is the highest number that a block takes. The issue tree sorts by ten digits of it.
const lastBlockNumber = 999_999_999

// gapShare says that new blocks take one part in gapShare of the gap that they stand in. A document often grows at one
// place again and again, and half of the gap each time would fill it after a few edits.
const gapShare = 32

// endStep is the largest distance between new blocks behind the last one. Most documents grow there, and a share of what
// is left would use that gap up after a few hundred edits.
const endStep = 16_384

// storedNumber is what the index holds of a block: the number of its row, nil for none, and when the row was written.
type storedNumber struct {
	number *int32
	joined time.Time
}

// numberBlocks numbers the blocks of a version, whose numbers rise in the order of its text. A block keeps its stored
// number where that order allows it, so an edit writes only the rows of the blocks that it adds or moves. New blocks
// stand beside the neighbour whose row is the newer one: the next ones then likely find the larger part of the gap.
//
// A gap without room for its new blocks gives every block a new number. Without all, the caller writes only some of the
// blocks, so the new ones share a number until the pass that writes all.
func numberBlocks(stored []storedNumber, all bool) []int32 {
	rising := risingNumbers(stored)
	if len(rising) == 0 {
		return evenNumbers(len(stored))
	}
	numbers := make([]int32, len(stored))
	for run := 0; run <= len(rising); run++ {
		from, below := 0, 0
		if run > 0 {
			from, below = rising[run-1]+1, int(*stored[rising[run-1]].number)
		}
		to, above := len(stored), lastBlockNumber+1
		if run < len(rising) {
			to, above = rising[run], int(*stored[rising[run]].number)
			numbers[to] = int32(above)
		}
		count, room := to-from, above-below-1
		if count == 0 {
			continue
		}
		if room < count {
			if all {
				return evenNumbers(len(stored))
			}
			for block := range count {
				numbers[from+block] = int32(min(below+block+1, max(above-1, below)))
			}
			continue
		}
		step := max(room/gapShare/count, 1)
		if run == len(rising) {
			step = min(step, endStep)
		}
		first := below + step
		if run == 0 || run < len(rising) && !stored[rising[run-1]].joined.After(stored[rising[run]].joined) {
			first = above - count*step
		}
		for block := range count {
			numbers[from+block] = int32(first + block*step)
		}
	}
	return numbers
}

// evenNumbers leaves the upper half of the range to the blocks that come behind the last one.
func evenNumbers(count int) []int32 {
	numbers, step := make([]int32, count), lastBlockNumber/2/(count+1)
	for block := range numbers {
		numbers[block] = int32((block + 1) * step)
	}
	return numbers
}

// risingNumbers answers the largest set of blocks whose stored numbers rise already.
func risingNumbers(stored []storedNumber) []int {
	// ends has, for each length, the block with the lowest number that ends a rising row of that length, and before
	// has the block that stands before each one in its row.
	var ends []int
	before := make([]int, len(stored))
	for block, held := range stored {
		if held.number == nil {
			continue
		}
		shorter := sort.Search(len(ends), func(length int) bool { return *stored[ends[length]].number >= *held.number })
		if shorter > 0 {
			before[block] = ends[shorter-1]
		}
		if shorter == len(ends) {
			ends = append(ends, block)
		} else {
			ends[shorter] = block
		}
	}
	rising := make([]int, len(ends))
	for length := len(ends) - 1; length >= 0; length-- {
		if length == len(ends)-1 {
			rising[length] = ends[length]
		} else {
			rising[length] = before[rising[length+1]]
		}
	}
	return rising
}

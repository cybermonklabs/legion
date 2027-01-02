package rank

import (
	"context"
	"math/bits"
	"slices"
	"strings"
	"testing"
)

type sortedRanks []string

func (l sortedRanks) first(ranks []string, holds func(string) bool) (string, error) {
	if at := slices.IndexFunc(ranks, holds); at >= 0 {
		return ranks[at], nil
	}
	return "", nil
}

func (l sortedRanks) Next(_ context.Context, after, before string) (string, error) {
	return l.first(l, func(rank string) bool { return rank > after && (before == "" || rank < before) })
}

func (l sortedRanks) Previous(_ context.Context, before string) (string, error) {
	descending := slices.Clone(l)
	slices.Reverse(descending)
	return l.first(descending, func(rank string) bool { return rank < before })
}

func (l sortedRanks) Last(context.Context) (string, error) {
	if len(l) == 0 {
		return "", nil
	}
	return l[len(l)-1], nil
}

func freeRanks(above, next string, most int) int {
	zeros, prefixed := strings.CutPrefix(next, above)
	if next == "" || !prefixed || strings.Trim(zeros, "0") != "" {
		return most
	}
	return min(most, len(zeros)-1)
}

func requireRunInOrder(t *testing.T, board sortedRanks, after, before, above string, made []string) {
	t.Helper()
	for placed := 0; placed < len(made); {
		next, _ := board.Next(t.Context(), above, "")
		free := freeRanks(above, next, len(made)-placed)
		if placed == 0 && free == 0 {
			if made[0] <= next {
				t.Fatalf("placed after %q and before %q in %q: got %q, whose first row is not above %q, with no rank free before it", after, before, board, made, next)
			}
			above, placed = made[0], 1
			continue
		}
		for _, rank := range made[placed : placed+free] {
			if rank <= above || (next != "" && rank >= next) {
				t.Fatalf("placed after %q and before %q in %q: got %q, whose row %q does not stand between %q and %q, with %d ranks free there", after, before, board, made, rank, above, next, free)
			}
			above = rank
		}
		if placed += free; placed < len(made) {
			above = next
		}
	}
}

func TestARunPassesNoRankWhileRanksAreFreeBeforeIt(t *testing.T) {
	t.Parallel()
	ranks := sortedRanks{"0", "00", "000", "0U", "1", "10", "100", "a", "a0", "a00", "a000", "a0000", "a00000", "a0U", "a10", "b"}
	for held := range uint(1) << len(ranks) {
		if bits.OnesCount(held) > 5 {
			continue
		}
		var board sortedRanks
		for at, rank := range ranks {
			if held&(1<<at) != 0 {
				board = append(board, rank)
			}
		}
		for at := -1; at < len(board); at++ {
			var above, next string
			if at >= 0 {
				above = board[at]
			}
			if at+1 < len(board) {
				next = board[at+1]
			}
			bounds := [][2]string{{"", next}}
			if at >= 0 {
				bounds = append(bounds, [2]string{above, ""})
				for _, later := range board[at+1:] {
					bounds = append(bounds, [2]string{above, later})
				}
			}
			for _, named := range bounds {
				for count := 1; count <= 5; count++ {
					made, err := PlaceRun(t.Context(), board, named[0], named[1], count)
					if err != nil {
						t.Fatal(err)
					}
					requireRunInOrder(t, board, named[0], named[1], above, made)
				}
			}
		}
	}
}

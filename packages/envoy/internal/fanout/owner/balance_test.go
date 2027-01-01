package owner

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func slotsOf(owners string) [native.FanoutSlices]slot {
	var slots [native.FanoutSlices]slot
	for slice, owner := range owners {
		switch owner {
		case '?':
		case '.':
			slots[slice] = slot{read: true}
		default:
			slots[slice] = slot{process: string(owner), read: true}
		}
	}
	return slots
}

func TestPlanOfOneLook(t *testing.T) {
	for _, tc := range []struct {
		name, live, owners, self string
		take                     []int
		over                     int
	}{
		{"the only process takes every free slice", "a", "........", "a", []int{0, 1, 2, 3, 4, 5, 6, 7}, 0},
		{"two that start together take different halves", "ab", "........", "b", []int{4, 5, 6, 7}, 0},
		{"a dead owner's slices are free", "ab", "aaaadddd", "b", []int{4, 5, 6, 7}, 0},
		{"a full share takes no dead owner's slice", "ab", "aaaadddd", "a", nil, 0},
		{"a joining process waits while no slice is free", "abc", "aaaabbbb", "c", nil, 0},
		{"each owner above the new share is over by one", "abc", "aaaabbbb", "b", nil, 1},
		{"no release while a slice waits for its taker", "abc", "aaa.bbbb", "b", nil, 0},
		{"the joining process takes what was released", "abc", "aaa.bbbb", "c", []int{3}, 0},
		{"three shares of three, three and two stay", "abc", "aaabbbcc", "a", nil, 0},
		{"the fifth process moves one slice of one owner", "abcde", "aabbccdd", "d", nil, 1},
		{"and none of an owner ranked before it", "abcde", "aabbccdd", "a", nil, 0},
		{"a ninth process has no share", "abcdefghi", "abcdefgh", "i", nil, 0},
		{"a key that was not read is not free", "a", "aaaaaaa?", "a", nil, 0},
		{"and holds back a release", "ab", "aaaaaaa?", "a", nil, 0},
		{"a process that is not live itself does nothing", "b", "........", "a", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			take, over := plan(tc.self, splitIDs(tc.live), slotsOf(tc.owners))
			if !slices.Equal(take, tc.take) || over != tc.over {
				t.Fatalf("plan(%s of %s over %s) = take %v, over %d; want take %v, over %d", tc.self, tc.live, tc.owners, take, over, tc.take, tc.over)
			}
		})
	}
}

func splitIDs(ids string) []string {
	var split []string
	for _, id := range ids {
		split = append(split, string(id))
	}
	return split
}

func TestPlansConvergeWithTheFewestMoves(t *testing.T) {
	for _, tc := range []struct {
		name, live, owners string
		shares             []int
		released           int
	}{
		{"second joins", "ab", "aaaaaaaa", []int{4, 4}, 4},
		{"third joins", "abc", "aaaabbbb", []int{3, 3, 2}, 2},
		{"fourth joins", "abcd", "aaabbbcc", []int{2, 2, 2, 2}, 2},
		{"fifth joins", "abcde", "aabbccdd", []int{2, 2, 2, 1, 1}, 1},
		{"ninth joins", "abcdefghi", "abcdefgh", []int{1, 1, 1, 1, 1, 1, 1, 1, 0}, 0},
		{"one of three dies", "ab", "aaabbbcc", []int{4, 4}, 0},
		{"two of four die", "ab", "aabbccdd", []int{4, 4}, 0},
		{"one is replaced", "bd", "aaaabbbb", []int{4, 4}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slots, released, live := slotsOf(tc.owners), 0, splitIDs(tc.live)
			for moved := true; moved; {
				moved = false
				seen := slots
				for _, self := range live {
					take, over := plan(self, live, seen)
					for _, slice := range take {
						if taken := slots[slice]; taken != seen[slice] {
							t.Fatalf("%s and %s took slice %d in one look", taken.process, self, slice)
						}
						slots[slice], moved = slot{process: self, read: true}, true
					}
					if over > 0 {
						slice := slices.Index(slots[:], slot{process: self, read: true})
						slots[slice], moved = slot{read: true}, true
						released++
					}
				}
			}
			var shares []int
			for _, id := range live {
				held := 0
				for _, slot := range slots {
					if slot.process == id {
						held++
					}
				}
				shares = append(shares, held)
			}
			slices.SortFunc(shares, func(a, b int) int { return b - a })
			if !slices.Equal(shares, tc.shares) || released != tc.released {
				t.Fatalf("%s over %s settled at shares %v after %d releases, want %v after %d", tc.live, tc.owners, shares, released, tc.shares, tc.released)
			}
		})
	}
}

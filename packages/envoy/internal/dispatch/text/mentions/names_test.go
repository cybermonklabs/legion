package mentions

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestAnEditSearchesTheBlocksThatItChanged(t *testing.T) {
	t.Parallel()
	blocks := make([]string, 20)
	for index := range blocks {
		blocks[index] = fmt.Sprintf("Block %d cites CORE-%d.", index, index+1)
	}
	written := func(blocks []string) (string, []uint32) {
		var ends []uint32
		at := 0
		for _, block := range blocks {
			ends = append(ends, uint32(at+len(block)))
			at += len(block) + len("\n\n")
		}
		return strings.Join(blocks, "\n\n") + "\n", ends
	}
	with := func(first, end int, written ...string) []string {
		return append(append(append([]string(nil), blocks[:first]...), written...), blocks[end:]...)
	}
	for _, test := range []struct {
		name             string
		after            []string
		from, first, end int
	}{
		{"a changed block", with(7, 8, "Changed."), 6, 7, 9},
		{"two changed blocks apart", append(with(3, 4, "Changed.")[:12], append([]string{"Changed."}, blocks[13:]...)...), 2, 3, 14},
		{"the first block", with(0, 1, "Changed."), 0, 0, 2},
		{"the last block", with(19, 20, "Changed."), 18, 19, 20},
		{"an added block", with(7, 7, "Added."), 6, 7, 10},
		{"a deleted block", with(7, 8), 6, 7, 9},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			body, ends := written(blocks)
			after, afterEnds := written(test.after)

			changed, ok := SearchNames(body, ends, text.Origins{}).changedIn(after, afterEnds)

			start := func(block int) int {
				if block == 0 {
					return 0
				}
				return int(afterEnds[block-1])
			}
			want := changedText{from: start(test.from), first: start(test.first), to: start(test.end), moved: len(after) - len(body)}
			if test.end == len(test.after) {
				want.to = len(after)
			}
			if !ok || changed != want {
				t.Errorf("the edit searches %+v (%t), want %+v", changed, ok, want)
			}
		})
	}
}

func TestASearchKeepsNoAnswerOfAResolver(t *testing.T) {
	t.Parallel()
	body := "See CORE-1 and [the question](dispatch://CORE-1/ask/" + askID[:8] + ").\n"
	names := SearchNames(body, nil, text.Origins{})
	before, err := names.Mentions(nil)
	if err != nil {
		t.Fatal(err)
	}
	before = append([]text.Located(nil), before...)

	resolved, err := names.Mentions(grammarResolver())
	if err != nil {
		t.Fatal(err)
	}
	after, err := names.Mentions(nil)
	if err != nil {
		t.Fatal(err)
	}

	if len(resolved) != len(before)+1 || fmt.Sprint(resolved) == fmt.Sprint(before) || !strings.Contains(fmt.Sprint(resolved), askID) {
		t.Fatalf("the resolver is not asked: %+v", resolved)
	}
	if fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("after a resolver answered, the search holds %+v, want %+v", after, before)
	}
}

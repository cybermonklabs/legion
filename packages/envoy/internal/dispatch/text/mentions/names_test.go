package mentions

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestAnEditSearchesTheBlocksThatItChanged(t *testing.T) {
	t.Parallel()
	blocks := make([]string, 8)
	for index := range blocks {
		blocks[index] = fmt.Sprintf("Block %d cites dispatch://CORE-%d/spec and CORE-%d", index, index+20, index+10)
	}
	with := func(first, end int, written ...string) []string {
		return slices.Concat(blocks[:first], written, blocks[end:])
	}
	const other = "CORE-90 and dispatch://CORE-91/spec"
	for _, test := range []struct {
		name          string
		before, after []string
		searched      string
	}{
		{"a changed block", blocks, with(3, 4, other), "\n\n" + other},
		{"two changed blocks", blocks, with(3, 6, other, blocks[4], other), "\n\n" + other + "\n\n" + blocks[4] + "\n\n" + other},
		{"the first block", blocks, with(0, 1, other), other},
		{"the last block", blocks, with(7, 8, other), "\n\n" + other},
		{"a block that loses its end", blocks, with(3, 4, strings.TrimSuffix(blocks[3], "3")), "\n\n" + strings.TrimSuffix(blocks[3], "3")},
		{"an added block", blocks, with(3, 3, other), "\n\n" + other},
		{"a deleted block", blocks, with(3, 4), ""},
		{"copies of the only block", blocks[:1], []string{blocks[0], blocks[0], blocks[0]}, "\n\n" + blocks[0] + "\n\n" + blocks[0]},
		{"a copy less", []string{blocks[0], blocks[0], blocks[0]}, []string{blocks[0], blocks[0]}, ""},
		{"a text after none", nil, blocks, strings.Join(blocks, "\n\n") + "\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			body := strings.Join(test.after, "\n\n") + "\n"
			var ends []uint32
			at := 0
			for _, block := range test.after {
				at += len(block)
				ends = append(ends, uint32(at))
				at += len("\n\n")
			}
			var before Names
			if test.before != nil {
				before = SearchNames(strings.Join(test.before, "\n\n")+"\n", text.Origins{})
			}

			changed := changedIn(before.body, body, ends)
			edited, whole := before.Edited(body, ends, text.Origins{}), SearchNames(body, text.Origins{})

			if searched := body[changed.from:changed.to]; searched != test.searched {
				t.Errorf("the edit searches %q, want %q", searched, test.searched)
			}
			if !slices.Equal(edited.located, whole.located) || !slices.Equal(edited.bare, whole.bare) {
				t.Errorf("the edit finds %+v and %+v, a search of the whole text %+v and %+v", edited.located, edited.bare, whole.located, whole.bare)
			}
		})
	}
}

func TestASearchKeepsNoAnswerOfAResolver(t *testing.T) {
	t.Parallel()
	body := "See CORE-1 and [the question](dispatch://CORE-1/ask/" + askID[:8] + ").\n"
	names := SearchNames(body, text.Origins{})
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

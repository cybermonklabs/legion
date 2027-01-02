//go:build testhooks

package textparts_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

func manyLists(count int) []string {
	pieces := make([]string, count)
	for index := range pieces {
		pieces[index] = string("-*"[index%2]) + " a\n\n"
	}
	return pieces
}

// Not parallel: BytesReadForTest counts for the whole process.
func TestChangedReadsNoLineForEachBlockBesideIt(t *testing.T) {
	const size, most = 60_000, 16
	for _, test := range []struct {
		name  string
		texts func() (stored []string, text string)
	}{
		{"lists before a part that ends in a long paragraph", func() (stored []string, text string) {
			lists := manyLists(size / 50)
			return append(lists, "p\n\n", "1. z\n\n", "end\n"),
				strings.Join(lists, "") + "- x\n\n" + strings.Repeat("b\n", size/4) + "\n1. z\n\nend\n"
		}},
		{"spaces put in before the lists that a text starts with", func() (stored []string, text string) {
			stored = append(manyLists(size/10), "end\n")
			return stored, strings.Repeat(" ", size/2) + "\n" + strings.Join(stored, "")
		}},
		{"empty lines put in between two lists with more lists after them", func() (stored []string, text string) {
			lists := append(manyLists(size/10), "end\n")
			return append([]string{"a\n\n", "1. z\n\n"}, lists...), "a\n\n1. z\n\n" + strings.Repeat("\n", size/2) + strings.Join(lists, "")
		}},
		{"parts that each take in the part before them, and empty lines in the first", func() (stored []string, text string) {
			stored, text = []string{"a\n\n", "b\n\n"}, "a\n\n"+strings.Repeat("\n", size/2)
			for index := range size / 50 {
				list := fmt.Sprintf("1. %d\n\n", index)
				stored = append(stored, list, fmt.Sprintf("p%d\n\n", index))
				text += list + "- x\n\np\n\n"
			}
			return append(stored, "end\n"), text + "end\n"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			pieces, text := test.texts()
			stored := strings.Join(pieces, "")
			before := textparts.BytesReadForTest()
			if _, whole := textparts.Changed(stored, blocksOf(pieces...), text); whole != "" {
				t.Fatalf("Changed asks for the whole text because of %q; want parts", whole)
			}
			read, bytes := textparts.BytesReadForTest()-before, int64(len(stored)+len(text))
			if read > most*bytes {
				t.Errorf("Changed reads %d bytes of texts of %d bytes, %d times each; want at most %d", read, bytes, read/bytes, most)
			}
			t.Logf("%d bytes, each read %.1f times", bytes, float64(read)/float64(bytes))
		})
	}
}

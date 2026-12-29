package embed

import (
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/itemblocks"
)

func TestEveryWindowFitsTheEmbedder(t *testing.T) {
	fixture := []itemblocks.WindowBlock{
		{ID: "b1", Type: "heading", Text: "What a window is"},
		{ID: "b2", Type: "paragraph", Text: strings.Repeat("a window holds neighbouring blocks. ", 10)},
		{ID: "b3", Type: "paragraph", Text: strings.Repeat("the next paragraph packs in beside it. ", 10)},
		{ID: "b4", Type: "heading", Text: "What a piece is"},
		{ID: "b5", Type: "paragraph", Text: strings.Repeat("a long block becomes pieces. ", 70)},
		{ID: "b6", Type: "paragraph", Text: "The last word."},
	}
	worst := []itemblocks.WindowBlock{{ID: "h", Type: "heading", Text: strings.Repeat("漢", 32000)}}
	for _, chars := range []int{0, 1, itemblocks.WindowOverlapChars, itemblocks.WindowTextChars - 1, itemblocks.WindowTextChars, itemblocks.WindowTextChars + 1, 4 * itemblocks.WindowTextChars} {
		for _, letter := range []string{"é", "漢", "🙂"} {
			worst = append(worst, itemblocks.WindowBlock{ID: "b" + strconv.Itoa(len(worst)), Type: "paragraph", Text: strings.Repeat(letter, chars)})
		}
	}
	for name, blocks := range map[string][]itemblocks.WindowBlock{"the fixture": fixture, "the worst case": worst} {
		for _, window := range itemblocks.Windows(strings.Repeat("the owner's title and the heading above. ", 1000), blocks) {
			if runes := utf8.RuneCountInString(window.Text); runes > MaxInputRunes {
				t.Errorf("%s: window %s holds %d runes, want at most MaxInputRunes (%d)", name, window.IDSuffix, runes, MaxInputRunes)
			}
			if !utf8.ValidString(window.Text) {
				t.Errorf("%s: window %s was cut inside a rune", name, window.IDSuffix)
			}
		}
	}
}

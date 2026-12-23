package itemblocks

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	// WindowTextChars is the most characters of block text one window holds: about 300 tokens at
	// the 4-characters-a-token rate the embedder's EstimateTokens uses, which is a passage a
	// reader would call one point rather than one document. Small enough that a hit names a
	// place in a long item, large enough that a paragraph is rarely cut.
	WindowTextChars = 1200
	// WindowOverlapChars is how much of a long block's previous text each of its pieces after
	// the first carries in front of it, so a sentence a piece boundary cuts stands whole in one
	// of the two pieces.
	WindowOverlapChars = 200
	headingType        = "heading"
)

type WindowBlock struct {
	ID   string
	Type string
	Text string
}

type Window struct {
	IDSuffix string
	Covers   []string
	Text     string
}

// Windows builds the windows one owner's blocks are embedded in, in the order the blocks are
// given. blocks are the owner's blocks in order, each with its id, its node type and its text,
// as the indexer that has just written them holds them; context is what gives those blocks
// their meaning (the owner's title and the nearest heading above for a document, the issue's
// title for a comment or a message, the question for an ask's parts).
//
// A window is a run of neighbouring blocks holding at most WindowTextChars characters of block
// text; a heading always starts a new one; and a block longer than that budget on its own
// becomes pieces of at most WindowTextChars characters, each after the first carrying the
// previous WindowOverlapChars characters of the block in front of it. Characters are runes, as
// the embedder counts them, and no cut falls inside one.
//
// Each window's text is the context, then its blocks' text, a blank line between each. The
// context is part of what is hashed, which is how a window notices that its context changed: an
// edited heading moves the hash of every window under it and of no other. It is cut to
// WindowTextChars runes, so a window of a heading as long as a block may be holds the blocks
// whole all the same; with that cut no window passes 4,800 runes, far inside what the embedder
// reads whole (embed.MaxInputRunes, which embed's TestEveryWindowFitsTheEmbedder holds these
// windows to).
func Windows(context string, blocks []WindowBlock) []Window {
	var windows []Window
	var run []WindowBlock
	runChars := 0
	flush := func() {
		if len(run) > 0 {
			windows = append(windows, wholeBlocks(context, run))
			run, runChars = nil, 0
		}
	}
	for _, block := range blocks {
		chars := utf8.RuneCountInString(block.Text)
		if chars > WindowTextChars {
			flush()
			windows = append(windows, pieces(context, block)...)
			continue
		}
		if block.Type == headingType || runChars+chars > WindowTextChars {
			flush()
		}
		run = append(run, block)
		runChars += chars
	}
	flush()
	return windows
}

// DocumentWindows is Windows for a document, whose context is its title and the nearest heading
// above the window, where Windows takes one context for every block it is given. It calls
// Windows once for each heading section - the heading and the blocks under it, up to the next
// heading - with that section's own context, which is what gives each window the heading it
// stands under. A heading always starts a window, so a section's windows are the windows of a
// run of blocks and the sections' windows together are the ones one call would make, each with
// the heading above it as context.
//
// The heading's own text is in the context of its section and in the first window of it, which
// covers the heading block: a query matching the heading's words finds that window, and an edit
// of the heading moves the content hash of every window of its section and of no other.
func DocumentWindows(title string, blocks []WindowBlock) []Window {
	var windows []Window
	section, context := []WindowBlock(nil), title
	flush := func() {
		if len(section) > 0 {
			windows = append(windows, Windows(context, section)...)
			section = nil
		}
	}
	for _, block := range blocks {
		if block.Type == headingType {
			flush()
			context = title
			if block.Text != "" {
				context = strings.TrimPrefix(title+"\n\n"+block.Text, "\n\n")
			}
		}
		section = append(section, block)
	}
	flush()
	return windows
}

func wholeBlocks(context string, run []WindowBlock) Window {
	covers := make([]string, len(run))
	texts := make([]string, len(run))
	for i, block := range run {
		covers[i], texts[i] = block.ID, block.Text
	}
	return Window{IDSuffix: run[0].ID, Covers: covers, Text: windowText(context, texts...)}
}

func pieces(context string, block WindowBlock) []Window {
	runes := []rune(block.Text)
	windows := make([]Window, 0, (len(runes)+WindowTextChars-1)/WindowTextChars)
	for start := 0; start < len(runes); start += WindowTextChars {
		piece := string(runes[max(start-WindowOverlapChars, 0):min(start+WindowTextChars, len(runes))])
		windows = append(windows, Window{
			IDSuffix: block.ID + "/p" + strconv.Itoa(len(windows)+1),
			Covers:   []string{block.ID},
			Text:     windowText(context, piece),
		})
	}
	return windows
}

func windowText(context string, texts ...string) string {
	parts := make([]string, 0, len(texts)+1)
	parts = append(parts, text.HeadRunes(context, WindowTextChars))
	parts = append(parts, texts...)
	parts = slices.DeleteFunc(parts, func(part string) bool { return part == "" })
	return strings.Join(parts, "\n\n")
}

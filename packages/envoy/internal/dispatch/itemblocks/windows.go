package itemblocks

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	WindowTextChars    = 1200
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
		block.Text = pmdoc.WithoutUnservedAttributes(block.Text)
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

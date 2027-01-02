package compare

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Spelling is one way in which the editor's text may differ from the server's. Form brings a text to
// the form that both spellings share. A Spelling with a From holds for a paragraph, a heading or a table
// cell alone, where the editor's has From bytes or more, and there it may add punctuation marks.
type Spelling struct {
	Name, Reason string
	From         int
	Form         func(text string) string
}

// Spellings is the list of spellings that may differ in a document that somebody wrote. Each one holds
// for a text only while both copies read both spellings as the same document and the editor adds no
// punctuation mark outside a large paragraph, which Documents tests for each text.
var Spellings = []Spelling{
	{
		Name:   "an address written twice",
		Reason: "the server writes some links whose words are their address as [address](address), and the editor as <address>",
		Form:   addressOnce,
	},
	{
		Name:   "a backslash for a reference",
		Reason: "the editor writes a sign that would open Markdown with a backslash, where the server writes some as a character reference",
		Form:   backslashForReference,
	},
	{
		Name:   "a sign that needs no backslash",
		Reason: "the editor writes a sign as it is where it opens no Markdown, such as the dot in **1. Every**",
		Form:   resolved,
	},
	{
		Name:   "a link inside marked words",
		Reason: "the editor writes bold, italic and struck words around a link as one run, and the server closes the run before the link and opens it again",
		Form:   withoutMarksAroundLinks,
	},
	{
		Name:   "spaces that code does not show",
		Reason: "the editor writes no spaces on an empty line of a code block, and sets the indent of a line that goes on in inline code",
		Form:   withoutUnseenSpaces,
	},
	{
		Name:   "every backslash in a large paragraph",
		Reason: "the editor writes a large paragraph with each backslash that it could need, and an address in it between < and >, so that a part of it can be read alone",
		From:   LargeParagraph,
		Form:   withoutEveryBackslash,
	},
}

func spelledBy(listed []Spelling, server, editor string) (names []string, ok bool) {
	if !sameForm(listed, server, editor) {
		return nil, false
	}
	for _, spelling := range listed {
		if sameForm([]Spelling{spelling}, server, editor) {
			return []string{spelling.Name}, true
		}
	}
	for index, spelling := range listed {
		if !sameForm(slices.Delete(slices.Clone(listed), index, index+1), server, editor) {
			names = append(names, spelling.Name)
		}
	}
	return names, true
}

func sameForm(listed []Spelling, server, editor string) bool {
	for _, spelling := range listed {
		server, editor = spelling.Form(server), spelling.Form(editor)
	}
	return server == editor
}

var wordsAndAddress = regexp.MustCompile(`\[((?:[^\[\]\\]|\\.)+)\]\(<?([^()\s<>]+)>?\)`)

func addressOnce(text string) string {
	return wordsAndAddress.ReplaceAllStringFunc(text, func(link string) string {
		parts := wordsAndAddress.FindStringSubmatch(link)
		if words, address := resolved(parts[1]), resolved(parts[2]); address == words || address == "mailto:"+words {
			return "<" + words + ">"
		}
		return link
	})
}

func backslashForReference(text string) string {
	var out strings.Builder
	for at := 0; at < len(text); {
		characters, form, width := readSign(text[at:])
		if form == reference && len(characters) == 1 && isPunctuation(rune(characters[0])) {
			out.WriteString(`\` + characters)
		} else {
			out.WriteString(text[at : at+width])
		}
		at += width
	}
	return out.String()
}

var markRun = regexp.MustCompile(`\*+|~~`)

func withoutMarksAroundLinks(text string) string {
	lines := strings.Split(text, "\n")
	for index, line := range lines {
		if strings.Contains(line, "](") {
			lines[index] = markRun.ReplaceAllString(line, "")
		}
	}
	return strings.Join(lines, "\n")
}

var (
	blankLine     = regexp.MustCompile(`(?m)^[ \t>]*$`)
	backticks     = regexp.MustCompile("`+")
	continuedLine = regexp.MustCompile(`\n[ \t>]*`)
)

func withoutUnseenSpaces(text string) string {
	paragraphs := strings.Split(blankLine.ReplaceAllString(text, ""), "\n\n")
	for index, paragraph := range paragraphs {
		paragraphs[index] = withoutIndentInCode(paragraph)
	}
	return strings.Join(paragraphs, "\n\n")
}

func withoutIndentInCode(paragraph string) string {
	runs := backticks.FindAllStringIndex(paragraph, -1)
	var out strings.Builder
	from := 0
	for opener := 0; opener < len(runs); opener++ {
		width := runs[opener][1] - runs[opener][0]
		closer := slices.IndexFunc(runs[opener+1:], func(run []int) bool { return run[1]-run[0] == width })
		if closer < 0 {
			continue
		}
		closer += opener + 1
		out.WriteString(paragraph[from:runs[opener][1]])
		out.WriteString(continuedLine.ReplaceAllString(paragraph[runs[opener][1]:runs[closer][0]], "\n"))
		from, opener = runs[closer][0], closer
	}
	return out.String() + paragraph[from:]
}

const shownSigns = 12

func spellingShape(server, editor string) string {
	at := 0
	for at < len(server) && at < len(editor) && server[at] == editor[at] {
		at++
	}
	for at > 0 && (at == len(server) || at == len(editor) || !utf8.RuneStart(server[at]) || !utf8.RuneStart(editor[at])) {
		at--
	}
	if at > 0 {
		_, width := utf8.DecodeLastRuneInString(server[:at])
		at -= width
	}
	return fmt.Sprintf("%q for %q", shapeOf(editor[at:]), shapeOf(server[at:]))
}

func shapeOf(text string) string {
	var out []rune
	for _, character := range text {
		switch {
		case unicode.IsLetter(character):
			character = 'a'
		case unicode.IsDigit(character):
			character = '1'
		case character >= utf8.RuneSelf:
			character = '?'
		}
		if last := len(out) - 1; last >= 0 && out[last] == character && strings.ContainsRune("a1?", character) {
			continue
		}
		if out = append(out, character); len(out) == shownSigns {
			break
		}
	}
	return string(out)
}

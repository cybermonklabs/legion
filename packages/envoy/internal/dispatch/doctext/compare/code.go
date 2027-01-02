package compare

import (
	"iter"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// SameCode reports whether both copies agree for each word of markdown that a reference can start with
// whether it stands in code. It leaves out the forms in which the editor's answer differs on purpose.
func SameCode(markdown string, pmdoc, editor doctext.Places) bool {
	_, same := codeFormsIn(markdown, pmdoc, editor, nil)
	return same
}

func codeFormsIn(markdown string, pmdoc, editor doctext.Places, projects map[string]bool) (named []string, same bool) {
	for at := range wordStarts(markdown) {
		inServer, inEditor := text.InCode(pmdoc.Code, at), text.InCode(editor.Code, at)
		if inServer == inEditor {
			continue
		}
		place := placeOf(markdown, at, editor.Links)
		if key := issueKey.FindStringSubmatch(place.line[place.column:]); key != nil {
			place.project = projects[key[1]]
		}
		form := slices.IndexFunc(codeForms, func(form codeForm) bool { return form.holds(place, inEditor) })
		if form < 0 {
			return nil, false
		}
		if name := codeForms[form].name; !slices.Contains(named, name) {
			named = append(named, name)
		}
	}
	return named, true
}

type codeForm struct {
	name, reason string
	holds        func(at codePlace, inEditor bool) bool
}

var codeForms = []codeForm{
	{
		name:   "an indented line under a table",
		reason: "the editor ends the table there and reads code, and the server's reader takes each line under a table for a row",
		holds: func(at codePlace, inEditor bool) bool {
			return inEditor && indented(at.line) && slices.ContainsFunc(at.above, isDelimiterRow)
		},
	},
	{
		name:   "an indented line under a line of = below a link definition",
		reason: "the editor reads the line of = as words, and the server's reader as the underline of a heading",
		holds: func(at codePlace, inEditor bool) bool {
			for index, line := range at.above {
				if index > 0 && underline.MatchString(line) && definition.MatchString(at.above[index-1]) {
					return !inEditor && indented(at.line)
				}
			}
			return false
		},
	},
	{
		name:   "a line under a ::: line that opens no typed block",
		reason: "the editor opens a block at each such line, and the server's reader only at one that it knows",
		holds: func(at codePlace, _ bool) bool {
			return slices.ContainsFunc(at.above, opensNoTypedBlock)
		},
	},
	{
		name:   "a line beside a lone carriage return",
		reason: "the editor ends a line there, and the server's reader only at a line feed",
		holds: func(at codePlace, _ bool) bool {
			return strings.Contains(strings.ReplaceAll(at.paragraph, "\r\n", "\n"), "\r")
		},
	},
	{
		name:   "an issue of an existing project in a code span in front matter",
		reason: "as for a code span in front matter; the editor's answer makes a link of the issue's key",
		holds: func(at codePlace, inEditor bool) bool {
			return !inEditor && at.inFrontMatter && at.project
		},
	},
	{
		name:   "words like a reference in a code span in front matter",
		reason: "as for a code span in front matter; most of these words lead nowhere",
		holds: func(at codePlace, inEditor bool) bool {
			return !inEditor && at.inFrontMatter && referenceWords.MatchString(at.line[at.column:])
		},
	},
	{
		name:   "a code span in front matter",
		reason: "front matter is no Markdown, and the server's reader looks for code spans there too",
		holds: func(at codePlace, inEditor bool) bool {
			return !inEditor && at.inFrontMatter
		},
	},
	{
		name:   "a backtick in an address, a footnote's label or a link definition",
		reason: "the server's reader looks for code spans before it reads any of these",
		holds: func(at codePlace, _ bool) bool {
			return at.linkHoldsBacktick || backtickOutsideWords.MatchString(at.paragraph)
		},
	},
	{
		name:   "a backtick in a table or in the paragraph above it",
		reason: "the server's reader looks for code spans over the cells of a row and over the line above the table",
		holds: func(at codePlace, _ bool) bool {
			return strings.Contains(at.paragraph, "`") && slices.ContainsFunc(strings.Split(at.paragraph, "\n"), isDelimiterRow)
		},
	},
}

type codePlace struct {
	line              string
	column            int
	project           bool
	above             []string
	paragraph         string
	inFrontMatter     bool
	linkHoldsBacktick bool
}

func placeOf(markdown string, at int, links []text.LinkRange) codePlace {
	from, to := 0, len(markdown)
	for _, blank := range blankLines.FindAllStringIndex(markdown, -1) {
		if blank[1] <= at {
			from = blank[1]
		} else if blank[0] >= at {
			to = blank[0]
			break
		}
	}
	above := strings.Split(markdown[from:at], "\n")
	lineStart := at - len(above[len(above)-1])
	line, _, _ := strings.Cut(markdown[lineStart:to], "\n")
	unmarked, mark := text.WithoutLeadingMark(markdown)
	frontMatter, _ := text.FrontMatterEnd(unmarked)
	return codePlace{
		line: line, column: at - lineStart, above: above[:len(above)-1], paragraph: markdown[from:to],
		inFrontMatter: at < mark+frontMatter,
		linkHoldsBacktick: slices.ContainsFunc(links, func(link text.LinkRange) bool {
			return link.Open >= from && link.Close <= to && strings.Contains(markdown[link.Words:link.Close], "`")
		}),
	}
}

var (
	blankLines           = regexp.MustCompile(`(?m)^[ \t>]*\r?\n`)
	wordStart            = regexp.MustCompile(`(?:^|[^\p{L}\p{N}])([A-Za-z]|#[0-9])`)
	issueKey             = regexp.MustCompile(`^([A-Z][A-Z0-9]*)-[0-9]`)
	referenceWords       = regexp.MustCompile(`^(?:[A-Z][A-Z0-9]*-[0-9]|#[0-9]|dispatch://|https?://)`)
	footnoteLabel        = regexp.MustCompile(`(?m)^[ \t>]*\[\^[^\]\n]*\]:`)
	quoteMarkers         = regexp.MustCompile(`^(?: {0,3}> ?)+`)
	delimiterRow         = regexp.MustCompile(`^[ \t>]*\|?[ \t]*:?-+:?[ \t]*(?:\|[ \t]*:?-+:?[ \t]*)*\|?[ \t]*\r?$`)
	definition           = regexp.MustCompile(`^[ \t>]*\[[^\]]+\]:`)
	underline            = regexp.MustCompile(`^[ \t>]*(?:=+|-+)[ \t]*\r?$`)
	backtickOutsideWords = regexp.MustCompile("(?im)\\[\\^[^\\]\\n]*`[^\\]\\n]*\\]|^[ \\t>]*\\[[^\\]\\n]+\\]:.*`|(?:https?://|www\\.)[^\\s<]*`")
)

func wordStarts(markdown string) iter.Seq[int] {
	return func(yield func(int) bool) {
		labels := footnoteLabel.FindAllStringIndex(markdown, -1)
		for _, word := range wordStart.FindAllStringSubmatchIndex(markdown, -1) {
			at := word[2]
			for len(labels) > 0 && labels[0][1] <= at {
				labels = labels[1:]
			}
			if len(labels) > 0 && labels[0][0] <= at {
				continue
			}
			if !yield(at) {
				return
			}
		}
	}
}

func indented(line string) bool {
	rest := line[len(quoteMarkers.FindString(line)):]
	return strings.HasPrefix(rest, "    ") || strings.Contains(rest[:len(rest)-len(strings.TrimLeft(rest, " \t"))], "\t")
}

func isDelimiterRow(line string) bool {
	return strings.Contains(line, "|") && delimiterRow.MatchString(line)
}

func opensNoTypedBlock(line string) bool {
	line = strings.TrimLeft(line, " \t>")
	if !strings.HasPrefix(line, ":::") || strings.Trim(line, ": \t\r") == "" {
		return false
	}
	_, _, opens := text.ParseDirectiveOpen(strings.TrimRight(line, "\r"), nil)
	return !opens
}

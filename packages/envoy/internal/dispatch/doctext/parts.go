package doctext

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type openBlock struct {
	front  bool
	code   string
	colons int
}

func partsOf(markdown string) (parts, footnotes []string, known bool) {
	if strings.Contains(markdown, "\r") {
		return nil, nil, false
	}
	var open openBlock
	start, at, afterEmpty := 0, 0, false
	for line := range strings.Lines(markdown) {
		bare := strings.TrimRight(line, " \t\n")
		if label, footnote, defines := definition(bare); defines && !open.front && open.code == "" {
			if !footnote {
				return nil, nil, false
			}
			footnotes = append(footnotes, label)
		}
		switch {
		case open != (openBlock{}):
			open.end(bare)
		case at == 0 && bare == "---":
			open.front = true
		case text.ClosingColons(bare) > 2 || goesOnAfterEmptyLines(bare):
			return nil, nil, false
		default:
			if afterEmpty && bare != "" && !canGoOn(bare) {
				parts, start = append(parts, markdown[start:at]), at
			}
			open.begin(bare)
		}
		afterEmpty = bare == ""
		at += len(line)
	}
	return append(parts, markdown[start:]), footnotes, true
}

func (o *openBlock) begin(line string) {
	if colons := text.ColonRun(line); colons > 2 {
		o.colons = colons
		return
	}
	if line == "" || line[0] != '`' && line[0] != '~' {
		return
	}
	rest := strings.TrimLeft(line, line[:1])
	if run := line[:len(line)-len(rest)]; len(run) > 2 && (run[0] == '~' || !strings.Contains(rest, "`")) {
		o.code = run
	}
}

func (o *openBlock) end(line string) {
	line = strings.TrimLeft(line, " ")
	switch {
	case o.front && line == "---", o.colons > 0 && text.ClosingColons(line) >= o.colons,
		o.code != "" && strings.HasPrefix(line, o.code) && strings.Trim(line, o.code[:1]) == "":
		*o = openBlock{}
	}
}

func goesOnAfterEmptyLines(line string) bool {
	line = strings.ToLower(line)
	return slices.ContainsFunc([]string{"<!", "<?", "<pre", "<script", "<style", "<textarea"}, func(tag string) bool {
		return strings.HasPrefix(line, tag)
	})
}

func canGoOn(line string) bool {
	marker := strings.TrimLeft(line, "0123456789")
	switch {
	case line[0] == ' ' || line[0] == '\t':
		return true
	case marker == "":
		return false
	case marker == line:
		return strings.IndexByte("-*+", line[0]) >= 0 && (len(line) == 1 || line[1] == ' ' || line[1] == '\t')
	}
	return marker[0] == '.' || marker[0] == ')'
}

// FootnoteLabels lists the labels of the footnotes that a stored text defines, for Piece.Footnotes of a
// piece of it.
func FootnoteLabels(markdown string) []string {
	var labels []string
	for line := range strings.Lines(markdown) {
		if label, footnote, defines := definition(line); defines && footnote {
			labels = append(labels, label)
		}
	}
	return labels
}

func definition(line string) (label string, footnote, defines bool) {
	opening, bracket := strings.CutPrefix(strings.TrimLeft(line, " \t>-*+.)0123456789"), "[")
	if !bracket {
		return "", false, false
	}
	name, _, defines := strings.Cut(opening, "]:")
	label, footnote = strings.CutPrefix(name, "^")
	return label, footnote, defines
}

package contractsource

import (
	"regexp"
	"regexp/syntax"
	"strings"

	"golang.org/x/tools/go/ssa"
)

// textSplit is a call that cuts a text at each separator.
type textSplit struct {
	call      *ssa.Call
	separator string
}

// cuts reads a library function that cuts text at a constant separator.
func cuts(id PrimitiveFunction, common *ssa.CallCommon) (string, bool) {
	if id.Package != "strings" || id.Receiver != "" {
		return "", false
	}
	switch id.Name {
	case "Lines":
		return "\n", true
	case "Split", "SplitSeq", "SplitAfter", "SplitAfterSeq":
		separator, constant := foldText(common.Args[1], 0)
		return separator, constant && separator != ""
	}
	return "", false
}

func cutText(text, separator, name string) []string {
	if name == "Split" || name == "SplitSeq" {
		return strings.Split(text, separator)
	}
	parts := strings.SplitAfter(text, separator)
	if name == "Lines" && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	return parts
}

// split lists the parts of a cut text, where each text that is cut is known.
func (r *textReader) split(cut textSplit) [][]TextPart {
	name := libraryIdentity(cut.call.Common().StaticCallee()).Name
	if !r.t.splitting[cut.call] {
		r.t.splitting[cut.call] = true
		texts, known := r.oneOf(cut.call.Common().Args[0], nil)
		delete(r.t.splitting, cut.call)
		if known && !strings.Contains(strings.Join(texts, ""), TextNumber) {
			var parts []string
			for _, text := range texts {
				parts = append(parts, cutText(text, cut.separator, name)...)
			}
			return constantChoices(sortedUnique(parts)...)
		}
	}
	r.refuse(cut.call, "text can come from the result of strings."+name)
	return nil
}

func partsText(parts []TextPart) string {
	var text strings.Builder
	for _, part := range parts {
		text.WriteString(part.Text)
	}
	return text.String()
}

// textMatch is a rule whose text is another rule's with each match of an expression replaced. Where
// kept is set, a match can also stay as it is.
type textMatch struct {
	rule, source int
	expression   *regexp.Regexp
	put          []TextPart
	kept         bool
}

// copyMatches replaces the matches in each constant part. It refuses a part at whose end a match can
// start, since the match can go on in the next part.
func (r *textReader) copyMatches(matched textMatch) {
	first, _ := matched.expression.LiteralPrefix()
	lined := first != "" && !matchesLine(matched.expression)
	copies := map[int]int{}
	var duplicate func(int) int
	duplicate = func(source int) int {
		if rule, ok := copies[source]; ok {
			return rule
		}
		rule := r.rule()
		copies[source] = rule
		var choices [][]TextPart
		for _, choice := range r.rules[source-1] {
			var parts []TextPart
			for _, part := range choice {
				if part.Rule != 0 {
					parts = append(parts, TextPart{Rule: duplicate(part.Rule)})
					continue
				}
				last := 0
				for _, match := range matched.expression.FindAllStringIndex(part.Text, -1) {
					put := TextPart{Rule: r.rule()}
					r.rules[put.Rule-1] = [][]TextPart{matched.put}
					if matched.kept {
						r.rules[put.Rule-1] = append(r.rules[put.Rule-1], constantChoices(part.Text[match[0]:match[1]])...)
					}
					parts = append(addText(parts, part.Text[last:match[0]]), put)
					last = match[1]
				}
				rest := part.Text[last:]
				if tail := rest[strings.LastIndexByte(rest, '\n')+1:]; !lined || strings.IndexByte(tail, first[0]) >= 0 {
					r.unknown["text that an expression matches can go on in the next part"] = true
				}
				if strings.ContainsAny(part.Text, TextNumber+TextQuoted+TextStatement+TextCatalogName) {
					r.unknown["an expression matches text that this check does not know"] = true
				}
				parts = addText(parts, rest)
			}
			choices = append(choices, parts)
		}
		r.rules[rule-1] = choices
		return rule
	}
	r.rules[matched.rule-1] = [][]TextPart{refer(duplicate(matched.source))}
}

// matchesLine reports an expression that can match the end of a line.
func matchesLine(expression *regexp.Regexp) bool {
	parsed, err := syntax.Parse(expression.String(), syntax.Perl)
	if err != nil {
		return true
	}
	var any func(*syntax.Regexp) bool
	any = func(at *syntax.Regexp) bool {
		switch at.Op {
		case syntax.OpAnyChar:
			return true
		case syntax.OpLiteral:
			return strings.ContainsRune(string(at.Rune), '\n')
		case syntax.OpCharClass:
			for index := 0; index < len(at.Rune); index += 2 {
				if at.Rune[index] <= '\n' && '\n' <= at.Rune[index+1] {
					return true
				}
			}
		}
		for _, inside := range at.Sub {
			if any(inside) {
				return true
			}
		}
		return false
	}
	return any(parsed)
}

package contractsource

import (
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

type textSplit struct {
	call      *ssa.Call
	separator string
}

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
			r.t.script(name, texts, parts)
			return constantChoices(sortedUnique(parts)...)
		}
	}
	r.refuse(cut.call, "text can come from the result of strings."+name)
	return nil
}

type textScript struct{ texts, pieces []string }

func (t *textFlow) script(name string, texts, parts []string) {
	if name == "Lines" || name == "SplitAfterSeq" {
		t.scripts = append(t.scripts, textScript{texts, sortedUnique(slices.Clone(parts))})
	}
}

func (r *textReader) joinScripts() {
	for index := range r.rules {
		piece := r.repeated(index + 1)
		if piece == 0 {
			continue
		}
		pieces, constant := r.rules.constants(piece)
		for _, script := range r.t.scripts {
			if constant && slices.Equal(pieces, script.pieces) {
				r.rules[index] = append(constantChoices(""), constantChoices(script.texts...)...)
				break
			}
		}
	}
}

func (r *textReader) repeated(rule int) int {
	piece, ends := 0, false
	for _, choice := range r.rules[rule-1] {
		if len(choice) == 0 {
			ends = true
			continue
		}
		if len(choice) != 2 || choice[0].Rule == 0 || choice[1].Rule == 0 || r.rules.target(choice[1].Rule) != rule {
			return 0
		}
		next := r.rules.target(choice[0].Rule)
		if piece != 0 && piece != next {
			return 0
		}
		piece = next
	}
	if !ends {
		return 0
	}
	return piece
}

func (rules Composition) constants(rule int) ([]string, bool) {
	var texts []string
	seen, pending := map[int]bool{}, []int{rule}
	for len(pending) != 0 {
		rule = pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if seen[rule] {
			continue
		}
		seen[rule] = true
		for _, choice := range rules[rule-1] {
			if len(choice) != 1 {
				return nil, false
			}
			if choice[0].Rule != 0 {
				pending = append(pending, choice[0].Rule)
			} else {
				texts = append(texts, choice[0].Text)
			}
		}
	}
	return sortedUnique(texts), true
}

func partsText(parts []TextPart) string {
	var text strings.Builder
	for _, part := range parts {
		text.WriteString(part.Text)
	}
	return text.String()
}

type textMatch struct {
	rule, source int
	expression   *regexp.Regexp
	put          []TextPart
	kept         bool
}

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

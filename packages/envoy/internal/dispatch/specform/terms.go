package specform

import (
	"fmt"
	"strings"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

const (
	ruleDefinitionSentences  Rule = "definition-sentences"
	ruleTermSecondDefinition Rule = "term-second-definition"
	ruleTermsHeading         Rule = "terms-heading"
	ruleTermName             Rule = "term-name"
)

const termsHeadingDetail = `it is no Terms heading, and a Terms heading has the form "## Terms" at any level`

const lineDetail = "%s defines this term. This line has the form of a definition, but it is not under a heading Terms. " +
	"If it is no definition, change its form. If it is a definition, use the definition there, or change that definition and request approval of its document"

const emptyNameDetail = "the name holds no letter from a to z and no digit. A term name holds at least one letter or digit"

func termNameDetail(held []rune) string {
	named := make([]string, len(held))
	for index, r := range held {
		named[index] = fmt.Sprintf("%q (U+%04X)", string(r), r)
	}
	list := named[0]
	if last := len(named) - 1; last > 0 {
		list = strings.Join(named[:last], ", ") + " and " + named[last]
	}
	return "the name holds " + list + ". A term name holds only the letters a to z, the digits 0 to 9, spaces and hyphens"
}

func outsideAlphabet(name string) []rune {
	var held []rune
	read := map[rune]bool{}
	for _, r := range name {
		if read[r] {
			continue
		}
		read[r] = true
		if strings.ContainsFunc(TermKey(string(r)), func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != ' ' && r != '-'
		}) {
			held = append(held, r)
		}
	}
	return held
}

// TermKey is a term's name as two names of one term compare: the caseless form that Unicode
// defines for identifiers (NFKC_Casefold, UAX #31), with each run of whitespace collapsed to one
// space. That is the compatibility form (NFKC), so that a letter with its accent in one code
// point or in two, a ligature and a full-width letter read as the letters they show; full case
// folding, so that a capital Σ and a final ς read as one letter; and no default-ignorable
// character, such as a zero-width space, a soft hyphen or a word joiner, which shows nothing. The
// list of terms of a root holds one definition of each key.
func TermKey(name string) string {
	folded := cases.Fold().String(norm.NFKC.String(name))
	shown := strings.Map(func(r rune) rune {
		if defaultIgnorable(r) {
			return -1
		}
		return r
	}, folded)
	return strings.Join(strings.Fields(norm.NFKC.String(shown)), " ")
}

func defaultIgnorable(r rune) bool {
	switch {
	case unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r), unicode.Is(unicode.Variation_Selector, r):
		return true
	case !unicode.Is(unicode.Cf, r), unicode.Is(unicode.White_Space, r), unicode.Is(unicode.Prepended_Concatenation_Mark, r):
		return false
	}
	return !(r >= 0xfff9 && r <= 0xfffb) && !(r >= 0x13430 && r <= 0x1343f)
}

type termIndex struct {
	listed   map[string]Term
	proposed map[string][]int
	defined  map[string]Term
}

func indexTerms(in Input) termIndex {
	index := termIndex{listed: map[string]Term{}, proposed: map[string][]int{}, defined: map[string]Term{}}
	for _, term := range in.List {
		key := TermKey(term.Name)
		if _, ok := index.listed[key]; !ok {
			index.listed[key] = term
		}
	}
	for at, term := range in.Proposed {
		key := TermKey(term.Name)
		index.proposed[key] = append(index.proposed[key], at)
	}
	for _, terms := range [][]Term{in.List, in.Proposed, in.Defined} {
		for _, term := range terms {
			key := TermKey(term.Name)
			if _, ok := index.defined[key]; !ok {
				index.defined[key] = term
			}
		}
	}
	return index
}

func holdsLetterOrDigit(key string) bool {
	return strings.ContainsFunc(key, func(r rune) bool { return (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') })
}

func (index termIndex) breaks(at int, term Term, noted footnotesHeld) []broken {
	var found []broken
	key := TermKey(term.Name)
	if held := outsideAlphabet(term.Name); len(held) > 0 {
		found = append(found, broken{rule: ruleTermName, detail: termNameDetail(held)})
	} else if !holdsLetterOrDigit(key) {
		found = append(found, broken{rule: ruleTermName, detail: emptyNameDetail})
	}
	if sentences := len(sentencesOf(proseLine(term.Definition))) + noted.count; sentences != 1 {
		found = append(found, broken{rule: ruleDefinitionSentences, detail: definitionSentencesDetail(sentences, noted)})
	}
	if listed, ok := index.listed[key]; ok {
		found = append(found, broken{rule: ruleTermSecondDefinition, detail: fmt.Sprintf(
			"%s already defines this term. Use that definition, or change it there and request approval of that document. When that issue has the status done, reopen it first",
			listed.Where), issue: listed.Issue})
	}
	if same := index.proposed[key]; len(same) > 1 && same[1] == at {
		found = append(found, broken{rule: ruleTermSecondDefinition, detail: fmt.Sprintf("this document defines this term %d times. Keep one definition", len(same))})
	}
	return found
}

func definitionSentencesDetail(sentences int, noted footnotesHeld) string {
	if len(noted.adds) == 0 {
		return fmt.Sprintf("the definition has %d sentences, and a definition has one", sentences)
	}
	total := fmt.Sprint(sentences)
	if noted.atLeast {
		total = "at least " + total
	}
	notes, say := "footnote", "says"
	if len(noted.adds) > 1 {
		notes, say = "footnotes", "say"
	}
	return fmt.Sprintf("the definition has %s sentences with its %s, and a definition has one. "+
		"A footnote is part of the definition that refers to it. "+
		"Put what the %s %s in the one sentence of the definition, or remove the %s", total, notes, notes, say, notes)
}

func (index termIndex) lineBreaks(line Text) []broken {
	definition, ok := index.defined[TermKey(line.Node)]
	if !ok {
		return nil
	}
	return []broken{{rule: ruleTermSecondDefinition, detail: fmt.Sprintf(lineDetail, definition.Where), issue: definition.Issue}}
}

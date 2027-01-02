package changeplan

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

const (
	namesAsked        = 6
	cannotFill        = "I cannot make this change from your words yet. Make it on its page."
	cannotResolve     = "I could not make this change from your words. Say it in other words."
	cannotResolveRead = "I could not make this read from your words. Say it in other words."
)

func (f *filler) slotAsk(s slot) string {
	found := f.found[s.id]
	if read, partial := f.partial[s.id]; partial && (found == nil || !found.read) {
		return fmt.Sprintf("Which %s do you mean? I read the first %d, and there are more.", s.noun, read)
	}
	if found == nil || !found.read {
		return "Which " + s.noun + " do you mean?"
	}
	of := ""
	if len(found.parents) == 1 {
		of = " of " + found.parents[0]
	}
	if len(found.entries) == 0 {
		return fmt.Sprintf("I found no %s%s. Which %s do you mean?", found.noun, of, found.noun)
	}
	names := make([]string, 0, len(found.entries))
	for _, e := range found.entries {
		if of == "" {
			names = append(names, e.shown())
			continue
		}
		names = append(names, e.called)
	}
	switch {
	case len(names) > namesAsked && found.more:
		return fmt.Sprintf("Which %s%s do you mean? I read the first %d, among them %s, and there are more.", found.noun, of, len(names), either(names[:3]))
	case len(names) > namesAsked:
		return fmt.Sprintf("Which %s%s do you mean? I found %d, among them %s.", found.noun, of, len(names), either(names[:3]))
	case found.more:
		return questioned("Which "+found.noun+of+": "+either(names)) + " I read the first " + strconv.Itoa(len(names)) + ", and there are more."
	}
	return questioned("Which " + found.noun + of + ": " + either(names))
}

func questioned(question string) string {
	if strings.HasSuffix(question, "?”") || strings.HasSuffix(question, "?") {
		return question
	}
	return question + "?"
}

func (f *filler) fieldAsk(field field) string {
	word := f.operation.Word(field.name)
	values := slices.Sorted(maps.Keys(field.options))
	for at, value := range values {
		values[at] = strings.ReplaceAll(value, "_", " ")
	}
	named := cmp.Or(word, strings.ReplaceAll(field.name, "_", " "))
	switch {
	case f.read && field.kind == fillChoice && len(values) > 0:
		return questioned("Which " + named + " do you mean: " + either(values))
	case f.read:
		return "Which " + named + " do you mean?"
	case word == "" || field.kind == fillOther || field.kind == fillRecord:
		return cannotFill
	case field.kind == fillChoice:
		return questioned("Which " + word + " should it have: " + either(values))
	case field.kind == fillPerson:
		return "Who should be the " + word + "?"
	case field.kind == fillProse:
		return "What should the " + word + " say?"
	}
	return "What should the " + word + " be?"
}

func (f *filler) leftOut(field field) string {
	switch word := f.operation.Word(field.name); {
	case word != "":
		return leftPrefix + "the " + word + ", which I cannot fill yet"
	case f.read:
		return leftPrefix + "a part of this read that I cannot fill yet"
	}
	return leftPrefix + "a part of this change that I cannot fill yet"
}

func (f *filler) whereAsk(name string, headings []string) string {
	place := "at the start or at the end"
	switch len(headings) {
	case 0:
	case 1:
		place = "at the start, at the end, or after its heading “" + headings[0] + "”"
	default:
		quoted := make([]string, len(headings))
		for at, heading := range headings {
			quoted[at] = "“" + heading + "”"
		}
		if len(quoted) > namesAsked {
			quoted = quoted[:namesAsked]
		}
		place = "at the start, at the end, or after one of its headings, " + either(quoted)
	}
	return "Where in " + f.shownOr(name, "the document") + " should it go: " + place + "?"
}

func (f *filler) shownOr(name, otherwise string) string {
	if words := f.shown[name]; words != "" {
		return words
	}
	return otherwise
}

package contractstore

import (
	"slices"
	"strconv"
	"strings"
)

// spellLimit is the number of names beyond which a gap counts as any name.
const (
	spellLimit = 64
	spellDepth = 8
)

// spell lists the names that a text with gaps can be, with a star for each part that is not known.
func (o *origins) spell(text sourceText, depth int) []string {
	names := []string{""}
	at := 0
	for {
		next := strings.IndexByte(text.text, hole)
		if next < 0 {
			return joinNames(names, []string{text.text})
		}
		names = joinNames(joinNames(names, []string{text.text[:next]}), o.spellHole(text.holes[at], depth))
		text.text = text.text[next+1:]
		at++
	}
}

func joinNames(before, after []string) []string {
	if len(before)*len(after) > spellLimit {
		return []string{"*"}
	}
	var names []string
	for _, first := range before {
		for _, second := range after {
			if name := first + second; !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names
}

func (o *origins) spellHole(computed sourceHole, depth int) []string {
	open := []string{"*"}
	if depth == spellDepth || computed.number || computed.output != nil || computed.name == "" {
		return open
	}
	if computed.script == nil {
		if computed.program == nil || computed.program.language == "document" || formatGap(computed) {
			return open
		}
		if loop := nearestLoop(computed.program.tokens, computed.at, computed.name); loop != nil {
			return o.spellTokens(computed.program, loop, depth+1)
		}
		tokens := o.expressionTokens(computed)
		if len(tokens) != 1 || tokens[0].string {
			return open
		}
		return o.spellTokens(computed.program, tokens, depth+1)
	}
	key := computed.script.source + "\x00" + strconv.Itoa(computed.script.line) + "\x00" + localName(computed.function, computed.name)
	if positional(computed.name) && computed.function == "" {
		return open
	}
	names, known := o.spelled[key]
	if !known {
		o.spelled[key] = open
		names = o.spellShell(computed, depth)
		o.spelled[key] = names
	}
	for _, text := range computed.also {
		names = append(slices.Clip(names), o.spell(text, depth+1)...)
	}
	if len(names) == 0 || len(names) > spellLimit {
		return open
	}
	return names
}

// spellShell lists the names that the values of a shell variable or an argument can be. A variable
// that its own values name is open.
func (o *origins) spellShell(computed sourceHole, depth int) []string {
	var given []sourceText
	if positional(computed.name) {
		given = o.operands(computed.script, computed.function, computed.name)
	} else {
		for _, binding := range o.bindings(computed.script, computed.function, computed.name) {
			if binding.unknown != "" {
				for _, name := range o.readNames(binding.input) {
					given = append(given, sourceText{text: name})
				}
				continue
			}
			given = append(given, binding.text)
		}
	}
	var names []string
	for _, text := range given {
		if names = append(names, o.spell(text, depth+1)...); len(names) > spellLimit || slices.Contains(names, "*") {
			return []string{"*"}
		}
	}
	return names
}

// spellTokens lists the names that an expression gives: a string, a list of them, or a variable.
func (o *origins) spellTokens(file *sourceFile, tokens []sourceToken, depth int) []string {
	open := []string{"*"}
	if depth >= spellDepth {
		return open
	}
	tokens = trimmed(tokens)
	for len(tokens) != 0 && !tokens[len(tokens)-1].string && strings.Contains(") ] \n ; const as", tokens[len(tokens)-1].value) {
		tokens = tokens[:len(tokens)-1]
	}
	var names []string
	for len(tokens) != 0 {
		end := argumentEnd(tokens, 0)
		part := trimmed(tokens[:end])
		tokens = tokens[min(end+1, len(tokens)):]
		switch at := leadingString(part); {
		case len(part) == 0:
		case at >= 0 && len(trimmed(part[at+1:])) == 0:
			names = append(names, o.spell(file.texts[part[at].text], depth+1)...)
		case at < 0 && len(part) == 1 && nameStart(part[0].value):
			bindings := o.expressionBindings(file, part[0].value)
			if len(bindings) == 0 {
				return open
			}
			key := file.name + "\x00\x00" + part[0].value
			held, known := o.spelled[key]
			if !known {
				o.spelled[key] = open
				for _, binding := range bindings {
					if held = append(held, o.spellTokens(binding.file, binding.tokens, depth+1)...); len(held) > spellLimit || slices.Contains(held, "*") {
						held = open
						break
					}
				}
				o.spelled[key] = held
			}
			names = append(names, held...)
		default:
			return open
		}
		if len(names) > spellLimit {
			return open
		}
	}
	if len(names) == 0 {
		return open
	}
	return names
}

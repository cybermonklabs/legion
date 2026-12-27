package contractsource

import (
	"cmp"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

// textCopy is a rule whose text is another rule's with a constant text replaced as strings.Replace
// does: from the left, and as many times as it says, or each time where that is negative.
//
// Where more is set, the old text goes on with one or more of its characters, and as many as follow.
type textCopy struct {
	rule, source int
	old          string
	more         func(byte) bool
	put          []TextPart
	times        int
}

// replaceState is where a replacement stands between two parts of a text: how much of the old text
// the parts before end with, and how many replacements are left.
type replaceState struct{ held, left int }

// replacePass is one reading of a rule, from the state that the text before it leaves.
type replacePass struct {
	rule int
	from replaceState
}

type replaceSpan struct {
	replacePass
	to replaceState
}

// textReplacer copies the rules under one replaced text. An occurrence of the old text can start in
// one part and end in another, so it copies a rule once for each state that it is read from and each
// that it ends in.
type textReplacer struct {
	reader *textReader
	copied textCopy
	// borders holds, for each start of the old text, the longest shorter start that it ends with.
	borders []int
	ends    map[replacePass][]replaceState
	spans   map[replaceSpan]int
}

// replaceText reads a call of strings.Replace or strings.ReplaceAll. The rules of its source can still
// be incomplete, so finish makes the copy.
func (r *textReader) replaceText(call *ssa.Call, id PrimitiveFunction, frame *textFrame) ([][]TextPart, bool) {
	arguments, times := call.Common().Args, -1
	if id.Name == "Replace" {
		count, constant := arguments[3].(*ssa.Const)
		if !constant {
			return nil, false
		}
		times = max(int(count.Int64()), -1)
	} else if old, _ := constantSQL(arguments[1]); old == "'" {
		if put, _ := constantSQL(arguments[2]); put == "''" {
			if _, unknown := r.t.composition(framedValue{arguments[0], frame}); len(unknown) != 0 {
				return constantChoices(TextQuoted), true
			}
		}
	}
	olds, known := r.oneOf(arguments[1], frame)
	if !known || len(olds) > textsLimit || slices.ContainsFunc(olds, func(old string) bool { return old == "" || strings.Contains(old, TextNumber) }) {
		return nil, false
	}
	source, put := r.value(arguments[0], frame), r.joined(arguments[2], frame, nil)
	var choices [][]TextPart
	for _, old := range olds {
		rule := r.rule()
		r.copies = append(r.copies, textCopy{rule: rule, source: source, old: old, put: put, times: times})
		choices = append(choices, refer(rule))
	}
	return choices, true
}

// copyReplaced fills the rule of each replaced text. A source can hold another replaced text, which
// goes first, and one that holds itself is not read.
func (r *textReader) copyReplaced() {
	const open, done = 1, 2
	waiting, states := map[int]int{}, make([]int, len(r.copies))
	for index, copied := range r.copies {
		waiting[copied.rule] = index
	}
	var settle func(int)
	settle = func(index int) {
		states[index] = open
		seen, rules := map[int]bool{}, []int{r.copies[index].source}
		for len(rules) != 0 {
			rule := rules[len(rules)-1]
			rules = rules[:len(rules)-1]
			if seen[rule] {
				continue
			}
			seen[rule] = true
			if inner, copied := waiting[rule]; copied && states[inner] != done {
				if states[inner] == open {
					r.unknown["text is replaced in a loop that this check does not read"] = true
					continue
				}
				settle(inner)
			}
			for _, choice := range r.rules[rule-1] {
				for _, part := range choice {
					if part.Rule != 0 {
						rules = append(rules, part.Rule)
					}
				}
			}
		}
		newTextReplacer(r, r.copies[index]).copy()
		states[index] = done
	}
	for index := range r.copies {
		if states[index] != done {
			settle(index)
		}
	}
}

func newTextReplacer(reader *textReader, copied textCopy) *textReplacer {
	borders := make([]int, len(copied.old)+1)
	for end := 2; end <= len(copied.old); end++ {
		held := borders[end-1]
		for held > 0 && copied.old[held] != copied.old[end-1] {
			held = borders[held]
		}
		if copied.old[held] == copied.old[end-1] {
			held++
		}
		borders[end] = held
	}
	return &textReplacer{reader, copied, borders, map[replacePass][]replaceState{}, map[replaceSpan]int{}}
}

func (p *textReplacer) copy() {
	start := replacePass{p.copied.source, replaceState{left: p.copied.times}}
	p.settle(start)
	var choices [][]TextPart
	for _, end := range p.ends[start] {
		choices = append(choices, addParts(refer(p.span(start, end)), p.held(end.held)))
	}
	p.reader.rules[p.copied.rule-1] = choices
}

// settle finds the states that each reading of a rule can end in.
func (p *textReplacer) settle(start replacePass) {
	passes := []replacePass{start}
	p.ends[start] = nil
	for changed := true; changed; {
		changed = false
		for index := 0; index < len(passes); index++ {
			pass := passes[index]
			for _, choice := range p.reader.rules[pass.rule-1] {
				states := []replaceState{pass.from}
				for _, part := range choice {
					var next []replaceState
					for _, state := range states {
						if part.Rule == 0 {
							_, end := p.text(part.Text, state)
							next = append(next, end)
							continue
						}
						inner := replacePass{part.Rule, state}
						if _, known := p.ends[inner]; !known {
							p.ends[inner] = nil
							passes, changed = append(passes, inner), true
						}
						next = append(next, p.ends[inner]...)
					}
					states = distinctStates(next)
				}
				for _, state := range states {
					if !slices.Contains(p.ends[pass], state) {
						p.ends[pass], changed = append(p.ends[pass], state), true
					}
				}
			}
		}
	}
}

func distinctStates(states []replaceState) []replaceState {
	slices.SortFunc(states, func(a, b replaceState) int { return cmp.Or(a.held-b.held, a.left-b.left) })
	return slices.Compact(states)
}

// span is the rule that holds the replaced texts of one reading that ends in one state.
func (p *textReplacer) span(pass replacePass, to replaceState) int {
	key := replaceSpan{pass, to}
	if rule, ok := p.spans[key]; ok {
		return rule
	}
	rule := p.reader.rule()
	p.spans[key] = rule
	var choices [][]TextPart
	for _, choice := range p.reader.rules[pass.rule-1] {
		ways := map[replaceState][][]TextPart{pass.from: {nil}}
		for _, part := range choice {
			next := map[replaceState][][]TextPart{}
			for _, state := range distinctStates(slicesOfKeys(ways)) {
				before := ways[state][0]
				if len(ways[state]) > 1 {
					joined := p.reader.rule()
					p.reader.rules[joined-1] = ways[state]
					before = refer(joined)
				}
				if part.Rule == 0 {
					parts, end := p.text(part.Text, state)
					next[end] = append(next[end], addParts(before, parts))
					continue
				}
				inner := replacePass{part.Rule, state}
				for _, end := range p.ends[inner] {
					next[end] = append(next[end], addParts(before, refer(p.span(inner, end))))
				}
			}
			ways = next
		}
		choices = append(choices, ways[to]...)
	}
	p.reader.rules[rule-1] = choices
	return rule
}

func slicesOfKeys(ways map[replaceState][][]TextPart) []replaceState {
	states := make([]replaceState, 0, len(ways))
	for state := range ways {
		states = append(states, state)
	}
	return states
}

func addParts(parts, more []TextPart) []TextPart {
	parts = slices.Clone(parts)
	for _, part := range more {
		if part.Rule == 0 {
			parts = addText(parts, part.Text)
		} else {
			parts = append(parts, part)
		}
	}
	return parts
}

// held is what the text so far ends with, where the old text goes no further.
func (p *textReplacer) held(held int) []TextPart {
	if held > len(p.copied.old) {
		return p.copied.put
	}
	return addText(nil, p.copied.old[:held])
}

// text replaces in one constant part. What it holds of the old text at the end goes to the next part.
func (p *textReplacer) text(text string, at replaceState) ([]TextPart, replaceState) {
	old, more := p.copied.old, p.copied.more
	var parts []TextPart
	var kept []byte
	put := func() {
		parts, kept = addParts(addText(parts, string(kept)), p.copied.put), nil
		at.held = 0
		if at.left > 0 {
			at.left--
		}
	}
	for index := range len(text) {
		if at.left == 0 {
			kept = append(kept, text[index:]...)
			break
		}
		char := text[index]
		if more != nil && at.held >= len(old) && (char == TextNumber[0] && more('0') || more(char)) {
			at.held = len(old) + 1
			continue
		}
		if at.held > len(old) {
			if char == TextQuoted[0] {
				p.reader.unknown["text that this check cannot read can be part of a text that is replaced"] = true
			}
			put()
		}
		if strings.IndexByte(TextNumber+TextQuoted+TextStatement+TextCatalogName, char) >= 0 {
			p.unread(char, at.held)
			kept = append(append(kept, old[:at.held]...), char)
			at.held = 0
			continue
		}
		for at.held > 0 && (at.held == len(old) || old[at.held] != char) {
			border := p.borders[at.held]
			kept = append(kept, old[:at.held-border]...)
			at.held = border
		}
		if old[at.held] == char {
			at.held++
		} else {
			kept = append(kept, char)
		}
		if at.held == len(old) && more == nil {
			put()
		}
	}
	return addText(parts, string(kept)), at
}

// pairsQuotes reports a text whose quotes all stand in pairs. Inside quoted text such a pair is one
// quote of the value, and does not end it.
func (p *textReplacer) pairsQuotes(parts []TextPart, seen map[int]bool) bool {
	for _, part := range parts {
		if part.Rule == 0 {
			if strings.Contains(strings.ReplaceAll(part.Text, "''", ""), "'") {
				return false
			}
			continue
		}
		if seen[part.Rule] {
			continue
		}
		seen[part.Rule] = true
		for _, choice := range p.reader.rules[part.Rule-1] {
			if !p.pairsQuotes(choice, seen) {
				return false
			}
		}
	}
	return true
}

// unread refuses a replacement that text which is not known can take part in. Quoted text that is not
// known stays inside its quotes unless the replacement writes one.
func (p *textReplacer) unread(char byte, held int) {
	old, unknown := p.copied.old, p.reader.unknown
	switch string(char) {
	case TextStatement:
		unknown["text is replaced in a statement that this check reads elsewhere"] = true
	case TextCatalogName:
		unknown["text is replaced in a name that this check does not know"] = true
	case TextQuoted:
		doubled := old == "'" && len(p.copied.put) == 1 && p.copied.put[0].Text == "''"
		if !p.pairsQuotes(p.copied.put, map[int]bool{}) && !doubled || old != "'" && strings.Contains(old, "'") || p.copied.more != nil && held == len(old) {
			unknown["a quote is written into text that this check cannot read"] = true
		}
	case TextNumber:
		for ; ; held = p.borders[held] {
			if held < len(old) && strings.IndexByte("-0123456789", old[held]) >= 0 {
				unknown["a computed number can be part of a text that is replaced"] = true
			}
			if held == 0 {
				return
			}
		}
	}
}

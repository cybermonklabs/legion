package contractstore

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
)

type sqlKind uint8

const (
	sqlWord sqlKind = iota
	sqlName
	sqlLiteral
	sqlNumber
	sqlMark
	sqlOpen
	sqlClose
	sqlRule
	sqlEnd
	sqlStatement
)

type sqlItem struct {
	kind  sqlKind
	texts []string
	rule  int
	exact bool
	meets bool
}

type sqlRuleFacts struct {
	empty, startsName, endsName, quoteSafe, named bool
	startsParameter, breaksLine, endsComment      bool
	first                                         string
	names                                         []string
}

const joiningMarks = "-*:'"

type composedSQL struct {
	rules    contractsource.Composition
	facts    []sqlRuleFacts
	choices  [][][]*sqlItem
	balanced []bool
	readings []sqlReading
	broken   []error
	err      error
}

type sqlReading struct{ started, done, repeats bool }

const composedNameLimit = 1024

const composedCutLimit = 512

func isNoText(char rune) bool {
	return char == unknownText || char == wholeStatement || char == catalogName
}

func nameChar(char rune) bool {
	return char == '_' || char == '$' || char == 1 || char >= 0x80 || char >= '0' && char <= '9' || char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z'
}

func lexComposed(rules contractsource.Composition) (*composedSQL, error) {
	sql := &composedSQL{rules: rules, facts: make([]sqlRuleFacts, len(rules)), choices: make([][][]*sqlItem, len(rules)), readings: make([]sqlReading, len(rules)), broken: make([]error, len(rules))}
	sql.judge()
	if err := sql.read(1); err != nil {
		return nil, err
	}
	sql.balance()
	return sql, nil
}

func (sql *composedSQL) read(rule int) error {
	reading := &sql.readings[rule-1]
	if reading.started {
		reading.repeats = reading.repeats || !reading.done
		return sql.broken[rule-1]
	}
	reading.started = true
	pending := slices.Clone(sql.rules[rule-1])
	for count := len(pending); len(pending) != 0 && sql.broken[rule-1] == nil; {
		choice := pending[0]
		pending = pending[1:]
		items, cut, err := sql.lex(choice, rule == 1)
		if sql.err != nil {
			return sql.err
		}
		if err == nil {
			sql.choices[rule-1] = append(sql.choices[rule-1], items)
			continue
		}
		if cut < 0 {
			sql.broken[rule-1] = err
			break
		}
		variants := sql.rules[choice[cut].Rule-1]
		if count += len(variants); count > composedCutLimit {
			sql.broken[rule-1] = err
		}
		for _, variant := range variants {
			pending = append(pending, spliced(choice, cut, variant))
		}
	}
	reading.done = true
	if reading.repeats {
		sql.err = sql.broken[rule-1]
	}
	return sql.broken[rule-1]
}

func spliced(choice []contractsource.TextPart, at int, variant []contractsource.TextPart) []contractsource.TextPart {
	var parts []contractsource.TextPart
	for _, part := range slices.Concat(choice[:at], variant, choice[at+1:]) {
		if last := len(parts) - 1; last >= 0 && part.Rule == 0 && parts[last].Rule == 0 {
			parts[last].Text += part.Text
			continue
		}
		parts = append(parts, part)
	}
	return parts
}

func (sql *composedSQL) balance() {
	sql.balanced = slices.Repeat([]bool{true}, len(sql.rules))
	for changed := true; changed; {
		changed = false
		for rule, choices := range sql.choices {
			if sql.balanced[rule] && slices.ContainsFunc(choices, func(items []*sqlItem) bool { return !sql.closes(items) }) {
				sql.balanced[rule], changed = false, true
			}
		}
	}
}

func (sql *composedSQL) closes(items []*sqlItem) bool {
	depth := 0
	for _, item := range items {
		switch item.kind {
		case sqlOpen:
			depth++
		case sqlClose:
			if depth--; depth < 0 {
				return false
			}
		case sqlRule:
			if !sql.balanced[item.rule-1] {
				return false
			}
		}
	}
	return depth == 0
}

func (sql *composedSQL) judge() {
	for index := range sql.facts {
		sql.facts[index].quoteSafe = true
	}
	for changed := true; changed; {
		changed = false
		for index, choices := range sql.rules {
			facts := sql.facts[index]
			for _, choice := range choices {
				empty, starts, ends := true, false, false
				for at, part := range choice {
					if part.Rule != 0 {
						other := sql.facts[part.Rule-1]
						starts = starts || empty && other.startsName
						if empty {
							facts.first = joinMarks(facts.first, other.first)
							facts.startsParameter = facts.startsParameter || other.startsParameter
						}
						ends = other.endsName || ends && other.empty
						empty = empty && other.empty
						facts.quoteSafe = facts.quoteSafe && other.quoteSafe
						facts.breaksLine = facts.breaksLine || other.breaksLine
						facts.endsComment = facts.endsComment || other.endsComment
						continue
					}
					text := []rune(part.Text)
					if empty && startsParameter(choice[at:]) {
						facts.startsParameter = true
					} else {
						starts = starts || empty && nameChar(text[0])
					}
					if empty && strings.ContainsRune(joiningMarks, text[0]) {
						facts.first = joinMarks(facts.first, string(text[0]))
					}
					ends = nameChar(text[len(text)-1])
					empty = false
					facts.breaksLine = facts.breaksLine || strings.ContainsAny(part.Text, "\r\n"+noText)
					facts.endsComment = facts.endsComment || strings.ContainsAny(part.Text, "*/"+noText)
					facts.quoteSafe = facts.quoteSafe && staysQuoted(part.Text)
				}
				facts.empty = facts.empty || empty
				facts.startsName = facts.startsName || starts
				facts.endsName = facts.endsName || ends
			}
			if old := sql.facts[index]; old.empty != facts.empty || old.startsName != facts.startsName || old.endsName != facts.endsName || old.first != facts.first ||
				old.startsParameter != facts.startsParameter || old.breaksLine != facts.breaksLine || old.endsComment != facts.endsComment || old.quoteSafe != facts.quoteSafe {
				sql.facts[index], changed = facts, true
			}
		}
	}
	read := make([]bool, len(sql.rules))
	for changed := true; changed; {
		changed = false
		for index := range sql.rules {
			if !read[index] && sql.names(index, read) {
				read[index], changed = true, true
			}
		}
	}
}

var betweenTexts = regexp.MustCompile(`^\s*(?:(?:,|\)\s*,\s*\()\s*)*$`)

func staysQuoted(text string) bool {
	outside := strings.Split(strings.ReplaceAll(text, "''", ""), "'")
	for index := 1; index < len(outside); index += 2 {
		if !betweenTexts.MatchString(outside[index]) {
			return false
		}
	}
	return len(outside)%2 == 1 && !strings.ContainsRune(text, wholeStatement) && !strings.ContainsRune(text, catalogName)
}

func startsParameter(parts []contractsource.TextPart) bool {
	text := []rune(parts[0].Text)
	if len(text) == 0 || text[0] != '$' {
		return false
	}
	if len(text) == 1 {
		return len(parts) > 1 && parts[1].Rule != 0
	}
	return digit(text[1])
}

func digit(char rune) bool { return char == 1 || char >= '0' && char <= '9' }

func joinMarks(marks, more string) string {
	for _, mark := range more {
		if !strings.ContainsRune(marks, mark) {
			marks += string(mark)
		}
	}
	return marks
}

func (sql *composedSQL) names(rule int, read []bool) bool {
	var names []string
	ready := true
	for _, choice := range sql.rules[rule] {
		for _, part := range choice {
			switch {
			case part.Rule == 0 && strings.ContainsFunc(part.Text, func(char rune) bool { return !nameChar(char) && char != catalogName }):
				return true
			case part.Rule != 0 && !read[part.Rule-1]:
				ready = false
			case part.Rule != 0 && !sql.facts[part.Rule-1].named:
				return true
			}
		}
	}
	if !ready {
		return false
	}
	for _, choice := range sql.rules[rule] {
		texts := []string{""}
		for _, part := range choice {
			more := []string{part.Text}
			if part.Rule != 0 {
				more = sql.facts[part.Rule-1].names
			}
			if len(texts)*len(more) > composedNameLimit {
				return true
			}
			texts = joinTexts(texts, more)
		}
		names = append(names, texts...)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	if len(names) != 0 && len(names) <= composedNameLimit {
		sql.facts[rule].names, sql.facts[rule].named = names, true
	}
	return true
}

func joinTexts(left, right []string) []string {
	joined := make([]string, 0, len(left)*len(right))
	for _, a := range left {
		for _, b := range right {
			joined = append(joined, a+b)
		}
	}
	return joined
}

type sqlLexer struct {
	sql   *composedSQL
	parts []contractsource.TextPart
	part  int
	text  []rune
	items []*sqlItem
	word  []string
	root  bool
	cut   bool
}

func (sql *composedSQL) lex(parts []contractsource.TextPart, root bool) ([]*sqlItem, int, error) {
	l := &sqlLexer{sql: sql, parts: parts, root: root}
	if err := l.run(); err != nil && l.cut {
		return nil, l.part - 1, err
	} else if err != nil {
		return nil, -1, err
	}
	return l.items, -1, nil
}

func (l *sqlLexer) run() error {
	for l.part < len(l.parts) {
		part := l.parts[l.part]
		l.part++
		if part.Rule != 0 {
			if err := l.reference(part.Rule); err != nil {
				return err
			}
			continue
		}
		l.text = []rune(part.Text)
		last := string(l.text[max(0, len(l.text)-2):])
		if strings.HasSuffix(last, "-") && l.mayMeet('-') || strings.HasSuffix(last, "/") && l.mayMeet('*') || strings.HasSuffix(last, ":") && last != "::" && l.mayMeet(':') {
			return fmt.Errorf("composed SQL can join an operator to the text after it")
		}
		text := l.text
		for len(l.text) != 0 {
			at := len(text) - len(l.text)
			if err := l.next(); err != nil {
				return fmt.Errorf("%w at %q", err, string(text[at:min(len(text), at+48)]))
			}
		}
	}
	l.flush()
	return nil
}

func (l *sqlLexer) add(item *sqlItem) { l.items = append(l.items, item) }

func (l *sqlLexer) mayMeet(mark rune) bool {
	for _, part := range l.parts[l.part:] {
		if part.Rule == 0 {
			return []rune(part.Text)[0] == mark
		}
		facts := l.sql.facts[part.Rule-1]
		if strings.ContainsRune(facts.first, mark) || !facts.empty {
			return strings.ContainsRune(facts.first, mark)
		}
	}
	return !l.root
}

func (l *sqlLexer) flush() {
	if l.word == nil {
		return
	}
	item := &sqlItem{kind: sqlWord, meets: len(l.text) == 0}
	number := true
	for _, text := range l.word {
		item.texts = append(item.texts, strings.ToLower(text))
		number = number && text != "" && (text[0] == 1 || text[0] >= '0' && text[0] <= '9')
	}
	if number {
		item.kind = sqlNumber
	}
	l.word = nil
	l.add(item)
}

func (l *sqlLexer) startsName() bool {
	if len(l.text) != 0 {
		return nameChar(l.text[0])
	}
	for at, part := range l.parts[l.part:] {
		if part.Rule == 0 {
			return nameChar([]rune(part.Text)[0]) && !startsParameter(l.parts[l.part+at:])
		}
		if facts := l.sql.facts[part.Rule-1]; facts.startsName {
			return true
		} else if !facts.empty {
			return false
		}
	}
	return false
}

func (l *sqlLexer) reference(rule int) error {
	facts := l.sql.facts[rule-1]
	if facts.named {
		if l.word == nil {
			l.word = []string{""}
		}
		if len(l.word)*len(facts.names) > composedNameLimit {
			return unlexed("composed SQL builds more than %d spellings of one name", composedNameLimit)
		}
		l.word = joinTexts(l.word, facts.names)
		return nil
	}
	if len(l.word) == 1 && strings.EqualFold(l.word[0], "e") && strings.Contains(facts.first, "'") {
		return fmt.Errorf("composed SQL can escape the text after it")
	}
	follows := l.startsName()
	if l.word != nil && facts.startsName || facts.endsName && follows || l.word != nil && facts.empty && follows {
		l.cut = true
		return unlexed("composed SQL joins a name to text that this check cannot spell: %q beside %s", l.word, shown(l.sql.rules, rule))
	}
	if err := l.sql.read(rule); err != nil {
		l.cut = true
		return err
	}
	l.flush()
	l.add(&sqlItem{kind: sqlRule, rule: rule})
	return nil
}

func shown(rules contractsource.Composition, rule int) string {
	var texts []string
	for _, choice := range rules[rule-1] {
		text := ""
		for _, part := range choice {
			if part.Rule != 0 {
				text += "…"
			}
			text += part.Text
		}
		if words := []rune(strings.Join(strings.Fields(text), " ")); len(words) > 40 {
			text = string(words[:40]) + "…"
		}
		if texts = append(texts, strconv.Quote(text)); len(texts) == 4 {
			break
		}
	}
	return strings.Join(texts, " or ")
}

const unknownText = '\x02'

const wholeStatement = '\x03'

const catalogName = '\x04'

const noText = string(unknownText) + string(wholeStatement) + string(catalogName)

func (l *sqlLexer) next() error {
	char := l.text[0]
	if char == unknownText || char == catalogName {
		return fmt.Errorf("composed SQL holds text that this check cannot read outside a quoted text")
	}
	if char == wholeStatement {
		l.flush()
		l.add(&sqlItem{kind: sqlStatement})
		l.text = l.text[1:]
		return nil
	}
	following := rune(0)
	if len(l.text) > 1 {
		following = l.text[1]
	}
	switch {
	case char == '$' && l.word == nil && l.dollarQuoted():
		return nil
	case char == '$' && l.word == nil:
		return l.parameter(len(l.text) == len([]rune(l.parts[l.part-1].Text)))
	case nameChar(char):
		if l.word == nil {
			l.word = []string{""}
		}
		end := 1
		for end < len(l.text) && nameChar(l.text[end]) {
			end++
		}
		l.word = joinTexts(l.word, []string{string(l.text[:end])})
		l.text = l.text[end:]
		return nil
	case char == '\'':
		escaped := len(l.word) == 1 && strings.EqualFold(l.word[0], "e")
		if escaped {
			l.word = nil
		}
		l.flush()
		return l.literal(escaped)
	}
	if char == '&' && len(l.word) == 1 && strings.EqualFold(l.word[0], "u") {
		switch following {
		case '\'':
			l.word, l.text = nil, l.text[1:]
			err := l.literal(false)
			if err == nil {
				l.items[len(l.items)-1].exact = false
			}
			return err
		case '"':
			return fmt.Errorf("composed SQL escapes a character of a quoted name")
		}
	}
	l.flush()
	switch {
	case char == ' ' || char == '\t' || char == '\n' || char == '\r':
		l.text = l.text[1:]
	case char == '"':
		return l.quoted()
	case char == '-' && following == '-':
		return l.lineComment()
	case char == '/' && following == '*':
		return l.blockComment()
	case char == '(':
		l.add(&sqlItem{kind: sqlOpen})
		l.text = l.text[1:]
	case char == ')':
		l.add(&sqlItem{kind: sqlClose})
		l.text = l.text[1:]
	case char == ':' && following == ':':
		l.add(&sqlItem{kind: sqlMark, texts: []string{"::"}})
		l.text = l.text[2:]
	default:
		l.add(&sqlItem{kind: sqlMark, texts: []string{string(char)}})
		l.text = l.text[1:]
	}
	return nil
}

func (l *sqlLexer) lineComment() error {
	for {
		end := slices.IndexFunc(l.text, func(char rune) bool { return char == '\n' || char == '\r' })
		if unknown := slices.IndexFunc(l.text, isNoText); unknown >= 0 && (end < 0 || unknown < end) {
			return fmt.Errorf("composed SQL can leave a comment inside text that this check cannot read")
		}
		if end >= 0 {
			l.text = l.text[end:]
			return nil
		}
		l.text = nil
		if l.part == len(l.parts) && l.root {
			return nil
		}
		if l.part == len(l.parts) || l.parts[l.part].Rule != 0 && l.sql.facts[l.parts[l.part].Rule-1].breaksLine {
			return unlexed("composed SQL leaves a comment open")
		}
		l.text = []rune(l.parts[l.part].Text)
		l.part++
	}
}

func (l *sqlLexer) blockComment() error {
	l.text = l.text[2:]
	for {
		text := string(l.text)
		end := strings.Index(text, "*/")
		if unknown := strings.IndexAny(text, noText); unknown >= 0 && (end < 0 || unknown < end) {
			return fmt.Errorf("composed SQL can leave a comment inside text that this check cannot read")
		}
		if nested := strings.Index(text, "/*"); nested >= 0 && (end < 0 || nested < end) || end < 0 && strings.HasSuffix(text, "*") {
			return unlexed("composed SQL nests or cuts a comment")
		}
		if end >= 0 {
			l.text = []rune(text[end+2:])
			return nil
		}
		if l.part == len(l.parts) || l.parts[l.part].Rule != 0 && l.sql.facts[l.parts[l.part].Rule-1].endsComment {
			return unlexed("composed SQL leaves a comment open")
		}
		l.text = []rune(l.parts[l.part].Text)
		l.part++
	}
}

var dollarTag = regexp.MustCompile(`^\$(?:[A-Za-z_][A-Za-z0-9_]*)?\$`)

func (l *sqlLexer) dollarQuoted() bool {
	text := string(l.text)
	tag := dollarTag.FindString(text)
	inside, after, closed := strings.Cut(text[len(tag):], tag)
	if tag == "" || !closed || strings.ContainsAny(inside, noText) {
		return false
	}
	l.add(&sqlItem{kind: sqlLiteral, texts: []string{inside}, exact: true})
	l.text = []rune(after)
	return true
}

func (l *sqlLexer) parameter(meets bool) error {
	l.text = l.text[1:]
	digits := 0
	for digits < len(l.text) && digit(l.text[digits]) {
		digits++
	}
	l.text = l.text[digits:]
	if digits == 0 {
		if len(l.text) != 0 || l.part == len(l.parts) || l.parts[l.part].Rule == 0 {
			return unlexed("composed SQL holds a dollar-quoted text")
		}
		facts := l.sql.facts[l.parts[l.part].Rule-1]
		if !facts.named || slices.ContainsFunc(facts.names, func(name string) bool { return strings.Trim(name, "\x010123456789") != "" || name == "" }) {
			return fmt.Errorf("composed SQL holds a parameter that is no number")
		}
		l.part++
	}
	if l.startsName() {
		return fmt.Errorf("composed SQL joins a parameter to a name")
	}
	l.add(&sqlItem{kind: sqlNumber, meets: meets})
	return nil
}

func (l *sqlLexer) literal(escaped bool) error {
	l.text = l.text[1:]
	var text strings.Builder
	exact := true
	for {
		for len(l.text) != 0 {
			char := l.text[0]
			l.text = l.text[1:]
			switch {
			case char == wholeStatement:
				return fmt.Errorf("composed SQL quotes a whole statement")
			case char == catalogName:
				return fmt.Errorf("composed SQL puts a name that can hold a quote in a quoted text")
			case char == unknownText && escaped:
				return fmt.Errorf("composed SQL escapes text that this check cannot read")
			case char == unknownText:
				exact = false
			case char == '\\' && escaped && len(l.text) != 0:
				l.text, exact = l.text[1:], false
			case char == '\'' && len(l.text) != 0 && l.text[0] == '\'':
				text.WriteByte('\'')
				l.text = l.text[1:]
			case char == '\'':
				l.add(&sqlItem{kind: sqlLiteral, texts: []string{text.String()}, exact: exact})
				return nil
			default:
				text.WriteRune(char)
			}
		}
		if l.part == len(l.parts) {
			return unlexed("composed SQL opens a quote that another text closes")
		}
		part := l.parts[l.part]
		l.part++
		if part.Rule != 0 {
			if escaped || !l.sql.facts[part.Rule-1].quoteSafe {
				l.cut = !escaped
				return unlexed("composed SQL puts text with an unescaped quote in a quoted text")
			}
			exact = false
		}
		l.text = []rune(part.Text)
	}
}

func (l *sqlLexer) quoted() error {
	l.text = l.text[1:]
	names := []string{""}
	for {
		if end := slices.Index(l.text, '"'); end >= 0 {
			names = joinTexts(names, []string{string(l.text[:end])})
			if strings.ContainsAny(strings.Join(names, ""), `\`+string(unknownText)+string(wholeStatement)) {
				return fmt.Errorf("composed SQL escapes a character of a quoted name")
			}
			l.text = l.text[end+1:]
			l.add(&sqlItem{kind: sqlName, texts: names})
			return nil
		}
		names = joinTexts(names, []string{string(l.text)})
		if l.part == len(l.parts) {
			return unlexed("composed SQL opens a quoted name that another text closes")
		}
		part := l.parts[l.part]
		l.part++
		l.text = []rune(part.Text)
		if part.Rule != 0 {
			facts := l.sql.facts[part.Rule-1]
			if !facts.named || len(names)*len(facts.names) > composedNameLimit {
				return fmt.Errorf("composed SQL quotes a name that this check cannot spell")
			}
			names = joinTexts(names, facts.names)
		}
	}
}

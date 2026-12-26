package contractstore

import (
	"go/scanner"
	"go/token"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// sourceToken is a word, a mark or a string of a program. A string points at its text.
type sourceToken struct {
	value  string
	text   int
	line   int
	string bool
	// inner counts the tokens before a string that are the expressions inside it.
	inner int
}

// afterInner skips the expressions inside a string that starts at a place.
func afterInner(tokens []sourceToken, start int) int {
	for index := start; index < len(tokens); index++ {
		if tokens[index].string && tokens[index].inner >= index-start {
			return index
		}
		if tokens[index].value == ";" {
			break
		}
	}
	return start
}

// leadingString is the place of the string that an expression starts with, or -1.
func leadingString(tokens []sourceToken) int {
	for index, part := range tokens {
		if part.string && !slices.ContainsFunc(tokens[:max(index-part.inner, 0)], func(before sourceToken) bool { return before.string || before.value != "\n" }) {
			return index
		}
	}
	return -1
}

var writtenGap = regexp.MustCompile(`^(?:\$\{[^}]*\}|\$[A-Za-z_][A-Za-z0-9_]*|\$[0-9@*]|\{\{[^}]*\}\}|%(?:\[[0-9]+\])?[svqIL]|%\([a-z_]+\)s)`)

var sqlFormat = regexp.MustCompile(`%(?:[0-9]+\$)?[IsL]`)

// openFormats reads each name and value that SQL's own format function puts into a text as a gap.
func (t *sourceText) openFormats() {
	from := strings.Index(t.text, "format(")
	if from < 0 {
		return
	}
	var written strings.Builder
	last, passed := 0, 0
	var holes []sourceHole
	for _, match := range sqlFormat.FindAllStringIndex(t.text[from:], -1) {
		start := from + match[0]
		between := strings.Count(t.text[last:start], string(hole))
		holes = append(append(holes, t.holes[passed:passed+between]...), sourceHole{name: t.text[from+match[1]-1 : from+match[1]]})
		passed += between
		written.WriteString(t.text[last:start])
		written.WriteByte(hole)
		last = from + match[1]
	}
	if last != 0 {
		t.text, t.holes = written.String()+t.text[last:], append(holes, t.holes[passed:]...)
	}
}

// goGap adds the verbs of a format of Go.
var goGap = regexp.MustCompile(writtenGap.String() + `|^%(?:\[[0-9]+\])?[-+# 0-9.]*[svqdxXtTcgfe]`)

var formatMark = regexp.MustCompile(`^%(\[[0-9]+\])?[svqrdIL]|^%\([a-z_]+\)[sd]`)

// plainText marks the gaps in a text that is not read as a program.
func plainText(text string, line int) sourceText { return gapText(text, line, writtenGap) }

func gapText(text string, line int, gap *regexp.Regexp) sourceText {
	result := sourceText{line: line}
	var written strings.Builder
	last := 0
	for at := 0; at < len(text); at++ {
		next := strings.IndexAny(text[at:], "$%{")
		if next < 0 {
			break
		}
		at += next
		mark := gap.FindString(text[at:min(at+256, len(text))])
		if mark == "" {
			continue
		}
		written.WriteString(text[last:at])
		written.WriteByte(hole)
		result.holes = append(result.holes, sourceHole{name: strings.Trim(mark, "${}% ")})
		last = at + len(mark)
		at = last - 1
	}
	if last == 0 {
		result.text = text
		return result
	}
	written.WriteString(text[last:])
	result.text = written.String()
	return result
}

// messages are the functions whose first argument is a message.
var messages = map[string]bool{"fmt.Errorf": true, "errors.New": true}

// goTexts reads the words and the strings of a Go file.
func goTexts(text string) ([]sourceText, []sourceToken) {
	set := token.NewFileSet()
	file := set.AddFile("", set.Base(), len(text))
	var lexer scanner.Scanner
	lexer.Init(file, []byte(text), nil, 0)
	var texts []sourceText
	var tokens []sourceToken
	for {
		position, kind, literal := lexer.Scan()
		if kind == token.EOF {
			return joinSums(tokens, texts), tokens
		}
		part := sourceToken{value: literal, line: set.Position(position).Line}
		if kind == token.STRING {
			said := len(tokens) > 3 && tokens[len(tokens)-1].value == "(" && tokens[len(tokens)-3].value == "." && messages[tokens[len(tokens)-4].value+"."+tokens[len(tokens)-2].value]
			value, err := strconv.Unquote(literal)
			if err != nil {
				value = literal
			}
			texts = append(texts, gapText(value, part.line, goGap))
			texts[len(texts)-1].part = said
			part.value, part.string, part.text = value, true, len(texts)-1
		} else if literal == "" {
			part.value = kind.String()
		} else if kind == token.SEMICOLON {
			part.value = ";"
		}
		tokens = append(tokens, part)
	}
}

// joinSums gives the first string of a sum the whole text of the sum, and marks the others as parts.
func joinSums(tokens []sourceToken, texts []sourceText) []sourceText {
	for index := range tokens {
		if !tokens[index].string {
			continue
		}
		joined := &texts[tokens[index].text]
		if index > 0 && !tokens[index-1].string && tokens[index-1].value == "+" {
			start, held := sumStart(tokens, index-1)
			if held {
				joined.part = true
				continue
			}
			joined.text = string(hole) + joined.text
			joined.holes = append([]sourceHole{{name: written(tokens[start : index-1])}}, joined.holes...)
		}
		for at := index + 1; at < len(tokens) && tokens[at].value == "+" && !tokens[at].string; {
			end := operandEnd(tokens, at+1)
			if end == at+2 && tokens[at+1].string {
				other := texts[tokens[at+1].text]
				joined.text, joined.holes = joined.text+other.text, append(joined.holes, other.holes...)
			} else {
				joined.text += string(hole)
				joined.holes = append(joined.holes, sourceHole{name: written(tokens[at+1 : end])})
			}
			at = end
		}
	}
	return texts
}

// sumStart finds where the sum before a place starts, and says whether it holds a string.
func sumStart(tokens []sourceToken, end int) (int, bool) {
	depth := 0
	for index := end - 1; index >= 0; index-- {
		if tokens[index].string {
			if depth == 0 {
				return index, true
			}
			continue
		}
		switch tokens[index].value {
		case ")", "]", "}":
			depth++
		case "(", "[", "{":
			if depth == 0 {
				return index + 1, false
			}
			depth--
		case ",", ";", "\n", "=", ":=", "+=", "?", ":", "%", "return", "=>":
			if depth == 0 {
				return index + 1, false
			}
		}
	}
	return 0, false
}

// operandEnd finds the end of one operand, at a mark that no bracket holds.
func operandEnd(tokens []sourceToken, start int) int {
	depth := 0
	for index := afterInner(tokens, start); index < len(tokens); index++ {
		if tokens[index].string {
			continue
		}
		switch tokens[index].value {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			if depth == 0 {
				return index
			}
			depth--
		case "+", ",", ";", "\n", "?", ":", "%", "=":
			if depth == 0 {
				return index
			}
		}
	}
	return len(tokens)
}

// written spells tokens as a program again.
func written(tokens []sourceToken) string {
	var text strings.Builder
	for _, part := range tokens {
		if part.string {
			text.WriteString(strconv.Quote(part.value))
		} else {
			text.WriteString(part.value)
		}
		text.WriteByte(' ')
	}
	return strings.TrimSpace(text.String())
}

type textLexer struct {
	text        string
	at, line    int
	python      bool
	tokens      []sourceToken
	texts       []sourceText
	broken      bool
	parentheses int
	// held is the string that the next one joins in Python, where joined tokens are read.
	held, joined int
}

// programTexts reads the words and the strings of a Python or a JavaScript file.
func programTexts(text string, line int, python bool) *textLexer {
	lexer := &textLexer{text: text, line: line, python: python}
	lexer.read(func() bool { return lexer.at >= len(lexer.text) })
	lexer.texts = joinSums(lexer.tokens, lexer.texts)
	return lexer
}

func (l *textLexer) add(value string) {
	l.tokens = append(l.tokens, sourceToken{value: value, line: l.line})
}

func (l *textLexer) has(prefix string) bool { return strings.HasPrefix(l.text[l.at:], prefix) }

func (l *textLexer) skip(count int) {
	for range count {
		if l.at < len(l.text) {
			if l.text[l.at] == '\n' {
				l.line++
			}
			l.at++
		}
	}
}

func (l *textLexer) skipTo(end string) {
	for l.at < len(l.text) && !l.has(end) {
		l.skip(1)
	}
}

func nameByte(char byte) bool {
	return char == '_' || char == '$' || char >= '0' && char <= '9' || char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= 0x80
}

func (l *textLexer) read(done func() bool) {
	for l.at < len(l.text) && !done() {
		char := l.text[l.at]
		switch {
		case char == '\n':
			if l.python && l.parentheses == 0 {
				l.add("\n")
			}
			l.skip(1)
		case char == ' ' || char == '\t' || char == '\r':
			l.skip(1)
		case l.python && char == '#', !l.python && l.has("//"):
			l.skipTo("\n")
		case !l.python && l.has("/*"):
			l.skipTo("*/")
			l.skip(2)
		case char == '"' || char == '\'':
			l.quoted("")
		case !l.python && char == '`':
			l.template()
		case !l.python && char == '/' && l.startsExpression():
			l.expression()
		case nameByte(char):
			start := l.at
			for l.at < len(l.text) && (nameByte(l.text[l.at]) || l.text[l.at] == '.' && l.at+1 < len(l.text) && nameByte(l.text[l.at+1])) {
				l.at++
			}
			word := l.text[start:l.at]
			if l.python && l.at < len(l.text) && (l.text[l.at] == '"' || l.text[l.at] == '\'') && len(word) <= 2 && strings.Trim(strings.ToLower(word), "rbuf") == "" {
				l.quoted(strings.ToLower(word))
				continue
			}
			l.add(word)
		default:
			switch char {
			case '(', '[', '{':
				l.parentheses++
			case ')', ']', '}':
				l.parentheses--
			}
			l.add(string(char))
			l.skip(1)
		}
	}
}

func (l *textLexer) startsExpression() bool {
	if len(l.tokens) == 0 {
		return true
	}
	last := l.tokens[len(l.tokens)-1]
	if last.string {
		return false
	}
	switch last.value {
	case ")", "]", "}":
		return false
	case "return", "case", "typeof", "in", "of", "await":
		return true
	}
	return !nameByte(last.value[len(last.value)-1])
}

func (l *textLexer) expression() {
	class := false
	l.skip(1)
	for l.at < len(l.text) && l.text[l.at] != '\n' {
		switch l.text[l.at] {
		case '\\':
			l.skip(1)
		case '[':
			class = true
		case ']':
			class = false
		case '/':
			if !class {
				l.skip(1)
				l.add("/x/")
				return
			}
		}
		l.skip(1)
	}
	l.broken = true
}

func (l *textLexer) quoted(prefix string) {
	quote := l.text[l.at : l.at+1]
	if l.python && l.has(quote+quote+quote) {
		quote = quote + quote + quote
	}
	raw, formatted := strings.Contains(prefix, "r"), strings.Contains(prefix, "f")
	text, start := sourceText{line: l.line}, len(l.tokens)
	var written strings.Builder
	l.skip(len(quote))
	for l.at < len(l.text) && !l.has(quote) {
		if l.text[l.at] == '\n' && len(quote) == 1 {
			break
		}
		if l.text[l.at] == '\\' && l.at+1 < len(l.text) {
			if raw {
				written.WriteByte('\\')
				written.WriteByte(l.text[l.at+1])
			} else {
				written.WriteString(unescaped(l.text[l.at+1]))
			}
			l.skip(2)
			continue
		}
		if formatted && (l.has("{{") || l.has("}}")) {
			written.WriteByte(l.text[l.at])
			l.skip(2)
			continue
		}
		if formatted && l.text[l.at] == '{' {
			l.computed(&text, &written)
			continue
		}
		if l.text[l.at] == '%' && !formatted {
			if mark := formatMark.FindString(l.text[l.at:min(l.at+64, len(l.text))]); mark != "" {
				written.WriteByte(hole)
				text.holes = append(text.holes, sourceHole{name: "%"})
				l.skip(len(mark))
				continue
			}
		}
		written.WriteByte(l.text[l.at])
		l.skip(1)
	}
	if !l.has(quote) {
		l.broken = true
	}
	l.skip(len(quote))
	text.text = written.String()
	l.string(text, start)
}

func unescaped(char byte) string {
	switch char {
	case 'n':
		return "\n"
	case 't':
		return "\t"
	case '\n':
		return ""
	}
	return string(char)
}

func (l *textLexer) string(text sourceText, start int) {
	if l.python && start != 0 && start == l.joined {
		held := &l.texts[l.held]
		held.text, held.holes = held.text+text.text, append(held.holes, text.holes...)
		l.joined = len(l.tokens)
		return
	}
	l.texts = append(l.texts, text)
	l.held = len(l.texts) - 1
	l.tokens = append(l.tokens, sourceToken{value: text.text, text: len(l.texts) - 1, line: text.line, string: true, inner: len(l.tokens) - start})
	l.joined = len(l.tokens)
}

// computed reads the program inside a string, up to the brace that ends it.
func (l *textLexer) computed(text *sourceText, written *strings.Builder) {
	l.skip(1)
	inner := &textLexer{text: l.text, at: l.at, line: l.line, python: l.python, parentheses: 1}
	inner.read(func() bool { return inner.parentheses == 1 && inner.text[inner.at] == '}' })
	source := strings.TrimSpace(l.text[l.at:min(inner.at, len(l.text))])
	if l.python {
		if at := strings.LastIndexAny(source, "!:"); at > 0 && !strings.ContainsAny(source[at:], ")]'\"") {
			source = source[:at]
		}
	}
	l.at, l.line = inner.at, inner.line
	l.skip(1)
	written.WriteByte(hole)
	text.holes = append(text.holes, sourceHole{name: source})
	base := len(l.texts)
	l.texts = append(l.texts, inner.texts...)
	l.tokens = append(l.tokens, sourceToken{value: "\n", line: l.line})
	for _, part := range inner.tokens {
		if part.string {
			part.text += base
		}
		l.tokens = append(l.tokens, part)
	}
	l.tokens = append(l.tokens, sourceToken{value: "\n", line: l.line})
}

func (l *textLexer) template() {
	text, start := sourceText{line: l.line}, len(l.tokens)
	var written strings.Builder
	l.skip(1)
	for l.at < len(l.text) && l.text[l.at] != '`' {
		switch {
		case l.text[l.at] == '\\' && l.at+1 < len(l.text):
			written.WriteString(unescaped(l.text[l.at+1]))
			l.skip(2)
		case l.has("${"):
			l.skip(1)
			l.computed(&text, &written)
		default:
			written.WriteByte(l.text[l.at])
			l.skip(1)
		}
	}
	l.broken = l.broken || l.at >= len(l.text)
	l.skip(1)
	text.text = written.String()
	l.string(text, start)
}

func identifier(text string) bool {
	for index, char := range text {
		if char != '_' && !unicode.IsLetter(char) && (index == 0 || !unicode.IsDigit(char)) {
			return false
		}
	}
	return text != ""
}

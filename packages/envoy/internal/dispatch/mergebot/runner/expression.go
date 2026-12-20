package runner

import (
	"math"
	"strconv"
	"strings"
	"unicode"
)

// truth is a three-valued reading of an if: on one event: an expression whose value depends on
// anything but the event (a job's result, a step's output, a status function) reads unknown.
type truth int

const (
	truthUnknown truth = iota
	truthFalse
	truthTrue
)

// AdmitsEvent says ci.yaml's if: can hold on a run of event: it is false only where the
// expression is false whatever the run's other facts. github.event_name is the event, and the
// inputs context is empty, as GitHub leaves it off a workflow_dispatch; every other context, and
// every function, is unknown. An if: that cannot be read admits the event, so a job is never left
// out of the inventory by a reading error.
func AdmitsEvent(expr, event string) bool {
	return evaluate(expr, event) != truthFalse
}

func evaluate(expr, event string) truth {
	text := strings.TrimSpace(expr)
	if text == "" {
		return truthTrue
	}
	if strings.HasPrefix(text, "${{") && strings.HasSuffix(text, "}}") {
		text = strings.TrimSpace(text[3 : len(text)-2])
	}
	tokens, read := tokenize(text)
	if !read {
		return truthUnknown
	}
	p := &exprParser{tokens: tokens, event: event}
	v, ok := p.or()
	if !ok || p.pos != len(p.tokens) {
		return truthUnknown
	}
	return v.truth()
}

type valueKind int

const (
	kindUnknown valueKind = iota
	kindNull
	kindBool
	kindNumber
	kindString
)

// value is an operand's value. A value of unknown kind may still have a known truth (t): `a || b`
// with `a` unknown and `b` truthy is truthy whichever operand it yields.
type value struct {
	kind valueKind
	b    bool
	n    float64
	s    string
	t    truth
}

func (v value) truth() truth {
	switch v.kind {
	case kindUnknown:
		return v.t
	case kindNull:
		return truthFalse
	case kindBool:
		return boolTruth(v.b)
	case kindNumber:
		return boolTruth(v.n != 0 && !math.IsNaN(v.n))
	default:
		return boolTruth(v.s != "")
	}
}

func boolTruth(b bool) truth {
	if b {
		return truthTrue
	}
	return truthFalse
}

func truthValue(t truth) value {
	if t == truthUnknown {
		return value{}
	}
	return value{kind: kindBool, b: t == truthTrue}
}

// number is GitHub's coercion of a value to a number for a comparison of two types.
func (v value) number() float64 {
	switch v.kind {
	case kindNull:
		return 0
	case kindBool:
		if v.b {
			return 1
		}
		return 0
	case kindNumber:
		return v.n
	default:
		if strings.TrimSpace(v.s) == "" {
			return 0
		}
		n, err := strconv.ParseFloat(strings.TrimSpace(v.s), 64)
		if err != nil {
			return math.NaN()
		}
		return n
	}
}

func equal(a, b value) truth {
	if a.kind == kindUnknown || b.kind == kindUnknown {
		return truthUnknown
	}
	if a.kind == b.kind {
		switch a.kind {
		case kindNull:
			return truthTrue
		case kindBool:
			return boolTruth(a.b == b.b)
		case kindString:
			return boolTruth(strings.EqualFold(a.s, b.s))
		}
	}
	x, y := a.number(), b.number()
	return boolTruth(!math.IsNaN(x) && !math.IsNaN(y) && x == y)
}

type exprParser struct {
	tokens []string
	pos    int
	event  string
}

func (p *exprParser) peek() string {
	if p.pos < len(p.tokens) {
		return p.tokens[p.pos]
	}
	return ""
}

func (p *exprParser) or() (value, bool) {
	left, ok := p.and()
	for ok && p.peek() == "||" {
		p.pos++
		var right value
		if right, ok = p.and(); !ok {
			break
		}
		// GitHub's || yields its left operand when it is truthy, else its right one.
		switch left.truth() {
		case truthTrue:
		case truthFalse:
			left = right
		default:
			left = value{}
			if right.truth() == truthTrue {
				left.t = truthTrue
			}
		}
	}
	return left, ok
}

func (p *exprParser) and() (value, bool) {
	left, ok := p.comparison()
	for ok && p.peek() == "&&" {
		p.pos++
		var right value
		if right, ok = p.comparison(); !ok {
			break
		}
		// GitHub's && yields its left operand when it is falsy, else its right one.
		switch left.truth() {
		case truthFalse:
		case truthTrue:
			left = right
		default:
			left = value{}
			if right.truth() == truthFalse {
				left.t = truthFalse
			}
		}
	}
	return left, ok
}

func (p *exprParser) comparison() (value, bool) {
	left, ok := p.unary()
	for ok && (p.peek() == "==" || p.peek() == "!=") {
		op := p.tokens[p.pos]
		p.pos++
		var right value
		if right, ok = p.unary(); !ok {
			break
		}
		t := equal(left, right)
		if op == "!=" && t != truthUnknown {
			t = boolTruth(t == truthFalse)
		}
		left = truthValue(t)
	}
	return left, ok
}

func (p *exprParser) unary() (value, bool) {
	if p.peek() == "!" {
		p.pos++
		v, ok := p.unary()
		switch v.truth() {
		case truthTrue:
			return truthValue(truthFalse), ok
		case truthFalse:
			return truthValue(truthTrue), ok
		default:
			return value{}, ok
		}
	}
	return p.primary()
}

func (p *exprParser) primary() (value, bool) {
	tok := p.peek()
	if tok == "" {
		return value{}, false
	}
	p.pos++
	var v value
	switch {
	case tok == "(":
		inner, ok := p.or()
		if !ok || p.peek() != ")" {
			return value{}, false
		}
		p.pos++
		v = inner
	case strings.HasPrefix(tok, "'"):
		v = value{kind: kindString, s: strings.ReplaceAll(tok[1:len(tok)-1], "''", "'")}
	case tok == "true" || tok == "false":
		v = value{kind: kindBool, b: tok == "true"}
	case tok == "null":
		v = value{kind: kindNull}
	case unicode.IsDigit(rune(tok[0])):
		n, err := strconv.ParseFloat(tok, 64)
		if err != nil {
			return value{}, false
		}
		v = value{kind: kindNumber, n: n}
	case p.peek() == "(":
		// A function call: its arguments are read and its value is unknown.
		p.pos++
		for p.peek() != ")" {
			if _, ok := p.or(); !ok {
				return value{}, false
			}
			if p.peek() == "," {
				p.pos++
			}
		}
		p.pos++
	default:
		v = p.context(tok)
	}
	// An index into a value reads unknown.
	for p.peek() == "[" {
		p.pos++
		if _, ok := p.or(); !ok || p.peek() != "]" {
			return value{}, false
		}
		p.pos++
		v = value{}
	}
	return v, true
}

func (p *exprParser) context(name string) value {
	switch {
	case name == "github.event_name":
		return value{kind: kindString, s: p.event}
	case strings.HasPrefix(name, "inputs."):
		return value{kind: kindNull}
	default:
		return value{}
	}
}

// tokenize splits an expression into tokens; false where a string has no closing quote or a
// character no rule reads, so the whole expression reads unknown.
func tokenize(text string) ([]string, bool) {
	var tokens []string
	for i := 0; i < len(text); {
		c := text[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '\'':
			j := i + 1
			for j < len(text) {
				if text[j] == '\'' {
					if j+1 < len(text) && text[j+1] == '\'' {
						j += 2
						continue
					}
					break
				}
				j++
			}
			if j >= len(text) {
				return nil, false
			}
			tokens = append(tokens, text[i:j+1])
			i = j + 1
		case strings.HasPrefix(text[i:], "&&") || strings.HasPrefix(text[i:], "||") ||
			strings.HasPrefix(text[i:], "==") || strings.HasPrefix(text[i:], "!="):
			tokens = append(tokens, text[i:i+2])
			i += 2
		case strings.ContainsRune("!()[],", rune(c)):
			tokens = append(tokens, string(c))
			i++
		default:
			j := i
			for j < len(text) && !strings.ContainsRune(" \t\n\r'!()[],=&|", rune(text[j])) {
				j++
			}
			if j == i {
				return nil, false
			}
			tokens = append(tokens, text[i:j])
			i = j
		}
	}
	return tokens, true
}

package githubfake

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

func parseGraphQL(document string) ([]selection, error) {
	p := &graphQLParser{source: document}
	if err := p.advance(); err != nil {
		return nil, err
	}
	if p.token.kind == tokenName {
		if p.token.text != "query" {
			return nil, refusedAt(p.token.at, "an operation other than query")
		}
		if err := p.advance(); err != nil {
			return nil, err
		}
		if p.token.kind == tokenName {
			if err := p.advance(); err != nil {
				return nil, err
			}
		}
		if p.is("(") {
			if err := p.skipVariables(); err != nil {
				return nil, err
			}
		}
	}
	set, err := p.selectionSet()
	if err != nil {
		return nil, err
	}
	if p.token.kind != tokenEnd {
		return nil, refusedAt(p.token.at, "text after the operation")
	}
	return set, nil
}

type tokenKind int

const (
	tokenEnd tokenKind = iota
	tokenPunctuator
	tokenName
	tokenNumber
	tokenString
)

type graphQLToken struct {
	kind tokenKind
	text string
	at   int
}

// refusedAt is the refusal of a query for what stands at its byte at. It goes to the log, so what
// holds no text of the query.
func refusedAt(at int, what string) error { return fmt.Errorf("%s, at byte %d", what, at) }

type graphQLParser struct {
	source string
	at     int
	token  graphQLToken
}

func (p *graphQLParser) is(punctuator string) bool {
	return p.token.kind == tokenPunctuator && p.token.text == punctuator
}

func (p *graphQLParser) expect(punctuator string) error {
	if !p.is(punctuator) {
		return refusedAt(p.token.at, fmt.Sprintf("no %q where one belongs", punctuator))
	}
	return p.advance()
}

func (p *graphQLParser) name() (string, error) {
	if p.token.kind != tokenName {
		return "", refusedAt(p.token.at, "no name where one belongs")
	}
	name := p.token.text
	return name, p.advance()
}

func (p *graphQLParser) advance() error {
	for p.at < len(p.source) {
		switch p.source[p.at] {
		case ' ', '\t', '\n', '\r', ',':
			p.at++
		case '#':
			for p.at < len(p.source) && p.source[p.at] != '\n' {
				p.at++
			}
		default:
			return p.read()
		}
	}
	p.token = graphQLToken{kind: tokenEnd, at: p.at}
	return nil
}

func (p *graphQLParser) read() error {
	start, c := p.at, p.source[p.at]
	switch {
	case strings.HasPrefix(p.source[p.at:], "..."):
		p.at += 3
		p.token = graphQLToken{kind: tokenPunctuator, text: "...", at: start}
	case strings.IndexByte("!$():=@[]{}|&", c) >= 0:
		p.at++
		p.token = graphQLToken{kind: tokenPunctuator, text: string(c), at: start}
	case c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
		for p.at < len(p.source) && isNameByte(p.source[p.at]) {
			p.at++
		}
		p.token = graphQLToken{kind: tokenName, text: p.source[start:p.at], at: start}
	case c == '-' || c >= '0' && c <= '9':
		p.at++
		for p.at < len(p.source) && strings.IndexByte("0123456789.eE+-", p.source[p.at]) >= 0 {
			p.at++
		}
		p.token = graphQLToken{kind: tokenNumber, text: p.source[start:p.at], at: start}
	case c == '"':
		if strings.HasPrefix(p.source[p.at:], `"""`) {
			return refusedAt(start, "a block string")
		}
		p.at++
		for p.at < len(p.source) && p.source[p.at] != '"' {
			if p.source[p.at] == '\\' {
				p.at++
			}
			p.at++
		}
		if p.at >= len(p.source) {
			return refusedAt(start, "a string with no end")
		}
		p.at++
		p.token = graphQLToken{kind: tokenString, text: p.source[start:p.at], at: start}
	default:
		return refusedAt(start, "a character that begins no token")
	}
	return nil
}

func isNameByte(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func (p *graphQLParser) skipVariables() error {
	for depth := 0; ; {
		switch {
		case p.token.kind == tokenEnd:
			return refusedAt(p.token.at, "variable definitions with no end")
		case p.is("("):
			depth++
		case p.is(")"):
			depth--
		}
		if err := p.advance(); err != nil {
			return err
		}
		if depth == 0 {
			return nil
		}
	}
}

func (p *graphQLParser) selectionSet() ([]selection, error) {
	if err := p.expect("{"); err != nil {
		return nil, err
	}
	var set []selection
	for !p.is("}") {
		if p.token.kind == tokenEnd {
			return nil, refusedAt(p.token.at, "a selection set with no end")
		}
		s, err := p.selection()
		if err != nil {
			return nil, err
		}
		set = append(set, s)
	}
	if len(set) == 0 {
		return nil, refusedAt(p.token.at, "an empty selection set")
	}
	return set, p.advance()
}

func (p *graphQLParser) selection() (selection, error) {
	if p.is("...") {
		if err := p.advance(); err != nil {
			return selection{}, err
		}
		if p.token.kind != tokenName || p.token.text != "on" {
			return selection{}, refusedAt(p.token.at, "a fragment spread")
		}
		if err := p.advance(); err != nil {
			return selection{}, err
		}
		at := p.token.at
		on, err := p.name()
		if err != nil {
			return selection{}, err
		}
		children, err := p.selectionSet()
		return selection{on: on, at: at, children: children}, err
	}
	at := p.token.at
	first, err := p.name()
	if err != nil {
		return selection{}, err
	}
	s := selection{name: first, at: at, arguments: map[string]any{}}
	if p.is(":") {
		if err := p.advance(); err != nil {
			return selection{}, err
		}
		s.at = p.token.at
		if s.name, err = p.name(); err != nil {
			return selection{}, err
		}
		s.alias = first
	}
	if p.is("(") {
		if err := p.advance(); err != nil {
			return selection{}, err
		}
		for !p.is(")") {
			name, err := p.name()
			if err != nil {
				return selection{}, err
			}
			if err := p.expect(":"); err != nil {
				return selection{}, err
			}
			if s.arguments[name], err = p.value(); err != nil {
				return selection{}, err
			}
		}
		if err := p.advance(); err != nil {
			return selection{}, err
		}
	}
	if p.is("@") {
		return selection{}, refusedAt(p.token.at, "a directive")
	}
	if p.is("{") {
		if s.children, err = p.selectionSet(); err != nil {
			return selection{}, err
		}
	}
	return s, nil
}

func (p *graphQLParser) value() (any, error) {
	token := p.token
	switch {
	case p.is("$"):
		if err := p.advance(); err != nil {
			return nil, err
		}
		name, err := p.name()
		return variable(name), err
	case p.is("["):
		if err := p.advance(); err != nil {
			return nil, err
		}
		list := []any{}
		for !p.is("]") {
			if p.token.kind == tokenEnd {
				return nil, refusedAt(p.token.at, "a list with no end")
			}
			item, err := p.value()
			if err != nil {
				return nil, err
			}
			list = append(list, item)
		}
		return list, p.advance()
	case p.is("{"):
		if err := p.advance(); err != nil {
			return nil, err
		}
		fields := map[string]any{}
		for !p.is("}") {
			name, err := p.name()
			if err != nil {
				return nil, err
			}
			if err := p.expect(":"); err != nil {
				return nil, err
			}
			if fields[name], err = p.value(); err != nil {
				return nil, err
			}
		}
		return fields, p.advance()
	case token.kind == tokenString:
		var text string
		if err := json.Unmarshal([]byte(token.text), &text); err != nil {
			return nil, refusedAt(token.at, "a string that does not decode")
		}
		return text, p.advance()
	case token.kind == tokenNumber:
		number, err := strconv.ParseFloat(token.text, 64)
		if err != nil {
			return nil, refusedAt(token.at, "a number that does not decode")
		}
		return number, p.advance()
	case token.kind == tokenName:
		var value any = token.text
		switch token.text {
		case "true":
			value = true
		case "false":
			value = false
		case "null":
			value = nil
		}
		return value, p.advance()
	}
	return nil, refusedAt(token.at, "no value where one belongs")
}

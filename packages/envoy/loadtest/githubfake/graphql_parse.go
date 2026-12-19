package githubfake

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// parseGraphQL parses document, one query operation, into its selections: an anonymous query or
// one named, whose variable definitions it skips, since the request's variables give their values.
// It reads the GraphQL the server writes and refuses the rest of the language (a mutation, a
// subscription, a named fragment, a directive), which the fake does not answer.
func parseGraphQL(document string) ([]selection, error) {
	p := &graphQLParser{source: document}
	if err := p.advance(); err != nil {
		return nil, err
	}
	if p.token.kind == tokenName {
		if p.token.text != "query" {
			return nil, fmt.Errorf("the operation %q", p.token.text)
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
		return nil, fmt.Errorf("%q after the operation", p.token.text)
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
}

type graphQLParser struct {
	source string
	at     int
	token  graphQLToken
}

func (p *graphQLParser) is(punctuator string) bool {
	return p.token.kind == tokenPunctuator && p.token.text == punctuator
}

// expect reads punctuator, the token the document must hold here.
func (p *graphQLParser) expect(punctuator string) error {
	if !p.is(punctuator) {
		return fmt.Errorf("%q where %q belongs", p.token.text, punctuator)
	}
	return p.advance()
}

// name reads a name, the token the document must hold here.
func (p *graphQLParser) name() (string, error) {
	if p.token.kind != tokenName {
		return "", fmt.Errorf("%q where a name belongs", p.token.text)
	}
	name := p.token.text
	return name, p.advance()
}

// advance reads the next token, past white space, commas and comments, which GraphQL ignores.
func (p *graphQLParser) advance() error {
	for p.at < len(p.source) {
		switch c := p.source[p.at]; {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == ',':
			p.at++
		case c == '#':
			for p.at < len(p.source) && p.source[p.at] != '\n' {
				p.at++
			}
		default:
			return p.read()
		}
	}
	p.token = graphQLToken{kind: tokenEnd}
	return nil
}

func (p *graphQLParser) read() error {
	start, c := p.at, p.source[p.at]
	switch {
	case strings.HasPrefix(p.source[p.at:], "..."):
		p.at += 3
		p.token = graphQLToken{kind: tokenPunctuator, text: "..."}
	case strings.IndexByte("!$():=@[]{}|&", c) >= 0:
		p.at++
		p.token = graphQLToken{kind: tokenPunctuator, text: string(c)}
	case c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
		for p.at < len(p.source) && isNameByte(p.source[p.at]) {
			p.at++
		}
		p.token = graphQLToken{kind: tokenName, text: p.source[start:p.at]}
	case c == '-' || c >= '0' && c <= '9':
		p.at++
		for p.at < len(p.source) && strings.IndexByte("0123456789.eE+-", p.source[p.at]) >= 0 {
			p.at++
		}
		p.token = graphQLToken{kind: tokenNumber, text: p.source[start:p.at]}
	case c == '"':
		if strings.HasPrefix(p.source[p.at:], `"""`) {
			return errors.New("a block string")
		}
		p.at++
		for p.at < len(p.source) && p.source[p.at] != '"' {
			if p.source[p.at] == '\\' {
				p.at++
			}
			p.at++
		}
		if p.at >= len(p.source) {
			return errors.New("a string with no end")
		}
		p.at++
		p.token = graphQLToken{kind: tokenString, text: p.source[start:p.at]}
	default:
		return fmt.Errorf("the character %q", c)
	}
	return nil
}

func isNameByte(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// skipVariables reads past the operation's variable definitions, from its ( to its ).
func (p *graphQLParser) skipVariables() error {
	for depth := 0; ; {
		switch {
		case p.token.kind == tokenEnd:
			return errors.New("variable definitions with no end")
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
			return nil, errors.New("a selection set with no end")
		}
		s, err := p.selection()
		if err != nil {
			return nil, err
		}
		set = append(set, s)
	}
	if len(set) == 0 {
		return nil, errors.New("an empty selection set")
	}
	return set, p.advance()
}

func (p *graphQLParser) selection() (selection, error) {
	if p.is("...") {
		if err := p.advance(); err != nil {
			return selection{}, err
		}
		if p.token.kind != tokenName || p.token.text != "on" {
			return selection{}, fmt.Errorf("the fragment spread %q", p.token.text)
		}
		if err := p.advance(); err != nil {
			return selection{}, err
		}
		on, err := p.name()
		if err != nil {
			return selection{}, err
		}
		children, err := p.selectionSet()
		return selection{on: on, children: children}, err
	}
	first, err := p.name()
	if err != nil {
		return selection{}, err
	}
	s := selection{name: first, arguments: map[string]any{}}
	if p.is(":") {
		if err := p.advance(); err != nil {
			return selection{}, err
		}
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
		return selection{}, fmt.Errorf("a directive on the field %s", s.name)
	}
	if p.is("{") {
		if s.children, err = p.selectionSet(); err != nil {
			return selection{}, err
		}
	}
	return s, nil
}

// value reads an argument's value: a variable, a list, an input object, a string, a number, true,
// false, null or an enum's name, which it holds as a string.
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
				return nil, errors.New("a list with no end")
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
			return nil, fmt.Errorf("the string %s: %w", token.text, err)
		}
		return text, p.advance()
	case token.kind == tokenNumber:
		number, err := strconv.ParseFloat(token.text, 64)
		if err != nil {
			return nil, fmt.Errorf("the number %s", token.text)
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
	return nil, fmt.Errorf("%q where a value belongs", token.text)
}

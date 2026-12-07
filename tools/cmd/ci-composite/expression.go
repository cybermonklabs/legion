package main

import (
	"fmt"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"golang.org/x/text/cases"
)

// Expressions deliberately accept only the subset the install proofs use. Both
// operands are read even when && or || already determines the value: an unknown
// context or function must not be hidden by an otherwise false condition.
var expressionToken = regexp.MustCompile(`^\s*(?:('(?:[^']|'')*')|(==|!=|&&|\|\||!|\(|\)|,)|([A-Za-z_][A-Za-z0-9_-]*(?:\.[A-Za-z_][A-Za-z0-9_-]*)*))`)
var placeholder = regexp.MustCompile(`(?s)\$\{\{(.*?)\}\}`)
var statusFunction = regexp.MustCompile(`\b(success|failure|always|cancelled)\s*\(`)

type token struct{ kind, text string }
type expression struct {
	text    string
	items   []token
	at      int
	context *actionContext
	err     error
}

type actionContext struct {
	// action is the action.yml this run reads, which a refusal of what it holds names.
	action string
	inputs map[string]string
	steps  map[string]any
	env    map[string]string
	failed bool
}

func textOf(value any) string {
	if value == nil {
		return ""
	}
	if number, ok := value.(float64); ok {
		text := strconv.FormatFloat(number, 'g', -1, 64)
		if !strings.ContainsAny(text, ".eE") {
			text += ".0"
		}
		return text
	}
	return fmt.Sprint(value)
}

// YAML scalars outside an expression used Python's str conversion in the
// source runner; expression values and input defaults use textOf instead.
func sourceText(value any) string {
	switch value {
	case nil:
		return "None"
	case true:
		return "True"
	case false:
		return "False"
	default:
		return textOf(value)
	}
}

func truthy(value any) bool {
	if value == nil {
		return false
	}
	if b, ok := value.(bool); ok {
		return b
	}
	return value != ""
}

func evaluate(text string, context *actionContext) (any, error) {
	p := expression{text: text, context: context}
	for rest := text; strings.TrimSpace(rest) != ""; {
		match := expressionToken.FindStringSubmatch(rest)
		if match == nil {
			return nil, refuse("the expression %q holds %q, which this program does not read", text, rest)
		}
		kind, value := "name", match[3]
		if match[1] != "" {
			kind, value = "string", match[1]
		} else if match[2] != "" {
			kind, value = "op", match[2]
		}
		p.items = append(p.items, token{kind, value})
		rest = rest[len(match[0]):]
	}
	value := p.either()
	if p.err == nil && p.at != len(p.items) {
		p.err = refuse("the expression %q goes on past what this program reads of it", text)
	}
	return value, p.err
}

func (p *expression) peek() token {
	if p.at < len(p.items) {
		return p.items[p.at]
	}
	return token{}
}

func (p *expression) take(want string) token {
	t := p.peek()
	if want != "" && t.text != want && p.err == nil {
		p.err = refuse("the expression %q wants %q where it has %q", p.text, want, t.text)
	}
	p.at++
	return t
}

func (p *expression) either() any {
	left := p.both()
	for p.err == nil && p.peek().text == "||" {
		p.take("")
		right := p.both()
		if !truthy(left) {
			left = right
		}
	}
	return left
}

func (p *expression) both() any {
	left := p.compare()
	for p.err == nil && p.peek().text == "&&" {
		p.take("")
		right := p.compare()
		if truthy(left) {
			left = right
		}
	}
	return left
}

func fold(value any) string { return cases.Fold().String(textOf(value)) }

func (p *expression) compare() any {
	left := p.negation()
	for p.err == nil && (p.peek().text == "==" || p.peek().text == "!=") {
		op := p.take("").text
		right := p.negation()
		same := fold(left) == fold(right)
		left = same == (op == "==")
	}
	return left
}

func (p *expression) negation() any {
	if p.peek().text == "!" {
		p.take("")
		return !truthy(p.negation())
	}
	return p.term()
}

func (p *expression) term() any {
	t := p.take("")
	if t.kind == "string" {
		return strings.ReplaceAll(t.text[1:len(t.text)-1], "''", "'")
	}
	if t == (token{"op", "("}) {
		value := p.either()
		p.take(")")
		return value
	}
	if t.kind == "name" {
		if p.peek().text == "(" {
			p.take("")
			var args []any
			if p.peek().text != ")" {
				args = append(args, p.either())
				for p.err == nil && p.peek().text == "," {
					p.take("")
					args = append(args, p.either())
				}
			}
			p.take(")")
			if p.err != nil {
				return nil
			}
			value, err := p.context.call(t.text, args)
			p.err = err
			return value
		}
		switch t.text {
		case "true":
			return true
		case "false":
			return false
		case "null":
			return nil
		}
		value, err := p.context.lookup(t.text)
		p.err = err
		return value
	}
	if p.err == nil {
		p.err = refuse("the expression %q holds %q where a value goes", p.text, t.text)
	}
	return nil
}

func (c *actionContext) lookup(dotted string) (any, error) {
	path := strings.Split(dotted, ".")
	if path[0] == "inputs" {
		if len(path) == 2 {
			if value, ok := c.inputs[path[1]]; ok {
				return value, nil
			}
		}
		return nil, refuse("%s is no input this action declares", dotted)
	}
	arch := runtime.GOARCH
	switch arch {
	case "amd64":
		arch = "X64"
	case "arm64":
		arch = "ARM64"
	}
	var value any
	switch path[0] {
	case "steps":
		value = c.steps
	case "env":
		value = c.env
	case "github":
		github := map[string]any{"job": c.env["GITHUB_JOB"], "ref": c.env["GITHUB_REF"], "repository": c.env["GITHUB_REPOSITORY"], "event": map[string]any{}}
		// No harness of this repository gives a composite action a job token: the tool fallback
		// proofs, this program's callers, run no action that reads one. So a step that reads it is
		// refused before it runs, rather than handed an empty token that reads as a run with none.
		if len(path) > 1 && path[1] == "token" {
			return nil, refuse("%s reads github.token, and no harness of this repository gives a composite action a job token", c.action)
		}
		value = github
	case "runner":
		value = map[string]any{"os": "Linux", "arch": arch, "temp": c.env["RUNNER_TEMP"]}
	default:
		return nil, refuse("%s reads the context %s, which this program does not hold", dotted, path[0])
	}
	for _, name := range path[1:] {
		switch object := value.(type) {
		case map[string]any:
			value = object[name]
		case map[string]string:
			if v, ok := object[name]; ok {
				value = v
			} else {
				value = nil
			}
		default:
			value = nil
		}
	}
	return value, nil
}

func (c *actionContext) call(name string, args []any) (any, error) {
	if len(args) == 0 {
		switch name {
		case "success":
			return !c.failed, nil
		case "failure":
			return c.failed, nil
		case "always":
			return true, nil
		case "cancelled":
			return false, nil
		}
	}
	if name == "startsWith" && len(args) == 2 {
		return strings.HasPrefix(fold(args[0]), fold(args[1])), nil
	}
	return nil, refuse("%s() with %d arguments is no function this program runs", name, len(args))
}

func expand(text string, context *actionContext) (string, error) {
	var err error
	out := placeholder.ReplaceAllStringFunc(text, func(match string) string {
		if err != nil {
			return ""
		}
		var value any
		value, err = evaluate(match[3:len(match)-2], context)
		return textOf(value)
	})
	return out, err
}

func runs(condition any, context *actionContext) (bool, error) {
	if condition == nil {
		return !context.failed, nil
	}
	if b, ok := condition.(bool); ok {
		return b && !context.failed, nil
	}
	text := strings.TrimSpace(textOf(condition))
	if match := placeholder.FindStringSubmatchIndex(text); match != nil && match[0] == 0 && match[1] == len(text) {
		text = text[match[2]:match[3]]
	}
	value, err := evaluate(text, context)
	return truthy(value) && (statusFunction.MatchString(text) || !context.failed), err
}

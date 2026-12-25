package turnon

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// matcher is one label matcher of a series selector: its label, its operator (=, !=, =~ or !~) and
// its value.
type matcher struct{ name, op, value string }

// querySelector is one series selector of a PromQL query: its metric name and its matchers but the
// name's own.
type querySelector struct {
	name     string
	matchers []matcher
}

// String is the selector in PromQL.
func (s querySelector) String() string {
	if len(s.matchers) == 0 {
		return s.name
	}
	parts := make([]string, 0, len(s.matchers))
	for _, m := range s.matchers {
		parts = append(parts, m.name+m.op+strconv.Quote(m.value))
	}
	return s.name + "{" + strings.Join(parts, ",") + "}"
}

// withStack is the selector within stack: its own matchers, and an equality matcher of each of the
// stack's project_id, cluster and namespace that the selector does not match already.
func (s querySelector) withStack(stack Stack) string {
	scoped := querySelector{name: s.name, matchers: slices.Clone(s.matchers)}
	for _, label := range []matcher{{"project_id", "=", stack.ProjectID}, {"cluster", "=", stack.Cluster}, {"namespace", "=", stack.Namespace}} {
		if !slices.ContainsFunc(s.matchers, func(m matcher) bool { return m.name == label.name }) {
			scoped.matchers = append(scoped.matchers, label)
		}
	}
	return scoped.String()
}

// The words of PromQL that are no metric name where they stand: the binary and modifier keywords,
// and the aggregation operators, which a label list or a parenthesis follows.
var (
	labelListKeywords = []string{"by", "without", "on", "ignoring", "group_left", "group_right"}
	plainKeywords     = []string{"and", "or", "unless", "bool", "atan2", "inf", "nan", "Inf", "NaN"}
	aggregations      = []string{"sum", "min", "max", "avg", "group", "stddev", "stdvar", "count", "count_values", "bottomk", "topk", "quantile", "limitk", "limit_ratio"}
)

// querySelectors are the series selectors of query, in the order they appear: each metric name that
// is no function, aggregation or keyword, with the matchers in braces after it, and each brace
// matcher set naming its metric by __name__. It refuses a query whose parentheses, brackets, braces
// or strings do not close, and a matcher that is not label, operator and quoted value.
func querySelectors(query string) ([]querySelector, error) {
	l := &lexer{s: query}
	var selectors []querySelector
	depth := 0
	for {
		l.space()
		if l.done() {
			break
		}
		c := l.s[l.i]
		switch {
		case c == '"' || c == '\'' || c == '`':
			if _, err := l.str(); err != nil {
				return nil, err
			}
		case c == '(':
			depth++
			l.i++
		case c == ')':
			if depth--; depth < 0 {
				return nil, fmt.Errorf("the query %q closes a parenthesis at %d that it never opened", query, l.i)
			}
			l.i++
		case c == '[':
			end := strings.IndexByte(l.s[l.i:], ']')
			if end < 0 {
				return nil, fmt.Errorf("the query %q opens a range at %d that it never closes", query, l.i)
			}
			l.i += end + 1
		case c == ']' || c == '}':
			return nil, fmt.Errorf("the query %q closes %q at %d that it never opened", query, c, l.i)
		case c == '{':
			matchers, err := l.matchers()
			if err != nil {
				return nil, err
			}
			i := slices.IndexFunc(matchers, func(m matcher) bool { return m.name == "__name__" && m.op == "=" })
			if i < 0 {
				return nil, fmt.Errorf("the query %q holds a selector with no metric name", query)
			}
			name := matchers[i].value
			selectors = append(selectors, querySelector{name: name, matchers: slices.Delete(matchers, i, i+1)})
		case isIdentStart(c):
			word := l.ident()
			switch {
			case slices.Contains(labelListKeywords, word):
				l.space()
				if !l.done() && l.s[l.i] == '(' {
					end := strings.IndexByte(l.s[l.i:], ')')
					if end < 0 {
						return nil, fmt.Errorf("the query %q opens a label list at %d that it never closes", query, l.i)
					}
					l.i += end + 1
				}
			case word == "offset":
				l.space()
				if !l.done() && l.s[l.i] == '-' {
					l.i++
				}
				l.ident()
			case slices.Contains(plainKeywords, word):
			case l.next() == '(':
			case slices.Contains(aggregations, word) && (l.nextWord() == "by" || l.nextWord() == "without"):
			default:
				selector := querySelector{name: word}
				if l.next() == '{' {
					l.space()
					matchers, err := l.matchers()
					if err != nil {
						return nil, err
					}
					selector.matchers = matchers
				}
				selectors = append(selectors, selector)
			}
		case c >= '0' && c <= '9' || c == '.':
			l.ident()
		default:
			l.i++
		}
	}
	if depth != 0 {
		return nil, fmt.Errorf("the query %q leaves %d parentheses open", query, depth)
	}
	return selectors, nil
}

type lexer struct {
	s string
	i int
}

func (l *lexer) done() bool { return l.i >= len(l.s) }

func (l *lexer) space() {
	for !l.done() && strings.IndexByte(" \t\r\n", l.s[l.i]) >= 0 {
		l.i++
	}
}

func isIdentStart(c byte) bool {
	return c == '_' || c == ':' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// ident reads a name, or a number or duration, from the lexer's place.
func (l *lexer) ident() string {
	start := l.i
	for !l.done() {
		c := l.s[l.i]
		if !isIdentStart(c) && !(c >= '0' && c <= '9') && c != '.' {
			break
		}
		l.i++
	}
	return l.s[start:l.i]
}

// next is the first byte past the white space at the lexer's place, 0 at the end.
func (l *lexer) next() byte {
	at := *l
	at.space()
	if at.done() {
		return 0
	}
	return at.s[at.i]
}

// nextWord is the name past the white space at the lexer's place.
func (l *lexer) nextWord() string {
	at := *l
	at.space()
	return at.ident()
}

// str reads a quoted string at the lexer's place, a Go string for double quotes and backquotes, and
// a single-quoted one with \' and \\ as its escapes.
func (l *lexer) str() (string, error) {
	quote := l.s[l.i]
	end := l.i + 1
	for end < len(l.s) && l.s[end] != quote {
		if l.s[end] == '\\' && quote != '`' {
			end++
		}
		end++
	}
	if end >= len(l.s) {
		return "", fmt.Errorf("the query %q opens a string at %d that it never closes", l.s, l.i)
	}
	raw := l.s[l.i : end+1]
	l.i = end + 1
	if quote == '\'' {
		return strings.NewReplacer(`\'`, `'`, `\\`, `\`).Replace(raw[1 : len(raw)-1]), nil
	}
	value, err := strconv.Unquote(raw)
	if err != nil {
		return "", fmt.Errorf("the query %q holds the string %s: %w", l.s, raw, err)
	}
	return value, nil
}

// matchers reads a brace matcher set at the lexer's place.
func (l *lexer) matchers() ([]matcher, error) {
	l.i++
	var matchers []matcher
	for {
		l.space()
		if l.done() {
			return nil, errors.New("the query " + strconv.Quote(l.s) + " opens a matcher set that it never closes")
		}
		if l.s[l.i] == '}' {
			l.i++
			return matchers, nil
		}
		if !isIdentStart(l.s[l.i]) {
			return nil, fmt.Errorf("the query %q holds no label name at %d", l.s, l.i)
		}
		name := l.ident()
		l.space()
		op := ""
		for _, candidate := range []string{"=~", "!~", "!=", "="} {
			if strings.HasPrefix(l.s[l.i:], candidate) {
				op = candidate
				break
			}
		}
		if op == "" {
			return nil, fmt.Errorf("the query %q holds no matcher operator after the label %s", l.s, name)
		}
		l.i += len(op)
		l.space()
		if l.done() || strings.IndexByte("\"'`", l.s[l.i]) < 0 {
			return nil, fmt.Errorf("the query %q holds no quoted value for the label %s", l.s, name)
		}
		value, err := l.str()
		if err != nil {
			return nil, err
		}
		matchers = append(matchers, matcher{name: name, op: op, value: value})
		l.space()
		if !l.done() && l.s[l.i] == ',' {
			l.i++
		}
	}
}

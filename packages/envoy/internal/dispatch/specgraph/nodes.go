package specgraph

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

var ErrUnprintable = errors.New("unprintable")

func (s Statement) Print() (string, error) { return printNode(s) }

func (c Check) Print() (string, error) { return printNode(c) }

func (c Component) Print() (string, error) { return printNode(c) }

func (t Term) Print() (string, error) { return printNode(t) }

func (s Statement) NodeID() string { return s.ID }
func (c Check) NodeID() string     { return c.ID }
func (c Component) NodeID() string { return c.ID }
func (t Term) NodeID() string      { return t.ID }

func (s Statement) NodePos() Position { return s.Pos }
func (c Check) NodePos() Position     { return c.Pos }
func (c Component) NodePos() Position { return c.Pos }
func (t Term) NodePos() Position      { return t.Pos }

func (Statement) KindName() string { return "statement" }
func (Check) KindName() string     { return "check" }
func (Term) KindName() string      { return "term" }

func (c Component) KindName() string {
	if c.Interface {
		return "interface"
	}
	return "component"
}

func (s Statement) WithPos(pos Position) Node { s.Pos = pos; return s }
func (c Check) WithPos(pos Position) Node     { c.Pos = pos; return c }
func (c Component) WithPos(pos Position) Node { c.Pos = pos; return c }
func (t Term) WithPos(pos Position) Node      { t.Pos = pos; return t }

func (s Statement) addTo(t *Tree) { t.Statements = append(t.Statements, s) }
func (c Check) addTo(t *Tree)     { t.Checks = append(t.Checks, c) }
func (c Component) addTo(t *Tree) { t.Components = append(t.Components, c) }
func (term Term) addTo(t *Tree)   { t.Terms = append(t.Terms, term) }

type (
	requirementFile struct {
		Type   string   `json:"type" yaml:"type" input:"nonzero"`
		ID     string   `json:"id" yaml:"id" input:"nonzero"`
		Kind   string   `json:"kind,omitempty" yaml:"kind,omitempty" input:"nonzero"`
		Parent string   `json:"parent,omitempty" yaml:"parent,omitempty" input:"zero: a statement with no parent is one of the top of the tree"`
		Serves []string `json:"serves,omitempty" yaml:"serves,omitempty" input:"zero: a statement that serves no other statement"`
		About  []string `json:"about,omitempty" yaml:"about,omitempty" input:"zero: a statement about no component or term; the schema requires it of a structure statement"`
		Text   []string `json:"text,omitempty" yaml:"text,omitempty" input:"nonzero"`
	}
	testFile struct {
		Runner   string `json:"runner,omitempty" yaml:"runner,omitempty" input:"nonzero"`
		Selector string `json:"selector,omitempty" yaml:"selector,omitempty" input:"nonzero"`
		Job      string `json:"job,omitempty" yaml:"job,omitempty" input:"nonzero"`
	}
	checkFile struct {
		Type           string    `json:"type" yaml:"type" input:"nonzero"`
		ID             string    `json:"id" yaml:"id" input:"nonzero"`
		Serves         string    `json:"serves,omitempty" yaml:"serves,omitempty" input:"nonzero"`
		Subject        string    `json:"subject,omitempty" yaml:"subject,omitempty" input:"nonzero"`
		Procedure      string    `json:"procedure,omitempty" yaml:"procedure,omitempty" input:"nonzero"`
		Test           *testFile `json:"test,omitempty" yaml:"test,omitempty" input:"zero: a check with no test part, which a query or an agent decides; the schema requires it of a program check"`
		TimeLimit      string    `json:"time_limit,omitempty" yaml:"time_limit,omitempty" input:"zero: no time limit, so a result of the check does not expire (R9)"`
		Claim          string    `json:"claim,omitempty" yaml:"claim,omitempty" input:"nonzero"`
		ProcedureText  []string  `json:"procedure_text,omitempty" yaml:"procedure_text,omitempty" input:"nonzero"`
		FailingExample []string  `json:"failing_example,omitempty" yaml:"failing_example,omitempty" input:"nonzero"`
	}
	componentFile struct {
		Type    string   `json:"type" yaml:"type" input:"nonzero"`
		ID      string   `json:"id" yaml:"id" input:"nonzero"`
		Name    string   `json:"name,omitempty" yaml:"name,omitempty" input:"nonzero"`
		Kind    string   `json:"kind,omitempty" yaml:"kind,omitempty" input:"nonzero"`
		Parent  string   `json:"parent,omitempty" yaml:"parent,omitempty" input:"zero: a component with no parent is one of the top"`
		Joins   []string `json:"joins,omitempty" yaml:"joins,omitempty" input:"zero: a component, which joins nothing; the schema requires it of an interface"`
		Purpose []string `json:"purpose,omitempty" yaml:"purpose,omitempty" input:"nonzero"`
	}
	termFile struct {
		Type       string   `json:"type" yaml:"type" input:"nonzero"`
		ID         string   `json:"id" yaml:"id" input:"nonzero"`
		Name       string   `json:"name,omitempty" yaml:"name,omitempty" input:"nonzero"`
		Definition []string `json:"definition,omitempty" yaml:"definition,omitempty" input:"nonzero"`
	}
)

func printNode(n Node) (string, error) {
	file, p := n.file()
	return p.document(file)
}

func (s Statement) file() (any, *nodePrinter) {
	p := newNodePrinter("requirement", s.ID)
	return requirementFile{
		Type: "requirement", ID: s.ID, Kind: p.line("kind", string(s.Kind)), Parent: p.line("parent", s.Parent),
		Serves: p.ids("serves", s.Serves), About: p.ids("about", s.About), Text: p.lines("text", s.Text),
	}, p
}

func (c Check) file() (any, *nodePrinter) {
	p := newNodePrinter("check", c.ID)
	f := checkFile{
		Type: "check", ID: c.ID, Serves: p.line("serves", c.Serves), Subject: p.line("subject", string(c.Subject)),
		Procedure: p.line("procedure", string(c.Procedure)), Claim: p.line("claim", c.Claim),
		ProcedureText: p.lines("procedure_text", c.ProcedureText), FailingExample: p.lines("failing_example", c.FailingExample),
	}
	if c.Test != nil {
		if *c.Test == (Test{}) {
			p.refuse("test", "a test part names a runner, a selector or a job")
		}
		f.Test = &testFile{Runner: p.line("runner", c.Test.Runner), Selector: p.line("selector", c.Test.Selector), Job: p.line("job", c.Test.Job)}
	}
	switch {
	case c.TimeLimit > 0:
		f.TimeLimit = c.TimeLimit.String()
	case c.TimeLimit < 0:
		p.refuse("time_limit", "a time limit is a positive duration")
	}
	return f, p
}

func (c Component) file() (any, *nodePrinter) {
	p := newNodePrinter("component", c.ID)
	return componentFile{
		Type: "component", ID: c.ID, Name: p.line("name", c.Name), Kind: c.KindName(), Parent: p.line("parent", c.Parent),
		Joins: p.ids("joins", c.Joins), Purpose: p.lines("purpose", c.Purpose),
	}, p
}

func (t Term) file() (any, *nodePrinter) {
	p := newNodePrinter("term", t.ID)
	return termFile{Type: "term", ID: t.ID, Name: p.line("name", t.Name), Definition: p.lines("definition", t.Definition)}, p
}

type nodePrinter struct {
	kind, id string
	err      error
	quote    bool
}

func newNodePrinter(kind, id string) *nodePrinter {
	p := &nodePrinter{kind: kind, id: id}
	if id == "" {
		p.refuse("id", "a node has an id")
	}
	p.line("id", id)
	return p
}

func (p *nodePrinter) refuse(field, reason string) {
	if p.err == nil {
		p.err = fmt.Errorf("%w: %s %q, %s: %s", ErrUnprintable, p.kind, Cut(p.id), field, reason)
	}
}

func (p *nodePrinter) line(field, value string) string {
	switch {
	case !utf8.ValidString(value):
		p.refuse(field, "a text is UTF-8")
	case strings.ContainsRune(value, 0):
		p.refuse(field, "a text holds no NUL byte")
	case strings.ContainsRune(value, '\r'):
		p.refuse(field, "a text holds no carriage return")
	case strings.ContainsRune(value, '\n'):
		p.refuse(field, "it is one line")
	}
	p.quote = p.quote || value != "" && quotedScalar(value)
	return value
}

func (p *nodePrinter) lines(field, text string) []string {
	lines := splitLines(text)
	for _, line := range lines {
		if line == "" {
			p.refuse(field, "a text holds no empty line")
		}
		p.line(field, line)
	}
	return lines
}

func (p *nodePrinter) ids(field string, ids []string) []string {
	sorted := slices.Sorted(slices.Values(ids))
	for _, id := range sorted {
		if id == "" {
			p.refuse(field, "a list holds no empty id")
		}
		p.line(field, id)
	}
	return sorted
}

func (p *nodePrinter) document(file any) (string, error) {
	if p.err != nil {
		return "", p.err
	}
	var text string
	var err error
	if p.quote {
		var node yaml.Node
		if err = node.Encode(file); err == nil {
			quoteScalars(&node)
			text, err = encodeYAML(&node)
		}
	} else {
		text, err = encodeYAML(file)
	}
	if err != nil {
		return "", fmt.Errorf("%w: %s %q: %v", ErrUnprintable, p.kind, Cut(p.id), err)
	}
	return "---\n" + text, nil
}

func encodeYAML(v any) (string, error) {
	var b strings.Builder
	encoder := yaml.NewEncoder(&b)
	encoder.SetIndent(2)
	if err := encoder.Encode(v); err != nil {
		return "", err
	}
	if err := encoder.Close(); err != nil {
		return "", err
	}
	return b.String(), nil
}

func quoteScalars(node *yaml.Node) {
	if node.Kind == yaml.ScalarNode && quotedScalar(node.Value) {
		node.Style, node.Tag = yaml.DoubleQuotedStyle, "!!str"
	}
	for _, child := range node.Content {
		quoteScalars(child)
	}
}

// quotedScalar reports whether the printer double-quotes s. strings.Contains finds U+2028 and
// U+2029 where strings.ContainsAny does: a byte E2 never continues another rune, so the runes of
// s start at each E2 that s holds, and an invalid byte is U+FFFD, neither of the two.
func quotedScalar(s string) bool {
	return strings.Contains(s, "\u2028") || strings.Contains(s, "\u2029") || nonStringPlain.MatchString(s)
}

var nonStringPlain = regexp.MustCompile(`^(?:` + strings.Join([]string{
	`~|null|Null|NULL|`,
	`y|Y|yes|Yes|YES|n|N|no|No|NO|true|True|TRUE|false|False|FALSE|on|On|ON|off|Off|OFF`,
	`[-+]?0b[0-1_]+|[-+]?0[0-7_]+|[-+]?(?:0|[1-9][0-9_]*)|[-+]?0x[0-9a-fA-F_]+|[-+]?[1-9][0-9_]*(?::[0-5]?[0-9])+`,
	`[-+]?[0-9]+|0o[0-7]+|0x[0-9a-fA-F]+`,
	`[-+]?(?:[0-9][0-9_]*)?\.[0-9.]*(?:[eE][-+][0-9]+)?`,
	`[-+]?[0-9][0-9_]*\.[0-9_]*(?:[eE][-+][0-9]+)?|\.[0-9][0-9_]*(?:[eE][-+][0-9]+)?`,
	`[-+]?[0-9][0-9_]*(?::[0-5]?[0-9])+(?:\.[0-9_]*)?`,
	`[-+]?(?:\.[0-9]+|[0-9]+(?:\.[0-9]*)?)(?:[eE][-+]?[0-9]+)?`,
	`[-+]?\.(?:inf|Inf|INF)|\.(?:nan|NaN|NAN)`,
	`[0-9]{4}-[0-9]{2}-[0-9]{2}`,
	`[0-9]{4}-[0-9]{1,2}-[0-9]{1,2}(?:[Tt]|[ \t]+)[0-9]{1,2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]*)?(?:[ \t]*(?:Z|[-+][0-9]{1,2}(?::[0-9]{2})?))?`,
	`<<|=`,
}, "|") + `)$`)

func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func joinLines(lines []string) string {
	return strings.Join(lines, "\n")
}

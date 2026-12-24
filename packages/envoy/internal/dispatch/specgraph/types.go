package specgraph

import (
	"slices"
	"time"
)

type Position struct {
	File string
	Line int
}

type Kind string

const (
	KindBehavior  Kind = "behavior"
	KindStructure Kind = "structure"
	KindProperty  Kind = "property"
)

type Statement struct {
	ID     string
	Text   string
	Kind   Kind
	Parent string
	Serves []string
	About  []string
	Pos    Position
}

type Subject string

const (
	SubjectCode       Subject = "code"
	SubjectProduction Subject = "production"
	SubjectGraph      Subject = "graph"
)

type Procedure string

const (
	ProcedureProgram Procedure = "program"
	ProcedureQuery   Procedure = "query"
	ProcedureAgent   Procedure = "agent"
)

type Test struct {
	Runner, Selector, Job string
}

type Check struct {
	ID                                   string
	Serves                               string
	Claim, ProcedureText, FailingExample string
	Subject                              Subject
	Procedure                            Procedure
	Test                                 *Test
	TimeLimit                            time.Duration
	Pos                                  Position
}

type Component struct {
	ID, Name, Purpose, Parent string
	Interface                 bool
	Joins                     []string
	Pos                       Position
}

type Term struct {
	ID, Name, Definition string
	Pos                  Position
}

type Tree struct {
	Statements []Statement
	Checks     []Check
	Components []Component
	Terms      []Term
}

type Node interface {
	NodeID() string
	NodePos() Position
	KindName() string
	WithPos(pos Position) Node
	Digest() string
	Print() (string, error)
	file() (any, *nodePrinter)
	addTo(t *Tree)
}

func Nodes(tree Tree) []Node {
	all := make([]Node, 0, len(tree.Statements)+len(tree.Checks)+len(tree.Components)+len(tree.Terms))
	for _, s := range tree.Statements {
		all = append(all, s)
	}
	for _, c := range tree.Checks {
		all = append(all, c)
	}
	for _, c := range tree.Components {
		all = append(all, c)
	}
	for _, t := range tree.Terms {
		all = append(all, t)
	}
	return all
}

type Problem struct {
	Pos                Position
	Node, Rule, Detail string
	Effect             Effect
}

func (p Problem) Text() string {
	return Cut(p.Node) + ": " + p.Detail
}

type Effect uint8

const (
	LosesNode Effect = iota + 1
	KeepsEachNode
)

type ProblemKind struct {
	Format string
	Effect Effect
}

func ProblemKinds() []ProblemKind {
	kinds := make([]ProblemKind, 0, len(problemKinds)+len(ruleKinds)+len(approvalKinds))
	for _, k := range problemKinds {
		kinds = append(kinds, ProblemKind{Format: k.format, Effect: k.effect})
	}
	for _, format := range ruleKinds {
		kinds = append(kinds, ProblemKind{Format: format})
	}
	for _, format := range approvalKinds {
		kinds = append(kinds, ProblemKind{Format: format})
	}
	return kinds
}

func (t Tree) StatementByID(id string) (Statement, bool) {
	i := slices.IndexFunc(t.Statements, func(s Statement) bool { return s.ID == id })
	if i < 0 {
		return Statement{}, false
	}
	return t.Statements[i], true
}

func (t Tree) CheckByID(id string) (Check, bool) {
	i := slices.IndexFunc(t.Checks, func(c Check) bool { return c.ID == id })
	if i < 0 {
		return Check{}, false
	}
	return t.Checks[i], true
}

func (t Tree) ComponentByID(id string) (Component, bool) {
	i := slices.IndexFunc(t.Components, func(c Component) bool { return c.ID == id })
	if i < 0 {
		return Component{}, false
	}
	return t.Components[i], true
}

func (t Tree) ChecksOf(statement string) []Check {
	var checks []Check
	for _, c := range t.Checks {
		if c.Serves == statement {
			checks = append(checks, c)
		}
	}
	return checks
}

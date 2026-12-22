package capabilitycensus

import (
	"go/ast"
	"go/token"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
)

// state is what a family's capabilityMatrixStates literal says of one rule: the cases whose state
// makes it refuse, or why no fixture can produce its refusal, or the binding whose fixed body no
// planned step's inputs reach it from; and where the first literal that names it says so.
type state struct {
	cases              []string
	at                 []token.Pos
	noFixture, noInput string
	entry              token.Pos
}

// matrix holds the verdict matrix (capability_matrix_test.go) to the census: each rule the walk
// reaches from a covered route's handler, outside every stop, that the route's judge does not name
// at-call has a state in a family's capabilityMatrixStates literal, read from the test files of
// package api: a case of a tool bound to that route whose state makes the rule refuse, or why no
// fixture can produce its refusal, or the binding whose fixed body no planned step's inputs reach
// its branch from. A state keyed "<METHOD> <pattern> <rule>" holds for that route alone, in place
// of the rule's own, so a reason that holds on one route exempts no other. The rules of routeLayers
// are the credential classes' own, which each case meets for every class. Each case a state names
// is one a family declares.
func (c *checker) matrix(inventory map[string][]rule, reaches map[string]reach) []finding {
	states, cases, findings, declared := c.matrixSource()
	if !declared {
		return append(findings, finding{check: checkMatrix, subject: "capabilityMatrixStates",
			message: "no test file of package api declares a capabilityMatrixStates literal, so the census cannot hold its rules to the verdict matrix: " +
				"declare each family's states as var _ = capabilityMatrixStates{...}"})
	}
	bindings, _ := c.bindings()
	bound := map[string][]string{}
	for _, each := range bindings {
		bound[each.Tool] = append(bound[each.Tool], each.Route)
	}
	for _, route := range slices.Sorted(maps.Keys(inventory)) {
		for _, found := range inventory[route] {
			if _, named := reaches[route].atCall[found.node.name]; found.origin != fromHandler || named {
				continue
			}
			held, ok := states[route+" "+found.node.name]
			if !ok {
				held, ok = states[found.node.name]
			}
			asks := slices.ContainsFunc(held.cases, func(named string) bool {
				tool, _, _ := strings.Cut(named, "/")
				return slices.Contains(bound[tool], route)
			})
			switch {
			case !ok:
				findings = append(findings, c.findingAt(found.node, checkMatrix, route+": "+found.node.name+" has no state in a capabilityMatrixStates literal: "+matrixAdvice))
			case held.noFixture == "" && held.noInput == "" && !asks:
				findings = append(findings, finding{at: held.entry, check: checkMatrix, subject: found.node.function(), message: route + ": the states of " + found.node.name +
					" (" + strings.Join(held.cases, ", ") + ") ask no tool bound to this route: " + matrixAdvice})
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(states)) {
		for index, named := range states[name].cases {
			if !cases[named] {
				findings = append(findings, finding{at: states[name].at[index], check: checkMatrix, subject: name[strings.LastIndex(name, " ")+1:],
					message: "the state of " + name + " names " + named + ", which no capabilityMatrixCase literal declares"})
			}
		}
	}
	return findings
}

const matrixAdvice = "give it a case whose state makes it refuse, in its family's capability_matrix_<family>_test.go, and name that case in the family's " +
	"capabilityMatrixStates, or name there why no fixture can produce its refusal (noFixture) or the binding whose fixed body no planned step's inputs reach it from (noInput)"

// matrixSource reads every capabilityMatrixStates literal of package api's test files, merged by
// rule (a rule two families' literals name takes the cases of both), every "<tool>/<state>" of
// their capabilityMatrixCase literals, and the faults of each part it cannot read; declared is
// whether any test file declares a capabilityMatrixStates literal.
func (c *checker) matrixSource() (states map[string]state, cases map[string]bool, faults []finding, declared bool) {
	states, cases = map[string]state{}, map[string]bool{}
	unread := func(node ast.Node, literal, what string) {
		faults = append(faults, finding{at: node.Pos(), check: checkMatrix, subject: literal, message: what + ", which the census reads only as a constant string"})
	}
	readCase := func(literal *ast.CompositeLit) {
		fields := literalFields(literal)
		tool, toolRead := c.stringOf(fields["tool"])
		named, stateRead := c.stringOf(fields["state"])
		if !toolRead || !stateRead {
			unread(literal, "capabilityMatrixCase", "a capabilityMatrixCase whose tool or state is not written")
			return
		}
		cases[tool+"/"+named] = true
	}
	for _, file := range c.tests {
		ast.Inspect(file, func(visited ast.Node) bool {
			literal, ok := visited.(*ast.CompositeLit)
			if !ok {
				return true
			}
			if array, ok := literal.Type.(*ast.ArrayType); ok && identName(array.Elt) == "capabilityMatrixCase" {
				for _, element := range literal.Elts {
					if each, ok := element.(*ast.CompositeLit); ok {
						readCase(each)
					}
				}
				return false
			}
			switch identName(literal.Type) {
			case "capabilityMatrixCase":
				readCase(literal)
				return false
			case "capabilityMatrixStates":
				declared = true
				for _, element := range literal.Elts {
					pair, paired := element.(*ast.KeyValueExpr)
					var value *ast.CompositeLit
					var name string
					named := false
					if paired {
						value, _ = ast.Unparen(pair.Value).(*ast.CompositeLit)
						name, named = c.stringOf(pair.Key)
					}
					if !named || value == nil {
						unread(element, "capabilityMatrixStates", "a capabilityMatrixStates entry whose rule or state is not written")
						continue
					}
					fields := literalFields(value)
					held, seen := states[name]
					if !seen {
						held.entry = element.Pos()
					}
					if listed, ok := fields["cases"].(*ast.CompositeLit); ok {
						for _, each := range listed.Elts {
							text, read := c.stringOf(each)
							if !read {
								unread(each, "capabilityMatrixStates", "a case of "+name+" that is not written")
								continue
							}
							held.cases = append(held.cases, text)
							held.at = append(held.at, each.Pos())
						}
					}
					for field, reason := range map[string]*string{"noFixture": &held.noFixture, "noInput": &held.noInput} {
						if fields[field] == nil {
							continue
						}
						text, read := c.stringOf(fields[field])
						if !read {
							unread(fields[field], "capabilityMatrixStates", "a "+field+" of "+name+" that is not written")
							continue
						}
						*reason = text
					}
					states[name] = held
				}
				return false
			}
			return true
		})
	}
	return states, cases, faults, declared
}

// stringOf is the value of expression where it is a string constant.
func (c *checker) stringOf(expression ast.Expr) (string, bool) {
	if expression == nil {
		return "", false
	}
	return astread.StringValue(c.pass, expression)
}

// literalFields is each keyed field of literal by its name.
func literalFields(literal *ast.CompositeLit) map[string]ast.Expr {
	fields := map[string]ast.Expr{}
	for _, element := range literal.Elts {
		if pair, ok := element.(*ast.KeyValueExpr); ok {
			fields[identName(pair.Key)] = pair.Value
		}
	}
	return fields
}

// identName is the name expression is written as, "" for any other expression.
func identName(expression ast.Expr) string {
	if ident, ok := expression.(*ast.Ident); ok {
		return ident.Name
	}
	return ""
}

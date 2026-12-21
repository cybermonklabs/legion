package capabilitycensus

import (
	"fmt"
	"go/ast"
	"go/types"
	"maps"
	"slices"
	"strings"
)

// atCallForm is the form of a ruleAtCallOf call's site (Census.AtCalls).
const atCallForm = "ruleAtCallOf"

// readAtCalls reads the rules each ruleAtCallOf call of package api's files names from table,
// Census.AtCalls (checker.atCallRules), and the faults of a call with no entry, of an entry that
// names no rule or a name that is no function (ruleNodes), and of an entry that names no call. The
// census keys a call itself, by the declared function whose body makes it and its ordinal among
// that function's ruleAtCallOf calls, so no argument of the call ties it to a rule; and since an
// added call has no entry and a removed one leaves an entry that names no call, the table pins how
// many each function makes.
func (c *checker) readAtCalls(table map[SiteKey][]string) []finding {
	c.atCallRules = map[*ast.CallExpr][]*node{}
	var faults []finding
	made := map[string]int{}
	for _, file := range c.files {
		for _, declared := range file.Decls {
			function := ""
			if decl, ok := declared.(*ast.FuncDecl); ok {
				if object, ok := c.pass.TypesInfo.Defs[decl.Name].(*types.Func); ok {
					function = funcName(object)
				}
			}
			ast.Inspect(declared, func(visited ast.Node) bool {
				call, ok := visited.(*ast.CallExpr)
				if !ok {
					return true
				}
				if fn := c.calledFunc(call); fn == nil || funcName(fn) != ruleAtCallOfName {
					return true
				}
				if function == "" {
					faults = append(faults, finding{at: call.Pos(), check: checkAtCall, subject: ruleAtCallOfName,
						message: "a ruleAtCallOf call outside any function declaration, which Census.AtCalls cannot key: make it in the function that judges the step"})
					return true
				}
				made[function]++
				key := SiteKey{Function: function, Form: atCallForm, Ordinal: made[function]}
				fault := func(format string, args ...any) {
					faults = append(faults, finding{at: call.Pos(), check: checkAtCall, subject: function, message: fmt.Sprintf(format, args...)})
				}
				names, entered := table[key]
				switch {
				case !entered:
					fault("its ruleAtCallOf call %d has no entry in Census.AtCalls, so the census cannot tell which rule it names: name there, by this function "+
						"and the call's ordinal among its ruleAtCallOf calls, the predicate whose rule the at-call answers, then each rule the write meets after it", key.Ordinal)
				case len(names) == 0:
					fault("the entry of its ruleAtCallOf call %d in Census.AtCalls names no rule: name the predicate whose rule the at-call answers", key.Ordinal)
				}
				var rules []*node
				for _, name := range names {
					named := c.ruleNodes(name)
					if len(named) == 0 {
						fault("the entry of its ruleAtCallOf call %d in Census.AtCalls names %s, which is no function of package api or of a package it imports", key.Ordinal, name)
					}
					rules = append(rules, named...)
				}
				c.atCallRules[call] = rules
				return true
			})
		}
	}
	for _, key := range slices.SortedFunc(maps.Keys(table), compareSites) {
		if key.Form != atCallForm || key.Ordinal < 1 || key.Ordinal > made[key.Function] {
			faults = append(faults, c.stopAt(key.Function, checkAtCall, fmt.Sprintf("Census.AtCalls names its %s call %d, and it makes %d ruleAtCallOf calls: "+
				"point the entry at the call it names", key.Form, key.Ordinal, made[key.Function])))
		}
	}
	return faults
}

// ruleNodes is the node of each function name names: those the program holds, else, for a function
// of another package the summary does not keep, which runs no refusal, the node of its name alone,
// as a function value that names it gives (nodeOf).
func (c *checker) ruleNodes(name string) []*node {
	if nodes := c.named[name]; len(nodes) > 0 {
		return nodes
	}
	if fn := c.importedFunc(name); fn != nil {
		return []*node{c.nodeOf(fn)}
	}
	return nil
}

// importedFunc is the function or method that name, "<package name>.<function>" or "<package
// name>.<type>.<method>", names in a package the pass imports, directly or not; nil for none.
func (c *checker) importedFunc(name string) *types.Func {
	pkg, member, _ := strings.Cut(name, ".")
	typeName, method, isMethod := strings.Cut(member, ".")
	seen := map[*types.Package]bool{}
	var search func(imports []*types.Package) *types.Func
	search = func(imports []*types.Package) *types.Func {
		for _, imported := range imports {
			if seen[imported] {
				continue
			}
			seen[imported] = true
			if imported.Name() == pkg {
				object := imported.Scope().Lookup(typeName)
				if declared, ok := object.(*types.TypeName); ok && isMethod {
					object, _, _ = types.LookupFieldOrMethod(types.NewPointer(declared.Type()), true, imported, method)
				}
				if fn, ok := object.(*types.Func); ok {
					return fn
				}
			}
			if fn := search(imported.Imports()); fn != nil {
				return fn
			}
		}
		return nil
	}
	return search(c.pass.Pkg.Imports())
}

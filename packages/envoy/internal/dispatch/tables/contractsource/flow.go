package contractsource

import (
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ssa"
)

type callable struct {
	function *ssa.Function
	bindings []ssa.Value
}

type valueFlow struct {
	program *Program
	functions []*ssa.Function
	closures map[*ssa.Function][]*ssa.MakeClosure
	embedded map[ssa.Value]string
	application map[string]bool
}

func newValueFlow(program *Program, inventory ExecutionInventory) *valueFlow {
	flow := &valueFlow{program: program, functions: inventory.Functions, closures: map[*ssa.Function][]*ssa.MakeClosure{}, embedded: map[ssa.Value]string{}, application: map[string]bool{}}
	packages, _ := inventoryPackages(program)
	for _, pkg := range packages {
		if pkg.Module == nil || !pkg.Module.Main { continue }
		flow.application[pkg.PkgPath] = true
		for _, file := range pkg.Syntax {
			for _, declaration := range file.Decls {
				decl, ok := declaration.(*ast.GenDecl)
				if !ok || decl.Tok != token.VAR { continue }
				for _, spec := range decl.Specs {
					value := spec.(*ast.ValueSpec)
					comments := value.Doc
					if comments == nil { comments = decl.Doc }
					if comments == nil || len(value.Names) != 1 { continue }
					for _, comment := range comments.List {
						pattern, ok := strings.CutPrefix(comment.Text, "//go:embed ")
						if !ok || len(strings.Fields(pattern)) != 1 { continue }
						pattern = strings.TrimSpace(pattern)
						if unquoted, err := strconv.Unquote(pattern); err == nil { pattern = unquoted }
						matches, err := filepath.Glob(filepath.Join(filepath.Dir(pkg.Fset.PositionFor(file.Pos(), false).Filename), pattern))
						if err != nil || len(matches) != 1 { continue }
						data, err := os.ReadFile(matches[0])
						if err != nil { continue }
						global, ok := program.SSA.Package(pkg.Types).Members[value.Names[0].Name].(*ssa.Global)
						if ok && types.Identical(global.Type().Underlying().(*types.Pointer).Elem(), types.Typ[types.String]) { flow.embedded[global] = string(data) }
					}
				}
			}
		}
	}
	for _, fn := range flow.functions {
		if !flow.isApplication(fn) { continue }
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				if closure, ok := instruction.(*ssa.MakeClosure); ok {
					if target, ok := closure.Fn.(*ssa.Function); ok { flow.closures[target] = append(flow.closures[target], closure) }
				}
			}
		}
	}
	return flow
}

func (flow *valueFlow) isApplication(fn *ssa.Function) bool {
	for fn != nil {
		if fn.Pkg != nil { return flow.application[fn.Pkg.Pkg.Path()] }
		fn = fn.Parent()
	}
	return false
}

func (flow *valueFlow) captures(value *ssa.FreeVar) []ssa.Value {
	index := slices.Index(value.Parent().FreeVars, value)
	if index < 0 { return nil }
	var values []ssa.Value
	for _, closure := range flow.closures[value.Parent()] {
		if index < len(closure.Bindings) { values = append(values, closure.Bindings[index]) }
	}
	return values
}

func (flow *valueFlow) stored(address ssa.Value, seen map[ssa.Value]bool) ([]ssa.Value, bool) {
	if address == nil || seen[address] { return nil, false }
	seen[address] = true
	defer delete(seen, address)
	var values []ssa.Value
	if free, ok := address.(*ssa.FreeVar); ok {
		bindings := flow.captures(free)
		if len(bindings) == 0 { return nil, false }
		for _, binding := range bindings {
			stored, known := flow.stored(binding, seen)
			if !known { return nil, false }
			values = append(values, stored...)
		}
	}
	for _, fn := range flow.functions {
		if !flow.isApplication(fn) { continue }
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				if store, ok := instruction.(*ssa.Store); ok && store.Addr == address { values = append(values, store.Val) }
				if closure, ok := instruction.(*ssa.MakeClosure); ok {
					for index, binding := range closure.Bindings {
						if binding != address { continue }
						target, ok := closure.Fn.(*ssa.Function)
						if !ok || index >= len(target.FreeVars) { return nil, false }
						for _, targetBlock := range target.Blocks {
							for _, targetInstruction := range targetBlock.Instrs {
								if store, ok := targetInstruction.(*ssa.Store); ok && store.Addr == target.FreeVars[index] { values = append(values, store.Val) }
							}
						}
					}
				}
			}
		}
	}
	if references := address.Referrers(); references != nil {
		for _, reference := range *references {
			switch reference := reference.(type) {
			case *ssa.DebugRef, *ssa.MakeClosure:
			case *ssa.Store:
				if reference.Addr != address { return nil, false }
			case *ssa.UnOp:
				if reference.Op != token.MUL { return nil, false }
			default:
				return nil, false
			}
		}
	}
	return values, len(values) != 0
}

func (flow *valueFlow) texts(value ssa.Value, seen map[ssa.Value]bool) ([]string, bool) {
	if value == nil || seen[value] { return nil, false }
	seen[value] = true
	defer delete(seen, value)
	if text, ok := constantSQL(value); ok { return []string{text}, true }
	var sources []ssa.Value
	switch value := value.(type) {
	case *ssa.Phi:
		sources = value.Edges
	case *ssa.ChangeType:
		sources = []ssa.Value{value.X}
	case *ssa.Convert:
		sources = []ssa.Value{value.X}
	case *ssa.FreeVar:
		sources = flow.captures(value)
	case *ssa.UnOp:
		if value.Op != token.MUL { return nil, false }
		if text, ok := flow.embedded[value.X]; ok { return []string{text}, true }
		var known bool
		sources, known = flow.stored(value.X, map[ssa.Value]bool{})
		if !known { return nil, false }
	case *ssa.BinOp:
		if value.Op != token.ADD { return nil, false }
		left, known := flow.texts(value.X, seen)
		if !known { return nil, false }
		right, known := flow.texts(value.Y, seen)
		if !known || len(left)*len(right) > 16 { return nil, false }
		var texts []string
		for _, a := range left { for _, b := range right { texts = append(texts, a+b) } }
		return sortedUnique(texts), true
	default:
		return nil, false
	}
	if len(sources) == 0 { return nil, false }
	var texts []string
	for _, source := range sources {
		part, known := flow.texts(source, seen)
		if !known { return nil, false }
		texts = append(texts, part...)
	}
	return sortedUnique(texts), true
}

func (flow *valueFlow) callees(value ssa.Value, seen map[ssa.Value]bool) ([]callable, bool) {
	if value == nil || seen[value] { return nil, false }
	seen[value] = true
	defer delete(seen, value)
	var sources []ssa.Value
	switch value := value.(type) {
	case *ssa.Function:
		return []callable{{function: value}}, true
	case *ssa.MakeClosure:
		fn, ok := value.Fn.(*ssa.Function)
		return []callable{{function: fn, bindings: value.Bindings}}, ok
	case *ssa.FreeVar:
		sources = flow.captures(value)
	case *ssa.Phi:
		sources = value.Edges
	case *ssa.UnOp:
		if value.Op != token.MUL { return nil, false }
		var known bool
		sources, known = flow.stored(value.X, map[ssa.Value]bool{})
		if !known { return nil, false }
	default:
		return nil, false
	}
	if len(sources) == 0 { return nil, false }
	var result []callable
	for _, source := range sources {
		part, known := flow.callees(source, seen)
		if !known { return nil, false }
		result = append(result, part...)
	}
	return result, true
}

func (flow *valueFlow) identity(value ssa.Value, seen map[ssa.Value]bool) (ssa.Value, bool) {
	if value == nil || seen[value] { return nil, false }
	seen[value] = true
	defer delete(seen, value)
	var sources []ssa.Value
	switch value := value.(type) {
	case *ssa.FreeVar:
		sources = flow.captures(value)
	case *ssa.UnOp:
		if value.Op != token.MUL { return nil, false }
		var known bool
		sources, known = flow.stored(value.X, map[ssa.Value]bool{})
		if !known { return nil, false }
	case *ssa.Phi:
		sources = value.Edges
	case *ssa.ChangeType:
		sources = []ssa.Value{value.X}
	case *ssa.MakeInterface:
		sources = []ssa.Value{value.X}
	case *ssa.ChangeInterface:
		sources = []ssa.Value{value.X}
	default:
		return value, true
	}
	var identity ssa.Value
	for _, source := range sources {
		current, known := flow.identity(source, seen)
		if !known || identity != nil && identity != current { return nil, false }
		identity = current
	}
	return identity, identity != nil
}

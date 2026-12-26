package contractsource

import (
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/tables/sqlsites"
	"golang.org/x/tools/go/ssa"
)

// InventoryKind distinguishes source bodies, initializers and callable uses.
type InventoryKind string

const (
	InventoryBody            InventoryKind = "body"
	InventoryDeclaration     InventoryKind = "declaration"
	InventoryInitializer     InventoryKind = "initializer"
	InventoryCall            InventoryKind = "call"
	InventoryFunctionValue   InventoryKind = "function_value"
	InventoryFunctionAddress InventoryKind = "function_address"
)

// InventoryKey identifies a half-open byte span in a verified canonical source file.
type InventoryKey struct {
	Kind        InventoryKind     `json:"kind"`
	Package     string            `json:"package"`
	Source      string            `json:"source"`
	Start       int               `json:"start"`
	End         int               `json:"end"`
	Lexical     string            `json:"lexical"`
	Declaration PrimitiveFunction `json:"declaration"`
	Target      PrimitiveFunction `json:"target"`
	Signature   string            `json:"signature"`
}

// InventoryEntry retains a source obligation even when lowering emits no instructions for it.
// Dynamic and Bodyless are semantic obligations, not evidence of absent effects.
type InventoryEntry struct {
	Key          InventoryKey                `json:"key"`
	Execution    *sqlsites.ExecutionArgument `json:"execution,omitempty"`
	Dynamic      bool                        `json:"dynamic,omitempty"`
	Bodyless     bool                        `json:"bodyless,omitempty"`
	Unmapped     bool                        `json:"unmapped,omitempty"`
	Function     *ssa.Function               `json:"-"`
	Instructions []ssa.Instruction           `json:"-"`
}

// ExecutionInventory binds source obligations and their compiler bodies to one verified load.
type ExecutionInventory struct {
	Inputs    Inputs           `json:"inputs"`
	Entries   []InventoryEntry `json:"entries"`
	Functions []*ssa.Function  `json:"-"`
}

type inventoryBuilder struct {
	result       ExecutionInventory
	entries      map[InventoryKey]int
	functions    map[*ssa.Function]*inventorySyntax
	initializers map[*ssa.Function]bool
	wrappers     map[*ssa.Function]InventoryKey
	queue        []*ssa.Function
}

// BuildInventory enumerates every imported source declaration, initializer and anonymous body.
// It maps SSA executions without using call reachability to select source bodies.
func BuildInventory(program *Program) (ExecutionInventory, error) {
	b := inventoryBuilder{
		entries: make(map[InventoryKey]int), functions: make(map[*ssa.Function]*inventorySyntax),
		initializers: make(map[*ssa.Function]bool), wrappers: make(map[*ssa.Function]InventoryKey),
	}
	pkgs, err := inventoryPackages(program)
	if err != nil {
		return b.result, err
	}
	if program.SSA == nil || program.SSA.Fset == nil {
		return b.result, fmt.Errorf("inventory: a built SSA program is required")
	}
	b.result.Inputs = program.Inputs
	var failures []error
	for _, pkg := range pkgs {
		if pkg.Types == types.Unsafe {
			continue
		}
		x, err := newInventorySyntax(program, pkg)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		ssaPackage := program.SSA.Package(pkg.Types)
		if ssaPackage == nil || ssaPackage.Prog != program.SSA {
			failures = append(failures, fmt.Errorf("inventory: %s has no compiler package mapping", pkg.PkgPath))
			continue
		}
		initializer := ssaPackage.Func("init")
		if initializer == nil || initializer.Synthetic != "package initializer" || initializer.Syntax() != nil || len(initializer.Blocks) == 0 {
			failures = append(failures, fmt.Errorf("inventory: %s has no compiler initializer body mapping", pkg.PkgPath))
		} else {
			b.initializers[initializer] = true
			if err := b.function(x, initializer); err != nil {
				failures = append(failures, err)
			} else {
				for _, initialized := range pkg.TypesInfo.InitOrder {
					if initialized == nil || initialized.Rhs == nil {
						failures = append(failures, fmt.Errorf("inventory: %s has a missing initializer mapping", pkg.PkgPath))
						continue
					}
					entry, err := x.initializer(initialized.Rhs)
					if err != nil {
						failures = append(failures, err)
						continue
					}
					entry.Function = initializer
					if err := b.add(entry); err != nil {
						failures = append(failures, err)
						continue
					}
					if err := b.source(x, initializer, initialized.Rhs); err != nil {
						failures = append(failures, err)
					}
				}
			}
		}
		var definitions []*ast.Ident
		for ident, object := range pkg.TypesInfo.Defs {
			if _, ok := object.(*types.Func); ok {
				definitions = append(definitions, ident)
			}
		}
		slices.SortFunc(definitions, func(a, b *ast.Ident) int {
			if a.Pos() < b.Pos() {
				return -1
			}
			if a.Pos() > b.Pos() {
				return 1
			}
			return 0
		})
		for _, ident := range definitions {
			fn := pkg.TypesInfo.Defs[ident].(*types.Func)
			decl, sourceDeclaration := x.parents[ident].(*ast.FuncDecl)
			if !sourceDeclaration {
				if fn.Signature().Recv() != nil && types.IsInterface(fn.Signature().Recv().Type()) {
					continue
				}
				failures = append(failures, fmt.Errorf("inventory: %s has an unmatched function declaration %s", pkg.PkgPath, fn.FullName()))
				continue
			}
			body := program.SSA.FuncValue(fn)
			if body == nil || body.Object() != fn || body.Syntax() != decl || body.Origin() != nil || body.Synthetic != "" {
				failures = append(failures, fmt.Errorf("inventory: %s has no unambiguous source-to-SSA body mapping", fn.FullName()))
				continue
			}
			if err := b.function(x, body); err != nil {
				failures = append(failures, err)
			}
		}
	}
	if err := errors.Join(failures...); err != nil {
		return b.result, err
	}
	for _, fn := range b.queue {
		if err := b.instructions(b.functions[fn], fn); err != nil {
			failures = append(failures, err)
		}
	}
	if err := errors.Join(failures...); err != nil {
		return b.result, err
	}
	for i := range b.result.Entries {
		entry := &b.result.Entries[i]
		entry.Unmapped = (entry.Key.Kind == InventoryCall || entry.Key.Kind == InventoryFunctionValue || entry.Key.Kind == InventoryFunctionAddress) && len(entry.Instructions) == 0
	}
	sortInventory(b.result.Entries)
	slices.SortFunc(b.result.Functions, func(a, c *ssa.Function) int {
		if a.Pos() < c.Pos() {
			return -1
		}
		if a.Pos() > c.Pos() {
			return 1
		}
		return 0
	})
	if err := verifyInventoryEntries(program, b.result); err != nil {
		return b.result, err
	}
	return b.result, nil
}

func (b *inventoryBuilder) add(entry InventoryEntry) error {
	if _, exists := b.entries[entry.Key]; exists {
		return fmt.Errorf("inventory: duplicate source-to-SSA entry %+v", entry.Key)
	}
	b.entries[entry.Key] = len(b.result.Entries)
	b.result.Entries = append(b.result.Entries, entry)
	return nil
}

func (b *inventoryBuilder) function(x *inventorySyntax, fn *ssa.Function) error {
	if fn == nil || fn.Prog != x.program.SSA {
		return fmt.Errorf("inventory: %s has a missing compiler function mapping", x.pkg.PkgPath)
	}
	if previous, exists := b.functions[fn]; exists {
		if previous != x {
			return fmt.Errorf("inventory: ambiguous compiler function mapping for %s", fn)
		}
		return nil
	}
	b.functions[fn] = x
	b.queue = append(b.queue, fn)
	b.result.Functions = append(b.result.Functions, fn)
	if !b.initializers[fn] {
		syntax := fn.Syntax()
		if syntax == nil || fn.Origin() != nil {
			return fmt.Errorf("inventory: %s has an unsupported synthetic or generic origin mapping", fn)
		}
		entry, err := x.body(syntax)
		if err != nil {
			return err
		}
		if !entry.Bodyless && len(fn.Blocks) == 0 || entry.Bodyless && len(fn.Blocks) != 0 {
			return fmt.Errorf("inventory: %s has a missing or inconsistent compiler body mapping", fn)
		}
		entry.Function = fn
		if err := b.add(entry); err != nil {
			return err
		}
		switch syntax := syntax.(type) {
		case *ast.FuncDecl:
			if syntax.Body != nil {
				if err := b.source(x, fn, syntax.Body); err != nil {
					return err
				}
			}
		case *ast.FuncLit:
			if err := b.source(x, fn, syntax.Body); err != nil {
				return err
			}
		case *ast.RangeStmt:
			if fn.Synthetic != "range-over-func yield" {
				return fmt.Errorf("inventory: %s has an unsupported range body mapping", fn)
			}
			if err := b.source(x, fn, syntax.Body); err != nil {
				return err
			}
		default:
			return fmt.Errorf("inventory: %s has an unsupported source body %T", fn, syntax)
		}
	}
	var failures []error
	for _, child := range fn.AnonFuncs {
		if child == nil || child.Parent() != fn || child.Syntax() == nil {
			failures = append(failures, fmt.Errorf("inventory: %s has a missing or ambiguous anonymous body mapping", fn))
			continue
		}
		if err := b.function(x, child); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (b *inventoryBuilder) source(x *inventorySyntax, fn *ssa.Function, root ast.Node) error {
	var failure error
	ast.Inspect(root, func(node ast.Node) bool {
		if node == nil || failure != nil {
			return false
		}
		if expr, ok := node.(ast.Expr); ok && x.runtime(expr) {
			entry, include, err := x.functionValue(expr)
			if err != nil {
				failure = err
				return false
			}
			if include {
				entry.Function = fn
				failure = b.add(entry)
			}
		}
		switch node := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.RangeStmt:
			if inventorySignature(x.pkg.TypesInfo.TypeOf(node.X)) != nil {
				entry, err := x.iterator(node)
				if err != nil {
					failure = err
					return false
				}
				entry.Function = fn
				failure = b.add(entry)
				if failure == nil {
					failure = b.source(x, fn, node.X)
				}
				return false
			}
		case *ast.CallExpr:
			if x.runtime(node) {
				entry, include, err := x.call(node)
				if err != nil {
					failure = err
					return false
				}
				if include {
					entry.Function = fn
					failure = b.add(entry)
				}
			}
		}
		return failure == nil
	})
	return failure
}

func (b *inventoryBuilder) attach(entry InventoryEntry, fn *ssa.Function, instruction ssa.Instruction) error {
	index, ok := b.entries[entry.Key]
	if !ok {
		return fmt.Errorf("inventory: unmatched SSA execution in %s at %+v", fn, entry.Key)
	}
	mapped := &b.result.Entries[index]
	if mapped.Function != fn {
		return fmt.Errorf("inventory: ambiguous lexical SSA mapping in %s at %+v", fn, entry.Key)
	}
	for _, previous := range mapped.Instructions {
		if previous == instruction {
			return fmt.Errorf("inventory: duplicate SSA instruction mapping in %s at %+v", fn, entry.Key)
		}
		if _, call := instruction.(ssa.CallInstruction); call {
			if _, priorCall := previous.(ssa.CallInstruction); priorCall {
				return fmt.Errorf("inventory: ambiguous SSA call mapping in %s at %+v", fn, entry.Key)
			}
		}
	}
	mapped.Instructions = append(mapped.Instructions, instruction)
	return nil
}

func (b *inventoryBuilder) instructions(x *inventorySyntax, fn *ssa.Function) error {
	for _, block := range fn.Blocks {
		if block == nil || block.Parent() != fn {
			return fmt.Errorf("inventory: %s has a missing compiler block mapping", fn)
		}
		for _, instruction := range block.Instrs {
			if instruction == nil || instruction.Parent() != fn {
				return fmt.Errorf("inventory: %s has a missing compiler instruction mapping", fn)
			}
			if debug, ok := instruction.(*ssa.DebugRef); ok {
				expr := debug.Expr
				if debug.IsAddr && expr != nil {
					expr = x.reference(expr)
				}
				if expr == nil || !x.runtime(expr) {
					continue
				}
				entry, include, err := x.functionValue(expr)
				if err != nil {
					return err
				}
				if include {
					address := entry.Key.Kind == InventoryFunctionAddress
					if debug.IsAddr != address {
						continue
					}
					if address {
						pointer, ok := debug.X.Type().Underlying().(*types.Pointer)
						if !ok || !types.Identical(pointer.Elem(), x.pkg.TypesInfo.TypeOf(expr)) {
							return fmt.Errorf("inventory: callable address has a different compiler type in %s at %+v", fn, entry.Key)
						}
					}
					if err := b.attach(entry, fn, instruction); err != nil {
						return err
					}
					if !address {
						if err := b.wrapper(entry.Key, debug.X); err != nil {
							return err
						}
					}
				}
				continue
			}
			call, ok := instruction.(ssa.CallInstruction)
			if !ok {
				continue
			}
			common := call.Common()
			if _, builtin := common.Value.(*ssa.Builtin); builtin {
				continue
			}
			if !common.Pos().IsValid() {
				if b.initializers[fn] {
					callee := common.StaticCallee()
					if callee != nil && callee.Pkg != nil {
						if callee == callee.Pkg.Func("init") && b.initializers[callee] {
							continue
						}
						if obj, ok := callee.Object().(*types.Func); ok && obj.Name() == "init" && obj.Pkg() == x.pkg.Types && obj.Signature().Recv() == nil && b.functions[callee] == x {
							continue
						}
						if callee.Pkg.Pkg == types.Unsafe && callee == callee.Pkg.Func("init") {
							continue
						}
					}
				}
				if len(common.Args) == 1 {
					if closure, ok := common.Args[0].(*ssa.MakeClosure); ok {
						if yield, ok := closure.Fn.(*ssa.Function); ok && yield.Parent() == fn && yield.Synthetic == "range-over-func yield" {
							if syntax, ok := yield.Syntax().(*ast.RangeStmt); ok {
								entry, err := x.iterator(syntax)
								if err != nil {
									return err
								}
								if err := b.attach(entry, fn, instruction); err != nil {
									return err
								}
								continue
							}
						}
					}
				}
				return fmt.Errorf("inventory: %s has an unsupported synthetic execution mapping", fn)
			}
			syntax := x.calls[common.Pos()]
			if syntax == nil {
				return fmt.Errorf("inventory: %s has no source call mapping at %s", fn, x.pkg.Fset.PositionFor(common.Pos(), false))
			}
			entry, include, err := x.call(syntax)
			if err != nil {
				return err
			}
			if !include {
				return fmt.Errorf("inventory: %s has an unmatched non-call compiler execution", fn)
			}
			if err := b.attach(entry, fn, instruction); err != nil {
				return err
			}
			if err := b.wrapper(entry.Key, common.Value); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *inventoryBuilder) wrapper(key InventoryKey, value ssa.Value) error {
	if closure, ok := value.(*ssa.MakeClosure); ok {
		value = closure.Fn
	}
	fn, ok := value.(*ssa.Function)
	if !ok || fn.Synthetic == "" || fn.Syntax() != nil && fn.Origin() == nil {
		return nil
	}
	if origin := fn.Origin(); origin != nil {
		if fn.Syntax() != origin.Syntax() || b.functions[origin] == nil {
			return fmt.Errorf("inventory: %s has an unsupported generic origin mapping", fn)
		}
		return nil
	}
	object, ok := fn.Object().(*types.Func)
	if key.Target == (PrimitiveFunction{}) && ok {
		key.Target = inventoryFunction(object)
	}
	if !ok || inventoryFunction(object) != key.Target {
		return fmt.Errorf("inventory: %s has an unsupported synthetic callable origin mapping", fn)
	}
	if previous, exists := b.wrappers[fn]; exists {
		if previous.Target != key.Target {
			return fmt.Errorf("inventory: %s has an ambiguous synthetic callable origin mapping", fn)
		}
		return nil
	}
	calls := 0
	for _, block := range fn.Blocks {
		for _, instruction := range block.Instrs {
			call, ok := instruction.(ssa.CallInstruction)
			if !ok {
				continue
			}
			common := call.Common()
			if builtin, ok := common.Value.(*ssa.Builtin); ok && builtin.Name() == "ssa:wrapnilchk" {
				continue
			}
			target := common.Method
			if callee := common.StaticCallee(); callee != nil {
				target, _ = callee.Object().(*types.Func)
			}
			if target == nil || inventoryFunction(target) != key.Target || common.Pos() != token.NoPos {
				return fmt.Errorf("inventory: %s has an unmatched synthetic execution mapping", fn)
			}
			calls++
		}
	}
	if calls != 1 {
		return fmt.Errorf("inventory: %s has a missing or ambiguous synthetic execution mapping", fn)
	}
	b.wrappers[fn] = key
	return nil
}

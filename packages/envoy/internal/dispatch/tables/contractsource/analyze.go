package contractsource

import (
	"cmp"
	"fmt"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables/sqlsites"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
)

type analyzer struct {
	program   *Program
	model     primitiveModel
	manifest  Manifest
	functions map[*ssa.Function]bool
	queue     []*ssa.Function
}

func newAnalyzer(program *Program) *analyzer {
	return &analyzer{
		program:   program,
		model:     newPrimitiveModel(program),
		manifest:  Manifest{Inputs: program.Inputs},
		functions: make(map[*ssa.Function]bool),
	}
}

// Analyze records fixed execution dependencies and preserves unresolved execution paths.
func Analyze(program *Program) (Manifest, error) {
	if program == nil || program.SSA == nil || program.SSA.Fset == nil {
		return Manifest{}, fmt.Errorf("analyze: a loaded SSA program is required")
	}
	inventory, err := BuildInventory(program)
	if err != nil {
		return Manifest{}, fmt.Errorf("execution inventory: %w", err)
	}
	if err := VerifyInventory(program, inventory); err != nil {
		return Manifest{}, fmt.Errorf("execution inventory coverage: %w", err)
	}
	a := newAnalyzer(program)
	for _, entry := range inventory.Entries {
		if entry.Unmapped {
			a.manifest.Unknown = append(a.manifest.Unknown, fmt.Sprintf("%s:%d-%d (%s): source execution has no compiler instruction mapping", entry.Key.Source, entry.Key.Start, entry.Key.End, entry.Key.Lexical))
		}
		if entry.Key.Kind == InventoryFunctionAddress {
			pos := entry.Function.Pos()
			if len(entry.Instructions) != 0 {
				pos = entry.Instructions[0].Pos()
			}
			a.unknown(entry.Function, pos, "callable address alias and escape effects are unresolved")
		}
	}
	packages.Visit(program.SourcePackages, nil, func(pkg *packages.Package) {
		a.manifest.Packages = append(a.manifest.Packages, pkg.PkgPath)
		for _, file := range pkg.CompiledGoFiles {
			a.manifest.Sources = append(a.manifest.Sources, a.source(file))
		}
		for _, file := range pkg.EmbedFiles {
			a.manifest.Sources = append(a.manifest.Sources, a.source(file))
		}
	})
	for _, fn := range inventory.Functions {
		a.function(fn)
	}
	if len(a.manifest.Packages) == 0 {
		a.manifest.Unknown = append(a.manifest.Unknown, "no source packages were analyzed")
	}
	a.drain()
	a.manifest.Packages = sortedUnique(a.manifest.Packages)
	a.manifest.Sources = sortedUnique(a.manifest.Sources)
	a.manifest.Unknown = sortedUnique(a.manifest.Unknown)
	slices.SortFunc(a.manifest.Sites, func(x, y Site) int {
		if c := compareLocations(x.Location, y.Location); c != 0 {
			return c
		}
		return strings.Compare(strings.Join(x.Unknown, "\n"), strings.Join(y.Unknown, "\n"))
	})
	slices.SortFunc(a.manifest.Effects, func(x, y PrimitiveEffect) int {
		if c := compareLocations(x.Location, y.Location); c != 0 {
			return c
		}
		return strings.Compare(fmt.Sprint(x.Function, x.Callbacks), fmt.Sprint(y.Function, y.Callbacks))
	})
	return a.manifest, nil
}

func compareLocations(x, y Location) int {
	if c := strings.Compare(x.File, y.File); c != 0 {
		return c
	}
	if c := cmp.Compare(x.Line, y.Line); c != 0 {
		return c
	}
	return strings.Compare(x.Function, y.Function)
}

func (a *analyzer) drain() {
	for index := 0; index < len(a.queue); index++ {
		a.scan(a.queue[index])
	}
}

func (a *analyzer) function(fn *ssa.Function) {
	if fn == nil || a.functions[fn] {
		return
	}
	a.functions[fn] = true
	a.queue = append(a.queue, fn)
	for _, child := range fn.AnonFuncs {
		a.function(child)
	}
}

func (a *analyzer) scan(fn *ssa.Function) {
	if len(fn.Blocks) == 0 {
		a.unknown(fn, fn.Pos(), "function body is unavailable")
		return
	}
	var operands [16]*ssa.Value
	for _, block := range fn.Blocks {
		for _, instruction := range block.Instrs {
			if _, debug := instruction.(*ssa.DebugRef); debug {
				continue
			}
			var common *ssa.CallCommon
			if call, ok := instruction.(ssa.CallInstruction); ok {
				common = call.Common()
				a.call(fn, instruction.Pos(), common)
			}
			for _, operand := range instruction.Operands(operands[:0]) {
				if common != nil && operand == &common.Value {
					continue
				}
				if target, ok := (*operand).(*ssa.Function); ok {
					if obj, ok := target.Object().(*types.Func); ok {
						if _, watched := sqlsites.Execution(obj, nil); watched {
							a.unknown(fn, instruction.Pos(), "execution function used as a value: "+obj.FullName()+"; alias and callback targets are unresolved")
						}
					}
				}
			}
		}
	}
}

func (a *analyzer) call(fn *ssa.Function, pos token.Pos, common *ssa.CallCommon) {
	if _, builtin := common.Value.(*ssa.Builtin); builtin {
		return
	}
	var obj *types.Func
	var recv types.Type
	offset := 0
	callee := common.StaticCallee()
	if common.IsInvoke() {
		obj, recv = common.Method, common.Value.Type()
	} else if callee != nil {
		obj, _ = callee.Object().(*types.Func)
		if obj != nil && obj.Signature().Recv() != nil {
			offset = len(common.Args) - obj.Signature().Params().Len()
			recv = obj.Signature().Recv().Type()
			if offset == 1 {
				recv = common.Args[0].Type()
			}
		}
	}
	argument, watched := sqlsites.Execution(obj, recv)
	if !watched && obj != nil && recv != nil {
		argument, watched = sqlsites.Execution(obj, nil)
	}
	if watched {
		site := Site{Location: a.location(fn, pos)}
		index := argument.Index + offset
		if offset < 0 || offset > 1 || index < 0 || index >= len(common.Args) {
			site.Unknown = []string{"typed execution arguments do not match the compiler method signature"}
		} else {
			switch argument.Kind {
			case sqlsites.StatementArgument:
				if text, ok := constantSQL(common.Args[index]); ok {
					site.Dependencies, site.Unknown = sqlDependencies(text)
				} else {
					site.Unknown = []string{"SQL argument is unresolved: " + common.Args[index].String()}
				}
			case sqlsites.IdentifierArgument:
				site.Unknown = []string{"identifier execution requires unresolved aggregate and alias facts"}
			case sqlsites.BatchArgument:
				site.Unknown = []string{"batch execution requires unresolved queue identity and callback facts"}
			default:
				site.Unknown = []string{"execution argument kind is unsupported"}
			}
		}
		if common.IsInvoke() {
			site.Unknown = append(site.Unknown, "effective SQL is unresolved: the receiver implementation and its query transformations are unproved")
		} else {
			site.Unknown = append(site.Unknown, "effective SQL is unresolved: driver callbacks, rewriting and prepared-session state are unproved")
		}
		a.manifest.Sites = append(a.manifest.Sites, site)
		return
	}
	if callee != nil {
		if len(callee.Blocks) == 0 {
			a.boundary(fn, pos, common, callee)
			return
		}
		if callee.Origin() != nil && a.functions[callee.Origin()] || obj != nil && a.functions[a.program.SSA.FuncValue(obj)] {
			return
		}
		a.function(callee)
		return
	}
	a.unknown(fn, pos, "dynamic callee is unresolved: "+common.Value.String())
}

func (a *analyzer) source(file string) string {
	if relative, err := filepath.Rel(a.program.Root, file); err == nil {
		return filepath.ToSlash(relative)
	}
	return filepath.ToSlash(file)
}

func (a *analyzer) location(fn *ssa.Function, pos token.Pos) Location {
	position := a.program.SSA.Fset.PositionFor(pos, false)
	return Location{File: a.source(position.Filename), Line: position.Line, Function: fn.String()}
}

func (a *analyzer) unknown(fn *ssa.Function, pos token.Pos, reason string) {
	a.manifest.Sites = append(a.manifest.Sites, Site{Location: a.location(fn, pos), Unknown: []string{reason}})
}

func sortedUnique(values []string) []string {
	slices.Sort(values)
	return slices.Compact(values)
}

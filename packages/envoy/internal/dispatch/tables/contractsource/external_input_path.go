package contractsource

import (
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/ssa"
)

type externalFileProof struct {
	proof  *externalInputProof
	seen   map[ssa.Value]bool
	opened bool
}

func (file *externalFileProof) visit(value ssa.Value) bool {
	defer file.proof.leave()
	if !file.proof.enter() {
		return false
	}
	if file.seen[value] {
		return true
	}
	file.seen[value] = true
	if literal, ok := value.(*ssa.Const); ok {
		return literal.Value == nil
	}
	if !file.proof.step() || !file.origin(value) {
		return false
	}
	for _, use := range *value.Referrers() {
		if !file.proof.step() || !file.use(value, use) {
			return false
		}
	}
	return true
}

func (file *externalFileProof) origin(value ssa.Value) bool {
	switch value := value.(type) {
	case *ssa.Alloc:
		return true
	case *ssa.UnOp:
		return value.Op == token.MUL && file.visit(value.X)
	case *ssa.Extract:
		call, ok := value.Tuple.(*ssa.Call)
		if !ok || value.Index != 0 || !file.proof.standard(call.Common(), "os", "", "Open") {
			return false
		}
		file.opened = true
		return file.proof.operatorPath(call.Common().Args[0])
	case *ssa.MakeInterface, *ssa.ChangeInterface, *ssa.FreeVar, *ssa.Parameter, *ssa.Phi:
		sources, known := file.proof.analyzer.flow.sources(value)
		for _, source := range sources {
			if !file.visit(source) {
				return false
			}
		}
		return known && len(sources) != 0
	}
	return false
}

func (file *externalFileProof) use(value ssa.Value, use ssa.Instruction) bool {
	switch use := use.(type) {
	case *ssa.DebugRef, *ssa.BinOp:
		return true
	case *ssa.Store:
		if use.Addr == value {
			return file.visit(use.Val)
		}
		return file.visit(use.Addr)
	case *ssa.UnOp:
		return file.visit(use)
	case *ssa.MakeInterface:
		return file.visit(use)
	case *ssa.ChangeInterface:
		return file.visit(use)
	case *ssa.Phi:
		return file.visit(use)
	case *ssa.MakeClosure:
		function, ok := use.Fn.(*ssa.Function)
		if !ok || closureEscapes(use) {
			return false
		}
		for index, binding := range use.Bindings {
			if binding == value && !file.visit(function.FreeVars[index]) {
				return false
			}
		}
		return true
	case ssa.CallInstruction:
		common := use.Common()
		if file.proof.standard(common, "os", "File", "Close") || file.proof.standard(common, "encoding/json", "", "NewDecoder") {
			return true
		}
		function := common.StaticCallee()
		if function == nil || !file.proof.analyzer.flow.isApplication(function) || len(function.Blocks) == 0 || len(common.Args) != len(function.Params) {
			return false
		}
		for index, argument := range common.Args {
			if argument == value && !file.visit(function.Params[index]) {
				return false
			}
		}
		return true
	}
	return false
}

type externalPathProof struct {
	proof    *externalInputProof
	values   []ssa.Value
	seen     map[ssa.Value]bool
	route    []*ssa.CallCommon
	routes   [][]*ssa.CallCommon
	selected map[*ssa.CallCommon][]*ssa.Function
}

func (proof *externalInputProof) operatorPath(value ssa.Value) bool {
	path := &externalPathProof{proof: proof, seen: map[ssa.Value]bool{}, selected: map[*ssa.CallCommon][]*ssa.Function{}}
	return path.derived(value, map[ssa.Value]bool{}) && path.contained()
}

func (path *externalPathProof) track(value ssa.Value) {
	if !path.seen[value] {
		path.seen[value] = true
		path.values = append(path.values, value)
	}
}

func (path *externalPathProof) derived(value ssa.Value, active map[ssa.Value]bool) bool {
	if active[value] || len(active) >= externalInputDepth || !path.proof.step() {
		return false
	}
	active[value] = true
	defer delete(active, value)
	path.track(value)
	var sources []ssa.Value
	switch value := value.(type) {
	case *ssa.UnOp:
		if value.Op != token.MUL {
			return false
		}
		switch address := value.X.(type) {
		case *ssa.IndexAddr:
			sources = []ssa.Value{address.X}
		case *ssa.Global:
			return path.arguments(value, address)
		}
	case *ssa.Slice:
		sources = []ssa.Value{value.X}
	case *ssa.ChangeType:
		sources = []ssa.Value{value.X}
	case *ssa.Phi:
		sources = value.Edges
	case *ssa.Parameter:
		return path.parameter(value, active)
	}
	for _, source := range sources {
		if !path.derived(source, active) {
			return false
		}
	}
	return len(sources) != 0
}

func (path *externalPathProof) parameter(parameter *ssa.Parameter, active map[ssa.Value]bool) bool {
	flow, function := path.proof.analyzer.flow, parameter.Parent()
	position := slices.Index(function.Params, parameter)
	calls, known := flow.callers(function)
	if !known || position < 0 {
		return false
	}
	for _, common := range calls {
		if len(common.Args) != len(function.Params) {
			return false
		}
		argument := common.Args[position]
		route := path.route
		if call := flow.registries().calls[common]; call != nil {
			if !call.excludes(argument) {
				return false
			}
			path.selected[common] = append(path.selected[common], function)
			path.route = append(slices.Clone(route), common)
		}
		derived := path.derived(argument, active)
		path.route = route
		if !derived {
			return false
		}
	}
	return len(calls) != 0
}

func (path *externalPathProof) arguments(load *ssa.UnOp, global *ssa.Global) bool {
	object, ok := global.Object().(*types.Var)
	if !ok || object.Name() != "Args" || object.Pkg() == nil || object.Pkg().Path() != "os" || !path.proof.toolchain(object) || load.Parent().Pkg == nil {
		return false
	}
	linked := map[*types.Package]bool{}
	entry := load.Parent().Pkg.Pkg
	if entry.Name() == "main" {
		externalImports(entry, linked)
	}
	for _, reference := range path.proof.analyzer.flow.globalRefs[global] {
		pkg := reference.Parent().Pkg
		if pkg == nil || !path.proof.step() {
			return false
		}
		if entry.Name() == "main" && !linked[pkg.Pkg] {
			continue
		}
		other, ok := reference.(*ssa.UnOp)
		if !ok || other.Op != token.MUL {
			return false
		}
		path.track(other)
	}
	path.routes = append(path.routes, path.route)
	return true
}

func externalImports(pkg *types.Package, linked map[*types.Package]bool) {
	if linked[pkg] {
		return
	}
	linked[pkg] = true
	for _, imported := range pkg.Imports() {
		externalImports(imported, linked)
	}
}

func (path *externalPathProof) contained() bool {
	for index := 0; index < len(path.values); index++ {
		value := path.values[index]
		for _, use := range *value.Referrers() {
			if !path.proof.step() || !path.use(value, use) {
				return false
			}
		}
	}
	return true
}

func (path *externalPathProof) use(value ssa.Value, use ssa.Instruction) bool {
	switch use := use.(type) {
	case *ssa.DebugRef:
		return true
	case *ssa.BinOp:
		if use.Op == token.ADD {
			path.track(use)
		}
		return true
	case *ssa.Phi:
		path.track(use)
		return true
	case *ssa.ChangeType:
		path.track(use)
		return true
	case *ssa.Slice:
		path.track(use)
		return true
	case *ssa.IndexAddr:
		for _, reference := range *use.Referrers() {
			switch reference := reference.(type) {
			case *ssa.DebugRef:
			case *ssa.UnOp:
				path.track(reference)
			default:
				return false
			}
		}
		return true
	case *ssa.MakeInterface:
		return path.formatted(use)
	case ssa.CallInstruction:
		return path.call(value, use)
	}
	return false
}

func (path *externalPathProof) call(value ssa.Value, instruction ssa.CallInstruction) bool {
	common := instruction.Common()
	if builtin, ok := common.Value.(*ssa.Builtin); ok {
		return builtin.Name() == "len"
	}
	if path.proof.standard(common, "os", "", "Open") {
		return true
	}
	targets := []*ssa.Function{common.StaticCallee()}
	if targets[0] == nil {
		targets = path.dispatched(common)
	}
	for _, target := range targets {
		if !path.proof.analyzer.flow.isApplication(target) || len(target.Blocks) == 0 || len(common.Args) != len(target.Params) {
			return false
		}
		for index, argument := range common.Args {
			if argument == value {
				path.track(target.Params[index])
			}
		}
	}
	return len(targets) != 0
}

func (path *externalPathProof) dispatched(common *ssa.CallCommon) []*ssa.Function {
	call := path.proof.analyzer.flow.registries().calls[common]
	if call == nil {
		return nil
	}
	elsewhere := slices.ContainsFunc(path.routes, func(route []*ssa.CallCommon) bool { return !slices.Contains(route, common) })
	if !elsewhere && len(path.routes) != 0 && path.once(common, 0) {
		return path.selected[common]
	}
	targets := make([]*ssa.Function, len(call.model.rows))
	for index, row := range call.model.rows {
		targets[index] = row.target
	}
	return targets
}

func (path *externalPathProof) once(common *ssa.CallCommon, depth int) bool {
	if !path.proof.step() {
		return false
	}
	call, ok := path.proof.index.sites[common].(*ssa.Call)
	if !ok || depth > externalPathLimit || path.repeats(call.Block()) {
		return false
	}
	function, flow := call.Parent(), path.proof.analyzer.flow
	if function.Parent() != nil || function.Pkg == nil || function.Signature.Recv() != nil || flow.escaped[function] || externalExported(function) {
		return false
	}
	calls := flow.staticCalls[function]
	if function.Name() == "main" && function.Pkg.Pkg.Name() == "main" {
		return len(calls) == 0
	}
	return len(calls) == 1 && path.once(calls[0], depth+1)
}

func (path *externalPathProof) repeats(block *ssa.BasicBlock) bool {
	seen := map[*ssa.BasicBlock]bool{}
	pending := slices.Clone(block.Succs)
	for len(pending) != 0 {
		next := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if next == block || !path.proof.step() {
			return true
		}
		if !seen[next] {
			seen[next] = true
			pending = append(pending, next.Succs...)
		}
	}
	return false
}

func (path *externalPathProof) formatted(boxed *ssa.MakeInterface) bool {
	for _, reference := range *boxed.Referrers() {
		if _, debug := reference.(*ssa.DebugRef); debug {
			continue
		}
		store, ok := reference.(*ssa.Store)
		if !ok {
			return false
		}
		element, ok := store.Addr.(*ssa.IndexAddr)
		if !ok {
			return false
		}
		list, ok := element.X.(*ssa.Alloc)
		if !ok {
			return false
		}
		for _, use := range *list.Referrers() {
			if !path.proof.step() || !path.printed(use) {
				return false
			}
		}
	}
	return true
}

func (path *externalPathProof) printed(use ssa.Instruction) bool {
	switch use := use.(type) {
	case *ssa.DebugRef:
		return true
	case *ssa.IndexAddr:
		for _, reference := range *use.Referrers() {
			if _, debug := reference.(*ssa.DebugRef); debug {
				continue
			}
			if store, ok := reference.(*ssa.Store); !ok || store.Addr != use {
				return false
			}
		}
		return true
	case *ssa.Slice:
		for _, reference := range *use.Referrers() {
			if _, debug := reference.(*ssa.DebugRef); debug {
				continue
			}
			call, ok := reference.(ssa.CallInstruction)
			if !ok || !slices.ContainsFunc([]string{"Errorf", "Fprint", "Fprintf", "Fprintln", "Print", "Printf", "Println"}, func(name string) bool {
				return path.proof.standard(call.Common(), "fmt", "", name)
			}) {
				return false
			}
		}
		return true
	}
	return false
}

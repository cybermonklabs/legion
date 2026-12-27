package contractsource

import (
	"fmt"
	"go/token"
	"go/types"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables/sqlsites"
	"golang.org/x/tools/go/ssa"
)

type executionCall struct {
	object   *types.Func
	receiver ssa.Value
	args     []ssa.Value
	argument sqlsites.ExecutionArgument
	source   ssa.CallInstruction
}

type analyzer struct {
	program             *Program
	flow                *valueFlow
	executionCandidates []ssa.CallInstruction
	manifest            Manifest
	operational         map[string]bool
	boundary            string
	externalInputs      *externalInputIndex
	parsed              map[string]bool
	closed              map[*types.Interface]bool
	rewriter            *bool
	declared            []declaredType
	text                *textFlow
	queues              map[ssa.Value][]queuedCall
	sent                map[ssa.Value]bool
}

// queuedCall is an execution that a local batch is given, with the instruction that gives it.
type queuedCall struct {
	executionCall
	instruction ssa.CallInstruction
}

// Analyze records each SQL-capable execution of the selected operational code, unvisited code
// included. It accounts for every inventory entry and judges only those that can execute SQL.
func Analyze(program *Program) (Manifest, error) {
	if program == nil || program.SSA == nil {
		return Manifest{}, fmt.Errorf("analyze: a loaded SSA program is required")
	}
	inventory, err := BuildInventory(program)
	if err != nil {
		return Manifest{}, err
	}
	operational, err := operationalPackages(program)
	if err != nil {
		return Manifest{}, err
	}
	files, err := RepositoryFiles(os.DirFS(program.Root))
	if err != nil {
		return Manifest{}, err
	}
	flow, err := newValueFlow(program, inventory)
	if err != nil {
		return Manifest{}, err
	}
	a := &analyzer{program: program, flow: flow, operational: operational, boundary: driverBoundary(program)}
	for _, instruction := range flow.calls {
		common := instruction.Common()
		if common.IsInvoke() {
			if _, watched := sqlsites.Execution(common.Method, common.Value.Type()); watched {
				a.executionCandidates = append(a.executionCandidates, instruction)
			}
			continue
		}
		var target *ssa.Function
		switch value := common.Value.(type) {
		case *ssa.Function:
			target = value
		case *ssa.MakeClosure:
			target, _ = value.Fn.(*ssa.Function)
		default:
			a.executionCandidates = append(a.executionCandidates, instruction)
			continue
		}
		if target != nil {
			obj, _ := target.Object().(*types.Func)
			if _, watched := sqlsites.Execution(obj, nil); watched {
				a.executionCandidates = append(a.executionCandidates, instruction)
			}
		}
	}
	a.manifest = Manifest{Inputs: program.Inputs, API: APIIdentity(), Files: maps.Clone(program.SourceFiles), RepositoryFiles: files}
	a.driverState(inventory.Functions)
	a.transactionSQLState()
	for _, entry := range inventory.Entries {
		a.manifest.Accounting = append(a.manifest.Accounting, entry.Key)
		if a.selected(entry) {
			a.entry(entry)
		}
	}
	for pkg := range operational {
		a.manifest.Packages = append(a.manifest.Packages, pkg)
	}
	for source := range program.SourceFiles {
		a.manifest.Sources = append(a.manifest.Sources, source)
	}
	a.manifest.Packages = sortedUnique(a.manifest.Packages)
	a.manifest.Sources = sortedUnique(a.manifest.Sources)
	a.manifest.Unknown = sortedUnique(a.manifest.Unknown)
	return a.manifest, nil
}

func (a *analyzer) entry(entry InventoryEntry) {
	var calls []executionCall
	for _, instruction := range entry.Instructions {
		if call, ok := instruction.(ssa.CallInstruction); ok {
			calls = append(calls, a.executions(call)...)
		}
	}
	boundary := a.rawBoundary(entry)
	if entry.Execution == nil && len(calls) == 0 && boundary == "" {
		return
	}
	a.manifest.Executions = append(a.manifest.Executions, entry.Key)
	site := Site{Key: entry.Key, Location: a.location(entry)}
	if boundary != "" {
		site.Unknown = append(site.Unknown, boundary)
	}
	if entry.Execution != nil {
		switch {
		case entry.Unmapped:
			site.Unknown = append(site.Unknown, "typed execution has no compiler instruction mapping")
		case entry.Key.Kind == InventoryFunctionAddress:
			site.Unknown = append(site.Unknown, "SQL-capable callable address has unresolved alias and escape effects")
		case entry.Key.Kind != InventoryCall:
			if !a.functionValueCalled(entry) {
				site.Unknown = append(site.Unknown, "SQL-capable function value has an unresolved caller or escape")
			}
		case len(calls) == 0:
			site.Unknown = append(site.Unknown, "SQL-capable call has an unresolved target")
		}
	}
	for _, call := range calls {
		a.summarize(&site, call)
	}
	site.Statements = sortedUnique(site.Statements)
	site.Unknown = sortedUnique(site.Unknown)
	a.manifest.Sites = append(a.manifest.Sites, site)
}

func (a *analyzer) selected(entry InventoryEntry) bool {
	return judged(entry.Key, a.operational)
}

func (a *analyzer) location(entry InventoryEntry) Location {
	var pos token.Pos
	function := entry.Key.Package + "." + entry.Key.Declaration.Name
	if entry.Function != nil {
		pos, function = entry.Function.Pos(), entry.Function.String()
	}
	if len(entry.Instructions) != 0 && entry.Instructions[0].Pos().IsValid() {
		pos = entry.Instructions[0].Pos()
	}
	line := 0
	if pos.IsValid() {
		line = a.program.SSA.Fset.PositionFor(pos, false).Line
	}
	return Location{File: strings.TrimPrefix(entry.Key.Source, "root/"), Line: line, Function: function}
}

// executions resolves a call to the typed database operations it can perform, including
// operations reached through method values.
func (a *analyzer) executions(source ssa.CallInstruction) []executionCall {
	common := source.Common()
	if common.IsInvoke() {
		argument, watched := sqlsites.Execution(common.Method, common.Value.Type())
		if watched {
			return []executionCall{{object: common.Method, receiver: common.Value, args: common.Args, argument: argument, source: source}}
		}
		return nil
	}
	targets, known := a.flow.callees(common.Value, map[ssa.Value]bool{})
	if !known {
		return nil
	}
	var result []executionCall
	for _, target := range targets {
		obj, ok := target.function.Object().(*types.Func)
		if !ok {
			continue
		}
		argument, watched := sqlsites.Execution(obj, nil)
		if !watched {
			continue
		}
		args := common.Args
		var receiver ssa.Value
		if obj.Signature().Recv() != nil {
			if len(target.bindings) != 0 {
				receiver = target.bindings[0]
			} else if len(args) != 0 {
				receiver, args = args[0], args[1:]
			}
		}
		result = append(result, executionCall{object: obj, receiver: receiver, args: args, argument: argument, source: source})
	}
	return result
}

func (a *analyzer) functionValueCalled(entry InventoryEntry) bool {
	for _, instruction := range entry.Instructions {
		debug, ok := instruction.(*ssa.DebugRef)
		if !ok || debug.IsAddr {
			continue
		}
		if called, ok := a.flow.valueOnlyCalled(debug.X, map[ssa.Value]bool{}); ok && called {
			return true
		}
	}
	return false
}

// delegates reports an application method or function that is itself a typed execution: each of
// its callers is a site of its own.
func (a *analyzer) delegates(obj *types.Func) bool {
	if obj == nil || obj.Pkg() == nil || !a.flow.application[obj.Pkg().Path()] {
		return false
	}
	if _, watched := sqlsites.Execution(obj, nil); !watched {
		return false
	}
	fn := a.program.SSA.FuncValue(obj)
	return fn != nil && len(fn.Blocks) != 0
}

// forwarded reports an argument a delegating wrapper passes through unchanged.
func (a *analyzer) forwarded(value ssa.Value) bool {
	parameter, ok := value.(*ssa.Parameter)
	if !ok {
		return false
	}
	obj, ok := parameter.Parent().Object().(*types.Func)
	if !ok || !a.delegates(obj) {
		return false
	}
	argument, _ := sqlsites.Execution(obj, nil)
	index := slices.Index(parameter.Parent().Params, parameter)
	if obj.Signature().Recv() != nil {
		index--
	}
	return index == argument.Index
}

// driverReceiver establishes positive provenance for an interface receiver: every value it can
// hold is a driver handle or a delegating wrapper.
func (a *analyzer) driverReceiver(value ssa.Value, method string, seen map[ssa.Value]bool) bool {
	if value == nil || seen[value] {
		return false
	}
	seen[value] = true
	defer delete(seen, value)
	if _, iface := value.Type().Underlying().(*types.Interface); !iface {
		if pkg, _ := typeIdentity(value.Type()); apiPackage(pkg) {
			return true
		}
		if obj, _, _ := types.LookupFieldOrMethod(value.Type(), false, nil, method); obj != nil {
			fn, ok := obj.(*types.Func)
			return ok && a.delegates(fn)
		}
		return false
	}
	sources, known := a.flow.sources(value)
	if !known || len(sources) == 0 {
		pkg, _ := typeIdentity(value.Type())
		return apiPackage(pkg)
	}
	for _, source := range sources {
		if !a.driverReceiver(source, method, seen) {
			return false
		}
	}
	return true
}

func (a *analyzer) summarize(site *Site, call executionCall) {
	id := functionIdentity(call.object)
	switch {
	case apiPackage(id.Package):
		if a.boundary != "" {
			site.Unknown = append(site.Unknown, a.boundary)
		}
	case !a.delegates(call.object) && !a.driverReceiver(call.receiver, id.Name, map[ssa.Value]bool{}) && !a.closedReceiver(call.receiver):
		site.Unknown = append(site.Unknown, "effective SQL receiver implementation is unresolved: "+call.object.FullName())
	}
	if call.argument.Index < 0 || call.argument.Index >= len(call.args) {
		site.Unknown = append(site.Unknown, "typed execution arguments do not match the compiler signature")
		return
	}
	value := call.args[call.argument.Index]
	batched := strings.HasSuffix(id.Receiver, ".Batch") || strings.HasSuffix(id.Receiver, ".WriteBatch")
	switch call.argument.Kind {
	case sqlsites.StatementArgument:
		if a.forwarded(value) {
			return
		}
		texts, known := a.flow.texts(value, map[ssa.Value]bool{})
		rewritten, handled := a.options(site, call, value)
		if handled {
			texts, known = rewritten, true
		}
		if !known && !handled && a.externalWholeStatement(value) {
			return
		}
		if !known {
			a.composedText(site, value, call.source, call)
			return
		}
		if !handled && !a.statementsParse(texts) {
			a.composedText(site, value, call.source, call)
			return
		}
		for _, text := range texts {
			if sqlText(text) {
				site.Statements = append(site.Statements, text)
			} else if !batched {
				a.addPrepared(site, call.receiver, text)
			} else if !a.batchSent(call.receiver) {
				site.Unknown = append(site.Unknown, "prepared name queued on a batch with no resolved SendBatch: "+text)
			}
		}
	case sqlsites.PreparedNameArgument:
		if batched {
			if !a.batchSent(call.receiver) {
				site.Unknown = append(site.Unknown, "prepared name queued on a batch with no resolved ExecBatch")
			}
			return
		}
		names, known := a.flow.texts(value, map[ssa.Value]bool{})
		if !known {
			site.Unknown = append(site.Unknown, "prepared statement name is unresolved")
			return
		}
		for _, name := range names {
			a.addPrepared(site, call.receiver, name)
		}
	case sqlsites.BatchArgument:
		a.batch(site, call.receiver, value)
	case sqlsites.IdentifierArgument:
		a.copyTarget(site, call, value)
	default:
		site.Unknown = append(site.Unknown, "prepared statement description ownership and SQL are unresolved")
	}
}

func (a *analyzer) batchSent(batchValue ssa.Value) bool {
	batch, known := a.flow.identity(batchValue, map[ssa.Value]bool{})
	a.indexBatches()
	return known && a.sent[batch]
}

func (a *analyzer) indexBatches() {
	if a.queues != nil {
		return
	}
	a.queues, a.sent = map[ssa.Value][]queuedCall{}, map[ssa.Value]bool{}
	for _, instruction := range a.executionCandidates {
		for _, call := range a.executions(instruction) {
			if receiver, known := a.flow.identity(call.receiver, map[ssa.Value]bool{}); known {
				a.queues[receiver] = append(a.queues[receiver], queuedCall{call, instruction})
			}
			if call.argument.Kind != sqlsites.BatchArgument || call.argument.Index >= len(call.args) {
				continue
			}
			if batch, known := a.flow.identity(call.args[call.argument.Index], map[ssa.Value]bool{}); known {
				a.sent[batch] = true
			}
		}
	}
}

func (a *analyzer) batch(site *Site, session, value ssa.Value) {
	batch, known := a.flow.identity(value, map[ssa.Value]bool{})
	if _, allocated := batch.(*ssa.Alloc); !known || !allocated {
		if a.passedBatch(value) {
			return
		}
		site.Unknown = append(site.Unknown, "batch queue has no proved local origin")
		return
	}
	a.queuedState(site, session, batch)
	a.indexBatches()
	for _, queued := range a.queues[batch] {
		if queued.argument.Index >= len(queued.args) {
			continue
		}
		arg := queued.args[queued.argument.Index]
		texts, known := a.flow.texts(arg, map[ssa.Value]bool{})
		if queued.argument.Kind == sqlsites.StatementArgument {
			if rewritten, handled := a.options(site, queued.executionCall, arg); handled {
				texts, known = rewritten, true
			} else {
				known = known && a.statementsParse(texts)
			}
		}
		if !known {
			if queued.argument.Kind == sqlsites.StatementArgument {
				a.composedText(site, arg, queued.instruction, queued.executionCall)
			} else {
				site.Unknown = append(site.Unknown, "queued SQL or prepared name is unresolved")
			}
			continue
		}
		for _, text := range texts {
			if queued.argument.Kind == sqlsites.PreparedNameArgument || !sqlText(text) {
				a.addPrepared(site, session, text)
			} else {
				site.Statements = append(site.Statements, text)
			}
		}
	}
}

// passedBatch reports a batch that only the application made. Each statement that it can hold is read
// where the application queues it, unless something changes a queued statement.
func (a *analyzer) passedBatch(value ssa.Value) bool {
	node := a.textFlow().node(value)
	return node.outside == "" && node.ungiven == "" && node.made && !slices.ContainsFunc(a.flow.stores, func(store *ssa.Store) bool {
		owner, field, known := storedField(store)
		return known && owner == driverPath+".QueuedQuery" && field == "SQL"
	})
}

func (a *analyzer) copyTarget(site *Site, call executionCall, value ssa.Value) {
	if a.forwarded(value) {
		return
	}
	var columns ssa.Value
	if call.argument.Index+1 < len(call.args) {
		columns = call.args[call.argument.Index+1]
	}
	if dependency, known := a.copied(value, columns, call.source); known {
		site.Dependencies = append(site.Dependencies, dependency)
		return
	}
	fn := call.source.Parent()
	callers, known := a.flow.callers(fn)
	if !known || len(callers) == 0 {
		site.Unknown = append(site.Unknown, "copy target identifier is unresolved")
		return
	}
	for _, caller := range callers {
		dependency, known := a.copiedBy(caller, fn, value, columns, call.source)
		if !known {
			site.Unknown = append(site.Unknown, "copy target identifier is unresolved")
			return
		}
		site.Dependencies = append(site.Dependencies, dependency)
	}
}

// copied reads the table and the columns of one copy. Columns that it cannot read count as all.
func (a *analyzer) copied(table, columns ssa.Value, consumer ssa.Instruction) (Dependency, bool) {
	parts, known := a.strings(table, consumer)
	if !known || len(parts) < 1 || len(parts) > 2 {
		return Dependency{}, false
	}
	dependency := Dependency{Table: strings.TrimPrefix(strings.Join(parts, "."), "public."), AllColumns: true}
	if columns != nil {
		if names, known := a.strings(columns, consumer); known && len(names) != 0 {
			dependency.AllColumns, dependency.Columns = false, names
		}
	}
	return dependency, true
}

// copiedBy reads a copy whose function takes the table or the columns, for one of its callers.
func (a *analyzer) copiedBy(caller *ssa.CallCommon, fn *ssa.Function, table, columns ssa.Value, consumer ssa.Instruction) (Dependency, bool) {
	if len(caller.Args) != len(fn.Params) {
		return Dependency{}, false
	}
	held := map[*ssa.Parameter][]ssa.Value{}
	for index, parameter := range fn.Params {
		if bound, ok := a.flow.bindings[parameter]; ok {
			held[parameter] = bound
		}
		a.flow.bindings[parameter] = []ssa.Value{caller.Args[index]}
		if parameter == columns {
			columns = caller.Args[index]
		}
	}
	a.flow.resolving++
	defer func() {
		a.flow.resolving--
		for _, parameter := range fn.Params {
			if bound, ok := held[parameter]; ok {
				a.flow.bindings[parameter] = bound
			} else {
				delete(a.flow.bindings, parameter)
			}
		}
	}()
	return a.copied(table, columns, consumer)
}

func (a *analyzer) strings(value ssa.Value, consumer ssa.Instruction) ([]string, bool) {
	elements, known := a.flow.elements(value, consumer)
	if !known {
		return nil, false
	}
	var result []string
	for _, element := range elements {
		texts, known := a.flow.texts(element, map[ssa.Value]bool{})
		if !known || len(texts) != 1 {
			return nil, false
		}
		result = append(result, texts[0])
	}
	return result, true
}

// sqlText separates statements from names: a single word is a prepared name unless it is a
// statement PostgreSQL accepts on its own.
func sqlText(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || strings.ContainsAny(trimmed, " \t\r\n();") || strings.HasPrefix(trimmed, "--") {
		return true
	}
	switch strings.ToLower(trimmed) {
	case "begin", "commit", "rollback", "vacuum", "analyze", "checkpoint":
		return true
	}
	return false
}

func (a *analyzer) addPrepared(site *Site, receiver ssa.Value, name string) {
	identity, known := a.flow.identity(receiver, map[ssa.Value]bool{})
	found := false
	for _, instruction := range a.executionCandidates {
		for _, call := range a.executions(instruction) {
			if call.object.Name() != "Prepare" && call.object.Name() != "SendPrepare" || call.argument.Index < 1 || call.argument.Index >= len(call.args) {
				continue
			}
			other, ok := a.flow.identity(call.receiver, map[ssa.Value]bool{})
			if !known || !ok || other != identity {
				continue
			}
			names, ok := a.flow.texts(call.args[call.argument.Index-1], map[ssa.Value]bool{})
			if !ok || !slices.Contains(names, name) {
				continue
			}
			texts, ok := a.flow.texts(call.args[call.argument.Index], map[ssa.Value]bool{})
			if !ok {
				site.Unknown = append(site.Unknown, "prepared SQL is unresolved: "+name)
			}
			site.Statements = append(site.Statements, texts...)
			found = true
		}
	}
	if !found {
		site.Unknown = append(site.Unknown, "prepared name has no SQL on the same session: "+name)
	}
}

// options checks pgx variadic option arguments for QueryRewriter implementations. Known
// application rewriters are resolved from their RewriteQuery returns; unresolved or third-party
// rewriters refuse.
func (a *analyzer) options(site *Site, call executionCall, sqlArg ssa.Value) ([]string, bool) {
	id := functionIdentity(call.object)
	if !apiPackage(id.Package) || id.Package == driverPath+"/pgconn" || !call.object.Signature().Variadic() || len(call.args) == 0 {
		return nil, false
	}
	values, known := a.optionValues(call.args[len(call.args)-1], call.source)
	if !known {
		if a.rewrites() {
			site.Unknown = append(site.Unknown, "query options or rewriter are unresolved")
		}
		return nil, false
	}
	var rewritten []string
	var active bool
	for _, value := range values {
		raw := value
		if boxed, ok := raw.(*ssa.MakeInterface); ok {
			raw = boxed.X
		}
		if pkg, name := typeIdentity(raw.Type()); pkg == driverPath && (name == "NamedArgs" || name == "StrictNamedArgs") {
			continue
		}
		selection := types.NewMethodSet(raw.Type()).Lookup(nil, "RewriteQuery")
		if selection != nil {
			methodObj, _ := selection.Obj().(*types.Func)
			texts, ok := a.rewrite(methodObj, raw, sqlArg)
			if !ok {
				site.Unknown = append(site.Unknown, "a QueryRewriter transforms this SQL: "+types.TypeString(raw.Type(), nil))
				continue
			}
			active = true
			rewritten = append(rewritten, texts...)
			continue
		}
		if converted, ok := raw.(*ssa.ChangeInterface); ok {
			raw = converted.X
		}
		if types.IsInterface(raw.Type()) && (a.rewrites() || types.NewMethodSet(raw.Type()).Lookup(nil, "RewriteQuery") != nil) {
			site.Unknown = append(site.Unknown, "a query argument may be an unresolved QueryRewriter")
		}
	}
	return sortedUnique(rewritten), active
}

func (a *analyzer) rewrite(methodObj *types.Func, receiver, sqlArg ssa.Value) ([]string, bool) {
	if methodObj == nil {
		return nil, false
	}
	fn := a.program.SSA.FuncValue(methodObj)
	if fn == nil || len(fn.Blocks) == 0 || !a.flow.isApplication(fn) || len(fn.Params) < 4 {
		return nil, false
	}
	prevRecv, hadRecv := a.flow.bindings[fn.Params[0]]
	prevSQL, hadSQL := a.flow.bindings[fn.Params[3]]
	a.flow.bindings[fn.Params[0]] = []ssa.Value{receiver}
	a.flow.bindings[fn.Params[3]] = []ssa.Value{sqlArg}
	a.flow.resolving++
	defer func() {
		a.flow.resolving--
		if hadRecv {
			a.flow.bindings[fn.Params[0]] = prevRecv
		} else {
			delete(a.flow.bindings, fn.Params[0])
		}
		if hadSQL {
			a.flow.bindings[fn.Params[3]] = prevSQL
		} else {
			delete(a.flow.bindings, fn.Params[3])
		}
	}()
	var result []string
	for _, block := range fn.Blocks {
		for _, instruction := range block.Instrs {
			ret, ok := instruction.(*ssa.Return)
			if !ok || len(ret.Results) == 0 {
				continue
			}
			texts, known := a.flow.texts(ret.Results[0], map[ssa.Value]bool{})
			if !known {
				return nil, false
			}
			for _, text := range texts {
				if strings.TrimSpace(text) != "" {
					result = append(result, text)
				}
			}
		}
	}
	return sortedUnique(result), len(result) != 0
}

// rawBoundary reports protocol escapes past the typed API.
func (a *analyzer) rawBoundary(entry InventoryEntry) string {
	id := entry.Key.Target
	if !apiPackage(id.Package) {
		return ""
	}
	raw := id.Name == "Conn" && id.Package == driverPath+"/pgconn" && strings.HasSuffix(id.Receiver, ".PgConn")
	if raw && len(entry.Instructions) != 0 && !slices.ContainsFunc(entry.Instructions, func(instruction ssa.Instruction) bool {
		call, called := instruction.(*ssa.Call)
		_, debug := instruction.(*ssa.DebugRef)
		return !debug && !(called && a.flow.onlyClosed(call))
	}) {
		return ""
	}
	if id.Name == "Frontend" || raw {
		return "raw driver protocol access is unresolved: " + id.Name
	}
	return ""
}

func (a *analyzer) sessions(config ssa.Value) []ssa.Value {
	var result []ssa.Value
	for _, instruction := range a.flow.calls {
		call, ok := instruction.(*ssa.Call)
		if !ok {
			continue
		}
		if id, ok := driverCallee(call.Common()); !ok || id.Name != "ConnectConfig" || len(call.Common().Args) != 2 {
			continue
		}
		if other, known := a.flow.identity(call.Common().Args[1], map[ssa.Value]bool{}); known && other == config {
			result = append(result, call)
		}
	}
	return result
}

// field names the configuration value and driver field that a field store writes. It refuses a
// field of any other type before it traces the value, which can read every call and store.
func (a *analyzer) field(field *ssa.FieldAddr) (ssa.Value, string, bool) {
	pointer, ok := field.X.Type().Underlying().(*types.Pointer)
	if !ok {
		return nil, "", false
	}
	structure, ok := pointer.Elem().Underlying().(*types.Struct)
	if !ok || field.Field >= structure.NumFields() {
		return nil, "", false
	}
	if owner, _ := typeIdentity(pointer.Elem()); !apiPackage(owner) {
		return nil, "", false
	}
	var value ssa.Value = field.X
	for {
		outer, ok := value.(*ssa.FieldAddr)
		if !ok {
			break
		}
		value = outer.X
	}
	identity, known := a.flow.identity(value, map[ssa.Value]bool{})
	return identity, structure.Field(field.Field).Name(), known
}

func sortedUnique(values []string) []string {
	slices.Sort(values)
	return slices.Compact(values)
}

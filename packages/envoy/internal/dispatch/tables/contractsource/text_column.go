package contractsource

import (
	"go/token"
	"go/types"
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"golang.org/x/tools/go/ssa"
)

// scannedColumn is one column of the rows that a call reads.
type scannedColumn struct {
	call  *ssa.Call
	index int
}

// scan records the column that the driver's Scan writes to each text. The driver can write anything to
// a target of another type.
func (t *textFlow) scan(common *ssa.CallCommon, call *ssa.Call, reason string) {
	var targets []ssa.Value
	known := false
	if call != nil {
		targets, known = t.flow.elements(common.Args[len(common.Args)-1], call)
	}
	if !known {
		if parameter, ok := common.Args[len(common.Args)-1].(*ssa.Parameter); !ok || !t.flow.forwards(parameter.Parent()) {
			t.give(common.Args, reason, true)
		}
		return
	}
	for index, target := range targets {
		box, ok := target.(*ssa.MakeInterface)
		if ok && types.NewMethodSet(box.X.Type()).Len() == 0 {
			if pointer, ok := box.X.Type().Underlying().(*types.Pointer); ok {
				if textType(pointer.Elem()) {
					cell := t.node(box.X).element()
					cell.scans = append(cell.scans, scannedColumn{call, index})
					continue
				}
				if _, basic := pointer.Elem().Underlying().(*types.Basic); basic {
					continue
				}
			}
		}
		t.give([]ssa.Value{target}, reason, true)
	}
}

// driverRows reports a call of the driver's Scan on the rows of a query, where the rows of each query
// are the driver's own. The driver alone gets the targets.
func (t *textFlow) driverRows(common *ssa.CallCommon, call *ssa.Call) bool {
	pkg := common.Method.Pkg()
	if call == nil || pkg == nil || !apiPackage(pkg.Path()) || common.Method.Name() != "Scan" {
		return false
	}
	query := t.flow.rowQuery(call)
	if query == nil {
		return false
	}
	if _, known := t.flow.elements(common.Args[len(common.Args)-1], call); !known {
		return false
	}
	name := ""
	if query.Common().IsInvoke() {
		name = query.Common().Method.Name()
	} else if target := query.Common().StaticCallee(); target != nil {
		name = target.Name()
	}
	if name != "Query" && name != "QueryRow" {
		return false
	}
	if t.forwarded == nil {
		t.forwarded = map[string]bool{}
		for _, name := range []string{"Query", "QueryRow"} {
			t.forwarded[name] = !slices.ContainsFunc(t.application, func(fn *ssa.Function) bool {
				return fn.Name() == name && fn.Signature.Recv() != nil && !t.flow.givesDriverRows(fn)
			})
		}
	}
	return t.forwarded[name]
}

// givesDriverRows reports a method whose rows are the driver's, or a type's that forwards Scan to them.
func (flow *valueFlow) givesDriverRows(fn *ssa.Function) bool {
	results := fn.Signature.Results()
	if results.Len() == 0 || !types.IsInterface(results.At(0).Type()) || types.NewMethodSet(results.At(0).Type()).Lookup(nil, "Scan") == nil {
		return true
	}
	seen := map[ssa.Value]bool{}
	var driver func(ssa.Value) bool
	driver = func(value ssa.Value) bool {
		if seen[value] {
			return true
		}
		seen[value] = true
		switch value := value.(type) {
		case *ssa.Const:
			return true
		case *ssa.Phi:
			return !slices.ContainsFunc(value.Edges, func(edge ssa.Value) bool { return !driver(edge) })
		case *ssa.ChangeInterface:
			return driver(value.X)
		case *ssa.MakeInterface:
			scan := flow.program.SSA.LookupMethod(value.X.Type(), nil, "Scan")
			return scan == nil || flow.forwards(scan)
		case *ssa.Extract:
			return driver(value.Tuple)
		case *ssa.Call:
			if value.Common().IsInvoke() {
				return value.Common().Method.Name() == "Query" || value.Common().Method.Name() == "QueryRow"
			}
			target := value.Common().StaticCallee()
			return target != nil && (libraryIdentity(target).Package == driverPath || apiPackage(libraryIdentity(target).Package) || flow.isApplication(target) && flow.givesDriverRows(target))
		case *ssa.UnOp:
			if value.Op == token.MUL {
				sources, known := flow.sources(value)
				return known && !slices.ContainsFunc(sources, func(source ssa.Value) bool { return !driver(source) })
			}
		}
		return false
	}
	for _, block := range fn.Blocks {
		if returned, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return); ok && !driver(returned.Results[0]) {
			return false
		}
	}
	return true
}

// forwards reports a Scan of the driver, or one that only gives its targets to another that does.
func (flow *valueFlow) forwards(fn *ssa.Function) bool {
	if fn.Name() != "Scan" || len(fn.Params) != 2 {
		return false
	}
	if apiPackage(libraryIdentity(fn).Package) {
		return true
	}
	if len(fn.Blocks) == 0 || !flow.isApplication(fn) && fn.Synthetic == "" {
		return false
	}
	targets := fn.Params[1]
	return !slices.ContainsFunc(*targets.Referrers(), func(use ssa.Instruction) bool {
		if _, debug := use.(*ssa.DebugRef); debug {
			return false
		}
		call, ok := use.(*ssa.Call)
		if !ok || call.Common().Args[len(call.Common().Args)-1] != targets {
			return true
		}
		if call.Common().IsInvoke() {
			pkg := call.Common().Method.Pkg()
			return call.Common().Method.Name() != "Scan" || pkg == nil || !apiPackage(pkg.Path())
		}
		target := call.Common().StaticCallee()
		return target == nil || target == fn || !flow.forwards(target)
	})
}

// collected rows are what a function makes of each row that the driver gives it.
var rowCollectors = []string{"CollectRows", "CollectOneRow", "CollectExactlyOneRow"}

// collect follows the driver's functions that call another one for each row of a query.
func (t *textFlow) collect(id PrimitiveFunction, common *ssa.CallCommon, call *ssa.Call) bool {
	if call == nil || id.Package != driverPath || id.Receiver != "" || !slices.Contains(rowCollectors, id.Name) {
		return false
	}
	each, result := common.Args[1], t.result(call, 0)
	if change, ok := each.(*ssa.ChangeType); ok {
		each = change.X
	}
	signature := each.Type().Underlying().(*types.Signature)
	typ := signature.Results().At(0).Type()
	if id.Name == "CollectRows" {
		result.made = true
		result = result.element()
	}
	reason := "the result of " + id.Package + "." + id.Name
	if fn, ok := each.(*ssa.Function); ok && libraryIdentity(fn).Package == driverPath {
		if libraryIdentity(fn).Name != "RowTo" || !textType(typ) {
			return false
		}
		result.scans = append(result.scans, scannedColumn{call, 0})
	} else {
		target := t.node(each)
		row := signature.Params().At(0).Type()
		t.unreadFrom(openNode{node: target.slot(0), typ: row, reason: reason, reads: true, driver: true})
		t.load(result, typ, target.slot(^0))
		if structType(typ) || sharedType(typ) {
			t.unanswered = append(t.unanswered, unansweredCall{target, result, typ})
		}
	}
	errors := common.Signature().Results().At(1).Type()
	t.unreadFrom(openNode{node: t.result(call, 1), typ: errors, reason: reason, reads: true, driver: true})
	return true
}

// catalogColumns names the columns of PostgreSQL's catalogs that hold the name of a relation or of a
// schema.
var catalogColumns = map[string]string{
	"pg_class": "relname", "pg_namespace": "nspname",
	"pg_stat_user_tables": "relname schemaname", "pg_stat_xact_user_tables": "relname schemaname",
}

// catalogName reports a column that holds the name of a relation or a schema that exists. The rows can
// come through the application's own database types, which answer the rows of the statement that they
// are given.
func (a *analyzer) catalogName(column scannedColumn) bool {
	return a.scansCatalog(column, namesCatalog)
}

// catalogDefinition reports a column that holds the definition of an index or a constraint that exists.
// PostgreSQL drops each of them with the table or the column that it uses, so the statement names
// nothing that is gone.
func (a *analyzer) catalogDefinition(column scannedColumn) bool {
	return a.scansCatalog(column, definesCatalog)
}

func (a *analyzer) scansCatalog(column scannedColumn, reads func(text string, index int) bool) bool {
	query := a.flow.rowQuery(column.call)
	if query == nil {
		return false
	}
	executions := a.executions(query)
	if len(executions) != 1 || !a.unrewritten(executions[0]) {
		return false
	}
	texts, known := a.flow.texts(executions[0].args[executions[0].argument.Index], map[ssa.Value]bool{})
	return known && len(texts) != 0 && !slices.ContainsFunc(texts, func(text string) bool { return !reads(text, column.index) })
}

// rowQuery is the query whose rows a call of Scan, or of a function that collects rows, reads.
func (flow *valueFlow) rowQuery(call *ssa.Call) *ssa.Call {
	rows := call.Common().Value
	if !call.Common().IsInvoke() {
		rows = call.Common().Args[0]
	}
	if parameter, ok := rows.(*ssa.Parameter); ok {
		uses := flow.functionUses[parameter.Parent()]
		if len(uses) != 1 || parameter != parameter.Parent().Params[0] {
			return nil
		}
		use := uses[0]
		if change, ok := use.(*ssa.ChangeType); ok && len(*change.Referrers()) == 1 {
			use = (*change.Referrers())[0]
		}
		collecting, ok := use.(*ssa.Call)
		if !ok {
			return nil
		}
		target := collecting.Common().StaticCallee()
		if target == nil || libraryIdentity(target).Package != driverPath || !slices.Contains(rowCollectors, libraryIdentity(target).Name) {
			return nil
		}
		rows = collecting.Common().Args[0]
	}
	if tuple, ok := rows.(*ssa.Extract); ok && tuple.Index == 0 {
		rows = tuple.Tuple
	}
	query, _ := rows.(*ssa.Call)
	return query
}

// catalogValue is one column of a query that reads only catalogs, with the alias of each.
func catalogValue(text string, index int) (*pg.Node, map[string]string) {
	parsed, err := pgquery.Parse(text)
	if err != nil || len(parsed.Stmts) != 1 {
		return nil, nil
	}
	query := parsed.Stmts[0].Stmt.GetSelectStmt()
	if query == nil || query.Op != pg.SetOperation_SETOP_NONE || query.WithClause != nil || index >= len(query.TargetList) {
		return nil, nil
	}
	aliases := map[string]string{}
	for _, item := range query.FromClause {
		if !catalogTables(item, aliases) {
			return nil, nil
		}
	}
	for _, target := range query.TargetList[:index] {
		if column := target.GetResTarget().GetVal().GetColumnRef(); column != nil && slices.ContainsFunc(column.Fields, func(field *pg.Node) bool { return field.GetAStar() != nil }) {
			return nil, nil
		}
	}
	value := query.TargetList[index].GetResTarget().GetVal()
	if cast := value.GetTypeCast(); cast != nil {
		value = cast.Arg
	}
	return value, aliases
}

// definesCatalog reports that one column of a query is the definition of an index or a constraint.
func definesCatalog(text string, index int) bool {
	value, _ := catalogValue(text, index)
	name := value.GetFuncCall().GetFuncname()
	return len(name) != 0 && slices.Contains([]string{"pg_get_indexdef", "pg_get_constraintdef"}, name[len(name)-1].GetString_().GetSval())
}

// namesCatalog reports that one column of a query is a name column of a catalog. PostgreSQL finds a
// catalog by its bare name before a table of any other schema.
func namesCatalog(text string, index int) bool {
	value, aliases := catalogValue(text, index)
	fields := value.GetColumnRef().GetFields()
	switch len(fields) {
	case 1:
		name := fields[0].GetString_().GetSval()
		found := 0
		for _, table := range aliases {
			if slices.Contains(strings.Fields(catalogColumns[table]), name) {
				found++
			}
		}
		return found == 1
	case 2:
		return slices.Contains(strings.Fields(catalogColumns[aliases[fields[0].GetString_().GetSval()]]), fields[1].GetString_().GetSval())
	}
	return false
}

// catalogTables records the alias of each table that a query reads, where all are catalogs.
func catalogTables(item *pg.Node, aliases map[string]string) bool {
	if join := item.GetJoinExpr(); join != nil {
		return join.Alias == nil && catalogTables(join.Larg, aliases) && catalogTables(join.Rarg, aliases)
	}
	table := item.GetRangeVar()
	if table == nil || !strings.HasPrefix(table.Relname, "pg_") || table.Schemaname != "" && table.Schemaname != "pg_catalog" {
		return false
	}
	alias := table.Relname
	if table.Alias != nil {
		alias = table.Alias.Aliasname
	}
	aliases[alias] = table.Relname
	return table.Alias == nil || len(table.Alias.Colnames) == 0
}

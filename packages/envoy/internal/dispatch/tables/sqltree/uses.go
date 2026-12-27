package sqltree

import (
	"fmt"
	"maps"
	"slices"

	pg "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// RelationUse is what a statement reads or writes of one public relation. An ambiguous
// column counts for each candidate relation in its lexical query scope.
type RelationUse struct {
	Table      string
	Columns    []string
	AllColumns bool
}

type relationUse struct {
	all     bool
	columns map[string]bool
}

type relationUses map[string]*relationUse

func (uses relationUses) of(table string) *relationUse {
	if uses[table] == nil {
		uses[table] = &relationUse{columns: map[string]bool{}}
	}
	return uses[table]
}

type relationBinding struct {
	name, schema  string
	base          *relationUse
	outputs       []string
	qualifiedOnly bool
	objectID      bool
}

func (binding relationBinding) column(name string) {
	if binding.base != nil && name != "" {
		binding.base.columns[name] = true
	}
}

func (binding relationBinding) wholeRow() {
	if binding.base != nil {
		binding.base.all = true
	}
}

func (binding relationBinding) columnField(fields []*pg.Node) int {
	if len(fields) > 1 && binding.name == fields[0].GetString_().GetSval() {
		return 1
	}
	if len(fields) > 2 && binding.schema != "" && binding.schema == fields[0].GetString_().GetSval() && binding.name == fields[1].GetString_().GetSval() {
		return 2
	}
	if len(fields) > 3 && binding.schema != "" && binding.schema == fields[1].GetString_().GetSval() && binding.name == fields[2].GetString_().GetSval() {
		return 3
	}
	return 0
}

type queryScope struct {
	parent   *queryScope
	bindings []relationBinding
	target   *relationUse
}

func (scope *queryScope) column(name string) {
	for current := scope; current != nil; current = current.parent {
		bound := false
		for _, binding := range current.bindings {
			if binding.name == name {
				binding.wholeRow()
			}
			if binding.qualifiedOnly {
				continue
			}
			binding.column(name)
			if slices.Contains(binding.outputs, name) {
				bound = true
			}
		}
		if bound {
			return
		}
	}
}

var objectIDColumns = map[string]bool{
	"oid": true, "relid": true, "relation": true, "index_relid": true, "indexrelid": true, "indrelid": true, "conrelid": true, "confrelid": true,
	"conindid": true, "attrelid": true, "adrelid": true, "polrelid": true, "tgrelid": true, "inhrelid": true, "inhparent": true,
	"objid": true, "refobjid": true, "classid": true, "refclassid": true,
}

func (scope *queryScope) objectID(node *pg.Node) bool {
	if isType(node.GetTypeCast().GetTypeName(), "oid") {
		return true
	}
	fields := node.GetColumnRef().GetFields()
	if len(fields) == 0 {
		return false
	}
	name := fields[len(fields)-1].GetString_().GetSval()
	if objectIDColumns[name] {
		return true
	}
	for current := scope; current != nil && len(fields) == 1; current = current.parent {
		if slices.ContainsFunc(current.bindings, func(binding relationBinding) bool { return binding.objectID && binding.name == name }) {
			return true
		}
	}
	return false
}

func (scope *queryScope) columnRef(fields []*pg.Node) {
	if len(fields) == 0 {
		return
	}
	if len(fields) == 1 {
		if fields[0].GetAStar() != nil {
			for _, binding := range scope.bindings {
				if !binding.qualifiedOnly {
					binding.wholeRow()
				}
			}
		} else {
			scope.column(fields[0].GetString_().GetSval())
		}
		return
	}
	for current := scope; current != nil; current = current.parent {
		matched := false
		for _, binding := range current.bindings {
			column := binding.columnField(fields)
			if column == 0 {
				continue
			}
			matched = true
			if fields[column].GetAStar() != nil {
				binding.wholeRow()
			} else {
				binding.column(fields[column].GetString_().GetSval())
			}
		}
		if matched {
			return
		}
	}
}

// RelationUses lists each public relation of a statement by name.
func RelationUses(tree protoreflect.Message) ([]RelationUse, error) {
	uses := relationUses{}
	if err := uses.walk(tree, &queryScope{}, nil); err != nil {
		return nil, err
	}
	var result []RelationUse
	for _, table := range slices.Sorted(maps.Keys(uses)) {
		use := uses[table]
		relation := RelationUse{Table: table, AllColumns: use.all}
		if !use.all {
			relation.Columns = slices.Sorted(maps.Keys(use.columns))
		}
		result = append(result, relation)
	}
	return result, nil
}

func (uses relationUses) walk(tree protoreflect.Message, scope *queryScope, ctes map[string][]string) error {
	if StatementKind(tree.Interface()) != "" {
		_, err := uses.statement(tree, scope, ctes)
		return err
	}
	switch n := tree.Interface().(type) {
	case *pg.ColumnRef:
		scope.columnRef(n.Fields)
		return nil
	case *pg.RangeVar:
		if table, public := publicTable(n); public {
			uses.of(table).all = true
		}
		return nil
	case *pg.LockingClause:
		return nil
	case *pg.TypeName:
		if last := len(n.Names) - 1; last >= 0 {
			if n.PctType && last > 0 && (last == 1 || n.Names[last-2].GetString_().GetSval() == "public") {
				uses.of(n.Names[last-1].GetString_().GetSval()).columns[n.Names[last].GetString_().GetSval()] = true
			} else if !n.PctType && !isType(n, "regclass") && (last == 0 || n.Names[last-1].GetString_().GetSval() == "public") {
				uses.of(n.Names[last].GetString_().GetSval()).all = true
			}
		}
	case *pg.TypeCast:
		if isType(n.TypeName, "regclass") && !scope.objectID(n.Arg) {
			relation := RelationArgument(&pg.FuncCall{Args: []*pg.Node{n.Arg}})
			if relation == nil {
				return fmt.Errorf("SQL regclass cast has unresolved relation dependencies")
			}
			if table, public := publicTable(relation); public {
				uses.of(table).all = true
			}
		}
	case *pg.FuncCall:
		name, ok := CallName(n)
		if !ok {
			return fmt.Errorf("SQL function name is unresolved")
		}
		if name.Name == "ts_stat" && len(n.Args) != 0 {
			query, err := ConstantQuery(n.Args[0])
			if err != nil {
				return fmt.Errorf("SQL function %s has unresolved query-text dependencies: its query %w", name.String(), err)
			}
			parsed, err := pgquery.Parse(query)
			if err != nil {
				return err
			}
			if err := uses.walk(parsed.ProtoReflect(), &queryScope{}, nil); err != nil {
				return err
			}
		} else if ReadsText(name.Name) {
			return fmt.Errorf("SQL function %s has unresolved query-text dependencies", name.String())
		}
		if ObjectCall(name) != pg.ObjectType_OBJECT_TYPE_UNDEFINED {
			relation := RelationArgument(n)
			if relation == nil {
				return fmt.Errorf("SQL function %s has unresolved relation dependencies", name.String())
			}
			if table, public := publicTable(relation); public {
				uses.of(table).all = true
			}
		}
	case *pg.IndexElem:
		if scope.target != nil && n.Name != "" {
			scope.target.columns[n.Name] = true
		}
	case *pg.MergeWhenClause:
		if scope.target != nil {
			scope.target.all = scope.target.all || n.CommandType == pg.CmdType_CMD_INSERT && len(n.TargetList) == 0
			scope.target.targets(n.TargetList)
		}
	}
	return uses.walkExcept(tree, scope, ctes)
}

func (uses relationUses) walkExcept(tree protoreflect.Message, scope *queryScope, ctes map[string][]string, skip ...protoreflect.Name) error {
	var err error
	tree.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		if field.Message() == nil || slices.Contains(skip, field.Name()) {
			return true
		}
		if field.IsList() {
			list := value.List()
			for i := range list.Len() {
				if err = uses.walk(list.Get(i).Message(), scope, ctes); err != nil {
					return false
				}
			}
		} else {
			err = uses.walk(value.Message(), scope, ctes)
		}
		return err == nil
	})
	return err
}

func (uses relationUses) with(tree protoreflect.Message, outer *queryScope, ctes map[string][]string) (map[string][]string, error) {
	statement, ok := tree.Interface().(interface{ GetWithClause() *pg.WithClause })
	if !ok || statement.GetWithClause() == nil {
		return ctes, nil
	}
	with := statement.GetWithClause()
	next := make(map[string][]string, len(ctes)+len(with.Ctes))
	maps.Copy(next, ctes)
	if with.Recursive {
		for _, definition := range with.Ctes {
			if cte := definition.GetCommonTableExpr(); cte != nil && cte.Ctename != "" {
				next[cte.Ctename] = nodeNames(cte.Aliascolnames)
			}
		}
	}
	for _, definition := range with.Ctes {
		cte := definition.GetCommonTableExpr()
		if cte == nil || cte.Ctename == "" || cte.Ctequery == nil {
			return nil, fmt.Errorf("SQL CTE definition is unresolved")
		}
		outputs, err := uses.query(cte.Ctequery, outer, next)
		if err != nil {
			return nil, err
		}
		outputs = renameOutputs(outputs, cte.Aliascolnames)
		if cte.SearchClause != nil && cte.SearchClause.SearchSeqColumn != "" {
			outputs = append(slices.Clone(outputs), cte.SearchClause.SearchSeqColumn)
		}
		if cte.CycleClause != nil {
			if cte.CycleClause.CycleMarkColumn != "" {
				outputs = append(slices.Clone(outputs), cte.CycleClause.CycleMarkColumn)
			}
			if cte.CycleClause.CyclePathColumn != "" {
				outputs = append(slices.Clone(outputs), cte.CycleClause.CyclePathColumn)
			}
		}
		next[cte.Ctename] = outputs
		if err := uses.walkExcept(cte.ProtoReflect(), outer, next, "ctequery"); err != nil {
			return nil, err
		}
	}
	return next, nil
}

func (uses relationUses) query(node *pg.Node, outer *queryScope, ctes map[string][]string) ([]string, error) {
	if node == nil {
		return nil, fmt.Errorf("SQL derived relation has no query")
	}
	switch {
	case node.GetSelectStmt() != nil:
		return uses.statement(node.GetSelectStmt().ProtoReflect(), outer, ctes)
	case node.GetInsertStmt() != nil:
		return uses.statement(node.GetInsertStmt().ProtoReflect(), outer, ctes)
	case node.GetUpdateStmt() != nil:
		return uses.statement(node.GetUpdateStmt().ProtoReflect(), outer, ctes)
	case node.GetDeleteStmt() != nil:
		return uses.statement(node.GetDeleteStmt().ProtoReflect(), outer, ctes)
	case node.GetMergeStmt() != nil:
		return uses.statement(node.GetMergeStmt().ProtoReflect(), outer, ctes)
	}
	return nil, fmt.Errorf("SQL derived relation has an unsupported query")
}

func (uses relationUses) statement(tree protoreflect.Message, outer *queryScope, ctes map[string][]string) ([]string, error) {
	ctes, err := uses.with(tree, outer, ctes)
	if err != nil {
		return nil, err
	}
	scope := &queryScope{parent: outer}
	var targets []*pg.Node
	skip := []protoreflect.Name{"with_clause"}
	var outputs []string
	switch n := tree.Interface().(type) {
	case *pg.SelectStmt:
		if err := uses.fromList(n.FromClause, scope, ctes); err != nil {
			return nil, err
		}
		skip = append(skip, "from_clause", "larg", "rarg")
		if n.Larg != nil {
			outputs, err = uses.statement(n.Larg.ProtoReflect(), outer, ctes)
			if err != nil {
				return nil, err
			}
			scope.bindings = append(scope.bindings, relationBinding{outputs: outputs})
		} else {
			targets = n.TargetList
		}
		if n.Rarg != nil {
			if _, err := uses.statement(n.Rarg.ProtoReflect(), outer, ctes); err != nil {
				return nil, err
			}
		}
	case *pg.InsertStmt:
		uses.target(n.Relation, scope, "excluded", "old", "new")
		if scope.target != nil {
			scope.target.all = scope.target.all || len(n.Cols) == 0 || n.OnConflictClause.GetInfer().GetConname() != ""
			scope.target.targets(n.Cols)
			scope.target.targets(n.OnConflictClause.GetTargetList())
		}
		if n.SelectStmt != nil {
			if _, err := uses.query(n.SelectStmt, outer, ctes); err != nil {
				return nil, err
			}
		}
		targets = n.ReturningList
		skip = append(skip, "relation", "select_stmt")
	case *pg.UpdateStmt:
		uses.target(n.Relation, scope, "old", "new")
		if scope.target != nil {
			scope.target.targets(n.TargetList)
		}
		if err := uses.fromList(n.FromClause, scope, ctes); err != nil {
			return nil, err
		}
		targets = n.ReturningList
		skip = append(skip, "relation", "from_clause")
	case *pg.DeleteStmt:
		uses.target(n.Relation, scope, "old", "new")
		if err := uses.fromList(n.UsingClause, scope, ctes); err != nil {
			return nil, err
		}
		targets = n.ReturningList
		skip = append(skip, "relation", "using_clause")
	case *pg.MergeStmt:
		uses.target(n.Relation, scope, "old", "new")
		if err := uses.from(n.SourceRelation, scope, ctes); err != nil {
			return nil, err
		}
		targets = n.ReturningList
		skip = append(skip, "relation", "source_relation")
	case *pg.CopyStmt:
		if n.Relation != nil {
			uses.target(n.Relation, scope)
			if scope.target != nil {
				scope.target.all = scope.target.all || len(n.Attlist) == 0
				for _, column := range n.Attlist {
					if name := column.GetString_().GetSval(); name != "" {
						scope.target.columns[name] = true
					}
				}
			}
		}
		skip = append(skip, "relation")
	case *pg.IndexStmt:
		uses.target(n.Relation, scope)
		skip = append(skip, "relation")
	case *pg.VacuumStmt:
		for _, item := range n.Rels {
			rel := item.GetVacuumRelation()
			if rel == nil || rel.Relation == nil {
				return nil, fmt.Errorf("SQL VACUUM relation is unresolved")
			}
			if table, public := publicTable(rel.Relation); public {
				use := uses.of(table)
				for _, column := range rel.VaCols {
					if name := column.GetString_().GetSval(); name != "" {
						use.columns[name] = true
					}
				}
			}
		}
		skip = append(skip, "rels")
	case *pg.DropStmt:
		uses.dropped(n)
	case *pg.ExecuteStmt, *pg.CallStmt:
		return nil, fmt.Errorf("SQL-level prepared execution or procedure call has unresolved dependencies")
	case *pg.AlterTableStmt, *pg.CreateStmt, *pg.CreateTrigStmt, *pg.TruncateStmt, *pg.LockStmt,
		*pg.ViewStmt, *pg.CreateTableAsStmt, *pg.CreatePolicyStmt, *pg.AlterPolicyStmt, *pg.RuleStmt,
		*pg.ReturnStmt, *pg.AlterSystemStmt, *pg.VariableSetStmt, *pg.VariableShowStmt, *pg.NotifyStmt,
		*pg.ListenStmt, *pg.UnlistenStmt, *pg.TransactionStmt, *pg.DiscardStmt,
		*pg.ExplainStmt, *pg.PrepareStmt, *pg.DeclareCursorStmt:
	case *pg.CreateExtensionStmt, *pg.AlterExtensionStmt, *pg.CreatedbStmt, *pg.AlterDatabaseStmt, *pg.AlterDatabaseSetStmt,
		*pg.AlterDatabaseRefreshCollStmt, *pg.DropdbStmt, *pg.CreateRoleStmt, *pg.AlterRoleStmt, *pg.AlterRoleSetStmt,
		*pg.GrantRoleStmt, *pg.DropRoleStmt, *pg.CreateTableSpaceStmt, *pg.AlterTableSpaceOptionsStmt, *pg.DropTableSpaceStmt,
		*pg.CheckPointStmt, *pg.LoadStmt, *pg.ConstraintsSetStmt, *pg.DeallocateStmt, *pg.FetchStmt, *pg.ClosePortalStmt:
	default:
		return nil, fmt.Errorf("SQL statement %s has unresolved relation dependencies", tree.Descriptor().Name())
	}
	if err := uses.walkExcept(tree, scope, ctes, skip...); err != nil {
		return nil, err
	}
	if targets != nil {
		outputs = projectedOutputs(targets, scope)
	}
	return outputs, nil
}

func (uses relationUses) dropped(drop *pg.DropStmt) {
	of := 0
	switch drop.RemoveType {
	case pg.ObjectType_OBJECT_TABLE, pg.ObjectType_OBJECT_FOREIGN_TABLE, pg.ObjectType_OBJECT_VIEW, pg.ObjectType_OBJECT_MATVIEW,
		pg.ObjectType_OBJECT_INDEX, pg.ObjectType_OBJECT_SEQUENCE:
	case pg.ObjectType_OBJECT_TRIGGER, pg.ObjectType_OBJECT_POLICY, pg.ObjectType_OBJECT_RULE:
		of = 1
	default:
		return
	}
	for _, object := range drop.Objects {
		if names := nodeNames(object.GetList().GetItems()); len(names) == of+1 || len(names) == of+2 && names[0] == "public" {
			uses.of(names[len(names)-1-of]).all = true
		}
	}
}

func (uses relationUses) target(relation *pg.RangeVar, scope *queryScope, aliases ...string) {
	binding := uses.base(relation)
	scope.target = binding.base
	scope.bindings = append(scope.bindings, binding)
	for _, name := range aliases {
		scope.bindings = append(scope.bindings, relationBinding{name: name, base: scope.target, qualifiedOnly: true})
	}
}

func (uses relationUses) base(relation *pg.RangeVar) relationBinding {
	if relation == nil {
		return relationBinding{}
	}
	binding := relationBinding{name: relation.Relname, schema: relation.Schemaname}
	if binding.schema == "" {
		binding.schema = "public"
	}
	if table, public := publicTable(relation); public {
		binding.base = uses.of(table)
	}
	if relation.Alias != nil {
		binding.name, binding.schema = relation.Alias.Aliasname, ""
		if len(relation.Alias.Colnames) != 0 {
			binding.wholeRow()
			binding.outputs = nodeNames(relation.Alias.Colnames)
		}
	}
	return binding
}

func (uses relationUses) fromList(nodes []*pg.Node, scope *queryScope, ctes map[string][]string) error {
	for _, node := range nodes {
		if err := uses.from(node, scope, ctes); err != nil {
			return err
		}
	}
	return nil
}

func (uses relationUses) from(node *pg.Node, scope *queryScope, ctes map[string][]string) error {
	if node == nil {
		return fmt.Errorf("SQL FROM item is missing")
	}
	switch {
	case node.GetRangeVar() != nil:
		relation := node.GetRangeVar()
		outputs, derived := ctes[relation.Relname]
		if derived && relation.Catalogname == "" && relation.Schemaname == "" {
			binding := relationBinding{name: relation.Relname, outputs: outputs}
			if relation.Alias != nil {
				binding.name = relation.Alias.Aliasname
				binding.outputs = renameOutputs(outputs, relation.Alias.Colnames)
			}
			scope.bindings = append(scope.bindings, binding)
		} else {
			scope.bindings = append(scope.bindings, uses.base(relation))
		}
	case node.GetRangeSubselect() != nil:
		relation := node.GetRangeSubselect()
		outer := scope.parent
		if relation.Lateral {
			outer = scope
		}
		outputs, err := uses.query(relation.Subquery, outer, ctes)
		if err != nil {
			return err
		}
		binding := relationBinding{outputs: outputs}
		if relation.Alias != nil {
			binding.name = relation.Alias.Aliasname
			binding.outputs = renameOutputs(outputs, relation.Alias.Colnames)
		}
		scope.bindings = append(scope.bindings, binding)
	case node.GetRangeTableSample() != nil:
		relation := node.GetRangeTableSample()
		if err := uses.from(relation.Relation, scope, ctes); err != nil {
			return err
		}
		return uses.walkExcept(relation.ProtoReflect(), scope, ctes, "relation")
	case node.GetJoinExpr() != nil:
		join := node.GetJoinExpr()
		start := len(scope.bindings)
		if err := uses.from(join.Larg, scope, ctes); err != nil {
			return err
		}
		if err := uses.from(join.Rarg, scope, ctes); err != nil {
			return err
		}
		inputs := scope.bindings[start:]
		using := nodeNames(join.UsingClause)
		for _, binding := range inputs {
			if join.IsNatural || join.Alias != nil {
				binding.wholeRow()
			}
			for _, column := range using {
				binding.column(column)
			}
		}
		joinScope := &queryScope{parent: scope.parent, bindings: inputs}
		if err := uses.walkExcept(join.ProtoReflect(), joinScope, ctes, "larg", "rarg", "alias", "using_clause", "join_using_alias"); err != nil {
			return err
		}
		if join.Alias != nil {
			var outputs []string
			if len(join.Alias.Colnames) != 0 {
				outputs = nodeNames(join.Alias.Colnames)
			} else if !join.IsNatural && len(using) == 0 {
				outputs = combinedOutputs(inputs)
			} else {
				outputs = using
			}
			scope.bindings = append(scope.bindings[:start], relationBinding{name: join.Alias.Aliasname, outputs: outputs})
		} else if len(using) != 0 || join.JoinUsingAlias != nil {
			binding := relationBinding{outputs: using}
			if join.JoinUsingAlias != nil {
				binding.name = join.JoinUsingAlias.Aliasname
			}
			scope.bindings = append(scope.bindings, binding)
		}
	case node.GetRangeFunction() != nil, node.GetRangeTableFunc() != nil, node.GetJsonTable() != nil:
		if err := uses.walkExcept(node.ProtoReflect(), scope, ctes, "alias"); err != nil {
			return err
		}
		scope.bindings = append(scope.bindings, rangeAliasBinding(node))
	default:
		return fmt.Errorf("SQL FROM item has unresolved relation dependencies")
	}
	return nil
}

func rangeAliasBinding(node *pg.Node) relationBinding {
	var alias *pg.Alias
	switch {
	case node.GetRangeFunction() != nil:
		alias = node.GetRangeFunction().Alias
	case node.GetRangeTableFunc() != nil:
		alias = node.GetRangeTableFunc().Alias
	case node.GetJsonTable() != nil:
		alias = node.GetJsonTable().Alias
	}
	if alias == nil {
		return relationBinding{}
	}
	return relationBinding{name: alias.Aliasname, outputs: nodeNames(alias.Colnames), objectID: returnsObjectIDs(node.GetRangeFunction())}
}

func returnsObjectIDs(function *pg.RangeFunction) bool {
	if function == nil || len(function.Functions) != 1 || len(function.Functions[0].GetList().GetItems()) == 0 {
		return false
	}
	call := function.Functions[0].GetList().Items[0].GetFuncCall()
	return call != nil && len(call.Args) == 1 && isType(call.Args[0].GetTypeCast().GetTypeName(), "oid")
}

func nodeNames(nodes []*pg.Node) []string {
	var names []string
	for _, node := range nodes {
		if name := node.GetString_().GetSval(); name != "" {
			names = append(names, name)
		}
	}
	return names
}

func renameOutputs(outputs []string, alias []*pg.Node) []string {
	if len(alias) == 0 {
		return outputs
	}
	return nodeNames(alias)
}

func combinedOutputs(bindings []relationBinding) []string {
	var outputs []string
	for _, binding := range bindings {
		if !binding.qualifiedOnly {
			outputs = append(outputs, binding.outputs...)
		}
	}
	return outputs
}

func projectedOutputs(targets []*pg.Node, scope *queryScope) []string {
	var outputs []string
	for _, node := range targets {
		target := node.GetResTarget()
		if target == nil {
			continue
		}
		if target.Name != "" {
			outputs = append(outputs, target.Name)
			continue
		}
		column := target.Val.GetColumnRef()
		if column == nil || len(column.Fields) == 0 {
			continue
		}
		last := column.Fields[len(column.Fields)-1]
		if last.GetAStar() == nil {
			if name := last.GetString_().GetSval(); name != "" {
				outputs = append(outputs, name)
			}
			continue
		}
		if len(column.Fields) == 1 {
			outputs = append(outputs, combinedOutputs(scope.bindings)...)
			continue
		}
		for _, binding := range scope.bindings {
			if binding.columnField(column.Fields) != 0 {
				outputs = append(outputs, binding.outputs...)
			}
		}
	}
	return outputs
}

func (use *relationUse) targets(columns []*pg.Node) {
	for _, node := range columns {
		if name := node.GetResTarget().GetName(); name != "" {
			use.columns[name] = true
		}
	}
}

func publicTable(relation *pg.RangeVar) (string, bool) {
	if relation == nil || relation.Relname == "" || relation.Schemaname != "" && relation.Schemaname != "public" {
		return "", false
	}
	return relation.Relname, true
}

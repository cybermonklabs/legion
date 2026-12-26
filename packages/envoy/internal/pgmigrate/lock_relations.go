package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// RelationReading is the complete conservative relation set, including named views. Reasons
// records every fallback to all existing tables; an unresolved body never yields a silent subset.
type RelationReading struct {
	Relations []string
	Reasons   []string
}

// RelationsRead includes relations read, written or row-locked by the SQL, the sequences its
// nextval calls advance, and the effects of its views, functions, column defaults, inheritance,
// triggers and foreign keys. It executes catalog queries only, never this SQL or its defaults.
func RelationsRead(ctx context.Context, q Querier, sql string) (RelationReading, error) {
	statements, err := StatementLocks(ctx, q, sql, LockTimeout)
	if err != nil {
		return RelationReading{}, err
	}
	var result RelationReading
	for _, s := range statements {
		for _, request := range s.Requests {
			result.Relations = append(result.Relations, request.Relation)
		}
		result.Reasons = append(result.Reasons, s.Reasons...)
	}
	slices.Sort(result.Relations)
	result.Relations = slices.Compact(result.Relations)
	slices.Sort(result.Reasons)
	result.Reasons = slices.Compact(result.Reasons)
	return result, nil
}

type rowOps int

const (
	insertsRows rowOps = 1 << iota
	updatesRows
	deletesRows
	truncatesRows
	dropsRows
)

type keyReference struct {
	id                           string
	from, to, onDelete, onUpdate string
	fromColumns, toColumns       []string
}

func readKeyReferences(ctx context.Context, q Querier) ([]keyReference, error) {
	rows, err := q.Query(ctx, `select c.oid::pg_catalog.text,
		pg_catalog.format('%I.%I',fn.nspname,fc.relname),pg_catalog.format('%I.%I',tn.nspname,tc.relname),
		confdeltype::pg_catalog.text,confupdtype::pg_catalog.text,
		array(select coalesce(a.attname::pg_catalog.text,'') from pg_catalog.unnest(c.conkey) with ordinality k(attnum,ord)
			left join pg_catalog.pg_attribute a on a.attrelid OPERATOR(pg_catalog.=) c.conrelid and a.attnum OPERATOR(pg_catalog.=) k.attnum and not a.attisdropped order by k.ord),
		array(select coalesce(a.attname::pg_catalog.text,'') from pg_catalog.unnest(c.confkey) with ordinality k(attnum,ord)
			left join pg_catalog.pg_attribute a on a.attrelid OPERATOR(pg_catalog.=) c.confrelid and a.attnum OPERATOR(pg_catalog.=) k.attnum and not a.attisdropped order by k.ord)
		from pg_catalog.pg_constraint c
		join pg_catalog.pg_class fc on fc.oid OPERATOR(pg_catalog.=) c.conrelid join pg_catalog.pg_namespace fn on fn.oid OPERATOR(pg_catalog.=) fc.relnamespace
		join pg_catalog.pg_class tc on tc.oid OPERATOR(pg_catalog.=) c.confrelid join pg_catalog.pg_namespace tn on tn.oid OPERATOR(pg_catalog.=) tc.relnamespace
		where contype OPERATOR(pg_catalog.=) 'f' order by 1,2,conname`)
	if err != nil {
		return nil, fmt.Errorf("read foreign keys: %w", err)
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (keyReference, error) {
		var key keyReference
		err := row.Scan(&key.id, &key.from, &key.to, &key.onDelete, &key.onUpdate, &key.fromColumns, &key.toColumns)
		key.from, key.to = canonicalRelationIdentity(key.from), canonicalRelationIdentity(key.to)
		return key, err
	})
	if err != nil {
		return nil, fmt.Errorf("read foreign keys: %w", err)
	}
	return keys, nil
}

type lockFunction struct {
	id, name, kind, language, definition, body string
	config                                     []string
	builtin                                    bool
	argc, minimum                              int
	variadic                                   bool
	parameters                                 []*pg_query.FunctionParameter
	argTypes                                   []uint32
	argNames                                   []string
	result, variadicType                       uint32
	metadata                                   bool
	owner                                      uint32
	definer                                    bool
	schema                                     string
	sqlBody                                    *pg_query.Node
}

type localLockTrigger struct {
	name     string
	call     functionCall
	events   rowOps
	columns  []columnIdentity
	when     *pg_query.Node
	mode     string
	before   bool
	row      bool
	instead  bool
	sequence int
}

type effectVisit struct {
	name          string
	inactive      bool
	principal     uint32
	row           string
	timeoutCaught bool
}

type triggerModeChange struct {
	relation, trigger, mode string
	sequence                int
	all                     bool
}

type relationVisit struct {
	name, mode        string
	write             rowOps
	children          childReach
	moves             bool
	precise, inactive bool
	bypassPolicies    bool
	inputs            string
	principal         uint32
	timeoutCaught     bool
}

type relationState struct {
	created              map[string]bool
	functions            map[string][]lockFunction
	triggers             map[string][]localLockTrigger
	eventTriggers        []functionCall
	indexes              map[string]string
	views                map[string]*pg_query.Node
	rules                map[string][]localLockRule
	keys                 []keyReference
	keysRead             bool
	priorWrites          map[string]bool
	rowPrecisionUnknown  bool
	resolutionUnknown    string
	replacements         map[string]lockFunction
	triggerModeChanges   []triggerModeChange
	droppedTriggers      map[string]map[string]bool
	triggerSequence      int
	columns              map[string][]expressionColumn
	catalogColumns       map[string][]expressionColumn
	columnReferences     map[*pg_query.ColumnRef]columnIdentity
	columnSequence       int32
	expressionParameters map[int32]uint32
	expressionBindings   map[string]uint32
	replicationRole      string
	relationNames        map[string]string
	temporary            map[string]string
	defaultSchema        string
	principal            uint32
	accessPrincipal      uint32
	casts                map[expressionCastKey][]expressionCast
	operators            map[string][]expressionOperator
	routineConfig        map[string][]string
	searchPath           []string
	dropped              map[string]bool
	unresolvedCasts      bool
	unresolvedOperators  map[string]bool
	routineSecurity      map[string]bool
	droppedFunctions     map[string]bool
	currentRelations     map[string]string
	relationLabels       map[string]string
	relationBindings     map[*pg_query.RangeVar]string
	relationSequence     int
}

type relationWalk struct {
	relationState
	q                  Querier
	ctx                context.Context
	activeFunctions    map[effectVisit]bool
	activeRelations    map[relationVisit]bool
	fallbacks          map[effectVisit]bool
	rowEffectsInactive bool
	rowRelation        string
	savepoints         []relationSavepoint
	timeoutCaught      bool
	opaqueRequests     bool
}

func newRelationWalk(q Querier, ctx context.Context) *relationWalk {
	return &relationWalk{
		q: q, ctx: ctx,
		relationState: relationState{
			created: map[string]bool{}, functions: map[string][]lockFunction{},
			triggers: map[string][]localLockTrigger{}, indexes: map[string]string{},
			views: map[string]*pg_query.Node{}, rules: map[string][]localLockRule{},
			replacements: map[string]lockFunction{}, droppedTriggers: map[string]map[string]bool{},
			columns: map[string][]expressionColumn{}, expressionParameters: map[int32]uint32{}, expressionBindings: map[string]uint32{},
			catalogColumns: map[string][]expressionColumn{}, columnReferences: map[*pg_query.ColumnRef]columnIdentity{},
			replicationRole: "origin",
			relationNames:   map[string]string{}, temporary: map[string]string{}, defaultSchema: "public",
			searchPath: []string{"pg_catalog", "public"}, dropped: map[string]bool{}, unresolvedOperators: map[string]bool{}, routineSecurity: map[string]bool{},
			casts:     map[expressionCastKey][]expressionCast{},
			operators: map[string][]expressionOperator{}, routineConfig: map[string][]string{}, droppedFunctions: map[string]bool{},
			currentRelations: map[string]string{}, relationLabels: map[string]string{}, relationBindings: map[*pg_query.RangeVar]string{},
		},
		activeFunctions: map[effectVisit]bool{}, activeRelations: map[relationVisit]bool{},
	}
}

func relationSafeSetting(name string) bool {
	name = strings.ToLower(name)
	return name == "lock_timeout" || name == "statement_timeout" || name == "synchronous_commit" ||
		name == "dispatch.statement_timeout_before"
}

func (w *relationWalk) statement(s statement, entry *StatementLock, bound *EffectiveLockTimeout, called bool) error {
	if !called {
		clear(w.fallbacks)
	}
	if handled, err := w.transaction(s, entry, bound, called); handled {
		return err
	}
	if handled, err := w.replicationSetting(s, entry, bound); handled {
		return err
	}
	resolutionChange := s.tree.GetDiscardStmt() != nil
	if v := s.tree.GetVariableSetStmt(); v != nil && (v.GetKind() == pg_query.VariableSetKind_VAR_RESET_ALL || !relationSafeSetting(v.GetName())) {
		resolutionChange = true
	}
	if resolutionChange {
		w.resolutionUnknown = "settings change relation resolution: " + firstLine(s.text)
		if err := w.fallback(entry, bound, w.resolutionUnknown); err != nil {
			return err
		}
	}
	if change, changes := timeoutChange(s); changes {
		entry.TimeoutChanges = append(entry.TimeoutChanges, change)
		if called {
			change = unknownLockTimeout("called code: " + firstLine(s.text))
		}
		*bound = change
		return nil
	}
	if w.resolutionUnknown != "" {
		return w.fallback(entry, bound, w.resolutionUnknown)
	}
	if err := w.qualifyRelations(s); err != nil {
		return fmt.Errorf("resolve statement relations: %w", err)
	}
	if err := w.skipColumnNoops(s); err != nil {
		return err
	}
	if s.tree.GetCreateEventTrigStmt() != nil {
		w.rowPrecisionUnknown = true
	}
	if tag, ddl := statementDDLTag(s); ddl {
		w.rowPrecisionUnknown = true
		if err := w.ddlEffects(tag, entry, bound); err != nil {
			return err
		}
	}
	if function := s.tree.GetCreateFunctionStmt(); function != nil {
		if err := w.rememberFunction(function, s.text); err != nil {
			return err
		}
		return nil
	}
	if block := s.tree.GetDoStmt(); block != nil {
		language, body := functionOptions(block.GetArgs())
		if language != "" && language != "plpgsql" {
			return w.fallback(entry, bound, "unresolved DO language "+language)
		}
		definition := "create function __lock_body__() returns void language plpgsql as '" + strings.ReplaceAll(body, "'", "''") + "'"
		return w.plpgsql(definition, entry, bound, "DO block")
	}
	raw := rawStatementLocks(s)
	if raw.unknown != "" {
		return w.fallback(entry, bound, raw.unknown)
	}
	if !called && raw.concurrentDrop != "" {
		entry.ConcurrentDrop.Name = raw.concurrentDrop
	}
	for _, name := range raw.created {
		key, vacant := w.relationAt(name)
		if vacant {
			w.createRelation(name)
			entry.CreatedRelations = append(entry.CreatedRelations, name)
			continue
		}
		exists := false
		if w.q != nil && !w.created[key] {
			if err := w.q.QueryRow(w.ctx, "select pg_catalog.to_regclass($1) is not null", key).Scan(&exists); err != nil {
				return fmt.Errorf("resolve created relation %s: %w", name, err)
			}
		}
		if create := s.tree.GetCreateStmt(); create != nil && create.GetIfNotExists() && (exists || w.created[key]) {
			return nil
		}
		if !exists {
			w.created[key] = true
			entry.CreatedRelations = append(entry.CreatedRelations, name)
		}
	}
	before := *bound
	for _, call := range raw.calls {
		if err := w.call(call, entry, bound); err != nil {
			return err
		}
	}
	if !bound.Known && before != *bound {
		entry.Timeout = *bound
	}
	if err := w.implicitExpressions(s, raw.calls, entry, bound); err != nil {
		return err
	}
	var updatedColumns []string
	if !called {
		updatedColumns = plainUpdateColumns(s)
	}
	for _, request := range raw.requests {
		request.direct = !called
		if request.source != nil && !request.index {
			request.key = w.relationRef(request.source)
		}
		if request.write == updatesRows {
			request.updatedColumns = updatedColumns
		}
		if err := w.relation(request, entry, bound, ""); err != nil {
			return err
		}
	}
	if index := s.tree.GetIndexStmt(); index != nil && index.GetIdxname() != "" {
		name := pgx.Identifier{index.GetIdxname()}
		if schema := index.GetRelation().GetSchemaname(); schema != "" {
			name = pgx.Identifier{schema, index.GetIdxname()}
		}
		w.indexes[identifierName(name)] = w.relationRef(index.GetRelation())
	}
	if view := s.tree.GetViewStmt(); view != nil {
		name := w.relationRef(view.GetView())
		if err := w.rememberView(name, view.GetQuery(), []string(names(view.GetAliases())), false); err != nil {
			return err
		}
	}
	if trigger := s.tree.GetCreateTrigStmt(); trigger != nil {
		name := w.relationRef(trigger.GetRelation())
		columns, err := w.columnIdentities(name, []string(names(trigger.GetColumns())))
		if err != nil {
			return err
		}
		if err := w.bindColumnExpression(name, trigger.GetWhenClause(), false); err != nil {
			return err
		}
		w.triggerSequence++
		w.triggers[name] = append(w.triggers[name], localLockTrigger{
			name: trigger.GetTrigname(), call: functionCall{name: names(trigger.GetFuncname()), argc: 0},
			events: triggerEvents(int(trigger.GetEvents())), columns: columns, when: trigger.GetWhenClause(), mode: "O",
			before: trigger.GetTiming()&2 != 0, row: trigger.GetRow(), instead: trigger.GetTiming()&64 != 0, sequence: w.triggerSequence,
		})
	}
	if trigger := s.tree.GetCreateEventTrigStmt(); trigger != nil {
		w.eventTriggers = append(w.eventTriggers, functionCall{name: names(trigger.GetFuncname()), argc: 0})
	}
	var from string
	if create := s.tree.GetCreateStmt(); create != nil {
		from = w.relationRef(create.GetRelation())
	}
	if alter := s.tree.GetAlterTableStmt(); alter != nil {
		from = w.relationRef(alter.GetRelation())
	}
	if create := s.tree.GetCreateStmt(); create != nil && create.GetIfNotExists() && !w.created[from] {
		return nil
	}
	if err := w.rememberRules(s); err != nil {
		return err
	}
	w.rememberTriggerModes(s)
	if err := w.rememberDroppedTriggers(s); err != nil {
		return err
	}
	if err := w.rememberColumns(s); err != nil {
		return err
	}
	if from != "" {
		var added []keyReference
		walk(s.tree.ProtoReflect(), func(m protoreflect.Message) {
			if constraint, ok := m.Interface().(*pg_query.Constraint); ok && constraint.GetPktable() != nil {
				added = append(added, keyReference{from: from, to: w.relationRef(constraint.GetPktable()), onDelete: constraint.GetFkDelAction(), onUpdate: constraint.GetFkUpdAction()})
			}
		})
		if len(added) > 0 {
			if err := w.readForeignKeys(); err != nil {
				return err
			}
			w.keys = append(w.keys, added...)
		}
	}
	if err := w.rememberExpressionDDL(s, entry, bound); err != nil {
		return err
	}
	w.rememberRelationRename(s)
	return nil
}

func (w *relationWalk) relationColumns(name string) ([]expressionColumn, error) {
	if columns, ok := w.columns[name]; ok {
		return columns, nil
	}
	if name == "" || w.q == nil || w.created[name] {
		return nil, nil
	}
	rows, err := w.q.Query(w.ctx, `select a.attnum,a.attname::pg_catalog.text,a.atttypid,a.attgenerated OPERATOR(pg_catalog.<>) '',coalesce(pg_catalog.pg_get_expr(d.adbin,d.adrelid),pg_catalog.pg_get_expr(t.typdefaultbin,0),'')
		from pg_catalog.pg_attribute a left join pg_catalog.pg_attrdef d on d.adrelid OPERATOR(pg_catalog.=) a.attrelid and d.adnum OPERATOR(pg_catalog.=) a.attnum
		join pg_catalog.pg_type t on t.oid OPERATOR(pg_catalog.=) a.atttypid
		where a.attrelid OPERATOR(pg_catalog.=) pg_catalog.to_regclass($1)::pg_catalog.oid and a.attnum OPERATOR(pg_catalog.>) 0 and not a.attisdropped order by a.attnum`, name)
	if err != nil {
		return nil, err
	}
	columns, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (expressionColumn, error) {
		var column expressionColumn
		var expression string
		column.attribute.relation = name
		if err := row.Scan(&column.attribute.number, &column.name, &column.typeID, &column.generated, &expression); err != nil {
			return column, err
		}
		if expression != "" {
			statements, ok := parseStatements("select " + expression)
			if !ok || len(statements) != 1 || len(statements[0].tree.GetSelectStmt().GetTargetList()) != 1 {
				column.defaultUnknown = true
			} else {
				column.defaultExpr = statements[0].tree.GetSelectStmt().GetTargetList()[0].GetResTarget().GetVal()
			}
		}
		return column, nil
	})
	if err != nil {
		return nil, err
	}
	w.columns[name] = columns
	w.catalogColumns[name] = slices.Clone(columns)
	for _, column := range columns {
		if err := w.bindColumnExpression(name, column.defaultExpr, true); err != nil {
			return nil, err
		}
	}
	return columns, nil
}

func (w *relationWalk) rememberView(name string, query *pg_query.Node, aliases []string, catalog bool) error {
	query = proto.Clone(query).(*pg_query.Node)
	if err := w.bindRelations(query.ProtoReflect(), catalog); err != nil {
		return err
	}
	if err := w.bindViewColumns(query, catalog); err != nil {
		return err
	}
	prior, err := w.relationColumns(name)
	if err != nil {
		return err
	}
	base, err := w.relationColumns(w.singleViewTarget(query))
	if err != nil {
		return err
	}
	var projected []expressionColumn
	for _, item := range query.GetSelectStmt().GetTargetList() {
		result := item.GetResTarget()
		fields := result.GetVal().GetColumnRef().GetFields()
		if len(fields) == 0 {
			projected = append(projected, expressionColumn{name: result.GetName()})
			continue
		}
		last := fields[len(fields)-1]
		if last.GetAStar() != nil {
			for _, column := range base {
				projected = append(projected, expressionColumn{name: column.name, typeID: column.typeID, source: column.attribute})
			}
			continue
		}
		source := last.GetString_().GetSval()
		column := expressionColumn{name: result.GetName(), source: w.columnReferences[result.GetVal().GetColumnRef()]}
		if column.name == "" {
			column.name = source
		}
		if candidate, ok := w.columnByIdentity(column.source); ok {
			column.typeID = candidate.typeID
		}
		projected = append(projected, column)
	}
	for i, column := range prior {
		if i < len(projected) {
			projected[i].name, projected[i].typeID = column.name, column.typeID
			projected[i].defaultExpr, projected[i].generated = column.defaultExpr, column.generated
			projected[i].defaultUnknown = column.defaultUnknown
			projected[i].attribute = column.attribute
		}
	}
	if len(projected) == 0 {
		projected = prior
	}
	for i, alias := range aliases {
		if i < len(projected) {
			projected[i].name = alias
		}
	}
	for i := range projected {
		if projected[i].attribute.number == 0 {
			projected[i].attribute = w.newColumnIdentity(name)
		}
	}
	w.views[name], w.columns[name] = query, projected
	return nil
}

func (w *relationWalk) rememberColumns(s statement) error {
	if create := s.tree.GetCreateStmt(); create != nil {
		name := w.relationRef(create.GetRelation())
		if _, modeled := w.columns[name]; create.GetIfNotExists() && (modeled || !w.created[name]) {
			return nil
		}
		columns := make([]expressionColumn, 0, len(create.GetTableElts()))
		for _, element := range create.GetTableElts() {
			column := element.GetColumnDef()
			if column == nil {
				continue
			}
			typeID, err := w.columnTypeID(column.GetTypeName())
			if err != nil {
				return err
			}
			value := expressionColumn{name: column.GetColname(), typeID: typeID, attribute: w.newColumnIdentity(name)}
			value.setDefault(column)
			if err := w.typeDefault(&value); err != nil {
				return err
			}
			columns = append(columns, value)
		}
		w.columns[name] = columns
		for _, column := range columns {
			if err := w.bindColumnExpression(name, column.defaultExpr, false); err != nil {
				return err
			}
		}
	}
	if alter := s.tree.GetAlterTableStmt(); alter != nil {
		name := w.relationRef(alter.GetRelation())
		columns, err := w.relationColumns(name)
		if err != nil {
			return err
		}
		for _, node := range alter.GetCmds() {
			cmd := node.GetAlterTableCmd()
			switch cmd.GetSubtype() {
			case pg_query.AlterTableType_AT_AddColumn:
				column := cmd.GetDef().GetColumnDef()
				if column == nil {
					continue
				}
				if cmd.GetMissingOk() && slices.ContainsFunc(columns, func(existing expressionColumn) bool { return existing.name == column.GetColname() }) {
					continue
				}
				typeID, err := w.columnTypeID(column.GetTypeName())
				if err != nil {
					return err
				}
				value := expressionColumn{name: column.GetColname(), typeID: typeID, attribute: w.newColumnIdentity(name)}
				value.setDefault(column)
				if err := w.typeDefault(&value); err != nil {
					return err
				}
				columns = append(columns, value)
				w.columns[name] = columns
				if err := w.bindColumnExpression(name, value.defaultExpr, false); err != nil {
					return err
				}
			case pg_query.AlterTableType_AT_DropColumn:
				columns, err = w.dropColumn(name, columns, cmd.GetName(), cmd.GetBehavior() == pg_query.DropBehavior_DROP_CASCADE)
				if err != nil {
					return err
				}
			case pg_query.AlterTableType_AT_ColumnDefault:
				for i := range columns {
					if columns[i].name == cmd.GetName() {
						columns[i].defaultExpr = cmd.GetDef()
						columns[i].defaultUnknown = false
						if err := w.typeDefault(&columns[i]); err != nil {
							return err
						}
					}
				}
			case pg_query.AlterTableType_AT_AlterColumnType:
				column := cmd.GetDef().GetColumnDef()
				if column == nil {
					continue
				}
				typeID, err := w.columnTypeID(column.GetTypeName())
				if err != nil {
					return err
				}
				for i := range columns {
					if columns[i].name == cmd.GetName() {
						columns[i].typeID = typeID
					}
				}
			}
		}
		w.columns[name] = columns
		for _, column := range columns {
			if err := w.bindColumnExpression(name, column.defaultExpr, false); err != nil {
				return err
			}
		}
	}
	if rename := s.tree.GetRenameStmt(); rename != nil && rename.GetRenameType() == pg_query.ObjectType_OBJECT_COLUMN {
		name := w.relationRef(rename.GetRelation())
		columns, err := w.relationColumns(name)
		if err != nil {
			return err
		}
		for i := range columns {
			if columns[i].name == rename.GetSubname() {
				columns[i].name = rename.GetNewname()
			}
		}
		w.columns[name] = columns
	}
	return nil
}

func (w *relationWalk) columnTypeID(node *pg_query.TypeName) (uint32, error) {
	if node == nil || w.q == nil {
		return 0, nil
	}
	name := identifierName(names(node.GetNames()))
	if len(node.GetArrayBounds()) != 0 {
		name += "[]"
	}
	var oid uint32
	if err := w.q.QueryRow(w.ctx, `select coalesce(pg_catalog.to_regtype($1)::pg_catalog.oid,0)`, name).Scan(&oid); err != nil {
		return 0, err
	}
	return oid, nil
}

func (w *relationWalk) singleViewTarget(query *pg_query.Node) string {
	selectStmt := query.GetSelectStmt()
	if selectStmt == nil || len(selectStmt.GetFromClause()) != 1 {
		return ""
	}
	return w.relationRef(selectStmt.GetFromClause()[0].GetRangeVar())
}

func triggerEvents(events int) rowOps {
	var result rowOps
	if events&4 != 0 {
		result |= insertsRows
	}
	if events&8 != 0 {
		result |= deletesRows
	}
	if events&16 != 0 {
		result |= updatesRows
	}
	if events&32 != 0 {
		result |= truncatesRows
	}
	return result
}

func statementDDLTag(s statement) (string, bool) {
	switch s.node {
	case "CreateFunctionStmt":
		if s.tree.GetCreateFunctionStmt().GetIsProcedure() {
			return "CREATE PROCEDURE", true
		}
		return "CREATE FUNCTION", true
	case "CreateStmt":
		return "CREATE TABLE", true
	case "ViewStmt":
		return "CREATE VIEW", true
	case "IndexStmt":
		return "CREATE INDEX", true
	case "CreateTrigStmt":
		return "CREATE TRIGGER", true
	case "RuleStmt":
		return "CREATE RULE", true
	case "AlterTableStmt":
		switch s.tree.GetAlterTableStmt().GetObjtype() {
		case pg_query.ObjectType_OBJECT_INDEX:
			return "ALTER INDEX", true
		case pg_query.ObjectType_OBJECT_VIEW:
			return "ALTER VIEW", true
		case pg_query.ObjectType_OBJECT_MATVIEW:
			return "ALTER MATERIALIZED VIEW", true
		case pg_query.ObjectType_OBJECT_FOREIGN_TABLE:
			return "ALTER FOREIGN TABLE", true
		case pg_query.ObjectType_OBJECT_SEQUENCE:
			return "ALTER SEQUENCE", true
		default:
			return "ALTER TABLE", true
		}
	case "RenameStmt":
		if s.tree.GetRenameStmt().GetRenameType() == pg_query.ObjectType_OBJECT_INDEX {
			return "ALTER INDEX", true
		}
		return "", true
	case "DropStmt":
		if s.tree.GetDropStmt().GetRemoveType() == pg_query.ObjectType_OBJECT_MATVIEW {
			return "DROP MATERIALIZED VIEW", true
		}
		return "DROP " + strings.ReplaceAll(strings.TrimPrefix(s.tree.GetDropStmt().GetRemoveType().String(), "OBJECT_"), "_", " "), true
	case "CreateEventTrigStmt":
		return "", false
	}
	return "", strings.HasPrefix(s.node, "Create") || strings.HasPrefix(s.node, "Alter") || strings.HasPrefix(s.node, "Drop")
}

func (w *relationWalk) ddlEffects(tag string, entry *StatementLock, bound *EffectiveLockTimeout) error {
	for _, call := range w.eventTriggers {
		if err := w.call(call, entry, bound); err != nil {
			return err
		}
	}
	if w.q == nil {
		return nil
	}
	rows, err := w.q.Query(w.ctx, `select p.oid::pg_catalog.text,p.oid::pg_catalog.regprocedure::pg_catalog.text,p.prokind::pg_catalog.text,l.lanname,pg_catalog.pg_get_functiondef(p.oid),p.prosrc,coalesce(p.proconfig,'{}'::pg_catalog.text[]),n.nspname OPERATOR(pg_catalog.=) 'pg_catalog',p.proowner,p.prosecdef
		from pg_catalog.pg_event_trigger e join pg_catalog.pg_proc p on p.oid OPERATOR(pg_catalog.=) e.evtfoid join pg_catalog.pg_language l on l.oid OPERATOR(pg_catalog.=) p.prolang join pg_catalog.pg_namespace n on n.oid OPERATOR(pg_catalog.=) p.pronamespace
		where e.evtevent OPERATOR(pg_catalog.=) any(array['ddl_command_start','ddl_command_end','sql_drop','table_rewrite']::pg_catalog.text[]) and e.evtenabled OPERATOR(pg_catalog.<>) 'D'
		and (e.evtenabled OPERATOR(pg_catalog.=) 'A' or (e.evtenabled OPERATOR(pg_catalog.=) 'R') OPERATOR(pg_catalog.=) ($2::pg_catalog.text OPERATOR(pg_catalog.=) 'replica'))
		and ($1::pg_catalog.text OPERATOR(pg_catalog.=) '' or e.evttags is null or $1::pg_catalog.text OPERATOR(pg_catalog.=) any(e.evttags)) order by e.oid`, tag, w.replicationRole)
	if err != nil {
		return fmt.Errorf("read DDL event triggers: %w", err)
	}
	functions, err := pgx.CollectRows(rows, scanLockFunction)
	if err != nil {
		return fmt.Errorf("read DDL event triggers: %w", err)
	}
	for _, f := range functions {
		if err := w.function(f, entry, bound); err != nil {
			return err
		}
	}
	return nil
}

func (w *relationWalk) relation(request rawRelationRequest, entry *StatementLock, bound *EffectiveLockTimeout, through string) error {
	inactive := w.rowEffectsInactive
	if !inactive && request.inactive {
		defer w.restoreRelationState(entry, bound)()
	}
	w.rowEffectsInactive = inactive || request.inactive
	defer func() { w.rowEffectsInactive = inactive }()
	if request.name == "" {
		return w.fallback(entry, bound, "empty relation name")
	}
	name, kind, hasChildren, partitionOf := request.key, "", false, ""
	if name == "" {
		resolved, err := w.qualifyName(request.name)
		if err != nil {
			return err
		}
		if entry.ConcurrentDrop.Name == request.name {
			entry.ConcurrentDrop.Name = resolved
		}
		request.name, name = resolved, resolved
		if !request.index {
			name = w.relationKey(resolved)
		}
	}
	if request.index {
		if table := w.indexes[name]; table != "" && entry.ConcurrentDrop.Name != name {
			name = table
		} else if w.q != nil {
			var table string
			if entry.ConcurrentDrop.Name == name {
				var target string
				err := w.q.QueryRow(w.ctx, `select pg_catalog.format('%I.%I',n.nspname,c.relname),case when t.oid is null then '' else pg_catalog.format('%I.%I',tn.nspname,t.relname) end
					from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid OPERATOR(pg_catalog.=) c.relnamespace
					left join pg_catalog.pg_index i on i.indexrelid OPERATOR(pg_catalog.=) c.oid
					left join pg_catalog.pg_class t on t.oid OPERATOR(pg_catalog.=) i.indrelid left join pg_catalog.pg_namespace tn on tn.oid OPERATOR(pg_catalog.=) t.relnamespace
					where c.oid OPERATOR(pg_catalog.=) pg_catalog.to_regclass($1)::pg_catalog.oid`, name).Scan(&target, &table)
				if errors.Is(err, pgx.ErrNoRows) {
					entry.ConcurrentDrop.Absent = true
					return nil
				}
				if err != nil {
					return fmt.Errorf("resolve concurrent-drop target %s: %w", name, err)
				}
				entry.ConcurrentDrop.Name = canonicalRelationIdentity(target)
				table = canonicalRelationIdentity(table)
			} else {
				var err error
				table, err = catalogIndexTable(w.ctx, w.q, name)
				if err != nil {
					return err
				}
			}
			if table == "" {
				return w.fallback(entry, bound, "unresolved index "+name)
			}
			name = table
		} else {
			return w.fallback(entry, bound, "unresolved index "+name)
		}
	}
	if !w.created[name] && w.q != nil {
		err := w.q.QueryRow(w.ctx, `select pg_catalog.format('%I.%I',n.nspname,c.relname),c.relkind::pg_catalog.text,c.relhassubclass,
			coalesce((select pg_catalog.format('%I.%I',pn.nspname,p.relname) from pg_catalog.pg_inherits i
				join pg_catalog.pg_class p on p.oid OPERATOR(pg_catalog.=) i.inhparent join pg_catalog.pg_namespace pn on pn.oid OPERATOR(pg_catalog.=) p.relnamespace
				where i.inhrelid OPERATOR(pg_catalog.=) c.oid and c.relispartition),'')
			from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid OPERATOR(pg_catalog.=) c.relnamespace
			where c.oid OPERATOR(pg_catalog.=) pg_catalog.to_regclass($1)::pg_catalog.oid`, name).Scan(&name, &kind, &hasChildren, &partitionOf)
		if errors.Is(err, pgx.ErrNoRows) {
			return w.fallback(entry, bound, "unresolved relation "+request.name)
		}
		if err != nil {
			return fmt.Errorf("resolve relation %s: %w", request.name, err)
		}
		name, partitionOf = canonicalRelationIdentity(name), canonicalRelationIdentity(partitionOf)
	}
	if w.views[name] != nil {
		kind = "v"
	}
	previousRowRelation := w.rowRelation
	w.rowRelation = name
	defer func() { w.rowRelation = previousRowRelation }()
	columns, err := w.foreignKeyUpdateColumns(name, request.updatedColumns)
	if err != nil {
		return err
	}
	entry.Requests = append(entry.Requests, RelationLockRequest{Relation: w.requestRelation(name), Mode: request.mode, Timeout: *bound, Created: w.created[name], Through: w.requestRelation(through), Direct: request.direct, Inactive: w.rowEffectsInactive, RelationOnly: request.relationOnly, TimeoutEscapes: !w.timeoutCaught})
	entry.visited = append(entry.visited, visitedRelation{key: name, through: through})
	if request.read {
		entry.Reads = append(entry.Reads, w.requestRelation(name))
	}
	if request.definition && !w.rowEffectsInactive {
		defer w.restoreRelationState(entry, bound)()
		w.rowEffectsInactive = true
	}
	moves := request.moves || kind == "p" && request.children != noChildren && request.write&updatesRows != 0 && request.write&insertsRows == 0
	key := relationVisit{name: name, mode: request.mode, write: request.write, children: request.children, moves: moves,
		precise: len(request.updatedColumns) != 0, inactive: w.rowEffectsInactive, bypassPolicies: request.bypassPolicies,
		inputs: fmt.Sprintf("%q/%q/%+v/%d", request.updatedColumns, request.triggerColumns, request.defaults, w.accessPrincipal), principal: w.principal, timeoutCaught: w.timeoutCaught}
	if w.activeRelations[key] {
		return nil
	}
	w.activeRelations[key] = true
	defer delete(w.activeRelations, key)
	executableWrite := request.write
	if request.write != 0 {
		suppressed, err := w.rewriteRules(name, request, entry, bound)
		if err != nil {
			return err
		}
		executableWrite &^= suppressed
	}
	storageWrite := executableWrite
	if kind == "v" || w.views[name] != nil {
		instead, err := w.insteadOfOperations(name, request.write, entry, bound)
		if err != nil {
			return err
		}
		storageWrite &^= instead
	}
	if request.write&(insertsRows|updatesRows|deletesRows|truncatesRows) != 0 {
		entry.Writes = append(entry.Writes, w.requestRelation(name))
		if !w.rowEffectsInactive && kind != "v" && executableWrite != 0 {
			entry.RowEffects.Writes = append(entry.RowEffects.Writes, w.requestRelation(name))
			if w.priorWrites == nil {
				w.priorWrites = make(map[string]bool)
			}
			w.priorWrites[name] = true
		}
	}
	if request.rowLock {
		entry.RowLocks = append(entry.RowLocks, w.requestRelation(name))
		if !w.rowEffectsInactive && kind != "v" {
			entry.RowEffects.RowLocks = append(entry.RowEffects.RowLocks, w.requestRelation(name))
		}
	}
	firstDependency := len(entry.visited)
	principal := w.accessPrincipal
	if kind == "v" {
		next, err := w.relationExecutionPrincipal(name)
		if err != nil {
			return err
		}
		w.accessPrincipal = next
		defer func() { w.accessPrincipal = principal }()
	}
	if kind == "m" && request.refresh {
		principal := w.principal
		next, err := w.relationExecutionPrincipal(name)
		if err != nil {
			return err
		}
		w.principal = next
		defer func() { w.principal = principal }()
	}
	if view := w.views[name]; view != nil {
		if err := w.typedBody(w.effectiveColumnExpression(view), entry, bound, "view "+name); err != nil {
			return err
		}
	}
	if (kind == "v" || kind == "m" && request.refresh) && w.views[name] == nil {
		var definition string
		if err := w.q.QueryRow(w.ctx, "select pg_catalog.pg_get_viewdef(pg_catalog.to_regclass($1), true)", name).Scan(&definition); err != nil {
			return fmt.Errorf("read view %s: %w", name, err)
		}
		statements, ok := parseStatements(definition)
		if !ok || len(statements) != 1 {
			return w.fallback(entry, bound, "unreadable view "+name)
		}
		if kind == "v" {
			if err := w.rememberView(name, statements[0].tree, nil, true); err != nil {
				return err
			}
		}
		if kind != "v" {
			if err := w.bindRelations(statements[0].tree.ProtoReflect(), true); err != nil {
				return err
			}
			if err := w.bindViewColumns(statements[0].tree, true); err != nil {
				return err
			}
		}
		body := statements[0].tree
		if kind == "v" {
			body = w.views[name]
		}
		if err := w.typedBody(w.effectiveColumnExpression(body), entry, bound, "view "+name); err != nil {
			return err
		}
	}
	if (request.write != 0 || request.rowLock) && (kind == "v" || w.views[name] != nil) {
		dependencies := entry.visited[firstDependency:]
		target := w.singleViewTarget(w.views[name])
		for _, dependency := range dependencies {
			if dependency.key == name || dependency.through != "" && slices.ContainsFunc(dependencies, func(other visitedRelation) bool { return other.key == dependency.through }) {
				continue
			}
			next := rawRelationRequest{name: dependency.key, key: dependency.key, mode: request.mode, write: request.write,
				read: request.read, rowLock: request.rowLock, children: partitionChildren,
				defaults: request.defaults, triggerColumns: request.triggerColumns, updatedColumns: request.updatedColumns,
				bypassPolicies: request.bypassPolicies}
			if target != "" && dependency.key != target {
				next.mode, next.write, next.read, next.rowLock = "AccessShareLock", 0, true, false
				next.defaults, next.triggerColumns, next.updatedColumns = defaultUse{}, nil, nil
			} else if target != "" {
				if err := w.mapViewRequest(name, &next); err != nil {
					return err
				}
			}
			next.inactive = request.write != 0 && storageWrite == 0
			if slices.ContainsFunc(dependencies, func(other visitedRelation) bool { return other.through == dependency.key }) {
				next.children = allChildren
			}
			if err := w.relation(next, entry, bound, name); err != nil {
				return err
			}
		}
	}
	if executableWrite&(insertsRows|updatesRows) != 0 {
		if err := w.columnDefaults(name, request, entry, bound); err != nil {
			return err
		}
		if err := w.storedWriteExpressions(name, entry, bound); err != nil {
			return err
		}
	}
	if request.read || request.rowLock || executableWrite != 0 {
		if err := w.policyExpressions(name, request, entry, bound); err != nil {
			return err
		}
	}
	if hasChildren && (request.children == allChildren || request.children == partitionChildren && kind == "p") {
		rows, err := w.q.Query(w.ctx, `select pg_catalog.format('%I.%I',n.nspname,c.relname) from pg_catalog.pg_inherits i join pg_catalog.pg_class c on c.oid OPERATOR(pg_catalog.=) i.inhrelid join pg_catalog.pg_namespace n on n.oid OPERATOR(pg_catalog.=) c.relnamespace where i.inhparent OPERATOR(pg_catalog.=) pg_catalog.to_regclass($1)::pg_catalog.oid order by i.inhseqno,i.inhrelid`, name)
		if err != nil {
			return fmt.Errorf("read children of %s: %w", name, err)
		}
		childNames, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("read children of %s: %w", name, err)
		}
		for _, child := range childNames {
			child = canonicalRelationIdentity(child)
			if w.dropped[child] {
				continue
			}
			next := request
			next.name, next.key, next.index, next.moves = child, child, false, moves
			next.direct, next.updatedColumns = false, nil
			if kind != "p" {
				next.write &^= insertsRows
				if next.write == 0 && request.write != 0 {
					continue
				}
			}
			if err := w.relation(next, entry, bound, name); err != nil {
				return err
			}
		}
	}
	if request.write&dropsRows != 0 && partitionOf != "" {
		if err := w.relation(rawRelationRequest{name: partitionOf, key: partitionOf, mode: "AccessExclusiveLock"}, entry, bound, name); err != nil {
			return err
		}
	}
	if executableWrite == 0 {
		return nil
	}
	if w.rowPrecisionUnknown {
		columns = nil
	}
	if err := w.foreignKeyEffects(name, executableWrite, columns, entry, bound); err != nil {
		return err
	}
	events := executableWrite
	if moves {
		events |= insertsRows | deletesRows
	}
	return w.triggerEffects(name, events, request.triggerColumns, entry, bound)
}

func (w *relationWalk) mapViewRequest(view string, request *rawRelationRequest) error {
	columns, err := w.relationColumns(view)
	if err != nil {
		return err
	}
	projected := make([]string, len(columns))
	mapping := make(map[string]string, len(columns))
	for i, column := range columns {
		projected[i] = w.columnName(column.source)
		mapping[column.name] = projected[i]
	}
	mapColumns := func(columns []string) ([]string, bool) {
		var out []string
		for _, column := range columns {
			base := mapping[column]
			if base == "" {
				return nil, false
			}
			out = append(out, base)
		}
		return out, true
	}
	request.triggerColumns, _ = mapColumns(request.triggerColumns)
	request.updatedColumns, _ = mapColumns(request.updatedColumns)
	if !request.defaults.known {
		return nil
	}
	use := request.defaults
	var known bool
	use.supplied, known = mapColumns(use.supplied)
	if !known {
		use.known = false
	}
	use.explicit, known = mapColumns(use.explicit)
	if !known {
		use.known = false
	}
	if use.positional {
		use.positional = false
		use.supplied = nil
		for i := range use.count {
			if i >= len(projected) || projected[i] == "" {
				use.known = false
				break
			}
			use.supplied = append(use.supplied, projected[i])
			if slices.Contains(use.positions, i) {
				use.explicit = append(use.explicit, projected[i])
			}
		}
		use.positions = nil
	}
	for i, column := range columns {
		source := projected[i]
		if (column.defaultExpr != nil || column.defaultUnknown) && source != "" {
			if !slices.Contains(use.supplied, source) {
				use.supplied = append(use.supplied, source)
			}
			use.explicit = slices.DeleteFunc(use.explicit, func(name string) bool { return name == source })
		}
	}
	request.defaults = use
	return nil
}

func (w *relationWalk) insteadOfOperations(name string, events rowOps, entry *StatementLock, bound *EffectiveLockTimeout) (rowOps, error) {
	var result rowOps
	for _, trigger := range w.triggers[name] {
		if trigger.instead && trigger.events&events != 0 && w.triggerEnabled(w.triggerMode(name, trigger.name, trigger.mode, trigger.sequence)) {
			result |= trigger.events & events
		}
	}
	if w.q == nil || w.created[name] {
		return result, nil
	}
	rows, err := w.q.Query(w.ctx, `select t.tgname::pg_catalog.text,t.tgenabled::pg_catalog.text,t.tgtype::pg_catalog.int4 from pg_catalog.pg_trigger t
		where t.tgrelid OPERATOR(pg_catalog.=) pg_catalog.to_regclass($1)::pg_catalog.oid and not t.tgisinternal and (t.tgtype::pg_catalog.int4 OPERATOR(pg_catalog.&) 64) OPERATOR(pg_catalog.<>) 0 and (t.tgtype::pg_catalog.int4 OPERATOR(pg_catalog.&) $2::pg_catalog.int4) OPERATOR(pg_catalog.<>) 0`, name, triggerMask(events))
	if err != nil {
		return 0, fmt.Errorf("read INSTEAD OF triggers of %s: %w", name, err)
	}
	type stored struct {
		name, mode string
		typeBits   int
	}
	triggers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (stored, error) {
		var trigger stored
		err := row.Scan(&trigger.name, &trigger.mode, &trigger.typeBits)
		return trigger, err
	})
	if err != nil {
		return 0, fmt.Errorf("read INSTEAD OF triggers of %s: %w", name, err)
	}
	for _, trigger := range triggers {
		if w.droppedTriggers[name][trigger.name] || slices.ContainsFunc(w.triggers[name], func(local localLockTrigger) bool { return local.name == trigger.name }) {
			continue
		}
		if !w.triggerEnabled(w.triggerMode(name, trigger.name, trigger.mode, 0)) {
			continue
		}
		result |= triggerEvents(trigger.typeBits) & events
	}
	return result, nil
}

func triggerMask(write rowOps) int {
	var mask int
	if write&insertsRows != 0 {
		mask |= 4
	}
	if write&deletesRows != 0 {
		mask |= 8
	}
	if write&updatesRows != 0 {
		mask |= 16
	}
	if write&truncatesRows != 0 {
		mask |= 32
	}
	return mask
}

func scanLockFunction(row pgx.CollectableRow) (lockFunction, error) {
	var f lockFunction
	err := row.Scan(&f.id, &f.name, &f.kind, &f.language, &f.definition, &f.body, &f.config, &f.builtin, &f.owner, &f.definer)
	return f, err
}

func (w *relationWalk) call(call functionCall, entry *StatementLock, bound *EffectiveLockTimeout) error {
	if call.expression && !call.stored && w.q != nil {
		return nil
	}
	scope := newExpressionScope(w, entry, bound)
	candidates, err := scope.resolveFunctions(call, false, false)
	if err != nil {
		return err
	}
	return scope.functionEffects(call, candidates)
}

func (w *relationWalk) builtinCall(f lockFunction, call functionCall, entry *StatementLock, bound *EffectiveLockTimeout) error {
	if !f.builtin || f.language != "internal" {
		return nil
	}
	switch f.body {
	case "nextval_oid":
		return w.nextval(call, entry, bound)
	case "set_config_by_name":
		if call.stored {
			return nil
		}
		return w.setConfigTimeout(call, entry, bound, f.name)
	case "table_to_xml", "table_to_xmlschema", "table_to_xml_and_xmlschema",
		"schema_to_xml", "schema_to_xmlschema", "schema_to_xml_and_xmlschema",
		"database_to_xml", "database_to_xmlschema", "database_to_xml_and_xmlschema":
		return w.tableReadingBuiltin(call, f, entry, bound)
	}
	return nil
}

func (w *relationWalk) setConfigTimeout(call functionCall, entry *StatementLock, bound *EffectiveLockTimeout, source string) error {
	*bound = unknownLockTimeout("call to " + source)
	setting, value := "", ""
	knownSetting, knownValue := false, false
	if len(call.args) > 0 {
		constant := settingArgument(call.args[0]).GetAConst()
		if constant != nil && constant.GetSval() != nil {
			setting, knownSetting = constant.GetSval().GetSval(), true
		}
	}
	if len(call.args) > 1 {
		constant := settingArgument(call.args[1]).GetAConst()
		if constant != nil && constant.GetSval() != nil {
			value, knownValue = constant.GetSval().GetSval(), true
		}
	}
	if !knownSetting || strings.EqualFold(setting, "lock_timeout") {
		change := unknownLockTimeout("call to " + source)
		change.Explicit = true
		if knownSetting && knownValue {
			if duration, err := parseLockDuration(value); err == nil {
				change = EffectiveLockTimeout{Known: true, Duration: duration, Explicit: true}
			} else {
				change.Reason = "call to " + source + ": " + err.Error()
			}
		}
		entry.TimeoutChanges = append(entry.TimeoutChanges, change)
	}
	if !knownSetting || !relationSafeSetting(setting) {
		w.resolutionUnknown = "call to " + source + " can change relation resolution"
		return w.fallback(entry, bound, w.resolutionUnknown)
	}
	return nil
}

func (w *relationWalk) tableReadingBuiltin(call functionCall, f lockFunction, entry *StatementLock, bound *EffectiveLockTimeout) error {
	if !f.builtin || f.language != "internal" {
		return nil
	}
	if call.stored {
		return nil
	}
	switch f.body {
	case "table_to_xml", "table_to_xmlschema", "table_to_xml_and_xmlschema":
		if len(call.args) == 0 {
			return w.fallback(entry, bound, "missing relation argument of "+f.name)
		}
		relation, _, ok := sequenceArgument(call.args[:1])
		if !ok {
			return w.fallback(entry, bound, "unresolved relation argument of "+f.name)
		}
		return w.relation(rawRelationRequest{name: relation, mode: "AccessShareLock", read: true, children: allChildren}, entry, bound, "")
	case "schema_to_xml", "schema_to_xmlschema", "schema_to_xml_and_xmlschema",
		"database_to_xml", "database_to_xmlschema", "database_to_xml_and_xmlschema":
		return w.fallback(entry, bound, "relation-reading builtin "+f.name)
	}
	return nil
}

func (w *relationWalk) nextval(call functionCall, entry *StatementLock, bound *EffectiveLockTimeout) error {
	sequence, early, ok := sequenceArgument(call.args)
	switch {
	case call.stored && !(ok && early):
		return nil
	case call.stored:
		return w.relation(rawRelationRequest{name: sequence, mode: "AccessShareLock"}, entry, bound, "")
	case !ok:
		return w.fallback(entry, bound, "unresolved sequence argument of "+identifierName(call.name))
	}
	return w.relation(rawRelationRequest{name: sequence, mode: "RowExclusiveLock"}, entry, bound, "")
}

func (w *relationWalk) function(f lockFunction, entry *StatementLock, bound *EffectiveLockTimeout) error {
	if replacement, ok := w.replacements[f.id]; ok {
		f = replacement
	}
	if f.definition != "" && !f.metadata {
		var err error
		f, err = newExpressionScope(w, entry, bound).functionMetadata(f)
		if err != nil {
			return err
		}
	}
	rowRelation := w.rowRelation
	if f.result != 2279 {
		w.rowRelation = ""
	}
	defer func() { w.rowRelation = rowRelation }()
	accessPrincipal := w.accessPrincipal
	w.accessPrincipal = 0
	defer func() { w.accessPrincipal = accessPrincipal }()
	parameters, bindings := w.expressionParameters, w.expressionBindings
	w.expressionParameters, w.expressionBindings = map[int32]uint32{}, map[string]uint32{}
	for i, typeID := range f.argTypes {
		w.expressionParameters[int32(i+1)] = typeID
		if i < len(f.argNames) && f.argNames[i] != "" {
			w.expressionBindings[f.argNames[i]] = typeID
		}
	}
	defer func() { w.expressionParameters, w.expressionBindings = parameters, bindings }()
	entry.Functions = append(entry.Functions, f.name)
	visit := effectVisit{name: f.id, inactive: w.rowEffectsInactive, principal: w.principal, row: w.rowRelation, timeoutCaught: w.timeoutCaught}
	if w.activeFunctions[visit] {
		return nil
	}
	w.activeFunctions[visit] = true
	defer delete(w.activeFunctions, visit)
	if definer, ok := w.routineSecurity[f.id]; ok {
		f.definer = definer
	}
	principal := w.principal
	if f.definer {
		w.principal = f.owner
	}
	defer func() { w.principal = principal }()
	if config, ok := w.routineConfig[f.id]; ok {
		f.config = config
	}
	if f.kind == "a" || f.kind == "w" {
		if f.builtin {
			return nil
		}
		return w.fallback(entry, bound, "unresolved support functions of "+f.name)
	}
	for _, setting := range f.config {
		name, value, _ := strings.Cut(setting, "=")
		if strings.EqualFold(name, "lock_timeout") {
			change := EffectiveLockTimeout{Reason: "function configuration of " + f.name, Explicit: true}
			if duration, err := parseLockDuration(value); err == nil {
				change = EffectiveLockTimeout{Known: true, Duration: duration, Explicit: true}
			}
			entry.TimeoutChanges = append(entry.TimeoutChanges, change)
			*bound = unknownLockTimeout("function configuration of " + f.name)
		}
		if !relationSafeSetting(name) {
			w.resolutionUnknown = "function configuration of " + f.name + " changes relation resolution"
			return w.fallback(entry, bound, w.resolutionUnknown)
		}
	}
	if f.builtin && f.language != "sql" && f.language != "plpgsql" {
		if f.language == "internal" {
			switch f.body {
			case "query_to_xml", "query_to_xmlschema", "query_to_xml_and_xmlschema",
				"ts_stat1", "ts_stat2", "tsquery_rewrite_query":
				w.resolutionUnknown = "SQL text executed by " + f.name + " can change relation resolution"
				return w.fallback(entry, bound, w.resolutionUnknown)
			}
		}
		return nil
	}
	switch f.language {
	case "sql":
		if f.body != "" {
			return w.sqlBody(f.body, entry, bound, "function "+f.name)
		}
		body := f.sqlBody
		if body == nil {
			statements, ok := parseStatements(f.definition)
			if !ok || len(statements) != 1 {
				return w.fallback(entry, bound, "unreadable SQL function "+f.name)
			}
			if body = statements[0].tree.GetCreateFunctionStmt().GetSqlBody(); body == nil {
				return w.fallback(entry, bound, "missing SQL body of "+f.name)
			}
			if err := w.bindRelations(body.ProtoReflect(), true); err != nil {
				return err
			}
		}
		return w.typedBody(body, entry, bound, f.name)
	case "plpgsql":
		return w.plpgsql(f.definition, entry, bound, "function "+f.name)
	default:
		return w.fallback(entry, bound, "unresolved language "+f.language+" of function "+f.name)
	}
}

func (w *relationWalk) typedBody(body *pg_query.Node, entry *StatementLock, bound *EffectiveLockTimeout, source string) error {
	if list := body.GetList(); list != nil {
		for _, item := range list.GetItems() {
			if err := w.typedBody(item, entry, bound, source); err != nil {
				return err
			}
		}
		return nil
	}
	kind, _, ok := nodeOf(body)
	if !ok {
		return w.fallback(entry, bound, "unreadable SQL body of "+source)
	}
	n, namesOK := treeNamesOf(body)
	return w.statement(statement{node: kind, tree: body, text: source, names: n, namesOK: namesOK}, entry, bound, true)
}

func (w *relationWalk) sqlBody(sql string, entry *StatementLock, bound *EffectiveLockTimeout, source string) error {
	statements, ok := parseStatements(sql)
	if !ok {
		return w.fallback(entry, bound, "cannot parse "+source)
	}
	for _, s := range statements {
		if _, changes := timeoutChange(s); changes || s.names.setConfig {
			*bound = unknownLockTimeout("lock_timeout can change in " + source)
		}
	}
	for _, s := range statements {
		if err := w.statement(s, entry, bound, true); err != nil {
			return err
		}
	}
	return nil
}

func (w *relationWalk) fallback(entry *StatementLock, bound *EffectiveLockTimeout, reason string) error {
	if !w.rowEffectsInactive {
		w.opaqueRequests = true
	}
	*bound = unknownLockTimeout(reason)
	w.rowPrecisionUnknown = true
	visit := effectVisit{name: reason, inactive: w.rowEffectsInactive}
	if w.fallbacks[visit] {
		return nil
	}
	if w.fallbacks == nil {
		w.fallbacks = make(map[effectVisit]bool)
	}
	w.fallbacks[visit] = true
	entry.Reasons = append(entry.Reasons, reason)
	slog.WarnContext(w.ctx, "relation reading selects every existing table", "reason", reason)
	if w.q == nil {
		return fmt.Errorf("%s: a catalog is required for the conservative all-table fallback", reason)
	}
	rows, err := w.q.Query(w.ctx, `select pg_catalog.format('%I.%I',n.nspname,c.relname) from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid OPERATOR(pg_catalog.=) c.relnamespace where c.relkind OPERATOR(pg_catalog.=) any(array['r','p','f']::pg_catalog."char"[]) and n.nspname OPERATOR(pg_catalog.<>) all(array['pg_catalog','information_schema']::pg_catalog.name[]) and n.nspname OPERATOR(pg_catalog.!~) '^pg_toast' order by 1`)
	if err != nil {
		return fmt.Errorf("select all existing tables after %s: %w", reason, err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, name := range names {
		name = canonicalRelationIdentity(name)
		entry.Requests = append(entry.Requests, RelationLockRequest{Relation: name, Mode: "AccessExclusiveLock", Timeout: *bound, Through: reason, Inactive: w.rowEffectsInactive})
		entry.visited = append(entry.visited, visitedRelation{key: name, through: reason})
		entry.Reads = append(entry.Reads, name)
		entry.Writes = append(entry.Writes, name)
		entry.RowLocks = append(entry.RowLocks, name)
		if !w.rowEffectsInactive {
			entry.RowEffects.Writes = append(entry.RowEffects.Writes, name)
			entry.RowEffects.RowLocks = append(entry.RowEffects.RowLocks, name)
		}
	}
	return nil
}

func (w *relationWalk) readForeignKeys() error {
	if !w.keysRead {
		w.keysRead = true
		if w.q != nil {
			keys, err := readKeyReferences(w.ctx, w.q)
			if err != nil {
				return err
			}
			w.keys = append(w.keys, keys...)
		}
	}
	return nil
}

func (w *relationWalk) foreignKeyUpdateColumns(name string, columns []string) ([]string, error) {
	if len(columns) == 0 || w.priorWrites[name] || w.rowPrecisionUnknown || w.rowEffectsInactive || w.q == nil || w.created[name] {
		return nil, nil
	}
	if err := w.readForeignKeys(); err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(w.keys, func(key keyReference) bool { return key.from == name || key.to == name }) {
		return nil, nil
	}
	var precise bool
	err := w.q.QueryRow(w.ctx, `select c.relkind OPERATOR(pg_catalog.=) 'r' and not c.relhassubclass and not c.relispartition
		and not exists(select from pg_catalog.pg_rewrite r where r.ev_class OPERATOR(pg_catalog.=) c.oid)
		and not exists(select from pg_catalog.pg_trigger t where t.tgrelid OPERATOR(pg_catalog.=) c.oid and not t.tgisinternal and (t.tgtype::pg_catalog.int4 OPERATOR(pg_catalog.&) $3::pg_catalog.int4) OPERATOR(pg_catalog.<>) 0)
		and not exists(select from pg_catalog.pg_attribute a where a.attrelid OPERATOR(pg_catalog.=) c.oid and not a.attisdropped and a.attgenerated OPERATOR(pg_catalog.<>) '')
		and not exists(select from pg_catalog.unnest($2::pg_catalog.text[]) u(name) where not exists(
			select from pg_catalog.pg_attribute a where a.attrelid OPERATOR(pg_catalog.=) c.oid and a.attnum OPERATOR(pg_catalog.>) 0 and not a.attisdropped and a.attname::pg_catalog.text OPERATOR(pg_catalog.=) u.name))
		from pg_catalog.pg_class c where c.oid OPERATOR(pg_catalog.=) pg_catalog.to_regclass($1)::pg_catalog.oid`, name, columns, triggerMask(updatesRows)).Scan(&precise)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read UPDATE column precision of %s: %w", name, err)
	}
	if !precise {
		return nil, nil
	}
	return columns, nil
}

func foreignKeyColumnsChanged(columns, key []string) bool {
	if len(columns) == 0 || len(key) == 0 {
		return true
	}
	for _, column := range key {
		if column == "" || slices.Contains(columns, column) {
			return true
		}
	}
	return false
}

func (w *relationWalk) foreignKeyActive(name string, key keyReference, disabled bool, write rowOps) (bool, error) {
	if key.id == "" || w.q == nil || name != key.from && name != key.to {
		return !disabled && w.replicationRole != "replica", nil
	}
	rows, err := w.q.Query(w.ctx, `select tgname::pg_catalog.text,tgenabled::pg_catalog.text from pg_catalog.pg_trigger
		where tgrelid OPERATOR(pg_catalog.=) pg_catalog.to_regclass($1)::pg_catalog.oid and tgconstraint OPERATOR(pg_catalog.=) $2::pg_catalog.oid and (tgtype::pg_catalog.int4 OPERATOR(pg_catalog.&) $3::pg_catalog.int4) OPERATOR(pg_catalog.<>) 0 order by oid`, name, key.id, triggerMask(write))
	if err != nil {
		return false, fmt.Errorf("read foreign key triggers of %s: %w", name, err)
	}
	type triggerState struct {
		name, mode string
	}
	triggers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (triggerState, error) {
		var trigger triggerState
		err := row.Scan(&trigger.name, &trigger.mode)
		return trigger, err
	})
	if err != nil {
		return false, fmt.Errorf("read foreign key triggers of %s: %w", name, err)
	}
	if len(triggers) == 0 {
		return true, nil
	}
	for _, trigger := range triggers {
		if w.triggerEnabled(w.effectiveTriggerMode(name, trigger.name, trigger.mode, 0, true)) {
			return true, nil
		}
	}
	return false, nil
}

func (w *relationWalk) foreignKeyEffects(name string, write rowOps, columns []string, entry *StatementLock, bound *EffectiveLockTimeout) error {
	if err := w.readForeignKeys(); err != nil {
		return err
	}
	disabled := false
	for _, change := range w.triggerModeChanges {
		if change.relation == name && change.trigger == "*" && change.all {
			disabled = change.mode == "D"
		}
	}
	for _, key := range w.keys {
		if key.from != name && key.to != name || w.dropped[key.from] || w.dropped[key.to] {
			continue
		}
		active, err := w.foreignKeyActive(name, key, disabled, write)
		if err != nil {
			return err
		}
		if key.from == name && write&(insertsRows|updatesRows|dropsRows) != 0 {
			mode := "RowShareLock"
			if write&dropsRows != 0 {
				mode = "AccessExclusiveLock"
			}
			inactive := write&dropsRows == 0 && !active || write == updatesRows && !foreignKeyColumnsChanged(columns, key.fromColumns)
			if err := w.relation(rawRelationRequest{name: key.to, key: key.to, mode: mode, rowLock: write&dropsRows == 0, children: partitionChildren, inactive: inactive, bypassPolicies: true}, entry, bound, name); err != nil {
				return err
			}
		}
		if key.to != name {
			continue
		}
		for _, operation := range [...]struct {
			write  rowOps
			action string
		}{{truncatesRows, ""}, {updatesRows, key.onUpdate}, {deletesRows, key.onDelete}} {
			if write&operation.write == 0 {
				continue
			}
			next := rawRelationRequest{name: key.from, key: key.from, mode: "RowShareLock", rowLock: true, children: partitionChildren, bypassPolicies: true}
			next.inactive = operation.write != truncatesRows && !active || operation.write == updatesRows && !foreignKeyColumnsChanged(columns, key.toColumns)
			switch {
			case operation.write == truncatesRows:
				next.mode, next.write, next.rowLock = "AccessExclusiveLock", truncatesRows, false
			case operation.action == "c":
				next.mode, next.write, next.rowLock = "RowExclusiveLock", operation.write, false
			case operation.action == "n" || operation.action == "d":
				next.mode, next.write, next.rowLock = "RowExclusiveLock", updatesRows, false
			}
			if err := w.relation(next, entry, bound, name); err != nil {
				return err
			}
		}
	}
	return nil
}

func functionOptions(options []*pg_query.Node) (language, body string) {
	for _, option := range options {
		def := option.GetDefElem()
		switch def.GetDefname() {
		case "language":
			language = def.GetArg().GetString_().GetSval()
		case "as":
			items := def.GetArg().GetList().GetItems()
			if len(items) > 0 {
				body = items[0].GetString_().GetSval()
			} else {
				body = def.GetArg().GetString_().GetSval()
			}
		}
	}
	return language, body
}

func lockFunctionFromStatement(node *pg_query.CreateFunctionStmt, text string) lockFunction {
	language, body := functionOptions(node.GetOptions())
	name := identifierName(names(node.GetFuncname()))
	f := lockFunction{id: "local:" + name, name: name, language: language, definition: text, body: body}
	for _, option := range node.GetOptions() {
		if def := option.GetDefElem(); def.GetDefname() == "security" {
			f.definer = def.GetArg().GetBoolean().GetBoolval()
		}
	}
	walk(node.ProtoReflect(), func(m protoreflect.Message) {
		if v, ok := m.Interface().(*pg_query.VariableSetStmt); ok {
			f.config = append(f.config, routineSetting(v, text))
		}
	})
	return f
}

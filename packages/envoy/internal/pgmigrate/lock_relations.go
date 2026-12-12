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
	"google.golang.org/protobuf/reflect/protoreflect"
)

// RelationReading is the complete conservative relation set, including named views. Reasons
// records every fallback to all existing tables; an unresolved body never yields a silent subset.
type RelationReading struct {
	Relations []string
	Reasons   []string
}

// RelationResolver shares the catalog-backed reader between lock analysis and request capture.
// It retains no catalog snapshot or per-request state, and can be reused for independent calls.
type RelationResolver struct{ q Querier }

func NewRelationResolver(q Querier) *RelationResolver { return &RelationResolver{q: q} }

func RelationsRead(ctx context.Context, q Querier, sql string) (RelationReading, error) {
	return NewRelationResolver(q).RelationsRead(ctx, sql)
}

// RelationsRead includes relations read, written or row-locked by the SQL, the sequences its
// nextval calls advance, and the effects of its views, functions, column defaults, inheritance,
// triggers and foreign keys. It executes catalog queries only, never this SQL or its defaults.
func (r *RelationResolver) RelationsRead(ctx context.Context, sql string) (RelationReading, error) {
	statements, err := r.StatementLocks(ctx, sql, LockTimeout)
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

type lockFunction struct {
	id, name, kind, language, definition, body string
	config                                     []string
	builtin                                    bool
}

type localLockTrigger struct {
	call   functionCall
	events rowWrite
}

type effectVisit struct {
	name     string
	inactive bool
}

// relationVisit is one relation the walk is reaching by one operation, which the walk does not
// reach again by that operation while the first reach lasts.
type relationVisit struct {
	name, mode string
	write      rowWrite
	children   childReach
	moves      bool
	// Only a root UPDATE can carry column precision. A recursive write of that same
	// relation has unknown columns, and an inactive FK path must not hide an active one.
	precise, inactive bool
}

type relationWalk struct {
	r               *RelationResolver
	ctx             context.Context
	created         map[string]bool
	functions       map[string][]lockFunction
	triggers        map[string][]localLockTrigger
	eventTriggers   []functionCall
	indexes         map[string]string
	views           map[string]*pg_query.Node
	activeFunctions map[effectVisit]bool
	activeRelations map[relationVisit]bool
	defaults        map[string][]functionCall
	keys            []foreignKey
	keysRead        bool
	fallbacks       map[effectVisit]bool
	// These affect only RowEffects, never the potential relation inventory.
	priorWrites         map[string]bool
	rowEffectsInactive  bool
	rowPrecisionUnknown bool
	// Once settings can change name lookup, this catalog connection's unchanged path is
	// not evidence for later statements. A known-safe setting cannot restore that evidence.
	resolutionUnknown string
}

func newRelationWalk(r *RelationResolver, ctx context.Context) *relationWalk {
	return &relationWalk{
		r: r, ctx: ctx, created: map[string]bool{}, functions: map[string][]lockFunction{},
		triggers: map[string][]localLockTrigger{}, indexes: map[string]string{},
		views: map[string]*pg_query.Node{}, activeFunctions: map[effectVisit]bool{}, activeRelations: map[relationVisit]bool{},
	}
}

// relationSafeSetting lists settings known to leave name lookup and SQL text parsing
// unchanged. synchronous_commit changes only WAL durability and commit waiting.
func relationSafeSetting(name string) bool {
	name = strings.ToLower(name)
	return name == "lock_timeout" || name == "statement_timeout" || name == "synchronous_commit"
}

func (w *relationWalk) statement(s statement, entry *StatementLock, bound *EffectiveLockTimeout, called bool) error {
	if !called {
		clear(w.fallbacks)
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
		if called {
			change = unknownLockTimeout("called code: " + firstLine(s.text))
		}
		*bound = change
		return nil
	}
	if w.resolutionUnknown != "" {
		return w.fallback(entry, bound, w.resolutionUnknown)
	}
	if s.tree.GetCreateEventTrigStmt() != nil {
		// Defining an event trigger changes later DDL, but fires no event trigger itself.
		w.rowPrecisionUnknown = true
	}
	if tag, ddl := statementDDLTag(s); ddl {
		// The walk never executes DDL on its catalog connection. Later column/key/trigger
		// facts can therefore be stale, including changes made by DDL event triggers.
		w.rowPrecisionUnknown = true
		if err := w.ddlEffects(tag, entry, bound); err != nil {
			return err
		}
	}
	if function := s.tree.GetCreateFunctionStmt(); function != nil {
		f := lockFunctionFromStatement(function, s.text)
		w.functions[f.name] = append(w.functions[f.name], f)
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
		exists := false
		if w.r.q != nil {
			if err := w.r.q.QueryRow(w.ctx, "select to_regclass($1) is not null", name).Scan(&exists); err != nil {
				return fmt.Errorf("resolve created relation %s: %w", name, err)
			}
		}
		if !exists {
			w.created[name] = true
			entry.CreatedRelations = append(entry.CreatedRelations, name)
		}
	}
	// Evaluate called code first conservatively. SQL does not promise an expression evaluation
	// order; a function can change the bound before another expression requests a lock.
	before := *bound
	for _, call := range raw.calls {
		if err := w.call(call, entry, bound); err != nil {
			return err
		}
	}
	if !bound.Known && before != *bound {
		entry.Timeout = *bound
	}
	var updatedColumns []string
	if !called {
		updatedColumns = plainUpdateColumns(s)
	}
	for _, request := range raw.requests {
		request.direct = !called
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
		w.indexes[identifierName(name)] = relationName(index.GetRelation())
	}
	if view := s.tree.GetViewStmt(); view != nil {
		w.views[relationName(view.GetView())] = view.GetQuery()
	}
	if trigger := s.tree.GetCreateTrigStmt(); trigger != nil {
		// Register a newly defined trigger for later statements in this same migration.
		w.triggers[relationName(trigger.GetRelation())] = append(w.triggers[relationName(trigger.GetRelation())], localLockTrigger{call: functionCall{name: names(trigger.GetFuncname()), argc: 0}, events: triggerEvents(int(trigger.GetEvents()))})
	}
	if trigger := s.tree.GetCreateEventTrigStmt(); trigger != nil {
		w.eventTriggers = append(w.eventTriggers, functionCall{name: names(trigger.GetFuncname()), argc: 0})
	}
	var from string
	if create := s.tree.GetCreateStmt(); create != nil {
		from = relationName(create.GetRelation())
	}
	if alter := s.tree.GetAlterTableStmt(); alter != nil {
		from = relationName(alter.GetRelation())
	}
	// Keep the new defaults for later writes, without executing them during their definition.
	if from != "" {
		for _, call := range raw.calls {
			if call.stored {
				if w.defaults == nil {
					w.defaults = make(map[string][]functionCall)
				}
				w.defaults[from] = append(w.defaults[from], call)
			}
		}
	}
	if from != "" {
		var added []foreignKey
		walk(s.tree.ProtoReflect(), func(m protoreflect.Message) {
			if constraint, ok := m.Interface().(*pg_query.Constraint); ok && constraint.GetPktable() != nil {
				added = append(added, foreignKey{from: from, to: relationName(constraint.GetPktable()), onDelete: constraint.GetFkDelAction(), onUpdate: constraint.GetFkUpdAction()})
			}
		})
		if len(added) > 0 {
			if err := w.readForeignKeys(); err != nil {
				return err
			}
			w.keys = append(w.keys, added...)
		}
	}
	// Reuse the census's discovery for shapes not yet assigned a typed lock mode. Such a
	// discovered request is unknown, never mislabeled as a plain read with a known bound.
	if w.r.q != nil && len(raw.requests) == 0 && len(s.names.relations) > 0 {
		tables, err := CensusTables(w.ctx, w.r.q, s.text)
		if err != nil {
			return err
		}
		for _, table := range tables {
			unknown := unknownLockTimeout("unresolved lock mode in " + firstLine(s.text))
			if err := w.relation(rawRelationRequest{name: table.Name, mode: "AccessExclusiveLock"}, entry, &unknown, table.Through); err != nil {
				return err
			}
		}
	}
	return nil
}

func triggerEvents(events int) rowWrite {
	var result rowWrite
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
		// PostgreSQL does not fire event triggers on event-trigger definitions themselves.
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
	if w.r.q == nil {
		return nil
	}
	// Like the census, include sql_drop code conservatively when reading DDL. Include disabled
	// definitions too: an earlier statement in this migration can enable one without applying it.
	rows, err := w.r.q.Query(w.ctx, `select p.oid::text, p.oid::regprocedure::text, p.prokind::text, l.lanname, pg_get_functiondef(p.oid), p.prosrc, coalesce(p.proconfig, '{}'::text[]), n.nspname = 'pg_catalog'
		from pg_event_trigger e join pg_proc p on p.oid=e.evtfoid join pg_language l on l.oid=p.prolang join pg_namespace n on n.oid=p.pronamespace
		where e.evtevent in ('ddl_command_start','ddl_command_end','sql_drop','table_rewrite') and ($1 = '' or e.evttags is null or $1=any(e.evttags)) order by e.oid`, tag)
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
	w.rowEffectsInactive = inactive || request.inactive
	defer func() { w.rowEffectsInactive = inactive }()
	if request.name == "" {
		return w.fallback(entry, bound, "empty relation name")
	}
	name, kind, hasChildren, partitionOf := request.name, "", false, ""
	if request.index {
		if table := w.indexes[name]; table != "" && entry.ConcurrentDrop.Name != name {
			name = table
		} else if w.r.q != nil {
			var table string
			if entry.ConcurrentDrop.Name == name {
				var target string
				err := w.r.q.QueryRow(w.ctx, `select c.oid::regclass::text, coalesce(i.indrelid::regclass::text, '')
					from pg_class c left join pg_index i on i.indexrelid = c.oid
					where c.oid = to_regclass($1)`, name).Scan(&target, &table)
				if errors.Is(err, pgx.ErrNoRows) {
					entry.ConcurrentDrop.Absent = true
					return nil
				}
				if err != nil {
					return fmt.Errorf("resolve concurrent-drop target %s: %w", name, err)
				}
				entry.ConcurrentDrop.Name = strings.TrimPrefix(target, "public.")
				table = strings.TrimPrefix(table, "public.")
			} else {
				var err error
				table, err = indexTable(w.ctx, w.r.q, name)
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
	if !w.created[name] && w.r.q != nil {
		err := w.r.q.QueryRow(w.ctx, `select c.oid::regclass::text, c.relkind::text, c.relhassubclass,
			coalesce((select i.inhparent::regclass::text from pg_inherits i where i.inhrelid = c.oid and c.relispartition), '')
			from pg_class c where c.oid = to_regclass($1)`, name).Scan(&name, &kind, &hasChildren, &partitionOf)
		if errors.Is(err, pgx.ErrNoRows) {
			return w.fallback(entry, bound, "unresolved relation "+request.name)
		}
		if err != nil {
			return fmt.Errorf("resolve relation %s: %w", request.name, err)
		}
		name, partitionOf = strings.TrimPrefix(name, "public."), strings.TrimPrefix(partitionOf, "public.")
	}
	// Resolve UPDATE precision before this write enters the transaction's history.
	columns, err := w.foreignKeyUpdateColumns(name, request.updatedColumns)
	if err != nil {
		return err
	}
	entry.Requests = append(entry.Requests, RelationLockRequest{Relation: name, Mode: request.mode, Timeout: *bound, Created: w.created[name], Through: through, Direct: request.direct})
	if request.read {
		entry.Reads = append(entry.Reads, name)
	}
	if request.write&(insertsRows|updatesRows|deletesRows|truncatesRows) != 0 {
		entry.Writes = append(entry.Writes, name)
		if !w.rowEffectsInactive {
			entry.RowEffects.Writes = append(entry.RowEffects.Writes, name)
			if w.priorWrites == nil {
				w.priorWrites = make(map[string]bool)
			}
			w.priorWrites[name] = true
		}
	}
	if request.rowLock {
		entry.RowLocks = append(entry.RowLocks, name)
		if !w.rowEffectsInactive {
			entry.RowEffects.RowLocks = append(entry.RowEffects.RowLocks, name)
		}
	}
	// An UPDATE of a partitioned table with its partitions may move a row from one partition to
	// another, deleting and inserting it there, so the triggers of the table and of each
	// partition it reaches may fire for DELETE and INSERT too. A leaf updated directly, ONLY the
	// table, and ON CONFLICT DO UPDATE move no row; a MERGE's own write already holds both.
	moves := request.moves || kind == "p" && request.children != noChildren && request.write&updatesRows != 0 && request.write&insertsRows == 0
	key := relationVisit{name: name, mode: request.mode, write: request.write, children: request.children, moves: moves,
		precise: len(request.updatedColumns) != 0, inactive: w.rowEffectsInactive}
	if w.activeRelations[key] {
		return nil
	}
	w.activeRelations[key] = true
	defer delete(w.activeRelations, key)
	firstDependency := len(entry.Requests)
	if view := w.views[name]; view != nil {
		if err := w.typedBody(view, entry, bound, "view "+name); err != nil {
			return err
		}
	}
	if (kind == "v" || kind == "m") && w.views[name] == nil {
		var definition string
		if err := w.r.q.QueryRow(w.ctx, "select pg_get_viewdef(to_regclass($1), true)", name).Scan(&definition); err != nil {
			return fmt.Errorf("read view %s: %w", name, err)
		}
		if err := w.sqlBody(definition, entry, bound, "view "+name); err != nil {
			return err
		}
	}
	if (request.write != 0 || request.rowLock) && (kind == "v" || kind == "m" || w.views[name] != nil) {
		// Auto-updatable views reach their base table. For a more complicated view, keeping
		// every dependency is conservative, including its INSTEAD OF trigger's possible path. A
		// request the view's query reached through another of its relations (Through), a child
		// through its parent among them, is reached again from that relation, by its own rule
		// for the operation, never given an INSERT an ordinary parent keeps; the same relation
		// read directly keeps the view's write. A parent whose children the query did not reach
		// still routes into partitions.
		dependencies := entry.Requests[firstDependency:]
		for _, dependency := range dependencies {
			if dependency.Relation == name || dependency.Through != "" && slices.ContainsFunc(dependencies, func(other RelationLockRequest) bool { return other.Relation == dependency.Through }) {
				continue
			}
			next := rawRelationRequest{name: dependency.Relation, mode: request.mode, write: request.write, read: request.read, rowLock: request.rowLock, children: partitionChildren}
			if slices.ContainsFunc(dependencies, func(other RelationLockRequest) bool { return other.Through == dependency.Relation }) {
				next.children = allChildren
			}
			if err := w.relation(next, entry, bound, name); err != nil {
				return err
			}
		}
	}
	if request.write&(insertsRows|updatesRows) != 0 {
		// Defaults created or changed earlier in this walk run when the table is written.
		for _, call := range w.defaults[name] {
			call.stored = false
			if err := w.call(call, entry, bound); err != nil {
				return err
			}
		}
	}
	if request.write&(insertsRows|updatesRows) != 0 && w.r.q != nil && !w.created[name] {
		// Read expressions, never evaluate them. The ordinary call path follows both catalog
		// functions and replacement definitions from earlier statements in this walk.
		rows, err := w.r.q.Query(w.ctx, `select pg_get_expr(adbin, adrelid) from pg_attrdef where adrelid = to_regclass($1) order by adnum`, name)
		if err != nil {
			return fmt.Errorf("read column defaults of %s: %w", name, err)
		}
		defaults, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("read column defaults of %s: %w", name, err)
		}
		for _, expression := range defaults {
			if err := w.sqlBody("select "+expression, entry, bound, "column default of "+name); err != nil {
				return err
			}
		}
	}
	if hasChildren && (request.children == allChildren || request.children == partitionChildren && kind == "p") {
		// Each child is a relation of its own, with the operation's mode, bound and row effects,
		// and a table, whatever index of its parent the statement named.
		rows, err := w.r.q.Query(w.ctx, `select inhrelid::regclass::text from pg_inherits where inhparent = to_regclass($1) order by inhseqno, inhrelid`, name)
		if err != nil {
			return fmt.Errorf("read children of %s: %w", name, err)
		}
		childNames, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("read children of %s: %w", name, err)
		}
		for _, child := range childNames {
			child = strings.TrimPrefix(child, "public.")
			next := request
			next.name, next.index, next.moves = child, false, moves
			next.direct, next.updatedColumns = false, nil
			if kind != "p" {
				// An ordinary parent's children take none of the rows an INSERT, or MERGE's
				// insert, gives the parent, and an INSERT alone does not reach them.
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
	if request.write&dropsTable != 0 && partitionOf != "" {
		// Dropping a partition locks its partitioned parent, which it neither drops nor writes.
		if err := w.relation(rawRelationRequest{name: partitionOf, mode: "AccessExclusiveLock"}, entry, bound, name); err != nil {
			return err
		}
	}
	if request.write == 0 {
		return nil
	}
	if w.rowPrecisionUnknown {
		// A dependency may have reached DDL or a fallback since the precision check.
		columns = nil
	}
	if err := w.foreignKeyEffects(name, request.write, columns, entry, bound); err != nil {
		return err
	}
	// Foreign keys keep the operation's own actions; row movement changes only the triggers.
	events := request.write
	if moves {
		events |= insertsRows | deletesRows
	}
	for _, trigger := range w.triggers[name] {
		if trigger.events&events != 0 {
			if err := w.call(trigger.call, entry, bound); err != nil {
				return err
			}
		}
	}
	if w.r.q == nil {
		return nil
	}
	rows, err := w.r.q.Query(w.ctx, `select p.oid::text, p.oid::regprocedure::text, p.prokind::text, l.lanname, pg_get_functiondef(p.oid), p.prosrc, coalesce(p.proconfig, '{}'::text[]), n.nspname = 'pg_catalog'
		from pg_trigger t join pg_proc p on p.oid = t.tgfoid join pg_language l on l.oid = p.prolang join pg_namespace n on n.oid = p.pronamespace
		where t.tgrelid = to_regclass($1) and not t.tgisinternal and (t.tgtype::int & $2::int) <> 0 order by t.oid`, name, triggerMask(events))
	if err != nil {
		return fmt.Errorf("read triggers of %s: %w", name, err)
	}
	functions, err := pgx.CollectRows(rows, scanLockFunction)
	if err != nil {
		return fmt.Errorf("read triggers of %s: %w", name, err)
	}
	for _, f := range functions {
		if err := w.function(f, entry, bound); err != nil {
			return err
		}
	}
	return nil
}

func triggerMask(write rowWrite) int {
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
	err := row.Scan(&f.id, &f.name, &f.kind, &f.language, &f.definition, &f.body, &f.config, &f.builtin)
	return f, err
}

func (w *relationWalk) call(call functionCall, entry *StatementLock, bound *EffectiveLockTimeout) error {
	if len(call.name) == 0 {
		return w.fallback(entry, bound, "unresolved function name")
	}
	last := call.name[len(call.name)-1]
	name := identifierName(call.name)
	local := w.functions[name]
	for _, f := range local {
		if call.stored {
			entry.Functions = append(entry.Functions, f.name)
			continue
		}
		if err := w.function(f, entry, bound); err != nil {
			return err
		}
	}
	if w.r.q == nil {
		if len(local) > 0 {
			return nil
		}
		return w.fallback(entry, bound, "cannot resolve function "+name+" without a catalog")
	}
	var schema *string
	if len(call.name) > 1 {
		schema = &call.name[len(call.name)-2]
	}
	// Raw trees have no argument types. Follow every visible overload accepting this arity,
	// including defaults and variadics, rather than guessing one from literal spelling.
	rows, err := w.r.q.Query(w.ctx, `select p.oid::text, p.oid::regprocedure::text, p.prokind::text, l.lanname,
		case when p.prokind in ('f','p') and l.lanname in ('sql','plpgsql') then pg_get_functiondef(p.oid) else '' end,
		p.prosrc, coalesce(p.proconfig, '{}'::text[]), n.nspname = 'pg_catalog'
		from pg_proc p join pg_namespace n on n.oid = p.pronamespace join pg_language l on l.oid = p.prolang
		where p.proname = $1 and p.prokind in ('f','p','a','w')
		and (($2::text is null and pg_function_is_visible(p.oid)) or n.nspname = $2)
		and $3 >= p.pronargs - p.pronargdefaults - case when p.provariadic <> 0 then 1 else 0 end
		and ($3 <= p.pronargs or p.provariadic <> 0) order by p.oid`, last, schema, call.argc)
	if err != nil {
		return fmt.Errorf("resolve function %s: %w", name, err)
	}
	functions, err := pgx.CollectRows(rows, scanLockFunction)
	if err != nil {
		return fmt.Errorf("resolve function %s: %w", name, err)
	}
	if len(functions) == 0 {
		if len(local) > 0 {
			return nil
		}
		return w.fallback(entry, bound, "unresolved function "+name)
	}
	for _, f := range functions {
		if call.stored {
			entry.Functions = append(entry.Functions, f.name)
		} else if err := w.function(f, entry, bound); err != nil {
			return err
		}
		if f.builtin && f.language == "internal" {
			switch f.body {
			case "nextval_oid":
				if err := w.nextval(call, entry, bound); err != nil {
					return err
				}
			case "set_config_by_name":
				if call.stored {
					continue
				}
				*bound = unknownLockTimeout("call to " + f.name)
				setting := ""
				if len(call.args) > 0 {
					setting = call.args[0].GetAConst().GetSval().GetSval()
				}
				// A computed name, or any setting not known to leave name lookup and
				// SQL text parsing unchanged, keeps later reads conservative.
				if !relationSafeSetting(setting) {
					w.resolutionUnknown = "call to " + f.name + " can change relation resolution"
					if err := w.fallback(entry, bound, w.resolutionUnknown); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

// nextval handles only the catalog-resolved internal nextval_oid, not a namesake. The catalog
// resolves its constant argument through to_regclass; no argument or SQL effect is evaluated.
// Execution requests ROW EXCLUSIVE. A stored default instead binds an early regclass constant
// under ACCESS SHARE; a late-bound text/computed argument takes no sequence lock at definition.
// A later write replays stored calls as execution, retaining fallback for unresolved targets.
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
	entry.Functions = append(entry.Functions, f.name)
	visit := effectVisit{name: f.id, inactive: w.rowEffectsInactive}
	if w.activeFunctions[visit] {
		return nil
	}
	w.activeFunctions[visit] = true
	defer delete(w.activeFunctions, visit)
	// Aggregate/window effects depend on support code, not an ordinary function body.
	// Keep builtin implementations precise and user support code conservative.
	if f.kind == "a" || f.kind == "w" {
		if f.builtin {
			return nil
		}
		return w.fallback(entry, bound, "unresolved support functions of "+f.name)
	}
	for _, setting := range f.config {
		name, _, _ := strings.Cut(setting, "=")
		if strings.EqualFold(name, "lock_timeout") {
			*bound = unknownLockTimeout("function configuration of " + f.name)
		}
		if !relationSafeSetting(name) {
			w.resolutionUnknown = "function configuration of " + f.name + " changes relation resolution"
			return w.fallback(entry, bound, w.resolutionUnknown)
		}
	}
	if f.builtin && f.language != "sql" && f.language != "plpgsql" {
		if f.language == "internal" {
			// These catalog-resolved implementations execute SQL supplied as text. Its
			// effects cannot be inferred by walking the argument's literal value.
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
		// SQL-standard BEGIN ATOMIC bodies live in prosqlbody, not prosrc. Deparse the
		// definition and walk its typed sql_body rather than treating empty prosrc as no-op.
		statements, ok := parseStatements(f.definition)
		if !ok || len(statements) != 1 {
			return w.fallback(entry, bound, "unreadable SQL function "+f.name)
		}
		body := statements[0].tree.GetCreateFunctionStmt().GetSqlBody()
		if body == nil {
			return w.fallback(entry, bound, "missing SQL body of "+f.name)
		}
		return w.typedBody(body, entry, bound, f.name)
	case "plpgsql":
		return w.plpgsql(f.definition, entry, bound, "function "+f.name)
	default:
		return w.fallback(entry, bound, "unresolved language "+f.language+" of function "+f.name)
	}
}

func (w *relationWalk) typedBody(body *pg_query.Node, entry *StatementLock, bound *EffectiveLockTimeout, source string) error {
	// sql_body is a List of statement Nodes. A ReturnStmt holds an expression, which the
	// ordinary typed walk can read as well. Keep the original function as diagnostic text.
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
	if w.r.q == nil {
		return fmt.Errorf("%s: a catalog is required for the conservative all-table fallback", reason)
	}
	rows, err := w.r.q.Query(w.ctx, `select c.oid::regclass::text from pg_class c join pg_namespace n on n.oid=c.relnamespace where c.relkind in ('r','p','f') and n.nspname not in ('pg_catalog','information_schema') and n.nspname !~ '^pg_toast' order by 1`)
	if err != nil {
		return fmt.Errorf("select all existing tables after %s: %w", reason, err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, name := range names {
		name = strings.TrimPrefix(name, "public.")
		entry.Requests = append(entry.Requests, RelationLockRequest{Relation: name, Mode: "AccessExclusiveLock", Timeout: *bound, Through: reason})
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
		if w.r.q != nil {
			// Read both actions with each key so cascading updates and deletes reach the child.
			keys, err := foreignKeysWithColumns(w.ctx, w.r.q)
			if err != nil {
				return err
			}
			w.keys = append(w.keys, keys...)
		}
	}
	return nil
}

// foreignKeyUpdateColumns admits column exclusion only while the catalog still describes a
// plain table's UPDATE. Triggers/rules can rewrite keys, generated columns can depend on an
// assigned column, and inheritance/partition movement can execute additional operations.
// A prior write can make PostgreSQL recheck an unchanged FK (OLD.xmin is this transaction).
// A new or renamed assignment column, or any earlier DDL, also keeps all FK paths conservative.
func (w *relationWalk) foreignKeyUpdateColumns(name string, columns []string) ([]string, error) {
	if len(columns) == 0 || w.priorWrites[name] || w.rowPrecisionUnknown || w.rowEffectsInactive || w.r.q == nil || w.created[name] {
		return nil, nil
	}
	if err := w.readForeignKeys(); err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(w.keys, func(key foreignKey) bool { return key.from == name || key.to == name }) {
		return nil, nil
	}
	var precise bool
	err := w.r.q.QueryRow(w.ctx, `select c.relkind = 'r' and not c.relhassubclass and not c.relispartition
		and not exists (select from pg_rewrite r where r.ev_class = c.oid)
		and not exists (select from pg_trigger t where t.tgrelid = c.oid and not t.tgisinternal and (t.tgtype::int & $3::int) <> 0)
		and not exists (select from pg_attribute a where a.attrelid = c.oid and not a.attisdropped and a.attgenerated <> '')
		and not exists (select from pg_catalog.unnest($2::text[]) u(name) where not exists (
			select from pg_attribute a where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped and a.attname = u.name))
		from pg_class c where c.oid = to_regclass($1)`, name, columns, triggerMask(updatesRows)).Scan(&precise)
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

// foreignKeyColumnsChanged keeps unknown assignment or key identities active. In particular,
// locally added keys with omitted column lists cannot be excluded using the old catalog.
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

func (w *relationWalk) foreignKeyEffects(name string, write rowWrite, columns []string, entry *StatementLock, bound *EffectiveLockTimeout) error {
	if err := w.readForeignKeys(); err != nil {
		return err
	}
	// Foreign-key checks and actions include partitions, never ordinary inheritance children.
	for _, key := range w.keys {
		if key.from == name && write&(insertsRows|updatesRows|dropsTable) != 0 {
			mode := "RowShareLock"
			if write&dropsTable != 0 {
				mode = "AccessExclusiveLock"
			}
			inactive := write == updatesRows && !foreignKeyColumnsChanged(columns, key.fromColumns)
			if err := w.relation(rawRelationRequest{name: key.to, mode: mode, rowLock: write&dropsTable == 0, children: partitionChildren, inactive: inactive}, entry, bound, name); err != nil {
				return err
			}
		}
		if key.to != name {
			continue
		}
		// Each operation the write can do takes the key's own action for it: an UPDATE the
		// key's ON UPDATE, a DELETE its ON DELETE, so a MERGE, which can do both, takes both.
		for _, operation := range [...]struct {
			write  rowWrite
			action string
		}{{truncatesRows, ""}, {updatesRows, key.onUpdate}, {deletesRows, key.onDelete}} {
			if write&operation.write == 0 {
				continue
			}
			next := rawRelationRequest{name: key.from, mode: "RowShareLock", rowLock: true, children: partitionChildren}
			next.inactive = operation.write == updatesRows && !foreignKeyColumnsChanged(columns, key.toColumns)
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
	walk(node.ProtoReflect(), func(m protoreflect.Message) {
		if v, ok := m.Interface().(*pg_query.VariableSetStmt); ok {
			f.config = append(f.config, v.GetName()+"=")
		}
	})
	return f
}

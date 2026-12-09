package pgmigrate

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// EffectiveLockTimeout distinguishes an unknown setting from a known zero (no bound).
// Reason identifies the statement or called code that made a setting unknown.
type EffectiveLockTimeout struct {
	Known    bool
	Duration time.Duration
	Reason   string
}

// RelationLockRequest is a possible request, not a claim that a branch ran or a row existed.
// Mode uses pg_locks spelling. Created relations have no old-build holder.
type RelationLockRequest struct {
	Relation string
	Mode     string
	Timeout  EffectiveLockTimeout
	Created  bool
	Through  string
	// Direct marks a relation named by top-level SQL, not an inferred dependency or called
	// body. It identifies a candidate SQL blocker, not proof that the request ran.
	Direct bool
}

// ConcurrentIndexDrop identifies the one index of an admitted DROP INDEX CONCURRENTLY IF EXISTS.
// Name keeps the typed identifier's quoting, or the catalog's regclass spelling when resolved.
// Absent is true only when the catalog confirms IF EXISTS has no target.
type ConcurrentIndexDrop struct {
	Name   string
	Absent bool
}

// StatementRowEffects separates writes from row locks so consumers can judge either effect.
// It excludes only automatic FK paths proved inactive by a plain top-level UPDATE's columns;
// conditional and unknown effects remain evidence, whether or not the database holds rows.
type StatementRowEffects struct {
	Writes, RowLocks []string
}

// StatementLock keeps each statement's source and effects together. Requests retain their own
// bounds because code called by one statement can request locks under a different setting.
type StatementLock struct {
	Text     string
	Kind     string
	Requests []RelationLockRequest
	Reads    []string
	Writes   []string
	RowLocks []string
	// RowEffects keeps writes and row locks except automatic foreign-key paths that a
	// plain top-level UPDATE cannot activate. Requests/Reads/Writes/RowLocks retain the
	// full potential inventory. Unknown paths stay in RowEffects, even on empty tables.
	RowEffects       StatementRowEffects
	Functions        []string
	CreatedRelations []string
	Timeout          EffectiveLockTimeout
	Reasons          []string
	ConcurrentDrop   ConcurrentIndexDrop
}

// StatementLocks reads without executing any migration statement. A zero runnerTimeout means
// LockTimeout, as in Locking. Use one call per migration transaction.
func StatementLocks(ctx context.Context, q Querier, sql string, runnerTimeout time.Duration) ([]StatementLock, error) {
	return NewRelationResolver(q).StatementLocks(ctx, sql, runnerTimeout)
}

// MatchStatementLock attributes an observed relation AND mode to its first possible request.
// An unexplained request is explicitly unknown; callers must not borrow another mode's bound.
func MatchStatementLock(statements []StatementLock, relation, mode string) (StatementLock, RelationLockRequest, bool) {
	relation = strings.TrimPrefix(relation, "public.")
	for _, statement := range statements {
		for _, request := range statement.Requests {
			if request.Relation == relation && request.Mode == mode {
				return statement, request, true
			}
		}
	}
	return StatementLock{}, RelationLockRequest{Relation: relation, Mode: mode, Timeout: unknownLockTimeout("no statement explains " + relation + " " + mode)}, false
}

func unknownLockTimeout(reason string) EffectiveLockTimeout {
	return EffectiveLockTimeout{Reason: reason}
}

func (r *RelationResolver) StatementLocks(ctx context.Context, sql string, runnerTimeout time.Duration) ([]StatementLock, error) {
	if !pinnable(runnerTimeout) {
		return nil, errUnpinnableTimeout
	}
	statements, ok := parseStatements(sql)
	if !ok {
		return nil, fmt.Errorf("read statement locks: cannot parse %q", firstLine(sql))
	}
	if runnerTimeout == 0 {
		runnerTimeout = LockTimeout
	}
	state := newRelationWalk(r, ctx)
	bound := EffectiveLockTimeout{Known: true, Duration: runnerTimeout}
	result := make([]StatementLock, 0, len(statements))
	for _, s := range statements {
		entry := StatementLock{Text: s.text, Kind: s.node, Timeout: bound}
		if err := state.statement(s, &entry, &bound, false); err != nil {
			return nil, err
		}
		if len(entry.Requests) == 0 || !bound.Known {
			entry.Timeout = bound
		}
		normalizeStatementLock(&entry)
		result = append(result, entry)
	}
	return result, nil
}

func normalizeStatementLock(s *StatementLock) {
	for _, list := range []*[]string{&s.Reads, &s.Writes, &s.RowLocks, &s.RowEffects.Writes, &s.RowEffects.RowLocks, &s.Functions, &s.CreatedRelations, &s.Reasons} {
		slices.Sort(*list)
		*list = slices.Compact(*list)
	}
	slices.SortStableFunc(s.Requests, func(a, b RelationLockRequest) int {
		if n := strings.Compare(a.Relation, b.Relation); n != 0 {
			return n
		}
		return strings.Compare(a.Mode, b.Mode)
	})
	// Multiple branches can request the same mode. Keep an unknown or the largest bound,
	// never a convenient first branch. A known zero is the largest possible bound.
	out := s.Requests[:0]
	for _, request := range s.Requests {
		if len(out) == 0 || out[len(out)-1].Relation != request.Relation || out[len(out)-1].Mode != request.Mode {
			out = append(out, request)
			continue
		}
		last := &out[len(out)-1]
		last.Direct = last.Direct || request.Direct
		if !request.Timeout.Known || (last.Timeout.Known && last.Timeout.Duration != 0 && (request.Timeout.Duration == 0 || request.Timeout.Duration > last.Timeout.Duration)) {
			last.Timeout = request.Timeout
		}
	}
	s.Requests = out
}

// rawLockEffects is entirely typed SQL parsing. Only PL/pgSQL's container format is JSON.
type rawLockEffects struct {
	requests []rawRelationRequest
	calls    []functionCall
	created  []string
	unknown  string

	concurrentDrop string
}

// childReach is which inheritance children of its relation an operation reaches as well, where
// the statement names the relation without ONLY: none, a partitioned table's partitions alone, or
// every child, partitions and ordinary inheritance children alike (relationWalk.relation).
type childReach uint8

const (
	noChildren childReach = iota
	partitionChildren
	allChildren
)

// rawRelationRequest is one relation an operation reaches. moves says it reached a partition
// through an UPDATE of its partitioned table, which may move the row to another partition: the
// partition's DELETE and INSERT triggers may fire, while write keeps the update's own effects
// (relationWalk.relation).
type rawRelationRequest struct {
	name                 string
	mode                 string
	write                rowWrite
	read, rowLock, index bool
	children             childReach
	moves                bool
	direct, inactive     bool
	updatedColumns       []string
}

// functionCall keeps the name, arity and unevaluated arguments used to resolve a call's effects.
// stored marks a column default declared by CREATE TABLE or SET DEFAULT: binding can take a
// dependency lock, but only a later write executes the default (relationWalk.relation).
type functionCall struct {
	name   pgx.Identifier
	argc   int
	args   []*pg_query.Node
	stored bool
}

func relationName(v *pg_query.RangeVar) string {
	if v == nil {
		return ""
	}
	if v.GetCatalogname() != "" {
		return identifierName(pgx.Identifier{v.GetCatalogname(), v.GetSchemaname(), v.GetRelname()})
	}
	if v.GetSchemaname() != "" {
		return identifierName(pgx.Identifier{v.GetSchemaname(), v.GetRelname()})
	}
	return identifierName(pgx.Identifier{v.GetRelname()})
}

func identifierName(parts pgx.Identifier) string {
	// Keep the parser's decoded components separate: a dot or an escaped quote inside one
	// component is not a qualifier. Match PostgreSQL's quote_identifier spelling, including
	// its keyword categories, while pgx owns the quoting and escaping itself.
	if len(parts) == 2 && parts[0] == "public" {
		parts = parts[1:]
	}
	rendered := make([]string, len(parts))
	for i, part := range parts {
		bare := len(part) > 0 && (part[0] >= 'a' && part[0] <= 'z' || part[0] == '_') &&
			strings.IndexFunc(part, func(c rune) bool {
				return !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_')
			}) < 0
		if bare {
			// Reuse PostgreSQL's scanner for keyword classification, not a second keyword
			// list. If classification is unavailable, quoting is always safe.
			scan, err := pgquery.Scan(part)
			bare = err == nil && len(scan.GetTokens()) == 1
			if bare {
				kind := scan.GetTokens()[0].GetKeywordKind()
				bare = kind == pg_query.KeywordKind_NO_KEYWORD || kind == pg_query.KeywordKind_UNRESERVED_KEYWORD
			}
		}
		if bare {
			rendered[i] = part
		} else {
			rendered[i] = pgx.Identifier{part}.Sanitize()
		}
	}
	return strings.Join(rendered, ".")
}

// sequenceArgument is the text of the one argument of a nextval(regclass) call where the call
// writes it as a constant: a string, bare or cast to regclass, or to text, which PostgreSQL casts
// to regclass, as nextval('s') and a column default's nextval('s'::regclass) do. The catalog reads
// that text as a regclass input reads it (relationWalk.relation): a name, quoted or qualified, or
// an OID. early says PostgreSQL reads it so as it parses the call, a regclass constant, since the
// string's own type, its innermost cast's, is regclass, or none, which the call's regclass
// parameter then gives it; a string cast to text first is read only when the call runs. ok is
// false for any other argument, whose sequence is known only when the call runs.
func sequenceArgument(args []*pg_query.Node) (text string, early, ok bool) {
	if len(args) != 1 {
		return "", false, false
	}
	arg := args[0]
	early = true
	for cast := arg.GetTypeCast(); cast != nil; cast = arg.GetTypeCast() {
		target := cast.GetTypeName()
		name := names(target.GetNames())
		if len(name) == 2 && name[0] == "pg_catalog" {
			name = name[1:]
		}
		if len(name) != 1 || name[0] != "regclass" && name[0] != "text" || target.GetSetof() || target.GetPctType() ||
			len(target.GetTypmods()) > 0 || len(target.GetArrayBounds()) > 0 {
			return "", false, false
		}
		early = name[0] == "regclass"
		arg = cast.GetArg()
	}
	constant := arg.GetAConst()
	if constant == nil || constant.GetIsnull() || constant.GetSval() == nil {
		return "", false, false
	}
	return constant.GetSval().GetSval(), early, true
}

func rawStatementLocks(s statement) rawLockEffects {
	var out rawLockEffects
	if !s.namesOK {
		out.unknown = "unreadable typed tree in " + firstLine(s.text)
		return out
	}
	if s.tree.GetCreateFunctionStmt() != nil || s.tree.GetDoStmt() != nil {
		return out
	}
	_, root, ok := nodeOf(s.tree)
	if !ok {
		out.unknown = "unreadable statement " + firstLine(s.text)
		return out
	}
	if drop := s.tree.GetDropStmt(); drop != nil && concurrentDropRefusal(drop) == nil {
		out.concurrentDrop = identifierName(names(drop.GetObjects()[0].GetList().GetItems()))
	}
	targets := map[*pg_query.RangeVar]bool{}
	var multiArrayUnnests, stored map[*pg_query.FuncCall]bool
	ctes := cteRangeVars(root)
	markStored := func(expression *pg_query.Node) {
		if expression == nil {
			return
		}
		walk(expression.ProtoReflect(), func(m protoreflect.Message) {
			if call, ok := m.Interface().(*pg_query.FuncCall); ok {
				if stored == nil {
					stored = make(map[*pg_query.FuncCall]bool)
				}
				stored[call] = true
			}
		})
	}
	add := func(v *pg_query.RangeVar, mode string, write rowWrite, read, rowLock, index bool, children childReach) {
		if v == nil {
			return
		}
		if ctes[v] {
			return
		}
		targets[v] = true
		if !v.GetInh() {
			children = noChildren
		}
		out.requests = append(out.requests, rawRelationRequest{name: relationName(v), mode: mode, write: write, read: read, rowLock: rowLock, index: index, children: children})
	}
	// Row marks descend through selected FROM subqueries, not through their CTE definitions
	// or scalar subqueries. An OF name belongs to this query level, never a nested alias.
	var lockFrom func(*pg_query.Node, []*pg_query.Node)
	lockFrom = func(from *pg_query.Node, locked []*pg_query.Node) {
		matches := func(alias string) bool {
			return len(locked) == 0 || slices.ContainsFunc(locked, func(p *pg_query.Node) bool {
				return p.GetRangeVar().GetRelname() == alias
			})
		}
		switch {
		case from.GetRangeVar() != nil:
			v := from.GetRangeVar()
			alias := v.GetAlias().GetAliasname()
			if alias == "" {
				alias = v.GetRelname()
			}
			if matches(alias) {
				add(v, "RowShareLock", 0, true, true, false, allChildren)
			}
		case from.GetRangeSubselect() != nil:
			subquery := from.GetRangeSubselect()
			if !matches(subquery.GetAlias().GetAliasname()) {
				return
			}
			query := subquery.GetSubquery().GetSelectStmt()
			if query == nil || query.GetLarg() != nil || query.GetRarg() != nil {
				out.unknown = "unresolved row-lock subquery in " + firstLine(s.text)
				return
			}
			for _, child := range query.GetFromClause() {
				lockFrom(child, nil)
			}
		case from.GetJoinExpr() != nil:
			join := from.GetJoinExpr()
			if join.GetAlias() != nil && matches(join.GetAlias().GetAliasname()) {
				locked = nil
			}
			lockFrom(join.GetLarg(), locked)
			lockFrom(join.GetRarg(), locked)
		default:
			kind, _, _ := nodeOf(from)
			if kind != "RangeFunction" && kind != "RangeTableFunc" {
				out.unknown = "unresolved row-lock FROM item in " + firstLine(s.text)
			}
		}
	}
	walk(root, func(m protoreflect.Message) {
		switch n := m.Interface().(type) {
		case *pg_query.InsertStmt:
			w := insertsRows
			if n.GetOnConflictClause().GetAction() == pg_query.OnConflictAction_ONCONFLICT_UPDATE {
				w |= updatesRows
			}
			// An INSERT routes its rows into a partitioned table's partitions, and never gives
			// them to an ordinary parent's children.
			add(n.GetRelation(), "RowExclusiveLock", w, false, false, false, partitionChildren)
		case *pg_query.UpdateStmt:
			add(n.GetRelation(), "RowExclusiveLock", updatesRows, false, false, false, allChildren)
		case *pg_query.DeleteStmt:
			add(n.GetRelation(), "RowExclusiveLock", deletesRows, false, false, false, allChildren)
		case *pg_query.MergeStmt:
			add(n.GetRelation(), "RowExclusiveLock", insertsRows|updatesRows|deletesRows, false, false, false, allChildren)
		case *pg_query.CopyStmt:
			// COPY ... FROM inserts rows: it takes ROW EXCLUSIVE and fires the table's insert
			// triggers and foreign keys, as INSERT does. COPY ... TO reads, which the walk of every
			// other relation below reads as ACCESS SHARE.
			if n.GetIsFrom() {
				add(n.GetRelation(), "RowExclusiveLock", insertsRows, false, false, false, partitionChildren)
			}
		case *pg_query.SelectStmt:
			if n.GetIntoClause() != nil {
				out.created = append(out.created, relationName(n.GetIntoClause().GetRel()))
				add(n.GetIntoClause().GetRel(), "AccessExclusiveLock", 0, false, false, false, noChildren)
			}
			for _, clause := range n.GetLockingClause() {
				locked := clause.GetLockingClause().GetLockedRels()
				for _, reference := range locked {
					targets[reference.GetRangeVar()] = true
				}
				for _, from := range n.GetFromClause() {
					lockFrom(from, locked)
				}
			}
		case *pg_query.AlterTableStmt:
			mode := int32(0)
			for _, c := range n.GetCmds() {
				cmd := c.GetAlterTableCmd()
				required := int32(8)
				switch cmd.GetSubtype() {
				case pg_query.AlterTableType_AT_ColumnDefault:
					// SET DEFAULT stores the expression; ADD COLUMN may execute its default.
					markStored(cmd.GetDef())
				case pg_query.AlterTableType_AT_EnableTrig, pg_query.AlterTableType_AT_DisableTrig, pg_query.AlterTableType_AT_EnableAlwaysTrig, pg_query.AlterTableType_AT_EnableReplicaTrig, pg_query.AlterTableType_AT_EnableTrigAll, pg_query.AlterTableType_AT_DisableTrigAll, pg_query.AlterTableType_AT_EnableTrigUser, pg_query.AlterTableType_AT_DisableTrigUser:
					required = 6
				case pg_query.AlterTableType_AT_ValidateConstraint:
					required = 4
				case pg_query.AlterTableType_AT_AddConstraint:
					if cmd.GetDef().GetConstraint().GetPktable() != nil {
						required = 6
					}
				}
				mode = max(mode, required)
			}
			if n.GetObjtype() == pg_query.ObjectType_OBJECT_INDEX {
				mode = 4
				walk(n.ProtoReflect(), func(m protoreflect.Message) {
					if option, ok := m.Interface().(*pg_query.DefElem); ok && option.GetDefname() == "fastupdate" {
						mode = 8
					}
				})
			}
			// ALTER TABLE takes the children with it unless ONLY; ALTER INDEX does not.
			children := allChildren
			if n.GetObjtype() == pg_query.ObjectType_OBJECT_INDEX {
				children = noChildren
			}
			add(n.GetRelation(), lockModeName(mode), 0, false, false, n.GetObjtype() == pg_query.ObjectType_OBJECT_INDEX, children)
		case *pg_query.IndexStmt:
			mode := "ShareLock"
			if n.GetConcurrent() {
				mode = "ShareUpdateExclusiveLock"
			}
			// An index on a partitioned table is built on each partition too; one on an ordinary
			// parent stays on the parent.
			add(n.GetRelation(), mode, 0, true, false, false, partitionChildren)
		case *pg_query.CreateTrigStmt:
			// A row trigger on a partitioned table is cloned onto each partition; a statement
			// trigger, or a trigger on an ordinary parent, stays on its table.
			children := noChildren
			if n.GetRow() {
				children = partitionChildren
			}
			add(n.GetRelation(), "ShareRowExclusiveLock", 0, false, false, false, children)
		case *pg_query.CreateStmt:
			name := relationName(n.GetRelation())
			out.created = append(out.created, name)
			add(n.GetRelation(), "AccessExclusiveLock", 0, false, false, false, noChildren)
			// CREATE TABLE stores each column's default and runs none of it: no row exists yet.
			for _, element := range n.GetTableElts() {
				for _, c := range element.GetColumnDef().GetConstraints() {
					if c.GetConstraint().GetContype() != pg_query.ConstrType_CONSTR_DEFAULT {
						continue
					}
					markStored(c.GetConstraint().GetRawExpr())
				}
			}
		case *pg_query.CreateTableAsStmt:
			out.created = append(out.created, relationName(n.GetInto().GetRel()))
			add(n.GetInto().GetRel(), "AccessExclusiveLock", 0, false, false, false, noChildren)
		case *pg_query.ViewStmt:
			out.created = append(out.created, relationName(n.GetView()))
			add(n.GetView(), "AccessExclusiveLock", 0, false, false, false, noChildren)
		case *pg_query.TruncateStmt:
			for _, v := range n.GetRelations() {
				add(v.GetRangeVar(), "AccessExclusiveLock", truncatesRows, false, false, false, allChildren)
			}
		case *pg_query.LockStmt:
			for _, v := range n.GetRelations() {
				add(v.GetRangeVar(), lockModeName(n.GetMode()), 0, false, false, false, allChildren)
			}
		case *pg_query.RenameStmt:
			mode := "AccessExclusiveLock"
			if n.GetRenameType() == pg_query.ObjectType_OBJECT_INDEX {
				mode = "ShareUpdateExclusiveLock"
			}
			// A renamed column or constraint is renamed in the children too, and a renamed
			// trigger in a partitioned table's partitions; a renamed table, view or index alone.
			children := noChildren
			switch n.GetRenameType() {
			case pg_query.ObjectType_OBJECT_COLUMN, pg_query.ObjectType_OBJECT_TABCONSTRAINT:
				children = allChildren
			case pg_query.ObjectType_OBJECT_TRIGGER:
				children = partitionChildren
			}
			add(n.GetRelation(), mode, 0, false, false, n.GetRenameType() == pg_query.ObjectType_OBJECT_INDEX, children)
		case *pg_query.Constraint:
			// A key that references a partitioned table locks each partition; one that
			// references an ordinary parent references the parent alone.
			if n.GetPktable() != nil {
				add(n.GetPktable(), "ShareRowExclusiveLock", 0, false, false, false, partitionChildren)
			}
		case *pg_query.DropStmt:
			for _, obj := range n.GetObjects() {
				parts := obj.GetList().GetItems()
				switch n.GetRemoveType() {
				case pg_query.ObjectType_OBJECT_TABLE, pg_query.ObjectType_OBJECT_VIEW, pg_query.ObjectType_OBJECT_MATVIEW, pg_query.ObjectType_OBJECT_SEQUENCE, pg_query.ObjectType_OBJECT_INDEX:
					mode := "AccessExclusiveLock"
					if n.GetConcurrent() {
						mode = "ShareUpdateExclusiveLock"
					}
					w, children := rowWrite(0), noChildren
					switch n.GetRemoveType() {
					case pg_query.ObjectType_OBJECT_TABLE:
						// A partitioned table's partitions are dropped with it; an ordinary
						// parent's children only with CASCADE, without which the drop fails.
						w, children = dropsTable, partitionChildren
						if n.GetBehavior() == pg_query.DropBehavior_DROP_CASCADE {
							children = allChildren
						}
					case pg_query.ObjectType_OBJECT_INDEX:
						// A partitioned index's partitions' indexes are dropped with it.
						children = partitionChildren
					}
					out.requests = append(out.requests, rawRelationRequest{name: identifierName(names(parts)), mode: mode, write: w, index: n.GetRemoveType() == pg_query.ObjectType_OBJECT_INDEX, children: children})
				case pg_query.ObjectType_OBJECT_TRIGGER:
					// A partitioned table's trigger is dropped from each partition too.
					if len(parts) > 1 {
						out.requests = append(out.requests, rawRelationRequest{name: identifierName(names(parts[:len(parts)-1])), mode: "AccessExclusiveLock", children: partitionChildren})
					}
				}
			}
		case *pg_query.RangeFunction:
			// PostgreSQL rewrites only direct, undecorated multi-array UNNEST items in
			// FROM. Keep their identities without changing the reusable typed tree.
			for _, item := range n.GetFunctions() {
				pair := item.GetList().GetItems()
				if len(pair) != 2 || len(pair[1].GetList().GetItems()) != 0 {
					continue
				}
				call := pair[0].GetFuncCall()
				if call == nil || len(call.GetFuncname()) != 1 || call.GetFuncname()[0].GetString_().GetSval() != "unnest" ||
					len(call.GetArgs()) <= 1 || len(call.GetAggOrder()) != 0 || call.GetAggFilter() != nil || call.GetOver() != nil ||
					call.GetAggStar() || call.GetAggDistinct() || call.GetFuncVariadic() {
					continue
				}
				if multiArrayUnnests == nil {
					multiArrayUnnests = make(map[*pg_query.FuncCall]bool)
				}
				multiArrayUnnests[call] = true
			}
		}
	})
	walk(root, func(m protoreflect.Message) {
		switch n := m.Interface().(type) {
		case *pg_query.RangeVar:
			if !targets[n] && !ctes[n] {
				add(n, "AccessShareLock", 0, true, false, false, allChildren)
			}
		case *pg_query.FuncCall:
			if multiArrayUnnests[n] {
				// Each argument becomes pg_catalog.unnest(arg). Their name and arity
				// are identical, so resolve them once; walk still visits every argument.
				out.calls = append(out.calls, functionCall{name: pgx.Identifier{"pg_catalog", "unnest"}, argc: 1})
			} else {
				out.calls = append(out.calls, functionCall{name: names(n.GetFuncname()), argc: len(n.GetArgs()), args: n.GetArgs(), stored: stored[n]})
			}
		}
	})
	return out
}

// plainUpdateColumns retains assignment identity only for the root UPDATE. Called bodies,
// MERGE, UPSERT and CTE writes have independent operations and keep unknown column effects.
// Catalog checks in foreignKeyUpdateColumns decide whether these names still describe the row.
func plainUpdateColumns(s statement) []string {
	update := s.tree.GetUpdateStmt()
	if update == nil || !updateFields.admits(update.ProtoReflect()) ||
		update.GetWithClause() != nil || len(update.GetFromClause()) != 0 {
		return nil
	}
	var columns []string
	for _, target := range update.GetTargetList() {
		set := target.GetResTarget()
		if !setColumnFields.admits(set.ProtoReflect()) || set.GetName() == "" {
			return nil
		}
		columns = append(columns, set.GetName())
	}
	return columns
}

// cteRangeVars marks references to CTEs, not physical relations. Scope matters: the base
// relation in WITH a AS (SELECT * FROM a) is not the CTE, nor is an outer b hidden by a
// nested WITH b. walk remains the common traversal for all effect and name extraction.
func cteRangeVars(root protoreflect.Message) map[*pg_query.RangeVar]bool {
	found := map[*pg_query.RangeVar]bool{}
	var visit func(protoreflect.Message, map[string]bool)
	visit = func(m protoreflect.Message, scope map[string]bool) {
		if m == nil || !m.IsValid() {
			return
		}
		if relation, ok := m.Interface().(*pg_query.RangeVar); ok {
			if relation.GetSchemaname() == "" && relation.GetCatalogname() == "" && scope[relation.GetRelname()] {
				found[relation] = true
			}
			return
		}
		// A DML target is always physical, even when a WITH item has the same name.
		physicalTarget := false
		switch m.Interface().(type) {
		case *pg_query.InsertStmt, *pg_query.UpdateStmt, *pg_query.DeleteStmt, *pg_query.MergeStmt:
			physicalTarget = true
		}
		var with *pg_query.WithClause
		if owner, ok := m.Interface().(interface{ GetWithClause() *pg_query.WithClause }); ok {
			with = owner.GetWithClause()
		}
		if with != nil {
			local := make(map[string]bool, len(scope)+len(with.GetCtes()))
			for name := range scope {
				local[name] = true
			}
			if with.GetRecursive() {
				for _, node := range with.GetCtes() {
					local[node.GetCommonTableExpr().GetCtename()] = true
				}
			}
			for _, node := range with.GetCtes() {
				cte := node.GetCommonTableExpr()
				visit(cte.GetCtequery().ProtoReflect(), local)
				local[cte.GetCtename()] = true
			}
			scope = local
		}
		m.Range(func(fd protoreflect.FieldDescriptor, value protoreflect.Value) bool {
			if fd.Kind() != protoreflect.MessageKind || (with != nil && fd.Name() == "with_clause") || (physicalTarget && fd.Name() == "relation") {
				return true
			}
			if fd.IsList() {
				list := value.List()
				for i := range list.Len() {
					visit(list.Get(i).Message(), scope)
				}
			} else {
				visit(value.Message(), scope)
			}
			return true
		})
	}
	visit(root, nil)
	return found
}

func lockModeName(mode int32) string {
	modes := [...]string{"", "AccessShareLock", "RowShareLock", "RowExclusiveLock", "ShareUpdateExclusiveLock", "ShareLock", "ShareRowExclusiveLock", "ExclusiveLock", "AccessExclusiveLock"}
	if mode > 0 && int(mode) < len(modes) {
		return modes[mode]
	}
	return "unknown lock mode " + strconv.Itoa(int(mode))
}

func timeoutChange(s statement) (EffectiveLockTimeout, bool) {
	if s.tree.GetDiscardStmt() != nil {
		return unknownLockTimeout(firstLine(s.text)), true
	}
	v := s.tree.GetVariableSetStmt()
	if v == nil || (!strings.EqualFold(v.GetName(), "lock_timeout") && v.GetKind() != pg_query.VariableSetKind_VAR_RESET_ALL) {
		return EffectiveLockTimeout{}, false
	}
	if v.GetKind() != pg_query.VariableSetKind_VAR_SET_VALUE || len(v.GetArgs()) != 1 {
		return unknownLockTimeout(firstLine(s.text)), true
	}
	c := v.GetArgs()[0].GetAConst()
	var value string
	switch n := c.GetVal().(type) {
	case *pg_query.A_Const_Sval:
		value = n.Sval.GetSval()
	case *pg_query.A_Const_Ival:
		value = strconv.FormatInt(int64(n.Ival.GetIval()), 10)
	case *pg_query.A_Const_Fval:
		value = n.Fval.GetFval()
	default:
		return unknownLockTimeout(firstLine(s.text)), true
	}
	duration, err := parseLockDuration(value)
	if err != nil {
		return unknownLockTimeout(firstLine(s.text) + ": " + err.Error()), true
	}
	return EffectiveLockTimeout{Known: true, Duration: duration}, true
}

func parseLockDuration(value string) (time.Duration, error) {
	value = strings.TrimSpace(value)
	if number, err := strconv.ParseInt(value, 10, 64); err == nil {
		if number < 0 || number > int64(maxLockTimeout/time.Millisecond) {
			return 0, fmt.Errorf("invalid lock_timeout %q", value)
		}
		return time.Duration(number) * time.Millisecond, nil
	}
	value = strings.ReplaceAll(value, " ", "")
	if strings.HasSuffix(value, "min") {
		value = strings.TrimSuffix(value, "min") + "m"
	}
	multiplier := time.Duration(1)
	if strings.HasSuffix(value, "d") {
		value = strings.TrimSuffix(value, "d") + "h"
		multiplier = 24
	}
	d, err := time.ParseDuration(value)
	if err != nil || d < 0 || d > maxLockTimeout/multiplier {
		return 0, fmt.Errorf("invalid lock_timeout %q", value)
	}
	d *= multiplier
	if d%time.Millisecond != 0 {
		return 0, fmt.Errorf("cannot prove the rounded millisecond lock_timeout %q", value)
	}
	return d, nil
}

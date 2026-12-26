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
// Explicit is true for a value assignment, not RESET, DEFAULT or DISCARD.
type EffectiveLockTimeout struct {
	Known    bool
	Duration time.Duration
	Reason   string
	Explicit bool
}

// RelationLockRequest is a possible request, not a claim that a branch ran or a row existed.
// Mode uses pg_locks spelling. Relation is the pre-migration name of a relation the migration
// did not create, also after it renames the relation. Created relations have no old-build holder.
// RelationOnly is true where only an explicit LOCK TABLE makes the request.
// TimeoutEscapes proves both 55P03 and 57014 escape without recovery or replacement.
// It is false for opaque executable code anywhere in the migration and conflicting bounds.
type RelationLockRequest struct {
	Relation       string
	Mode           string
	Timeout        EffectiveLockTimeout
	Created        bool
	Through        string
	Inactive       bool
	Direct         bool
	RelationOnly   bool
	TimeoutEscapes bool
}

// ConcurrentIndexDrop identifies the one index of an admitted DROP INDEX CONCURRENTLY IF EXISTS.
// Name keeps the typed identifier's quoting, or the catalog's regclass spelling when resolved.
// Absent is true only when the catalog confirms IF EXISTS has no target.
type ConcurrentIndexDrop struct {
	Name   string
	Absent bool
}

// StatementRowEffects separates writes from row locks so consumers can judge either effect.
// Rule-free ordinary views contribute their base relations, not row storage of their own.
// Automatic FK paths proved inactive by a plain top-level UPDATE's columns are excluded;
// conditional and unknown effects remain evidence, whether or not the database holds rows.
type StatementRowEffects struct {
	Writes, RowLocks []string
}

// StatementLock keeps each statement's source and effects together. Requests retain their own
// bounds because code called by one statement can request locks under a different setting.
// TimeoutChanges retains every encountered setting independently of later overrides or requests.
type StatementLock struct {
	Text             string
	Kind             string
	Requests         []RelationLockRequest
	Reads            []string
	Writes           []string
	RowLocks         []string
	RowEffects       StatementRowEffects
	Functions        []string
	CreatedRelations []string
	Timeout          EffectiveLockTimeout
	TimeoutChanges   []EffectiveLockTimeout
	Reasons          []string
	ConcurrentDrop   ConcurrentIndexDrop
	visited          []visitedRelation
}

type visitedRelation struct {
	key, through string
}

func unknownLockTimeout(reason string) EffectiveLockTimeout {
	return EffectiveLockTimeout{Reason: reason}
}

// StatementLocks reads without executing any migration statement. A zero runnerTimeout means
// LockTimeout, as in Locking. Use one call per migration transaction.
func StatementLocks(ctx context.Context, q Querier, sql string, runnerTimeout time.Duration) ([]StatementLock, error) {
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
	state := newRelationWalk(q, ctx)
	if q != nil {
		if err := state.q.QueryRow(ctx, `select pg_catalog.current_setting('session_replication_role'),coalesce(pg_catalog.current_schema(),''),(select oid from pg_catalog.pg_roles where rolname OPERATOR(pg_catalog.=) current_user),pg_catalog.current_schemas(true)::pg_catalog.text[]`).Scan(&state.replicationRole, &state.defaultSchema, &state.principal, &state.searchPath); err != nil {
			return nil, fmt.Errorf("read trigger session mode: %w", err)
		}
	}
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
	if state.opaqueRequests {
		for i := range result {
			for j := range result[i].Requests {
				result[i].Requests[j].TimeoutEscapes = false
			}
		}
	}
	return result, nil
}

func normalizeStatementLock(s *StatementLock) {
	s.visited = nil
	for _, list := range []*[]string{&s.Reads, &s.Writes, &s.RowLocks, &s.RowEffects.Writes, &s.RowEffects.RowLocks, &s.CreatedRelations} {
		for i := range *list {
			(*list)[i] = canonicalRelationName((*list)[i])
		}
	}
	for i := range s.Requests {
		s.Requests[i].Relation = canonicalRelationName(s.Requests[i].Relation)
		if s.Requests[i].Through != "" {
			s.Requests[i].Through = canonicalRelationName(s.Requests[i].Through)
		}
	}
	s.ConcurrentDrop.Name = canonicalRelationName(s.ConcurrentDrop.Name)
	for _, list := range []*[]string{&s.Reads, &s.Writes, &s.RowLocks, &s.RowEffects.Writes, &s.RowEffects.RowLocks, &s.Functions, &s.CreatedRelations, &s.Reasons} {
		slices.Sort(*list)
		*list = slices.Compact(*list)
	}
	slices.SortStableFunc(s.Requests, func(a, b RelationLockRequest) int {
		if n := strings.Compare(a.Relation, b.Relation); n != 0 {
			return n
		}
		if n := strings.Compare(a.Mode, b.Mode); n != 0 || a.Created == b.Created {
			return n
		}
		if a.Created {
			return 1
		}
		return -1
	})
	out := s.Requests[:0]
	for _, request := range s.Requests {
		if len(out) == 0 || out[len(out)-1].Relation != request.Relation || out[len(out)-1].Mode != request.Mode || out[len(out)-1].Created != request.Created {
			out = append(out, request)
			continue
		}
		last := &out[len(out)-1]
		last.Direct = last.Direct || request.Direct
		last.RelationOnly = last.RelationOnly && request.RelationOnly
		if last.Inactive && !request.Inactive {
			last.Inactive = false
			last.Timeout = request.Timeout
			last.TimeoutEscapes = request.TimeoutEscapes
		} else if last.Inactive == request.Inactive {
			last.TimeoutEscapes = last.TimeoutEscapes && request.TimeoutEscapes &&
				last.Timeout.Known && request.Timeout.Known && last.Timeout.Duration == request.Timeout.Duration
			if !request.Timeout.Known || (last.Timeout.Known && last.Timeout.Duration != 0 && (request.Timeout.Duration == 0 || request.Timeout.Duration > last.Timeout.Duration)) {
				last.Timeout = request.Timeout
			}
		}
	}
	s.Requests = out
}

type rawLockEffects struct {
	requests []rawRelationRequest
	calls    []functionCall
	created  []string
	unknown  string

	concurrentDrop string
}

type childReach uint8

const (
	noChildren childReach = iota
	partitionChildren
	allChildren
)

type rawRelationRequest struct {
	name                 string
	key                  string
	source               *pg_query.RangeVar
	mode                 string
	write                rowOps
	read, rowLock, index bool
	children             childReach
	moves                bool
	direct, inactive     bool
	relationOnly         bool
	updatedColumns       []string
	triggerColumns       []string
	defaults             defaultUse
	definition           bool
	selectPolicy         bool
	refresh              bool
	bypassPolicies       bool
}

type functionCall struct {
	name       pgx.Identifier
	argc       int
	args       []*pg_query.Node
	node       *pg_query.FuncCall
	stored     bool
	expression bool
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

// CanonicalRelationName formats schema and relation with PostgreSQL identifier
// quoting rules, omitting the "public" schema prefix.
func CanonicalRelationName(schema, relation string) string {
	if schema == "" || schema == "public" {
		return identifierName(pgx.Identifier{relation})
	}
	return identifierName(pgx.Identifier{schema, relation})
}

func identifierName(parts pgx.Identifier) string {
	rendered := make([]string, len(parts))
	for i, part := range parts {
		bare := len(part) > 0 && (part[0] >= 'a' && part[0] <= 'z' || part[0] == '_') &&
			strings.IndexFunc(part, func(c rune) bool {
				return !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_')
			}) < 0
		if bare {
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
	add := func(v *pg_query.RangeVar, mode string, write rowOps, read, rowLock, index bool, children childReach) {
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
		out.requests = append(out.requests, rawRelationRequest{name: relationName(v), source: v, mode: mode, write: write, read: read, rowLock: rowLock, index: index, children: children})
	}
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
	definition := s.tree.GetRuleStmt() != nil || s.tree.GetViewStmt() != nil || s.tree.GetCreateTrigStmt() != nil ||
		s.tree.GetCreateStmt() != nil || (s.tree.GetCreateTableAsStmt() != nil && s.tree.GetCreateTableAsStmt().GetInto().GetSkipData()) ||
		(s.tree.GetExplainStmt() != nil && !explainExecutes(s.tree.GetExplainStmt()))
	walk(root, func(m protoreflect.Message) {
		switch n := m.Interface().(type) {
		case *pg_query.InsertStmt:
			w := insertsRows
			if n.GetOnConflictClause().GetAction() == pg_query.OnConflictAction_ONCONFLICT_UPDATE {
				w |= updatesRows
			}
			add(n.GetRelation(), "RowExclusiveLock", w, false, false, false, partitionChildren)
			out.requests[len(out.requests)-1].defaults = insertDefaultUse(n)
			if w&updatesRows != 0 {
				out.requests[len(out.requests)-1].triggerColumns = targetColumns(n.GetOnConflictClause().GetTargetList())
			}
			out.requests[len(out.requests)-1].selectPolicy = len(n.GetReturningList()) != 0 || w&updatesRows != 0 || n.GetOnConflictClause().GetInfer() != nil
		case *pg_query.UpdateStmt:
			add(n.GetRelation(), "RowExclusiveLock", updatesRows, false, false, false, allChildren)
			out.requests[len(out.requests)-1].defaults = updateDefaultUse(n.GetTargetList())
			out.requests[len(out.requests)-1].triggerColumns = targetColumns(n.GetTargetList())
			out.requests[len(out.requests)-1].selectPolicy = readsTargetColumns(n.GetTargetList(), n.GetWhereClause(), n.GetReturningList())
		case *pg_query.DeleteStmt:
			add(n.GetRelation(), "RowExclusiveLock", deletesRows, false, false, false, allChildren)
			out.requests[len(out.requests)-1].selectPolicy = readsTargetColumns(nil, n.GetWhereClause(), n.GetReturningList())
		case *pg_query.MergeStmt:
			first := len(out.requests)
			for _, action := range n.GetMergeWhenClauses() {
				clause := action.GetMergeWhenClause()
				var event rowOps
				use := defaultUse{known: true}
				switch clause.GetCommandType() {
				case pg_query.CmdType_CMD_INSERT:
					event = insertsRows
					use = mergeInsertDefaultUse(clause)
				case pg_query.CmdType_CMD_UPDATE:
					event = updatesRows
					use = updateDefaultUse(clause.GetTargetList())
				case pg_query.CmdType_CMD_DELETE:
					event = deletesRows
				default:
					continue
				}
				add(n.GetRelation(), "RowExclusiveLock", event, false, false, false, allChildren)
				request := &out.requests[len(out.requests)-1]
				request.defaults = use
				if event == updatesRows {
					request.triggerColumns = targetColumns(clause.GetTargetList())
				}
				request.selectPolicy = true
			}
			if len(out.requests) == first {
				add(n.GetRelation(), "RowExclusiveLock", 0, false, false, false, allChildren)
			}
		case *pg_query.CopyStmt:
			if n.GetRelation() == nil {
				break
			}
			if n.GetIsFrom() {
				add(n.GetRelation(), "RowExclusiveLock", insertsRows, false, false, false, partitionChildren)
				out.requests[len(out.requests)-1].defaults = defaultUse{known: true, insert: true, supplied: []string(names(n.GetAttlist()))}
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
					markStored(cmd.GetDef())
				case pg_query.AlterTableType_AT_EnableTrig, pg_query.AlterTableType_AT_DisableTrig, pg_query.AlterTableType_AT_EnableAlwaysTrig, pg_query.AlterTableType_AT_EnableReplicaTrig, pg_query.AlterTableType_AT_EnableTrigAll, pg_query.AlterTableType_AT_DisableTrigAll, pg_query.AlterTableType_AT_EnableTrigUser, pg_query.AlterTableType_AT_DisableTrigUser:
					required = 6
				case pg_query.AlterTableType_AT_ValidateConstraint, pg_query.AlterTableType_AT_SetStatistics, pg_query.AlterTableType_AT_SetOptions, pg_query.AlterTableType_AT_ResetOptions:
					required = 4
				case pg_query.AlterTableType_AT_ClusterOn, pg_query.AlterTableType_AT_DropCluster:
					required = 4
				case pg_query.AlterTableType_AT_SetRelOptions, pg_query.AlterTableType_AT_ResetRelOptions, pg_query.AlterTableType_AT_ReplaceRelOptions:
					required = relationOptionsLock(cmd.GetDef())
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
			add(n.GetRelation(), mode, 0, true, false, false, partitionChildren)
		case *pg_query.CreateTrigStmt:
			children := noChildren
			if n.GetRow() {
				children = partitionChildren
			}
			add(n.GetRelation(), "ShareRowExclusiveLock", 0, false, false, false, children)
		case *pg_query.RuleStmt:
			add(n.GetRelation(), "AccessExclusiveLock", 0, false, false, false, noChildren)
		case *pg_query.CreateStmt:
			name := relationName(n.GetRelation())
			out.created = append(out.created, name)
			add(n.GetRelation(), "AccessExclusiveLock", 0, false, false, false, noChildren)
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
				before := len(out.requests)
				add(v.GetRangeVar(), lockModeName(n.GetMode()), 0, false, false, false, allChildren)
				if len(out.requests) > before {
					out.requests[len(out.requests)-1].relationOnly = true
				}
			}
		case *pg_query.RefreshMatViewStmt:
			mode := "AccessExclusiveLock"
			if n.GetConcurrent() {
				mode = "ExclusiveLock"
			}
			add(n.GetRelation(), mode, insertsRows, false, false, false, noChildren)
			out.requests[len(out.requests)-1].refresh = !n.GetSkipData()
		case *pg_query.RenameStmt:
			mode := "AccessExclusiveLock"
			if n.GetRenameType() == pg_query.ObjectType_OBJECT_INDEX {
				mode = "ShareUpdateExclusiveLock"
			}
			children := noChildren
			switch n.GetRenameType() {
			case pg_query.ObjectType_OBJECT_COLUMN, pg_query.ObjectType_OBJECT_TABCONSTRAINT:
				children = allChildren
			case pg_query.ObjectType_OBJECT_TRIGGER:
				children = partitionChildren
			}
			add(n.GetRelation(), mode, 0, false, false, n.GetRenameType() == pg_query.ObjectType_OBJECT_INDEX, children)
		case *pg_query.Constraint:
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
					w, children := rowOps(0), noChildren
					switch n.GetRemoveType() {
					case pg_query.ObjectType_OBJECT_TABLE:
						w, children = dropsRows, partitionChildren
						if n.GetBehavior() == pg_query.DropBehavior_DROP_CASCADE {
							children = allChildren
						}
					case pg_query.ObjectType_OBJECT_INDEX:
						children = partitionChildren
					}
					out.requests = append(out.requests, rawRelationRequest{name: identifierName(names(parts)), mode: mode, write: w, index: n.GetRemoveType() == pg_query.ObjectType_OBJECT_INDEX, children: children})
				case pg_query.ObjectType_OBJECT_TRIGGER, pg_query.ObjectType_OBJECT_RULE:
					if len(parts) > 1 {
						out.requests = append(out.requests, rawRelationRequest{name: identifierName(names(parts[:len(parts)-1])), mode: "AccessExclusiveLock", children: partitionChildren})
					}
				}
			}
		case *pg_query.RangeFunction:
			for _, item := range n.GetFunctions() {
				pair := item.GetList().GetItems()
				if len(pair) != 2 || len(pair[1].GetList().GetItems()) != 0 {
					continue
				}
				call := pair[0].GetFuncCall()
				if !multiArrayUnnest(call) {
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
				out.calls = append(out.calls, functionCall{name: pgx.Identifier{"pg_catalog", "unnest"}, argc: 1})
			} else {
				out.calls = append(out.calls, functionCall{name: names(n.GetFuncname()), argc: len(n.GetArgs()), args: n.GetArgs(), node: n, stored: stored[n], expression: expressionStatement(s)})
				if definition {
					out.calls[len(out.calls)-1].stored = true
				}
			}
		}
	})
	if definition {
		for i := range out.requests {
			if out.requests[i].mode != "AccessExclusiveLock" && out.requests[i].mode != "ShareRowExclusiveLock" {
				out.requests[i].definition = true
			}
			if s.tree.GetRuleStmt() != nil {
				out.requests[i].write, out.requests[i].rowLock, out.requests[i].read = 0, false, true
			}
		}
	}
	return out
}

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

func readsTargetColumns(targets []*pg_query.Node, where *pg_query.Node, returning []*pg_query.Node) bool {
	found := false
	for _, node := range slices.Concat(targets, []*pg_query.Node{where}, returning) {
		if node == nil {
			continue
		}
		walk(node.ProtoReflect(), func(message protoreflect.Message) {
			if _, ok := message.Interface().(*pg_query.ColumnRef); ok {
				found = true
			}
		})
	}
	return found
}

func relationOptionsLock(definition *pg_query.Node) int32 {
	if definition == nil {
		return 8
	}
	for _, node := range definition.GetList().GetItems() {
		option := node.GetDefElem()
		name := option.GetDefname()
		if option.GetDefnamespace() == "toast" {
			name = "toast." + name
		}
		name = strings.TrimPrefix(name, "toast.")
		switch name {
		case "fillfactor", "parallel_workers", "toast_tuple_target", "vacuum_index_cleanup", "vacuum_truncate",
			"autovacuum_enabled", "autovacuum_vacuum_threshold", "autovacuum_vacuum_insert_threshold",
			"autovacuum_vacuum_max_threshold", "vacuum_max_eager_freeze_failure_rate",
			"autovacuum_analyze_threshold", "autovacuum_vacuum_scale_factor", "autovacuum_vacuum_insert_scale_factor",
			"autovacuum_analyze_scale_factor", "autovacuum_vacuum_cost_delay", "autovacuum_vacuum_cost_limit",
			"autovacuum_freeze_min_age", "autovacuum_freeze_max_age", "autovacuum_freeze_table_age",
			"autovacuum_multixact_freeze_min_age", "autovacuum_multixact_freeze_max_age", "autovacuum_multixact_freeze_table_age",
			"log_autovacuum_min_duration":
		default:
			return 8
		}
	}
	return 4
}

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
		return EffectiveLockTimeout{Reason: firstLine(s.text), Explicit: true}, true
	}
	duration, err := parseLockDuration(value)
	if err != nil {
		return EffectiveLockTimeout{Reason: firstLine(s.text) + ": " + err.Error(), Explicit: true}, true
	}
	return EffectiveLockTimeout{Known: true, Duration: duration, Explicit: true}, true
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

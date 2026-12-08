package pgmigrate

import (
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// statementWriteTargets supplements the text reader once a table is already being judged.
// direct makes parsed identities authoritative for a top-level write's named targets; other
// statements keep the text reader's structural touches. Only unread identities may reach any
// judged table. reason can also record a resolved target that is ineligible for bounded writes.
type statementWriteTargets struct {
	oids           []uint32
	direct, unread bool
	reason         writeTargetReason
}

// unreadWhy says, in words that follow "and", that a statement whose write targets these are, one
// of them unread, is no bounded write, and why that target is unread.
func (t statementWriteTargets) unreadWhy() string {
	return "a statement whose write target is unread is not one: " + t.reason.explanation()
}

type writeTargetReason uint8

const (
	writeTargetKnown writeTargetReason = iota
	writeTargetUnsupported
	writeTargetPathUnread
	writeTargetCatalogUnread
	writeTargetMissing
	writeTargetAbsent
	writeTargetNotTable
	writeTargetRebound
)

func (r writeTargetReason) explanation() string {
	switch r {
	case writeTargetUnsupported:
		return "the parsed target is not a supported relation name"
	case writeTargetPathUnread:
		return "the census could not read the target's search path as an identifier list"
	case writeTargetCatalogUnread:
		return "the census could not read the target's snapshot and live identities"
	case writeTargetMissing:
		return "the target is missing from the snapshot or the live lookup"
	case writeTargetAbsent:
		return "the target is missing from the snapshot and the live lookup"
	case writeTargetNotTable:
		return "the snapshot target is not a plain table"
	case writeTargetRebound:
		return "the snapshot target and live lookup name different relation OIDs"
	}
	return "the census could not resolve the target"
}

// writeRelationReading separates an agreed relation identity (known, oid) from its eligibility:
// a matching non-table OID is known, with writeTargetNotTable as its refusal reason.
type writeRelationReading struct {
	oid    uint32
	known  bool
	reason writeTargetReason
}

// writeTargetPath holds session values, not catalog bindings. The census executes no migration
// code, so its reset search_path, current user and temporary namespace do not change during a
// writeReading. Schema names are bound to snapshot rows afresh by writeRelationOIDQuery.
type writeTargetPath struct {
	setting, user string
	temp          uint32
	names         []string
	parsed        bool
	known         bool
}

// readWriteTargets resolves every parsed write and invalidating DDL/lock target for this
// migration, including writes in data-modifying CTEs. Every occurrence is cross-checked, even when
// another spelling already resolved to its OID. Deferred bodies are not walked; existing structural
// checks still apply.
func (w *writeReading) readWriteTargets() error {
	if w.writeTargets != nil {
		return nil
	}
	readings := make([]statementWriteTargets, len(w.statements))
	for i, statement := range w.statements {
		var relations []*pg_query.RangeVar
		walkDML := false
		switch statement.node {
		case "InsertStmt", "UpdateStmt", "DeleteStmt", "MergeStmt", "TruncateStmt":
			readings[i].direct = true
			walkDML = true
		case "CopyStmt":
			readings[i].direct = statement.tree.GetCopyStmt().GetIsFrom()
			walkDML = true
		case "SelectStmt":
			walkDML = true
		case "AlterTableStmt":
			alter := statement.tree.GetAlterTableStmt()
			if alter.GetObjtype() == pg_query.ObjectType_OBJECT_TABLE {
				relations = append(relations, alter.GetRelation())
			}
		case "CreateTrigStmt":
			trig := statement.tree.GetCreateTrigStmt()
			relations = append(relations, trig.GetRelation())
			if trig.GetConstrrel() != nil {
				relations = append(relations, trig.GetConstrrel())
			}
		case "LockStmt":
			lock := statement.tree.GetLockStmt()
			if len(lock.GetRelations()) == 0 {
				readings[i].unread, readings[i].reason = true, writeTargetUnsupported
			}
			for _, relation := range lock.GetRelations() {
				relations = append(relations, relation.GetRangeVar())
			}
		case "DropStmt":
			drop := statement.tree.GetDropStmt()
			switch drop.GetRemoveType() {
			case pg_query.ObjectType_OBJECT_TABLE, pg_query.ObjectType_OBJECT_TRIGGER:
				dropLast := drop.GetRemoveType() == pg_query.ObjectType_OBJECT_TRIGGER
				if len(drop.GetObjects()) == 0 {
					readings[i].unread, readings[i].reason = true, writeTargetUnsupported
				}
				for _, object := range drop.GetObjects() {
					if relation, ok := dropObjectRangeVar(object, dropLast); ok {
						relations = append(relations, relation)
					} else {
						readings[i].unread, readings[i].reason = true, writeTargetUnsupported
					}
				}
			}
		case "RenameStmt":
			rename := statement.tree.GetRenameStmt()
			if rename.GetRelation() != nil && (rename.GetRenameType() == pg_query.ObjectType_OBJECT_TABLE ||
				rename.GetRelationType() == pg_query.ObjectType_OBJECT_TABLE ||
				rename.GetRenameType() == pg_query.ObjectType_OBJECT_TRIGGER ||
				rename.GetRenameType() == pg_query.ObjectType_OBJECT_RULE ||
				rename.GetRenameType() == pg_query.ObjectType_OBJECT_POLICY ||
				rename.GetRenameType() == pg_query.ObjectType_OBJECT_TABCONSTRAINT) {
				relations = append(relations, rename.GetRelation())
			} else {
				readings[i].unread, readings[i].reason = true, writeTargetUnsupported
			}
		default:
			continue
		}
		if walkDML {
			walk(statement.tree.ProtoReflect(), func(message protoreflect.Message) {
				switch node := message.Interface().(type) {
				case *pg_query.InsertStmt:
					relations = append(relations, node.GetRelation())
				case *pg_query.UpdateStmt:
					relations = append(relations, node.GetRelation())
				case *pg_query.DeleteStmt:
					relations = append(relations, node.GetRelation())
				case *pg_query.MergeStmt:
					relations = append(relations, node.GetRelation())
				case *pg_query.CopyStmt:
					if node.GetIsFrom() {
						relations = append(relations, node.GetRelation())
					}
				case *pg_query.TruncateStmt:
					for _, relation := range node.GetRelations() {
						relations = append(relations, relation.GetRangeVar())
					}
				}
			})
		}
		if readings[i].direct && len(relations) == 0 {
			readings[i].unread, readings[i].reason = true, writeTargetUnsupported
		}
		for _, relation := range relations {
			reading, err := w.writeRelationOID(relation)
			if err != nil {
				return err
			}
			if reading.reason == writeTargetAbsent {
				if !readings[i].unread {
					readings[i].reason = writeTargetAbsent
				}
				continue
			}
			if !reading.known {
				if !readings[i].unread {
					readings[i].reason = reading.reason
				}
				readings[i].unread = true
			} else {
				if reading.reason == writeTargetNotTable && !readings[i].unread {
					readings[i].reason = writeTargetNotTable
				}
				if !slices.Contains(readings[i].oids, reading.oid) {
					readings[i].oids = append(readings[i].oids, reading.oid)
				}
			}
		}
	}
	w.writeTargets = readings
	return nil
}

// dropObjectRangeVar converts one DropStmt object list (1, 2 or 3 String parts) into a RangeVar.
// When dropLast is true, the trailing trigger name is stripped before reading the table parts.
func dropObjectRangeVar(object *pg_query.Node, dropLast bool) (*pg_query.RangeVar, bool) {
	list := object.GetList()
	if list == nil {
		return nil, false
	}
	items := list.GetItems()
	if dropLast {
		if len(items) < 2 {
			return nil, false
		}
		items = items[:len(items)-1]
	}
	if len(items) < 1 || len(items) > 3 {
		return nil, false
	}
	parts := make([]string, len(items))
	for i, item := range items {
		str := item.GetString_()
		if str == nil || str.GetSval() == "" {
			return nil, false
		}
		parts[i] = str.GetSval()
	}
	switch len(parts) {
	case 1:
		return &pg_query.RangeVar{Relname: parts[0]}, true
	case 2:
		return &pg_query.RangeVar{Schemaname: parts[0], Relname: parts[1]}, true
	case 3:
		return &pg_query.RangeVar{Catalogname: parts[0], Schemaname: parts[1], Relname: parts[2]}, true
	default:
		return nil, false
	}
}

// writeRelationOID is the one resolver for parsed writes, both statement selection and the
// shape check of an already-judged table. Ordinary pg_namespace/pg_class rows bind the name in
// the census's snapshot. The live to_regclass of exactly that sanitized name can only refuse:
// differing OIDs, including a target missing from only one lookup, are unread regardless of kind.
// Matching OIDs identify the relation even when its kind is ineligible for bounded writes.
// Absence in both lookups identifies no existing relation. The canonical cache is keyed by OID,
// and is consulted only after each occurrence's snapshot/live cross-check.
func (w *writeReading) writeRelationOID(relation *pg_query.RangeVar) (writeRelationReading, error) {
	if relation == nil || !writtenTableFields.admits(relation.ProtoReflect()) || relation.GetCatalogname() != "" || relation.GetRelname() == "" {
		return writeRelationReading{reason: writeTargetUnsupported}, nil
	}
	name := rangeVarOf(relation)
	paths := []string{name.Schemaname}
	var temp uint32
	if name.Schemaname == "" || name.Schemaname == "pg_temp" {
		if w.writePath == nil {
			path := &writeTargetPath{}
			found, err := w.c.read(w.c.census, writeTargetContextQuery, 0, &path.setting, &path.user, &path.temp)
			if err != nil {
				return writeRelationReading{}, err
			}
			path.known = found
			w.writePath = path
		}
		path := w.writePath
		if !path.known {
			return writeRelationReading{reason: writeTargetPathUnread}, nil
		}
		temp = path.temp
		if name.Schemaname == "" {
			if !path.parsed {
				path.names, path.known = writeSearchPath(path.setting)
				path.parsed = true
				for i, schema := range path.names {
					if schema == "$user" {
						path.names[i] = path.user
					}
				}
			}
			if !path.known {
				return writeRelationReading{reason: writeTargetPathUnread}, nil
			}
			paths = path.names
		}
	}
	// One argument keeps the exact sanitized name beside its parsed parts and search path.
	// Indexes 1..4 are name, relname, qualified, temp OID; the remaining items are schema names.
	args := make([]string, 4, 4+len(paths))
	args[0], args[1] = name.sanitized(), name.Relname
	args[2], args[3] = strconv.FormatBool(name.Schemaname != ""), strconv.FormatUint(uint64(temp), 10)
	args = append(args, paths...)
	var oid, live uint32
	var kind string
	found, err := w.c.read(w.c.census, writeRelationOIDQuery, args, &oid, &kind, &live)
	if err != nil {
		return writeRelationReading{}, err
	}
	var reason writeTargetReason
	switch {
	case !found:
		reason = writeTargetCatalogUnread
	case oid == 0 && live == 0:
		reason = writeTargetAbsent
	case oid == 0 || live == 0:
		reason = writeTargetMissing
	case oid != live:
		reason = writeTargetRebound
	}
	if reason != writeTargetKnown {
		return writeRelationReading{reason: reason}, nil
	}
	if reading, read := w.writeRelations[oid]; read {
		return reading, nil
	}
	reading := writeRelationReading{oid: oid, known: true}
	if kind != "r" {
		reading.reason = writeTargetNotTable
	}
	if w.writeRelations == nil {
		w.writeRelations = make(map[uint32]writeRelationReading)
	}
	w.writeRelations[oid] = reading
	return reading, nil
}

const writeTargetContextQuery = `select current_setting('search_path'), current_user::text,
	pg_catalog.pg_my_temp_schema() where $1::int = 0`

// Explicit namespace names are bound by snapshot rows, including pg_temp's session OID alias.
// Implicit temp and pg_catalog precede the explicit path only when their OIDs are absent from it.
// A non-table in an earlier schema shadows later tables; only after selection is relkind judged.
const writeRelationOIDQuery = `/* census write target snapshot */
	with input as (
		select ($1::text[])[1] as name, ($1::text[])[2] as relname,
			($1::text[])[3]::boolean as qualified, ($1::text[])[4]::oid as temp
	), explicit as (
		select n.oid, min(p.ord) as ord
		from input i cross join unnest(($1::text[])[5:]) with ordinality p(name, ord)
		join pg_catalog.pg_namespace n on
			(p.name = 'pg_temp' and n.oid = i.temp) or (p.name <> 'pg_temp' and n.nspname = p.name)
		group by n.oid
	), path as (
		select oid, ord from explicit
		union all
		select n.oid, -1 from input i cross join pg_catalog.pg_namespace n
		where not i.qualified and n.nspname = 'pg_catalog' and not exists (select from explicit e where e.oid = n.oid)
		union all
		select n.oid, -2 from input i join pg_catalog.pg_namespace n on n.oid = i.temp
		where not i.qualified and not exists (select from explicit e where e.oid = n.oid)
	), target as (
		select c.oid, c.relkind from input i cross join path p
		join pg_catalog.pg_class c on c.relnamespace = p.oid and c.relname = i.relname
		order by p.ord limit 1
	)
	select coalesce(t.oid, 0::oid), coalesce(t.relkind::text, ''),
		coalesce(pg_catalog.to_regclass(i.name)::oid, 0::oid)
	from input i left join target t on true`

// writeSearchPath uses the pinned PostgreSQL lexer for identifier tokens and the existing typed
// parser for identifier decoding, case folding, quote escaping and truncation. It does not treat
// SQL string literals, comments or expressions as schema names. Keywords in the setting are
// identifiers, not SELECT expressions, so quote those lexer-identified words before parsing.
func writeSearchPath(setting string) (path []string, ok bool) {
	if strings.TrimSpace(setting) == "" {
		if err := parserInput(setting); err != nil {
			return nil, false
		}
		return []string{}, true
	}
	scanned, err := scanTree(setting)
	if err != nil || len(scanned.GetTokens())%2 != 1 {
		return nil, false
	}
	var sql strings.Builder
	sql.WriteString("select ")
	for i, token := range scanned.GetTokens() {
		if i%2 == 1 {
			if token.GetToken() != pg_query.Token_ASCII_44 {
				return nil, false
			}
			sql.WriteByte(',')
			continue
		}
		if token.GetToken() != pg_query.Token_IDENT && token.GetKeywordKind() == pg_query.KeywordKind_NO_KEYWORD {
			return nil, false
		}
		start, end := int(token.GetStart()), int(token.GetEnd())
		if start < 0 || end <= start || end > len(setting) {
			return nil, false
		}
		word := setting[start:end]
		if token.GetToken() != pg_query.Token_IDENT {
			word = pgx.Identifier{strings.ToLower(word)}.Sanitize()
		}
		sql.WriteString(word)
	}
	statements, parsed := parseStatements(sql.String())
	if !parsed || len(statements) != 1 || statements[0].tree.GetSelectStmt() == nil {
		return nil, false
	}
	for _, target := range statements[0].tree.GetSelectStmt().GetTargetList() {
		ref := target.GetResTarget().GetVal().GetColumnRef()
		if !columnReferenceFields.admits(ref.ProtoReflect()) {
			return nil, false
		}
		parts := names(ref.GetFields())
		if len(parts) != 1 || parts[0] == "" {
			return nil, false
		}
		path = append(path, parts[0])
	}
	return path, len(path) == (len(scanned.GetTokens())+1)/2
}

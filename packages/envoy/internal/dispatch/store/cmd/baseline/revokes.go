package main

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/proto"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

var (
	mayChangeRevokes = regexp.MustCompile(`(?i)^(?:revoke|drop|alter|do)\b`)
	mayDropInBlock   = regexp.MustCompile(`(?i)\b(?:drop|rename|set\s+schema)\b`)
	words            = regexp.MustCompile(`[\w$\x{80}-\x{10FFFF}]+`)
)

const (
	aRelation = "relation"
	aFunction = "function"
	aType     = "type"
	aSchema   = "schema"
)

var kindsWithRights = map[pg_query.ObjectType]string{
	pg_query.ObjectType_OBJECT_TABLE: aRelation, pg_query.ObjectType_OBJECT_VIEW: aRelation, pg_query.ObjectType_OBJECT_MATVIEW: aRelation,
	pg_query.ObjectType_OBJECT_FOREIGN_TABLE: aRelation, pg_query.ObjectType_OBJECT_SEQUENCE: aRelation,
	pg_query.ObjectType_OBJECT_FUNCTION: aFunction, pg_query.ObjectType_OBJECT_PROCEDURE: aFunction, pg_query.ObjectType_OBJECT_ROUTINE: aFunction,
	pg_query.ObjectType_OBJECT_AGGREGATE: aFunction,
	pg_query.ObjectType_OBJECT_TYPE:      aType, pg_query.ObjectType_OBJECT_DOMAIN: aType,
	pg_query.ObjectType_OBJECT_SCHEMA: aSchema,
}

func decidedRevokes(source []pgmigrate.Migration, cut int, declared []guard, roles []string) ([]string, error) {
	unknown := refuseUnknownKinds(source, cut, declared, roles)
	revokes, err := plainRevokes(source, cut, declared, roles)
	switch {
	case unknown == nil:
		return statementsOf(revokes), err
	case errors.As(err, new(undecided)):
		return nil, undecided{fmt.Errorf("%w\n%w", unknown, err), ofAStatement + "\n" + ofABlock}
	}
	return nil, unknown
}

type repeat struct{ file, statement string }

func plainRevokes(source []pgmigrate.Migration, cut int, declared []guard, roles []string) ([]repeat, error) {
	kept, taken, asked, err := followRevokes(source, cut, declared, func(revoke *pg_query.Node) bool { return carried(revoke, roles) })
	if err != nil {
		return nil, err
	}
	if len(asked) > 0 {
		slices.Sort(asked)
		return nil, undecided{errors.New(strings.Join(slices.Compact(asked), "; ")), ofABlock}
	}
	var repeats []repeat
	for _, revoke := range kept {
		if len(revoke.GetGrantStmt().Objects) == 0 {
			continue
		}
		statement, err := pgquery.Deparse(&pg_query.ParseResult{Stmts: []*pg_query.RawStmt{{Stmt: revoke}}})
		if err != nil {
			return nil, fmt.Errorf("write a revoke again: %w", err)
		}
		if !slices.ContainsFunc(repeats, func(r repeat) bool { return r.statement == statement }) {
			repeats = append(repeats, repeat{taken[revoke].file, statement})
		}
	}
	return repeats, nil
}

func followRevokes(source []pgmigrate.Migration, cut int, declared []guard, takes func(*pg_query.Node) bool) (kept []*pg_query.Node, taken map[*pg_query.Node]repeat, asked []string, err error) {
	taken = map[*pg_query.Node]repeat{}
	for _, m := range source {
		if m.Baseline != nil || m.Version > cut {
			continue
		}
		for _, statement := range pgmigrate.Statements(m.SQL) {
			if !mayChangeRevokes.MatchString(statement) || isDeclared(declared, m.Name, statement) {
				continue
			}
			parsed, err := pgquery.Parse(statement)
			if err != nil {
				if carriedUnread.MatchString(statement) {
					continue
				}
				return nil, nil, nil, fmt.Errorf("%s: parse %q: %w", m.Name, statement, err)
			}
			node := parsed.Stmts[0].Stmt
			switch s := node.Node.(type) {
			case *pg_query.Node_GrantStmt:
				if takes(node) && !s.GrantStmt.IsGrant && keepsForTheRoles(s.GrantStmt) {
					for _, revoke := range oneForEachTable(node) {
						kept = append(kept, revoke)
						taken[revoke] = repeat{m.Name, startOf(statement)}
					}
				}
			case *pg_query.Node_DropStmt:
				for _, revoke := range kept {
					grant := revoke.GetGrantStmt()
					if kindsWithRights[grant.Objtype] != kindsWithRights[s.DropStmt.RemoveType] {
						continue
					}
					grant.Objects = slices.DeleteFunc(grant.Objects, func(object *pg_query.Node) bool {
						return slices.ContainsFunc(s.DropStmt.Objects, func(dropped *pg_query.Node) bool { return sameObject(object, dropped) })
					})
				}
			case *pg_query.Node_AlterTableStmt:
				dropColumnsIn(kept, s.AlterTableStmt)
			case *pg_query.Node_DoStmt:
				if !mayDropInBlock.MatchString(statement) {
					continue
				}
				named := objectsNamedIn(statement)
				for _, revoke := range kept {
					for _, object := range revoke.GetGrantStmt().Objects {
						if named(object) {
							name, _, _ := objectOf(object)
							asked = append(asked, fmt.Sprintf("%s takes a right on %s with %q, and a block of %s can drop, rename or move it", taken[revoke].file, name, taken[revoke].statement, m.Name))
						}
					}
				}
			case *pg_query.Node_RenameStmt:
				renameIn(kept, s.RenameStmt)
			}
		}
	}
	return kept, taken, asked, nil
}

func statementsOf(repeats []repeat) []string {
	var statements []string
	for _, r := range repeats {
		statements = append(statements, r.statement)
	}
	return statements
}

func objectsNamedIn(text string) func(object *pg_query.Node) bool {
	held, lower := words.FindAllString(text, -1), strings.ToLower(text)
	return func(object *pg_query.Node) bool {
		name := bareName(object)
		if words.FindString(name) == name {
			return slices.ContainsFunc(held, func(word string) bool { return strings.EqualFold(word, name) })
		}
		quoted := strings.ToLower(strings.ReplaceAll(name, `"`, `""`))
		return strings.Contains(lower, `"`+quoted+`"`) || strings.Contains(lower, "'"+quoted+"'")
	}
}

func partsOf(object *pg_query.Node) []*pg_query.Node {
	switch named := object.Node.(type) {
	case *pg_query.Node_ObjectWithArgs:
		return named.ObjectWithArgs.Objname
	case *pg_query.Node_TypeName:
		return named.TypeName.Names
	case *pg_query.Node_List:
		return named.List.Items
	}
	return []*pg_query.Node{object}
}

func bareName(object *pg_query.Node) string {
	if table := object.GetRangeVar(); table != nil {
		return table.Relname
	}
	names := partsOf(object)
	return names[len(names)-1].GetString_().GetSval()
}

func isPublic(grantee *pg_query.Node) bool {
	return grantee.GetRoleSpec().GetRoletype() == pg_query.RoleSpecType_ROLESPEC_PUBLIC
}

func keepsForTheRoles(revoke *pg_query.GrantStmt) bool {
	if kind := kindsWithRights[revoke.Objtype]; kind == aFunction || kind == aType {
		revoke.Grantees = slices.DeleteFunc(revoke.Grantees, isPublic)
	}
	return len(revoke.Grantees) > 0
}

func oneForEachTable(revoke *pg_query.Node) []*pg_query.Node {
	grant := revoke.GetGrantStmt()
	if !slices.ContainsFunc(grant.Privileges, func(right *pg_query.Node) bool { return len(right.GetAccessPriv().Cols) > 0 }) {
		return []*pg_query.Node{revoke}
	}
	var each []*pg_query.Node
	for i := range grant.Objects {
		one := proto.Clone(revoke).(*pg_query.Node)
		one.GetGrantStmt().Objects = one.GetGrantStmt().Objects[i : i+1]
		each = append(each, one)
	}
	return each
}

func dropColumnsIn(revokes []*pg_query.Node, alter *pg_query.AlterTableStmt) {
	table := &pg_query.Node{Node: &pg_query.Node_RangeVar{RangeVar: alter.Relation}}
	for _, command := range alter.Cmds {
		change := command.GetAlterTableCmd()
		if change.GetSubtype() != pg_query.AlterTableType_AT_DropColumn {
			continue
		}
		for _, revoke := range revokes {
			grant := revoke.GetGrantStmt()
			if len(grant.Privileges) == 0 || len(grant.Objects) == 0 || !sameObject(grant.Objects[0], table) {
				continue
			}
			grant.Privileges = slices.DeleteFunc(grant.Privileges, func(right *pg_query.Node) bool {
				access := right.GetAccessPriv()
				ofColumns := len(access.Cols) > 0
				access.Cols = slices.DeleteFunc(access.Cols, func(column *pg_query.Node) bool { return column.GetString_().GetSval() == change.Name })
				return ofColumns && len(access.Cols) == 0
			})
			if len(grant.Privileges) == 0 {
				grant.Objects = nil
			}
		}
	}
}

func renameIn(revokes []*pg_query.Node, rename *pg_query.RenameStmt) {
	kind, renamed := kindsWithRights[rename.RenameType], rename.Object
	switch {
	case rename.Relation != nil:
		kind, renamed = aRelation, &pg_query.Node{Node: &pg_query.Node_RangeVar{RangeVar: rename.Relation}}
	case kind == aSchema:
		renamed = pg_query.MakeStrNode(rename.Subname)
	case kind == "":
		return
	}
	for _, revoke := range revokes {
		grant := revoke.GetGrantStmt()
		if kindsWithRights[grant.Objtype] != kind {
			continue
		}
		for _, object := range grant.Objects {
			switch table := object.GetRangeVar(); {
			case !sameObject(object, renamed):
			case rename.RenameType == pg_query.ObjectType_OBJECT_COLUMN:
				for _, right := range grant.Privileges {
					for _, column := range right.GetAccessPriv().Cols {
						if column.GetString_().GetSval() == rename.Subname {
							column.GetString_().Sval = rename.Newname
						}
					}
				}
			case table == nil:
				names := partsOf(object)
				names[len(names)-1].GetString_().Sval = rename.Newname
			case rename.Subname == "":
				table.Relname = rename.Newname
			}
		}
	}
}

func sameObject(a, b *pg_query.Node) bool {
	aName, aTypes, aAny := objectOf(a)
	bName, bTypes, bAny := objectOf(b)
	return aName == bName && (aAny || bAny || slices.Equal(aTypes, bTypes))
}

const ofAColumn = "%type"

func objectOf(object *pg_query.Node) (name string, types []string, anyTypes bool) {
	if table := object.GetRangeVar(); table != nil {
		return cmp.Or(table.Schemaname, "public") + "." + table.Relname, nil, false
	}
	if schema := object.GetString_(); schema != nil {
		return schema.Sval, nil, false
	}
	names := partsOf(object)
	if function := object.GetObjectWithArgs(); function != nil {
		anyTypes = function.ArgsUnspecified
		for _, argument := range function.Objargs {
			named := argument.GetTypeName()
			ofType := strings.TrimPrefix(strings.TrimPrefix(dotted(named.GetNames()), "pg_catalog."), "public.")
			if named.GetPctType() {
				ofType += ofAColumn
			}
			if len(named.GetArrayBounds()) > 0 {
				ofType += "[]"
			}
			types = append(types, ofType)
		}
		types = append(types, "()")
	}
	if name = dotted(names); len(names) == 1 {
		name = "public." + name
	}
	return name, types, anyTypes
}

func dotted(names []*pg_query.Node) string {
	var parts []string
	for _, name := range names {
		parts = append(parts, name.GetString_().GetSval())
	}
	return strings.Join(parts, ".")
}

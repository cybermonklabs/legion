package catalogstore

import (
	"fmt"
	"maps"
	"slices"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// MigrationEffects describes the direct SQL of a function or DO body.
type MigrationEffects struct {
	Writes, Calls, Objects, Locks []string
}

// ReadMigrationEffects includes constant SQL on paths an empty database does not take.
func ReadMigrationEffects(stmt *pg.Node, source string) (MigrationEffects, error) {
	writes, calls, objects := map[string]bool{}, map[string]bool{}, map[string]bool{}
	visitTree := func(tree protoreflect.Message) error {
		return sqltree.Walk(tree, func(node protoreflect.Message) error {
			if err := sqltree.CheckDropBehavior(node); err != nil {
				return err
			}
			message := node.Interface()
			switch n := message.(type) {
			case *pg.AlterTableStmt:
				writes[sqltree.RelationName(n.Relation)] = true
				for _, item := range n.Cmds {
					if part := item.GetAlterTableCmd().GetDef().GetPartitionCmd(); part != nil && part.Name != nil {
						writes[sqltree.RelationName(part.Name)] = true
					}
				}
			case *pg.AlterExtensionStmt, *pg.AlterRoleSetStmt:
			default:
				if err := sqltree.CheckStoredStatement(message); err != nil {
					return err
				}
			}
			targets, readable := sqltree.WriteTargets(message)
			if !readable {
				return fmt.Errorf("%s", sqltree.TruncateCascade)
			}
			for _, target := range targets {
				if target == nil {
					return fmt.Errorf("cannot read write target")
				}
				writes[sqltree.RelationName(target)] = true
			}
			if fn, ok := message.(*pg.FuncCall); ok {
				name, ok := sqltree.CallName(fn)
				if !ok {
					return fmt.Errorf("cannot read function call")
				}
				calls[name.String()] = true
				if sqltree.ObjectCall(name) != pg.ObjectType_OBJECT_TYPE_UNDEFINED {
					object := sqltree.RelationArgument(fn)
					if object == nil {
						return fmt.Errorf("cannot read object of %s", name)
					}
					objects[sqltree.RelationName(object)] = true
				}
			}
			return nil
		})
	}
	visitSQL := func(sql string) error {
		tree, err := pgquery.Parse(sql)
		if err != nil {
			return err
		}
		return visitTree(tree.ProtoReflect())
	}
	if err := WalkMigrationBody(stmt, source, visitSQL, visitTree); err != nil {
		return MigrationEffects{}, err
	}
	locks, err := MigrationRowLocks(stmt, source)
	return MigrationEffects{Writes: slices.Sorted(maps.Keys(writes)), Calls: slices.Sorted(maps.Keys(calls)), Objects: slices.Sorted(maps.Keys(objects)), Locks: locks}, err
}

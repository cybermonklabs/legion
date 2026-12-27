package dbcompare

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"

	"github.com/sjawhar/envoy/internal/dispatch/store/supersedecases"
)

// Leftover identifies an inert object and the migration that supersedes its origin.
type Leftover struct {
	Superseder string
	Object     supersedecases.Object
}

func (item Leftover) errorPrefix() string {
	if item.Superseder == "" {
		return ""
	}
	return item.Superseder + ": "
}

// ValidateRemoval accepts only supported object drops without CASCADE.
func ValidateRemoval(object supersedecases.Object) error {
	tree, err := pgquery.Parse(object.RemoveSQL)
	if err != nil {
		return fmt.Errorf("removal of %s does not parse: %w", object.Name, err)
	}
	if len(tree.GetStmts()) == 0 {
		return fmt.Errorf("removal of %s has no executable statement", object.Name)
	}
	for _, statement := range tree.GetStmts() {
		if drop := statement.GetStmt().GetDropStmt(); drop != nil {
			if drop.GetBehavior() != pg_query.DropBehavior_DROP_RESTRICT {
				return fmt.Errorf("removal of %s must not use CASCADE", object.Name)
			}
			switch drop.GetRemoveType() {
			case pg_query.ObjectType_OBJECT_TABLE, pg_query.ObjectType_OBJECT_FOREIGN_TABLE,
				pg_query.ObjectType_OBJECT_VIEW, pg_query.ObjectType_OBJECT_MATVIEW,
				pg_query.ObjectType_OBJECT_SEQUENCE, pg_query.ObjectType_OBJECT_INDEX,
				pg_query.ObjectType_OBJECT_TRIGGER, pg_query.ObjectType_OBJECT_FUNCTION,
				pg_query.ObjectType_OBJECT_PROCEDURE:
				continue
			}
		}
		if alter := statement.GetStmt().GetAlterTableStmt(); alter != nil && len(alter.GetCmds()) > 0 {
			for _, node := range alter.GetCmds() {
				command := node.GetAlterTableCmd()
				if command == nil || (command.GetSubtype() != pg_query.AlterTableType_AT_DropColumn && command.GetSubtype() != pg_query.AlterTableType_AT_DropConstraint) {
					return fmt.Errorf("removal of %s uses an unsupported statement: %s", object.Name, object.RemoveSQL)
				}
				if command.GetBehavior() != pg_query.DropBehavior_DROP_RESTRICT {
					return fmt.Errorf("removal of %s must not use CASCADE", object.Name)
				}
			}
			continue
		}
		return fmt.Errorf("removal of %s uses an unsupported statement: %s", object.Name, object.RemoveSQL)
	}
	return nil
}

// RemoveLeftovers removes separately listed dependents first and audits every removal.
// The connection must be outside a transaction because concurrent index drops require it.
// A nonnil origin validates each automatically removed dependent; ownership is always checked.
// Callers must use a disposable database because successful removals are committed separately.
func RemoveLeftovers(ctx context.Context, conn *pgx.Conn, items []Leftover, origin func(Leftover, string) error) error {
	if len(items) == 0 {
		return nil
	}
	for _, item := range items {
		object := item.Object
		if object.Name == "" || strings.TrimSpace(object.RemoveSQL) == "" || strings.TrimSpace(object.Reason) == "" {
			return fmt.Errorf("%slisted object %q needs a name, removal statement and reason", item.errorPrefix(), object.Name)
		}
		if object.PurposefulDrop && strings.TrimSpace(object.LockReason) == "" {
			return fmt.Errorf("%slisted purposeful drop %s needs a lock reason", item.errorPrefix(), object.Name)
		}
		if err := ValidateRemoval(object); err != nil {
			return fmt.Errorf("%s%w", item.errorPrefix(), err)
		}
	}
	before, err := ReadCatalog(ctx, conn)
	if err != nil {
		return err
	}
	ownership, err := readSupersedeOwnership(ctx, conn)
	if err != nil {
		return err
	}
	var remaining []Leftover
	for _, item := range items {
		if owners := ownership.inseparable[item.Object.Name]; len(owners) > 0 {
			return fmt.Errorf("%slisted leftover %s is owned by %s and cannot be removed on its own; list its owner instead", item.errorPrefix(), item.Object.Name, strings.Join(owners, ", "))
		}
		if _, present := before[item.Object.Name]; present {
			remaining = append(remaining, item)
			continue
		}
		if _, err := conn.Exec(ctx, item.Object.RemoveSQL); err != nil {
			return fmt.Errorf("%sremoval of %s must also work where the object is absent: %w", item.errorPrefix(), item.Object.Name, err)
		}
		after, err := ReadCatalog(ctx, conn)
		if err != nil {
			return err
		}
		if err := checkSupersedeRemoval(item, before, after, ownership, origin); err != nil {
			return fmt.Errorf("%s%w", item.errorPrefix(), err)
		}
		before = after
	}
	for len(remaining) > 0 {
		var next []Leftover
		var blocked []string
		progressed := false
		for i, item := range remaining {
			concurrent, err := supersedeDropsConcurrently(item.Object.RemoveSQL)
			if err != nil {
				return fmt.Errorf("%sremoval of %s does not parse: %w", item.errorPrefix(), item.Object.Name, err)
			}
			if concurrent {
				if _, err := conn.Exec(ctx, item.Object.RemoveSQL); err != nil {
					blocked = append(blocked, supersedeBlockedRemovalError(item, ownership, err).Error())
					next = append(next, item)
					continue
				}
				after, err := ReadCatalog(ctx, conn)
				if err != nil {
					return err
				}
				if err := checkSupersedeRemoval(item, before, after, ownership, origin); err != nil {
					return fmt.Errorf("%s%w", item.errorPrefix(), err)
				}
				before = after
				progressed = true
				continue
			}
			tx, err := conn.Begin(ctx)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, item.Object.RemoveSQL); err != nil {
				_ = tx.Rollback(ctx)
				blocked = append(blocked, supersedeBlockedRemovalError(item, ownership, err).Error())
				next = append(next, item)
				continue
			}
			after, err := ReadCatalog(ctx, tx)
			if err != nil {
				_ = tx.Rollback(ctx)
				return err
			}
			dropsOtherListed := false
			for j, other := range remaining {
				if j == i {
					continue
				}
				if _, existed := before[other.Object.Name]; existed {
					if _, remains := after[other.Object.Name]; !remains {
						dropsOtherListed = true
						break
					}
				}
			}
			if dropsOtherListed {
				_ = tx.Rollback(ctx)
				next = append(next, item)
				continue
			}
			if err := checkSupersedeRemoval(item, before, after, ownership, origin); err != nil {
				_ = tx.Rollback(ctx)
				return fmt.Errorf("%s%w", item.errorPrefix(), err)
			}
			if err := tx.Commit(ctx); err != nil {
				return err
			}
			before = after
			progressed = true
		}
		if !progressed {
			if len(blocked) > 0 {
				return fmt.Errorf("leftover removal blocked: %s", strings.Join(blocked, "; "))
			}
			var names []string
			for _, item := range next {
				names = append(names, item.Object.Name)
			}
			return fmt.Errorf("listed leftovers mutually drop one another: %s", strings.Join(names, ", "))
		}
		remaining = next
	}
	return nil
}

func supersedeDropsConcurrently(sql string) (bool, error) {
	tree, err := pgquery.Parse(sql)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(tree.GetStmts(), func(statement *pg_query.RawStmt) bool {
		return statement.GetStmt().GetDropStmt().GetConcurrent()
	}), nil
}

func supersedeBlockedRemovalError(item Leftover, ownership supersedeOwnership, err error) error {
	if owners := ownership.owners[item.Object.Name]; len(owners) > 0 {
		return fmt.Errorf("%sremoval of %s failed (owned by %s): %w", item.errorPrefix(), item.Object.Name, strings.Join(owners, ", "), err)
	}
	return fmt.Errorf("%sremoval of %s failed: %w", item.errorPrefix(), item.Object.Name, err)
}

func checkSupersedeRemoval(item Leftover, before, after Catalog, ownership supersedeOwnership, origin func(Leftover, string) error) error {
	name := item.Object.Name
	removedColumns := map[string][]int{}
	for object, fact := range before {
		if _, present := after[object]; present {
			continue
		}
		if object != name {
			if !ownership.isPartOf(name, object) {
				return fmt.Errorf("removal of %s also removed %s, which is not part of %s", name, object, name)
			}
			if origin != nil {
				if err := origin(item, object); err != nil {
					return err
				}
			}
		}
		if fact.Kind == "column" {
			var definition []json.RawMessage
			if err := json.Unmarshal([]byte(fact.Definition), &definition); err != nil || len(definition) == 0 || len(fact.Tables) == 0 {
				return fmt.Errorf("removal of %s cannot read the column order of %s", name, object)
			}
			var position int
			if err := json.Unmarshal(definition[0], &position); err != nil {
				return fmt.Errorf("removal of %s cannot read the column order of %s: %w", name, object, err)
			}
			removedColumns[fact.Tables[0]] = append(removedColumns[fact.Tables[0]], position)
		}
	}
	for object, current := range after {
		previous, present := before[object]
		if !present {
			return fmt.Errorf("removal of %s added %s", name, object)
		}
		if previous.Kind == current.Kind && previous.Definition == current.Definition {
			continue
		}
		if previous.Kind == "column" && current.Kind == "column" && len(previous.Tables) > 0 &&
			ColumnShift(previous.Definition, current.Definition, removedColumns[previous.Tables[0]]) {
			continue
		}
		return fmt.Errorf("removal of %s changed the definition of %s", name, object)
	}
	if _, remains := after[name]; remains {
		return fmt.Errorf("removal of %s left its declared object present", name)
	}
	return nil
}

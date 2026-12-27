package store

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/dispatch/store/supersedecases"
)

type supersedeLeftoverOrigin struct {
	made, dropped bool
}

type supersedeListedObject struct {
	pair   supersedePairCase
	object supersedecases.Object
}

func supersedeBelongsToL(histories []supersedeHistoryResult, version int, object string) supersedeLeftoverOrigin {
	var origin supersedeLeftoverOrigin
	for _, history := range histories {
		before, beforeOK := history.beforeL[version]
		after, afterOK := history.afterL[version]
		if !beforeOK || !afterOK {
			continue
		}
		_, existed := before[object]
		_, remains := after[object]
		if !existed && remains {
			origin.made = true
		}
		if existed && !remains {
			origin.dropped = true
		}
	}
	return origin
}

func compareSupersedeSchemas(t *testing.T, ctx context.Context, copies *supersedeCopies, databases []supersedeDatabase, pairs []supersedePairCase, histories []supersedeHistoryResult) error {
	t.Helper()
	catalogs := make([]supersedeCatalog, len(databases))
	for i, database := range databases {
		catalog, err := readSupersedeCatalog(ctx, database.store.Pool)
		if err != nil {
			return fmt.Errorf("schema for %s: %w", database.history, err)
		}
		catalogs[i] = catalog
	}
	seen := map[string]bool{}
	for _, pair := range pairs {
		if err := validateSupersedeEntry(pair.next.Name, pair.entry); err != nil {
			return err
		}
		for _, object := range pair.entry.Objects {
			if seen[object.Name] {
				return fmt.Errorf("%s: duplicate leftover %s", pair.next.Name, object.Name)
			}
			seen[object.Name] = true
			present := 0
			for _, catalog := range catalogs {
				if _, ok := catalog[object.Name]; ok {
					present++
				}
			}
			if present == 0 || present == len(catalogs) {
				return fmt.Errorf("%s: listed leftover %s is present on every history or absent on every history", pair.next.Name, object.Name)
			}
			origin := supersedeBelongsToL(histories, pair.old.Version, object.Name)
			if !origin.made && !origin.dropped {
				return fmt.Errorf("%s: leftover %s was not created or dropped by L %s", pair.next.Name, object.Name, pair.old.Name)
			}
			if origin.dropped && object.PurposefulDrop == object.DroppedByMistake {
				return fmt.Errorf("%s: leftover %s dropped by L %s must declare exactly one of a purposeful drop with a lock reason or dropped by mistake", pair.next.Name, object.Name, pair.old.Name)
			}
			if err := validateSupersedeRemoval(object); err != nil {
				return fmt.Errorf("%s: %w", pair.next.Name, err)
			}
		}
	}
	var firstSchema, firstHistory string
	for i, database := range databases {
		schema, err := supersedeSchemaAfterRemovals(t, ctx, copies, database, pairs, histories)
		if err != nil {
			return fmt.Errorf("schema for %s: %w", database.history, err)
		}
		if i == 0 {
			firstSchema, firstHistory = schema, database.history
			continue
		}
		if diff := dbcompare.SchemaDiff(firstSchema, schema); diff != "" {
			return fmt.Errorf("schema differs for %s against %s: %s", firstHistory, database.history, diff)
		}
	}
	return nil
}

func validateSupersedeRemoval(object supersedecases.Object) error {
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

func supersedeSchemaAfterRemovals(t *testing.T, ctx context.Context, copies *supersedeCopies, database supersedeDatabase, pairs []supersedePairCase, histories []supersedeHistoryResult) (string, error) {
	t.Helper()
	result := &supersedeHistoryResult{history: database.history}
	copy, err := supersedeCopy(t, ctx, copies, database.store, result)
	if err != nil {
		return "", err
	}
	defer supersedeDiscard(t, copy)
	var items []supersedeListedObject
	for _, pair := range pairs {
		for _, object := range pair.entry.Objects {
			items = append(items, supersedeListedObject{pair: pair, object: object})
		}
	}
	if len(items) == 0 {
		return dbcompare.SchemaDump(ctx, copy.Pool.Config().ConnString())
	}
	before, err := readSupersedeCatalog(ctx, copy.Pool)
	if err != nil {
		return "", err
	}
	ownership, err := readSupersedeOwnership(ctx, copy.Pool)
	if err != nil {
		return "", err
	}
	var remaining []supersedeListedObject
	for _, item := range items {
		if owners := ownership.inseparable[item.object.Name]; len(owners) > 0 {
			return "", fmt.Errorf("%s: listed leftover %s is owned by %s and cannot be removed on its own; list its owner instead", item.pair.next.Name, item.object.Name, strings.Join(owners, ", "))
		}
		if _, present := before[item.object.Name]; present {
			remaining = append(remaining, item)
			continue
		}
		if _, err := copy.Pool.Exec(ctx, item.object.RemoveSQL); err != nil {
			return "", fmt.Errorf("%s: removal of %s must also work where the object is absent: %w", item.pair.next.Name, item.object.Name, err)
		}
		after, err := readSupersedeCatalog(ctx, copy.Pool)
		if err != nil {
			return "", err
		}
		if err := checkSupersedeRemoval(item, before, after, ownership, histories); err != nil {
			return "", fmt.Errorf("%s: %w", item.pair.next.Name, err)
		}
		before = after
	}
	for len(remaining) > 0 {
		if len(remaining) == 1 {
			item := remaining[0]
			if _, err := copy.Pool.Exec(ctx, item.object.RemoveSQL); err != nil {
				return "", supersedeBlockedRemovalError(item, ownership, err)
			}
			after, err := readSupersedeCatalog(ctx, copy.Pool)
			if err != nil {
				return "", err
			}
			if err := checkSupersedeRemoval(item, before, after, ownership, histories); err != nil {
				return "", fmt.Errorf("%s: %w", item.pair.next.Name, err)
			}
			break
		}
		var next []supersedeListedObject
		var blocked []string
		progressed := false
		for i, item := range remaining {
			tx, err := copy.Pool.Begin(ctx)
			if err != nil {
				return "", err
			}
			if _, err := tx.Exec(ctx, item.object.RemoveSQL); err != nil {
				_ = tx.Rollback(ctx)
				blocked = append(blocked, supersedeBlockedRemovalError(item, ownership, err).Error())
				next = append(next, item)
				continue
			}
			after, err := readSupersedeCatalog(ctx, tx)
			if err != nil {
				_ = tx.Rollback(ctx)
				return "", err
			}
			dropsOtherListed := false
			for j, other := range remaining {
				if j == i {
					continue
				}
				if _, existed := before[other.object.Name]; existed {
					if _, remains := after[other.object.Name]; !remains {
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
			if err := checkSupersedeRemoval(item, before, after, ownership, histories); err != nil {
				_ = tx.Rollback(ctx)
				return "", fmt.Errorf("%s: %w", item.pair.next.Name, err)
			}
			if err := tx.Commit(ctx); err != nil {
				return "", err
			}
			before = after
			progressed = true
		}
		if !progressed {
			if len(blocked) > 0 {
				return "", fmt.Errorf("leftover removal order blocked: %s", strings.Join(blocked, "; "))
			}
			var names []string
			for _, item := range next {
				names = append(names, item.object.Name)
			}
			return "", fmt.Errorf("listed leftovers mutually drop one another: %s", strings.Join(names, ", "))
		}
		remaining = next
	}
	return dbcompare.SchemaDump(ctx, copy.Pool.Config().ConnString())
}

func supersedeBlockedRemovalError(item supersedeListedObject, ownership supersedeOwnership, err error) error {
	if owners := ownership.owners[item.object.Name]; len(owners) > 0 {
		return fmt.Errorf("%s: removal of %s failed (owned by %s): %w", item.pair.next.Name, item.object.Name, strings.Join(owners, ", "), err)
	}
	return fmt.Errorf("%s: removal of %s failed: %w", item.pair.next.Name, item.object.Name, err)
}

func checkSupersedeRemoval(item supersedeListedObject, before, after supersedeCatalog, ownership supersedeOwnership, histories []supersedeHistoryResult) error {
	name := item.object.Name
	removedColumns := map[string][]int{}
	for object, fact := range before {
		if _, present := after[object]; present {
			continue
		}
		if object != name {
			if !ownership.isPartOf(name, object) {
				return fmt.Errorf("removal of %s also removed %s, which is not part of %s", name, object, name)
			}
			origin := supersedeBelongsToL(histories, item.pair.old.Version, object)
			if !origin.made && !origin.dropped {
				return fmt.Errorf("removal of %s also removed %s, which was not created or dropped by L %s", name, object, item.pair.old.Name)
			}
		}
		if fact.kind == "column" {
			var definition []json.RawMessage
			if err := json.Unmarshal([]byte(fact.definition), &definition); err != nil || len(definition) == 0 || len(fact.tables) == 0 {
				return fmt.Errorf("removal of %s cannot read the column order of %s", name, object)
			}
			var position int
			if err := json.Unmarshal(definition[0], &position); err != nil {
				return fmt.Errorf("removal of %s cannot read the column order of %s: %w", name, object, err)
			}
			removedColumns[fact.tables[0]] = append(removedColumns[fact.tables[0]], position)
		}
	}
	for object, current := range after {
		previous, present := before[object]
		if !present {
			return fmt.Errorf("removal of %s added %s", name, object)
		}
		if previous.kind == current.kind && previous.definition == current.definition {
			continue
		}
		if previous.kind == "column" && current.kind == "column" && len(previous.tables) > 0 &&
			supersedeColumnShift(previous.definition, current.definition, removedColumns[previous.tables[0]]) {
			continue
		}
		return fmt.Errorf("removal of %s changed the definition of %s", name, object)
	}
	if _, remains := after[name]; remains {
		return fmt.Errorf("removal of %s left its declared object present", name)
	}
	return nil
}

func supersedeColumnShift(before, after string, removed []int) bool {
	if len(removed) == 0 {
		return false
	}
	var previous, current []json.RawMessage
	if json.Unmarshal([]byte(before), &previous) != nil || json.Unmarshal([]byte(after), &current) != nil ||
		len(previous) == 0 || len(previous) != len(current) || !slices.EqualFunc(previous[1:], current[1:], func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }) {
		return false
	}
	var oldPosition, newPosition int
	if json.Unmarshal(previous[0], &oldPosition) != nil || json.Unmarshal(current[0], &newPosition) != nil {
		return false
	}
	shift := 0
	for _, position := range removed {
		if position < oldPosition {
			shift++
		}
	}
	return newPosition == oldPosition-shift
}

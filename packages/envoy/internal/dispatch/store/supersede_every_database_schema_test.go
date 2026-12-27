package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
)

type supersedeLeftoverOrigin struct {
	made, dropped bool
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
	catalogs := make([]dbcompare.Catalog, len(databases))
	for i, database := range databases {
		catalog, err := dbcompare.ReadCatalog(ctx, database.store.Pool)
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
			if err := dbcompare.ValidateRemoval(object); err != nil {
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

func supersedeSchemaAfterRemovals(t *testing.T, ctx context.Context, copies *supersedeCopies, database supersedeDatabase, pairs []supersedePairCase, histories []supersedeHistoryResult) (string, error) {
	t.Helper()
	result := &supersedeHistoryResult{history: database.history}
	copy, err := supersedeCopy(t, ctx, copies, database.store, result)
	if err != nil {
		return "", err
	}
	defer supersedeDiscard(t, copy)
	var items []dbcompare.Leftover
	bySuperseder := make(map[string]int, len(pairs))
	for i, pair := range pairs {
		bySuperseder[pair.next.Name] = i
		for _, object := range pair.entry.Objects {
			items = append(items, dbcompare.Leftover{Superseder: pair.next.Name, Object: object})
		}
	}
	if len(items) == 0 {
		return dbcompare.SchemaDump(ctx, copy.Pool.Config().ConnString())
	}
	conn, err := copy.Pool.Acquire(ctx)
	if err != nil {
		return "", err
	}
	err = dbcompare.RemoveLeftovers(ctx, conn.Conn(), items, func(item dbcompare.Leftover, object string) error {
		pair := pairs[bySuperseder[item.Superseder]]
		origin := supersedeBelongsToL(histories, pair.old.Version, object)
		if !origin.made && !origin.dropped {
			return fmt.Errorf("removal of %s also removed %s, which was not created or dropped by L %s", item.Object.Name, object, pair.old.Name)
		}
		return nil
	})
	conn.Release()
	if err != nil {
		return "", err
	}
	return dbcompare.SchemaDump(ctx, copy.Pool.Config().ConnString())
}

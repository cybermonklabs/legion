//go:build testhooks

package store

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// copyKeys updates the live parent and target keys of rows below one row of parent, and the rows
// below each row it changes, in q's transaction. The registry defines those relationships.
// Copied words retain the keys stored with them. row names each identifying column and its value as text.
// Where parent holds no such row, as for a repository that no project owns, the rows below take
// what they hold without it. The caller writes the parent's own key first.
//
// A trigger that copies a key at an insert must lock the parent's row for share, so that the insert
// commits before the parent's key changes, or reads the new key. Stored keys are kept current only
// for writers at read committed: a writer with a fixed snapshot can keep a key its parent has left.
func (l RowSecurityList) copyKeys(ctx context.Context, q Queryer, parent string, row map[string]string) error {
	if err := l.validateCopyKeys(parent, row); err != nil {
		return err
	}
	if tx, ok := q.(pgx.Tx); ok {
		return l.copyKeysInTx(ctx, tx, parent, row)
	}
	pool, ok := q.(*Pool)
	if !ok {
		return fmt.Errorf("copy keys: %T is neither a transaction nor a pool", q)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := l.copyKeysInTx(ctx, tx, parent, row); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func copyStaleKeys(ctx context.Context, tx pgx.Tx, statement string, identity []byte) (bool, error) {
	changed := false
	for {
		var stale int64
		if err := tx.QueryRow(ctx, statement, "(0,0)", "(4294967295,0)", identity).Scan(&stale); err != nil {
			return false, err
		}
		if stale == 0 {
			return changed, nil
		}
		changed = true
	}
}

func (l RowSecurityList) validateCopyKeys(parent string, row map[string]string) error {
	table, found := l[parent]
	if !found || !table.Keyed() || table.View || table.PartitionOf != "" || len(table.CustomKeyColumns) != 0 || !l.givesKeys(parent) {
		return fmt.Errorf("copy keys: %q is not a keyed parent table", parent)
	}
	if len(row) == 0 {
		return fmt.Errorf("copy keys: name the row of %s whose key moved", parent)
	}
	return nil
}

func (l RowSecurityList) givesKeys(parent string) bool {
	live := func(from RowSecurityParent) bool { return from.Table == parent && !from.Copy }
	for _, table := range l {
		if slices.ContainsFunc(table.edges(), live) {
			return true
		}
	}
	return false
}

func (l RowSecurityList) copyKeysInTx(ctx context.Context, tx pgx.Tx, parent string, row map[string]string) error {
	identity, err := json.Marshal(row)
	if err != nil {
		return fmt.Errorf("name the row of %s whose key moved: %w", parent, err)
	}
	matches := make([]string, 0, len(row))
	for _, column := range slices.Sorted(maps.Keys(row)) {
		name := pgx.Identifier{column}.Sanitize()
		matches = append(matches, `standing.`+name+` = (named.given).`+name)
	}
	rows := `select (coalesce(standing, named.given)).*
		from (select jsonb_populate_record(null::public.` + parent + `, $3::jsonb) as given) named
		left join public.` + parent + ` standing on ` + strings.Join(matches, " and ")

	var below func(parent, rows string, path []string) error
	below = func(parent, rows string, path []string) error {
		path = append(slices.Clone(path), parent)
		for _, child := range slices.Sorted(maps.Keys(l)) {
			table := l[child]
			seen := 0
			for _, passed := range path {
				if passed == child {
					seen++
				}
			}
			if !table.installed() || len(table.CustomKeyColumns) != 0 || seen > 1 {
				continue
			}
			for _, from := range table.edges() {
				if from.Table != parent || from.Copy || l[parent].TargetOnly && !from.Second {
					continue
				}
				on := from.On
				if from.Lookup != "" {
					on = from.Lookup + " and (" + on + ")"
				}
				children := `select t.ctid as row_place, t.* from (` + rows + `) p join public.` + child + ` t on ` + on
				keys, err := l.keysOfRow(child, true)
				if err != nil {
					return err
				}
				statement := l.keyStatementOf(child, children, keys, l.storesOtherKeys(child), "", "", "count(*) from stale")
				changed, err := copyStaleKeys(ctx, tx, statement, identity)
				if err != nil {
					return fmt.Errorf("copy the key of a row of %s to %s: %w", parent, child, err)
				}
				if changed {
					if err := below(child, children, path); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	return below(parent, rows, nil)
}

package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// KeyedTablesForTest lists the tables of RowSecurityClasses whose rows store protection keys. A partition's rows are
// its partitioned table's.
func KeyedTablesForTest() []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(RowSecurityClasses)), func(name string) bool {
		table := RowSecurityClasses[name]
		return !table.installed() || table.TargetOnly
	})
}

// MisKeyedRowsForTest describes the rows of tables that hold other keys than their sources give them, or no complete
// key: how many a table has, and at most five of them with the keys that their sources give.
func (s *Store) MisKeyedRowsForTest(ctx context.Context, tables ...string) ([]string, error) {
	return s.misKeyedRowsUnder(ctx, RowSecurityClasses, tables...)
}

func (s *Store) misKeyedRowsUnder(ctx context.Context, classes RowSecurityList, tables ...string) ([]string, error) {
	var found []string
	var batch pgx.Batch
	for _, table := range tables {
		metadata, err := RowSecurityMetadataFor(classes, table)
		if err != nil {
			return nil, err
		}
		if metadata.ExpectedKeys == "" || metadata.Complete == "" || len(metadata.Columns) == 0 {
			return nil, fmt.Errorf("the metadata of %s names no key, or no rule for one", table)
		}
		columns := make([]string, len(metadata.Columns))
		for index, column := range metadata.Columns {
			columns[index] = column.Name
		}
		relation := pgx.Identifier{"public", table}.Sanitize()
		batch.Queue(`select count(*) over (), (`+metadata.Complete+`) is true, (
				select jsonb_object_agg(held.key, held.value)::text from jsonb_each(to_jsonb(t)) held
				where held.key = any($1::text[]) or held.key in (
					select a.attname::text from pg_index i join pg_attribute a on a.attrelid = i.indrelid and a.attnum = any(i.indkey)
					where i.indrelid = '`+relation+`'::regclass and i.indisprimary)
			), coalesce((select to_jsonb(k)::text from (`+metadata.ExpectedKeys+`) k), 'no keys')
			from `+relation+` t where `+rowSecurityExpectedKeyDifferenceSQL(metadata)+` or (`+metadata.Complete+`) is not true limit 5`, columns).Query(func(rows pgx.Rows) error {
			var total int
			var complete bool
			var held, given string
			var shown []string
			if _, err := pgx.ForEachRow(rows, []any{&total, &complete, &held, &given}, func() error {
				shown = append(shown, fmt.Sprintf("%s (complete=%t), where its sources give %s", held, complete, given))
				return nil
			}); err != nil {
				return fmt.Errorf("check the keys of %s: %w", table, err)
			}
			if total != 0 {
				found = append(found, fmt.Sprintf("%s holds %d rows with other keys than their sources give them, or without a complete key: %s", table, total, strings.Join(shown, "; ")))
			}
			return nil
		})
	}
	if err := s.Pool.SendBatch(ctx, &batch).Close(); err != nil {
		return nil, err
	}
	return found, nil
}

func rowSecurityExpectedKeyDifferenceSQL(metadata RowSecurityMetadata) string {
	stored := make([]string, len(metadata.Columns))
	expected := make([]string, len(metadata.Columns))
	for index, column := range metadata.Columns {
		stored[index] = "t." + pgx.Identifier{column.Name}.Sanitize()
		expected[index] = "k." + pgx.Identifier{"key_" + column.Name}.Sanitize()
	}
	return "row(" + strings.Join(stored, ", ") + ") is distinct from (select row(" + strings.Join(expected, ", ") + ") from (" + metadata.ExpectedKeys + ") k)"
}

// WithoutInsertStepForTest is the statement that makes the inserts of a table pass no keys on, as a control.
func WithoutInsertStepForTest(table string) string {
	return `create or replace trigger zz_row_security_propagate after update on public.` + table + ` for each row
		execute function public.` + table + `_row_security_propagate()`
}

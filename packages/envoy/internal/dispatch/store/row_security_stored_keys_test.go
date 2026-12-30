package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// keyedTables lists the tables of RowSecurityClasses whose rows store protection keys. A partition's rows are
// its partitioned table's.
func keyedTables() []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(RowSecurityClasses)), func(name string) bool {
		table := RowSecurityClasses[name]
		return !table.installed() || table.TargetOnly
	})
}

// misKeyedRows describes the rows of tables that hold other keys than their sources give them, or no complete
// key: how many a table has, and at most five of them with the keys that their sources give.
func (s *Store) misKeyedRows(ctx context.Context, tables ...string) ([]string, error) {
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

const apartFromItemSQL = `
	with named (source, repo, number, head_sha, head_ref, read_via) as (
		select 'pull_request_heads', regexp_replace(lower(h.repo), '\.git$', ''), h.number, lower(h.head_sha), coalesce(h.head_ref, ''), regexp_replace(lower(coalesce(h.read_via, '')), '\.git$', '')
		from pull_request_heads h where h.head_sha <> ''
		union all
		select 'pull_request_former_heads', regexp_replace(lower(f.repo), '\.git$', ''), f.number, lower(f.head_sha), null, null from pull_request_former_heads f where f.head_sha <> ''
	), apart as (
		select format('the item of %s#%s holds no commit %s, which %s names', n.repo, n.number, n.head_sha, n.source) as said, n.repo, n.number from named n
		where n.repo <> '' and n.number > 0 and not exists (select from pull_request_item_heads i where i.repo = n.repo and i.number = n.number and i.head_sha = n.head_sha
			and i.head_ref = coalesce(n.head_ref, i.head_ref) and i.read_via = coalesce(n.read_via, i.read_via))
		union all
		select format('the item of %s#%s holds the claims %s, and its sources give %s', i.repo, i.number, held.claims, given.claims), i.repo, i.number from pull_request_items i
		cross join lateral pull_request_item_claims(i.repo, i.number) c
		cross join lateral (select concat_ws(' ', i.item_claim_issue_keys, i.item_claims_unread, i.item_own_claimed, i.item_words_unread) as claims) held
		cross join lateral (select concat_ws(' ', c.issue_keys, c.unread, c.own_claimed, c.words_unread) as claims) given
		where held.claims <> given.claims
	)
	select said from apart where not exists (select from pull_request_item_claim_marks m where m.repo = apart.repo and m.number = apart.number) order by said limit 5`

// itemsApartFromTheirSources describes at most five commits and claims that no item holds and that no mark owes it.
func (s *Store) itemsApartFromTheirSources(ctx context.Context) ([]string, error) {
	rows, err := s.Pool.Query(ctx, apartFromItemSQL)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

type copyOwedMark struct {
	columns      []string
	clear, write string
}

// copyOwedMarks are the columns that name the transaction which last owed an issue some work, by
// table. The server works for each issue that holds one, and clears only the one it read. So the
// copy holds those of its snapshot, once for each replica, and none that its own writes made. An
// id says nothing of who wrote it, since the snapshot's server and the copy's count their own.
var copyOwedMarks = map[string]copyOwedMark{
	"check_state_pull_scope_owed": {
		columns: []string{"generation"},
		clear:   `truncate check_state_pull_scope_owed`,
		write:   `insert into check_state_pull_scope_owed (issue_key, generation) select o.issue_key, o.generation from %s o`,
	},
	"check_state_serials": {
		columns: []string{"basis_owed", "parent_verification_owed"},
		clear: `update check_state_serials set basis_owed = null, parent_verification_owed = null
			where num_nonnulls(basis_owed, parent_verification_owed) > 0`,
		write: `update check_state_serials s set basis_owed = o.basis_owed, parent_verification_owed = o.parent_verification_owed
			from %s o where o.issue_key = s.issue_key`,
	},
}

func savedOwedMarks(table string) string { return copyOwedSchema + "." + quoteIdent(table) }

func saveOwedMarks(ctx context.Context, tx pgx.Tx) error {
	for _, table := range slices.Sorted(maps.Keys(copyOwedMarks)) {
		columns := copyOwedMarks[table].columns
		var held bool
		if err := tx.QueryRow(ctx, `select count(*) = cardinality($2::text[]) from information_schema.columns
			where table_schema = 'public' and table_name = $1 and column_name = any($2::text[])`, table, columns).Scan(&held); err != nil {
			return fmt.Errorf("look for the marks of %s: %w", table, err)
		}
		if !held {
			continue
		}
		if _, err := tx.Exec(ctx, `drop table if exists `+savedOwedMarks(table)); err != nil {
			return fmt.Errorf("save the marks of %s: %w", table, err)
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`create table %s as select issue_key, %s from public.%s where num_nonnulls(%s) > 0`,
			savedOwedMarks(table), quotedList(columns), quoteIdent(table), quotedList(columns))); err != nil {
			return fmt.Errorf("save the marks of %s: %w", table, err)
		}
	}
	return nil
}

func eachSavedOwedMark(ctx context.Context, tx pgx.Tx, do func(table string, mark copyOwedMark) error) error {
	for _, table := range slices.Sorted(maps.Keys(copyOwedMarks)) {
		var saved bool
		if err := tx.QueryRow(ctx, `select to_regclass($1) is not null`, savedOwedMarks(table)).Scan(&saved); err != nil {
			return fmt.Errorf("look for the saved marks of %s: %w", table, err)
		}
		if !saved {
			continue
		}
		if err := do(table, copyOwedMarks[table]); err != nil {
			return err
		}
	}
	return nil
}

func renameOwedMarks(ctx context.Context, tx pgx.Tx, keys []copyRename) error {
	held, images := make([]string, len(keys)), make([]string, len(keys))
	for i, key := range keys {
		held[i], images[i] = key.old, key.new
	}
	return eachSavedOwedMark(ctx, tx, func(table string, _ copyOwedMark) error {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`update %s m set issue_key = k.image || substr(m.issue_key, length(k.held) + 1)
			from unnest($1::text[], $2::text[]) k (held, image) where split_part(m.issue_key, '-', 1) = k.held`, savedOwedMarks(table)), held, images); err != nil {
			return fmt.Errorf("rename the issues of the saved marks of %s: %w", table, err)
		}
		return nil
	})
}

func restoreOwedMarks(ctx context.Context, tx pgx.Tx, multiple int) error {
	return eachSavedOwedMark(ctx, tx, func(table string, mark copyOwedMark) error {
		if _, err := tx.Exec(ctx, mark.clear); err != nil {
			return fmt.Errorf("clear the marks of %s that the copy's own writes made: %w", table, err)
		}
		owed := fmt.Sprintf(`(select case when r = 0 then m.issue_key else loadtest_copy.key(m.issue_key, r) end as issue_key, %s
			from %s m cross join generate_series(0, $1::integer - 1) r)`, "m."+strings.Join(mark.columns, ", m."), savedOwedMarks(table))
		if _, err := tx.Exec(ctx, fmt.Sprintf(mark.write, owed), multiple); err != nil {
			return fmt.Errorf("owe each replica the marks of %s that the snapshot held: %w", table, err)
		}
		return nil
	})
}

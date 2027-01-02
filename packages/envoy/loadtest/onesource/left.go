package onesource

import (
	"context"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"
)

const changedSoFar = `select relname::text, n_tup_ins, n_tup_upd, n_tup_del from pg_stat_user_tables where schemaname = 'public'`

// TableRows are the rows that were added, changed and deleted in a table.
type TableRows struct {
	Added   int64 `json:"added,omitempty"`
	Changed int64 `json:"changed,omitempty"`
	Deleted int64 `json:"deleted,omitempty"`
}

// ChangedSoFar counts for each table what has changed in it since the database began to count, and says
// whether a server of this program has run on the database already: before the first one, the program
// keeps the statistics of the start in the database itself.
func ChangedSoFar(ctx context.Context, db *pgx.Conn) (map[string]TableRows, bool, error) {
	all, err := rowsOf[struct {
		Table string
		TableRows
	}](ctx, db, changedSoFar)
	if err != nil {
		return nil, false, Fail("the rows that changed in each table", err)
	}
	tables := map[string]TableRows{}
	for _, one := range all {
		tables[one.Table] = one.TableRows
	}
	ran, err := keptNow(ctx, db, atTheStart)
	return tables, ran, err
}

func (r *run) onThisClone(ctx context.Context, n int, h *Half) error {
	if h.Tables != nil {
		return nil
	}
	tables, ran, err := r.rig.Tables(ctx)
	if err != nil {
		return notBegun{err}
	}
	h.Tables = tables
	if first := r.record[0]; n == 2 && ran {
		h.After = true
		r.log.Say("the first half ran on this clone too, so this half finds what that one left")
		if first != nil && first.Tables != nil {
			h.Left = map[string]TableRows{}
			for _, table := range slices.Sorted(maps.Keys(tables)) {
				now, then := tables[table], first.Tables[table]
				left := TableRows{now.Added - then.Added, now.Changed - then.Changed, now.Deleted - then.Deleted}
				if left == (TableRows{}) {
					continue
				}
				h.Left[table] = left
				r.log.Say("what the first half left in a table", Name("table", Word(table)), Count("added", left.Added), Count("changed", left.Changed), Count("deleted", left.Deleted))
			}
		}
	}
	return r.save(ctx)
}

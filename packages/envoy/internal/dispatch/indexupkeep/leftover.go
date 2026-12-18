package indexupkeep

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// dropLeftovers is the pass's leftover check, read from the catalog alone: for each table of the
// record on which no index build of this database runs (pg_stat_progress_create_index), it drops
// every invalid <index>_ccnew[N] and <index>_ccold[N] of one of the table's recorded indexes,
// whoever left it, with DROP INDEX CONCURRENTLY under the store's lock watch for index drops, on
// the process's maintenance connection, named dispatch-maintenance:leftover-drop and holding UPKP,
// and logs each drop. A build whose table this login cannot see (otherBuilds' 0) could be on any
// table, so while one runs it drops none. It dials only where a leftover is to be dropped. It
// answers false where the pass must end, as the process's maintenance slot is taken or another
// session holds UPKP, and otherwise the tables that still hold a leftover: one another build runs
// on, or might, or one whose drop failed and is tried again at the next pass.
func (u *Upkeep) dropLeftovers(ctx context.Context, indexes map[string]*indexRow, tables []string) (bool, map[string]bool, error) {
	leftovers, err := u.readLeftovers(ctx, indexes, tables)
	if err != nil || len(leftovers) == 0 {
		return err == nil, nil, err
	}
	built, err := u.otherBuilds(ctx)
	if err != nil {
		return false, nil, err
	}
	remaining := map[string]bool{}
	unknown := slices.Contains(built, 0)
	leftovers = slices.DeleteFunc(leftovers, func(l leftover) bool {
		building := unknown || slices.Contains(built, l.tableOID)
		if building {
			remaining[l.table] = true
		}
		return building
	})
	if len(leftovers) == 0 {
		return true, remaining, nil
	}
	b, ok, err := u.begin(ctx, store.MaintenanceLeftoverDropApplication, nil, nil)
	if err != nil || !ok {
		return false, nil, err
	}
	defer u.release()
	locking := u.store.IndexBuildLocking()
	// UPKP keeps every other maintenance statement off while the drops run.
	locking.GiveWay = nil
	for _, l := range leftovers {
		if b.conn.IsClosed() {
			remaining[l.table] = true
			continue
		}
		err := locking.ExecIndexDrop(ctx, b.conn, pgmigrate.IndexDrop{Name: "leftover " + l.qualified(), Schema: l.schema, Index: l.name}, nil)
		outcome := "done"
		fields := []any{"table", l.table, "index", l.index, "leftover", l.qualified()}
		if err != nil {
			pgmigrate.DiagnoseLockTimeout(ctx, err)
			outcome = "error"
			remaining[l.table] = true
		}
		fields = append(fields, "outcome", outcome)
		if err != nil {
			fields = append(fields, "error", err.Error())
		}
		u.log().Info(LineLeftoverDropped, fields...)
	}
	u.hangUp(b.conn, !b.conn.IsClosed())
	return true, remaining, nil
}

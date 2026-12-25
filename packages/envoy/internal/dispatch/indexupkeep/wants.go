package indexupkeep

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// wantCut is the decision, made again at each pass, that the head cycle, the cycle due longest that
// still has a rebuild, takes the turn over a want. It applies while either holds: the cycle has been
// due for half the cycle deadline (half_deadline); or the room cut leaves no room, because a
// statement of the cycle's remainder, each of its graphs not yet rebuilt and its cleanup, or the
// want's own rebuild has no recorded duration (unrecorded), or the want's rebuild at its recorded
// duration would leave the cycle less time than its remainder before its deadline (deadline_room).
// Only the head cycle is judged: another due cycle waits behind it whatever the want does. A want
// of the head cycle's own table whose rebuild is of a graph the cycle has not yet rebuilt is no
// cut, since that rebuild is a step of the cycle (rebaselineIndex).
type wantCut struct {
	applies          bool
	reason           string
	remaining, taken time.Duration
	room             time.Duration
	// unrecorded names the first statement with no recorded duration, "" where each has one.
	unrecorded string
}

func (u *Upkeep) wantCut(now time.Time, catalog map[string]*catalogTable, tables map[string]*tableRow, indexes map[string]*indexRow, cycle, want candidate) wantCut {
	if cycle.table == "" || want.step.Statement == "" {
		return wantCut{}
	}
	row := tables[cycle.table]
	if want.table == cycle.table && !slices.Contains(row.rebuilt, want.step.Target) {
		return wantCut{}
	}
	deadline := u.config.CycleDeadline
	cut := wantCut{room: cycle.dueAt.Add(deadline).Sub(now)}
	var seconds []*float64
	note := func(s *float64, statement string) {
		if s == nil && cut.unrecorded == "" {
			cut.unrecorded = statement
		}
	}
	for _, graph := range catalog[cycle.table].graphs {
		if slices.Contains(row.rebuilt, graph.qualified()) {
			continue
		}
		var s *float64
		if index, ok := indexes[graph.qualified()]; ok {
			s = index.rebuildSeconds
		}
		note(s, string(StatementRebuild)+" "+graph.qualified())
		seconds = append(seconds, s)
	}
	note(row.cleanupSeconds, string(StatementCleanup)+" "+cycle.table)
	seconds = append(seconds, row.cleanupSeconds)
	var wanted *float64
	if index, ok := indexes[want.step.Target]; ok {
		wanted = index.rebuildSeconds
	}
	note(wanted, string(StatementRebuild)+" "+want.step.Target)
	cut.remaining, _ = Remainder(seconds...)
	cut.taken, _ = Remainder(wanted)
	switch {
	case CycleTakesEveryTurn(cycle.dueAt, now, deadline):
		cut.applies, cut.reason = true, "half_deadline"
	case cut.unrecorded != "":
		cut.applies, cut.reason = true, "unrecorded"
	case !WantLeavesRoom(cycle.dueAt, now, deadline, cut.remaining, cut.taken):
		cut.applies, cut.reason = true, "deadline_room"
	}
	return cut
}

// holdWant logs, once for each want, that want waited behind cycle at a pass where the cut applied,
// with the cut's reason and readings. The cut is judged again at each pass, so the want can start at
// a later pass where it no longer applies.
func (u *Upkeep) holdWant(ctx context.Context, want, cycle candidate, cut wantCut) error {
	tag, err := u.store.Pool.Exec(ctx, `update public.index_upkeep_wants set held_at = now()
		where table_name = $1 and wanted_xid = $2::text::xid8 and held_at is null`, want.table, xidText(want.step.WantedXID))
	if err != nil {
		return fmt.Errorf("record the hold of the want of %s: %w", want.table, err)
	}
	if tag.RowsAffected() > 0 {
		fields := []any{"table", want.table, "wanted_xid", want.step.WantedXID, "cycle", cycle.table,
			"cycle_due_at", cycle.dueAt.UTC().Format(time.RFC3339Nano), "cut", cut.reason, "half_deadline", u.config.CycleDeadline / 2,
			"room", cut.room}
		if cut.unrecorded != "" {
			fields = append(fields, "unrecorded", cut.unrecorded)
		} else {
			fields = append(fields, "remaining", cut.remaining, "want_took", cut.taken)
		}
		u.log().Info(LineWantHeld, fields...)
	}
	return nil
}

// wantedStep is the rebuild a want calls for (store.WantIndexUpkeep). First it serves the wants it
// can: for each named table with a pending want, it deletes the wants whose transaction ID is below
// the table's clean horizon (CleanHorizon), every want of a table with no graph, and logs them
// served. Then, of the tables whose oldest remaining want's transaction ID is below this pass's
// snapshot xmin, it takes the one wanted first, by that ID, and its next rebuild (WantedRebuild). A
// want whose transaction ID is at or above that xmin gives its table no priority: a transaction at
// least as old is still open, so a rebuild started now would read a horizon at or below the want's
// ID and serve nothing, and each pass would start it again. It answers no table where no want calls
// for a rebuild now.
func (u *Upkeep) wantedStep(ctx context.Context, catalog map[string]*catalogTable, indexes map[string]*indexRow) (string, CycleStep, error) {
	wants, err := u.readWants(ctx)
	if err != nil || len(wants) == 0 {
		return "", CycleStep{}, err
	}
	var xminText string
	if err := u.store.Pool.QueryRow(ctx, `select pg_snapshot_xmin(pg_current_snapshot())::text`).Scan(&xminText); err != nil {
		return "", CycleStep{}, fmt.Errorf("read the pass's snapshot xmin: %w", err)
	}
	xmin, err := strconv.ParseUint(xminText, 10, 64)
	if err != nil {
		return "", CycleStep{}, fmt.Errorf("read the pass's snapshot xmin %q: %w", xminText, err)
	}
	pending := make([]pendingWant, 0, len(wants))
	for _, w := range wants {
		pending = append(pending, w)
	}
	slices.SortFunc(pending, func(a, b pendingWant) int { return cmp.Or(cmp.Compare(a.xid, b.xid), cmp.Compare(a.table, b.table)) })
	var chosen string
	var step CycleStep
	for _, w := range pending {
		t, ok := catalog[w.table]
		if !ok || !u.named(t.schema, t.name) {
			continue
		}
		graphs := make([]WantedIndex, len(t.graphs))
		for i, graph := range t.graphs {
			graphs[i] = WantedIndex{Name: graph.qualified(), Size: graph.size}
			if index, ok := indexes[graph.qualified()]; ok && index.oid == graph.oid && index.filenode != nil && *index.filenode == graph.filenode {
				graphs[i].Horizon = index.horizon
			}
		}
		horizon, clean := CleanHorizon(graphs)
		if clean || len(graphs) == 0 {
			oldest, err := u.serveWants(ctx, w, horizon, clean)
			if err != nil {
				return "", CycleStep{}, err
			}
			if oldest == 0 {
				continue
			}
			w.xid = oldest
		}
		if chosen != "" || w.xid >= xmin {
			continue
		}
		if next := WantedRebuild(w.xid, graphs); next != "" {
			chosen, step = w.table, CycleStep{Statement: StatementRebuild, Target: next, WantedXID: w.xid}
		}
	}
	return chosen, step, nil
}

// serveWants deletes w's table's wants that its clean horizon serves, those below it, or every want
// of a table with no graph (clean false), logs them served, and answers the transaction ID of the
// table's oldest want that remains, 0 where none does.
func (u *Upkeep) serveWants(ctx context.Context, w pendingWant, horizon uint64, clean bool) (uint64, error) {
	var tag pgconn.CommandTag
	var err error
	if clean {
		tag, err = u.store.Pool.Exec(ctx, `delete from public.index_upkeep_wants where table_name = $1 and wanted_xid < $2::text::xid8`,
			w.table, xidText(horizon))
	} else {
		tag, err = u.store.Pool.Exec(ctx, `delete from public.index_upkeep_wants where table_name = $1`, w.table)
	}
	if err != nil {
		return 0, fmt.Errorf("delete the served wants of %s: %w", w.table, err)
	}
	if tag.RowsAffected() > 0 {
		u.log().Info(LineWantServed, "table", w.table, "wanted_xid", w.xid, "wanted_at", w.at.UTC().Format(time.RFC3339Nano),
			"wants", tag.RowsAffected(), "horizon", horizonField(horizon))
	}
	var oldest *string
	if err := u.store.Pool.QueryRow(ctx, `select (select wanted_xid::text from public.index_upkeep_wants where table_name = $1
		order by wanted_xid limit 1)`, w.table).Scan(&oldest); err != nil {
		return 0, fmt.Errorf("read the oldest want of %s: %w", w.table, err)
	}
	xid, err := parseXID(oldest)
	if err != nil || xid == nil {
		return 0, err
	}
	return *xid, nil
}

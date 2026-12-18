package store

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

// HistoryEntities are the entities whose reads at a cut take their typed history,
// public.<entity>_history, once that history's background fill is done, in the order of their
// progress-row migrations, which is the order the fills run in. Until an entity's fill is done its
// reads keep the payload derivation of the release before, so a read at a cut is right before,
// during and after the fill (README.md, typed history).
var HistoryEntities = [...]string{
	"issues", "issue_links", "issue_external_links", "issue_components", "projects", "asks",
	"ask_followers", "comments", "messages", "comment_deliveries", "message_deliveries", "artifacts",
}

// HistoryDone is a set of history fills recorded done: bit i is the fill of HistoryEntities[i].
type HistoryDone uint32

// AllHistoriesDone is the set that holds every history fill.
const AllHistoriesDone HistoryDone = 1<<len(HistoryEntities) - 1

// HistoryIndex answers the place of entity in HistoryEntities, or -1 for an entity that has no
// history fill.
func HistoryIndex(entity string) int {
	for index, name := range HistoryEntities {
		if name == entity {
			return index
		}
	}
	return -1
}

// Of answers whether d holds the fill of entity. An entity with no history fill is in no set.
func (d HistoryDone) Of(entity string) bool {
	index := HistoryIndex(entity)
	return index >= 0 && d&(1<<index) != 0
}

// HistoryGate is the set of history fills one process has read done. A fill recorded done never
// becomes owed again, so the gate only grows: a process that read a fill done keeps reading its
// history, and the process that records a fill done adds it at once (MarkDone).
type HistoryGate struct {
	done atomic.Uint32
}

// NewHistoryGate is a gate that holds no fill: every entity reads its payload derivation until
// a read of the progress rows (RunHistoryGate) or the process's own fill adds it.
func NewHistoryGate() *HistoryGate {
	return &HistoryGate{}
}

// Done is the set of fills the gate holds now. It takes no lock and reads no row.
func (g *HistoryGate) Done() HistoryDone {
	return HistoryDone(g.done.Load())
}

// MarkDone adds the fills of d to the gate.
func (g *HistoryGate) MarkDone(d HistoryDone) {
	g.done.Or(uint32(d))
}

// historyGateReread is how often RunHistoryGate reads the progress rows again while a fill is
// owed, so a process reads a fill that another process finished within this time of its finish.
const historyGateReread = 30 * time.Second

// ReadHistoryDone reads the progress row of each history fill, public.<entity>_history_fill, and
// answers the set of those that record done. A progress table or row that is not there reads
// owed, as a CursorFill's absent row does.
func (s *Store) ReadHistoryDone(ctx context.Context) (HistoryDone, error) {
	tables := make([]string, len(HistoryEntities))
	for index, entity := range HistoryEntities {
		tables[index] = "public." + entity + "_history_fill"
	}
	rows, err := s.Pool.Query(ctx, `
		select t.ordinality - 1 from unnest($1::text[]) with ordinality t(name, ordinality)
		where to_regclass(t.name) is not null`, tables)
	if err != nil {
		return 0, fmt.Errorf("read which history fill progress tables exist: %w", err)
	}
	var present []int
	for rows.Next() {
		var index int
		if err := rows.Scan(&index); err != nil {
			rows.Close()
			return 0, fmt.Errorf("read which history fill progress tables exist: %w", err)
		}
		present = append(present, index)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("read which history fill progress tables exist: %w", err)
	}
	if len(present) == 0 {
		return 0, nil
	}
	arms := make([]string, len(present))
	for place, index := range present {
		arms[place] = fmt.Sprintf("select %d where exists (select 1 from %s where done)", index, tables[index])
	}
	rows, err = s.Pool.Query(ctx, strings.Join(arms, " union all "))
	if err != nil {
		return 0, fmt.Errorf("read which history fills are done: %w", err)
	}
	defer rows.Close()
	var done HistoryDone
	for rows.Next() {
		var index int
		if err := rows.Scan(&index); err != nil {
			return 0, fmt.Errorf("read which history fills are done: %w", err)
		}
		done |= 1 << index
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("read which history fills are done: %w", err)
	}
	return done, nil
}

// RunHistoryGate reads the history fills' progress rows into gate when the process starts, and
// again every historyGateReread until the gate holds every fill or ctx ends. A failed read is
// logged and read again at the next tick: until then the gate keeps what it held, and an entity
// it does not hold reads its payload derivation, which answers right before, during and after
// its fill.
func RunHistoryGate(ctx context.Context, s *Store, gate *HistoryGate) {
	runHistoryGate(ctx, s, gate, clock.Real())
}

// RunHistoryGateOnClockForTest is RunHistoryGate whose wait between two reads runs on c, so a
// test moves it one re-read at a time (clocktest.Fake). No server calls it.
func RunHistoryGateOnClockForTest(ctx context.Context, s *Store, gate *HistoryGate, c clock.Clock) {
	runHistoryGate(ctx, s, gate, c)
}

func runHistoryGate(ctx context.Context, s *Store, gate *HistoryGate, c clock.Clock) {
	for {
		if done, err := s.ReadHistoryDone(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Warn("dispatch: read the history fills' progress rows", "err", err)
		} else {
			gate.MarkDone(done)
		}
		if gate.Done() == AllHistoriesDone {
			return
		}
		if c.Sleep(ctx, historyGateReread) != nil {
			return
		}
	}
}

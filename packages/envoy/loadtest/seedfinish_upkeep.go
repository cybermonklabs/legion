package main

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/bootwork"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const seedFinishUpkeep = "search_upkeep"

// upkeepCountLine begins the log line that holds the record of the wait; cluster/scratch.sh reads
// the record of the copy's wait into prepare.json by it.
const upkeepCountLine = "search_upkeep count: "

// upkeepUnendedStarts is how many starts of the first count may go without an end before the wait
// stops: the server starts a cut count again for as long as it runs, each time from its beginning.
const upkeepUnendedStarts = 2

// sqlUpkeepCounting names the transaction of a running first count. Before the activation ends that
// transaction alone writes search_upkeep_issues, from its first statement to its commit.
const sqlUpkeepCounting = `select coalesce(min(virtualtransaction), '') from pg_catalog.pg_locks
	where relation = to_regclass('public.search_upkeep_issues') and mode = 'RowExclusiveLock' and granted
		and database = (select oid from pg_catalog.pg_database where datname = current_database())`

const sqlUpkeepActivated = `select max(activated_at) from public.search_upkeep_state where marking and activated_at is not null`

// upkeepCount is what the wait for the search upkeep's first count saw.
type upkeepCount struct {
	FirstRead         time.Time `json:"first_read"`
	ActiveAtFirstRead bool      `json:"active_at_first_read"`
	// Starts are the times of the reads that first saw a count run.
	Starts []time.Time `json:"starts"`
	// CountsStarted counts the starts that the wait knows of: one between two reads is known by its
	// end alone, and one that ended before the first read is not known.
	CountsStarted int        `json:"counts_started"`
	ActivatedAt   *time.Time `json:"activated_at"`

	running string
	unended int
}

func (c *upkeepCount) read(ctx context.Context, db pgSession, now func() time.Time) (int64, error) {
	var running string
	if err := db.QueryRow(ctx, sqlUpkeepCounting).Scan(&running); err != nil {
		return 0, fmt.Errorf("%s: read the running count: %w", seedFinishUpkeep, err)
	}
	// This read comes second, so that a count which is gone from the first read has its end in it.
	if err := db.QueryRow(ctx, sqlUpkeepActivated).Scan(&c.ActivatedAt); err != nil {
		return 0, fmt.Errorf("%s: read the activation: %w", seedFinishUpkeep, err)
	}
	at, first := now().UTC(), c.FirstRead.IsZero()
	if first {
		c.FirstRead, c.ActiveAtFirstRead = at, c.ActivatedAt != nil
	}
	if c.ActivatedAt != nil {
		if !first && c.running == "" {
			c.CountsStarted++
		}
		return 0, nil
	}
	if running == c.running {
		return 1, nil
	}
	if c.running != "" {
		c.unended++
	}
	c.running = running
	if running != "" {
		c.Starts, c.CountsStarted = append(c.Starts, at), c.CountsStarted+1
	}
	if c.unended == upkeepUnendedStarts {
		return 0, fmt.Errorf("%s: the first count started %d times and none of them ended, the first seen at %s: one statement of it may run 30 minutes, "+
			"a statement cut there starts the count again, and Dispatch's log names the cause (dispatch upkeep: work did not commit)",
			seedFinishUpkeep, c.unended, c.Starts[0].Format(time.RFC3339))
	}
	return 1, nil
}

func (f seedFinisher) waitUpkeep(ctx context.Context, db pgSession) error {
	work, ok := bootWorkNamed(seedFinishUpkeep)
	if !ok {
		return fmt.Errorf("no Work of the boot work has the name %s", seedFinishUpkeep)
	}
	present, err := work.Present(ctx, db)
	if err != nil {
		return err
	}
	if !present {
		f.lg.Printf("no %s (a build older than its migration): no first count to wait for", work.Name)
		return nil
	}
	f.lg.Printf("waiting for a server with the job search upkeep to end Dispatch's %s: %s", work.Name, work.What)
	count := upkeepCount{Starts: []time.Time{}}
	err = f.waitOwed(ctx, func(ctx context.Context) (int64, error) { return count.read(ctx, db, f.now) }, func(n int64) string {
		return fmt.Sprintf("Dispatch still owes %s, %s; the wait saw the count start %d times", bootwork.Debt{Name: work.Name, Count: n}, work.What, count.CountsStarted)
	})
	record, recordErr := json.Marshal(count)
	if recordErr != nil {
		return recordErr
	}
	f.lg.Print(upkeepCountLine + string(record))
	return err
}

// requireUpkeepCounted refuses a database on which the first count of the search upkeep has not
// ended: a server started on it counts every window and issue once, and embeds nothing before the end.
func requireUpkeepCounted(ctx context.Context, q store.Queryer) error {
	work, ok := bootWorkNamed(seedFinishUpkeep)
	if !ok {
		return fmt.Errorf("no Work of the boot work has the name %s", seedFinishUpkeep)
	}
	n, err := work.Owed(ctx, q)
	if err != nil {
		return err
	}
	if n != 0 {
		return fmt.Errorf("the database owes %s: the first count of the search upkeep has not ended on it (public.search_upkeep_state), "+
			"so a run on it would hold that count; make the copy again and let loadgen seed-finish end before it is saved", work.Name)
	}
	return nil
}

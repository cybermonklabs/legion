//go:build unix

package wirerecord

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// CursorStatistics retains the raw PostgreSQL counters and reset provenance. Available distinguishes
// an observed absent relation from a missing observation. OtherBackends must be zero at the final
// observation: a backend flushes its statistics before it exits, not when its client disconnects.
type CursorStatistics struct {
	Available     bool       `json:"available"`
	TrackCounts   bool       `json:"track_counts"`
	OtherBackends int        `json:"other_backends"`
	Exists        bool       `json:"exists"`
	Relation      uint32     `json:"relation_oid"`
	SeqScan       int64      `json:"seq_scan"`
	IdxScan       int64      `json:"idx_scan"`
	Inserted      int64      `json:"n_tup_ins"`
	Updated       int64      `json:"n_tup_upd"`
	Deleted       int64      `json:"n_tup_del"`
	StatsReset    *time.Time `json:"stats_reset"`
}

// CursorCreation is measured in the same Job by running Commit's migration statements on a fresh
// database. Its one creation scan is PostgreSQL's primary-key index build, not an outbox pass.
// RunID binds the measurement to this invocation, and Migration retains the exact compared text.
type CursorCreation struct {
	RunID     string           `json:"run_id"`
	Commit    string           `json:"commit"`
	Migration string           `json:"migration"`
	Before    CursorStatistics `json:"before"`
	After     CursorStatistics `json:"after"`
}

// CursorObservation brackets one Dispatch process window. CreationApplied is nonzero only when
// this window starts without the table and its own commit creates it. Existing-table restarts do
// not get the creation contribution again.
type CursorObservation struct {
	RunID           string           `json:"run_id"`
	Commit          string           `json:"commit"`
	Before          CursorStatistics `json:"before"`
	After           CursorStatistics `json:"after"`
	Creation        *CursorCreation  `json:"creation"`
	CreationApplied int64            `json:"creation_applied"`
}

// ReadCursorStatistics reads only catalog/statistics views, never the cursor table. A new connection
// avoids a cached statistics snapshot and closes before the store is copied as a database template.
func ReadCursorStatistics(ctx context.Context, databaseURL string) (CursorStatistics, error) {
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return CursorStatistics{}, fmt.Errorf("connect to read cursor statistics: %w", err)
	}
	defer conn.Close(ctx)
	var statistics CursorStatistics
	err = conn.QueryRow(ctx, `
		select current_setting('track_counts')::boolean,
		       (select count(*) from pg_stat_activity where datname = current_database()
		        and pid <> pg_backend_pid() and backend_type = 'client backend'),
		       to_regclass('public.outbox_kept_expiry_cursor') is not null,
		       coalesce(t.relid, 0::oid), coalesce(t.seq_scan, 0), coalesce(t.idx_scan, 0),
		       coalesce(t.n_tup_ins, 0), coalesce(t.n_tup_upd, 0), coalesce(t.n_tup_del, 0),
		       d.stats_reset
		from pg_stat_database d
		left join pg_stat_user_tables t on t.relid = to_regclass('public.outbox_kept_expiry_cursor')
		where d.datname = current_database()
	`).Scan(&statistics.TrackCounts, &statistics.OtherBackends, &statistics.Exists, &statistics.Relation,
		&statistics.SeqScan, &statistics.IdxScan, &statistics.Inserted, &statistics.Updated, &statistics.Deleted, &statistics.StatsReset)
	if err != nil {
		return CursorStatistics{}, fmt.Errorf("read cursor statistics: %w", err)
	}
	statistics.Available = true
	return statistics, nil
}

func cursorDelta(before, after CursorStatistics) (int64, error) {
	switch {
	case !before.Available || !after.Available || !before.TrackCounts || !after.TrackCounts:
		return 0, errors.New("cursor statistics are unavailable")
	case before.OtherBackends != 0 || after.OtherBackends != 0:
		return 0, errors.New("cursor statistics were read before all other database backends exited")
	case !after.Exists:
		return 0, errors.New("the cursor table did not exist at the end of the window")
	case before.Exists && before.Relation != after.Relation:
		return 0, errors.New("the cursor relation was replaced")
	case !sameReset(before.StatsReset, after.StatsReset):
		return 0, errors.New("the database statistics reset timestamp changed")
	case after.SeqScan < before.SeqScan || after.IdxScan < before.IdxScan || after.Inserted < before.Inserted || after.Updated < before.Updated || after.Deleted < before.Deleted:
		return 0, errors.New("a cursor statistics counter decreased")
	case after.Inserted != before.Inserted || after.Updated != before.Updated || after.Deleted != before.Deleted:
		return 0, fmt.Errorf("the cursor table was written: %d inserted, %d updated, %d deleted", after.Inserted-before.Inserted, after.Updated-before.Updated, after.Deleted-before.Deleted)
	}
	return after.SeqScan - before.SeqScan + after.IdxScan - before.IdxScan, nil
}

// Contribution refuses an unmeasured or different creation behavior rather than assuming one scan.
func (c CursorCreation) Contribution(runID, commit string) (int64, error) {
	if runID == "" || c.RunID != runID || len(commit) != 40 || c.Commit != commit || c.Migration == "" {
		return 0, errors.New("the creation contribution is not from this Job's proof of this commit")
	}
	if c.Before.Exists {
		return 0, errors.New("the creation proof did not start on a fresh database")
	}
	scans, err := cursorDelta(c.Before, c.After)
	if err != nil {
		return 0, fmt.Errorf("creation proof: %w", err)
	}
	if scans != 1 {
		return 0, fmt.Errorf("creation proof measured %d scans, not exactly one", scans)
	}
	return scans, nil
}

// Scans subtracts only this Job's measured creation contribution, where this window creates the
// table. It retains all raw counters; a reset that erases scans also fails the caller's read-count
// equality even if PostgreSQL's database reset timestamp did not move for a per-table reset.
func (o CursorObservation) Scans() (int64, error) {
	if o.Creation == nil {
		return 0, errors.New("the window has no same-Job creation proof")
	}
	contribution, err := o.Creation.Contribution(o.RunID, o.Commit)
	if err != nil {
		return 0, err
	}
	if o.Before.Exists {
		contribution = 0
	}
	if o.CreationApplied != contribution {
		return 0, fmt.Errorf("creation contribution applied %d, want %d for this window", o.CreationApplied, contribution)
	}
	scans, err := cursorDelta(o.Before, o.After)
	if err != nil {
		return 0, err
	}
	if scans < contribution {
		return 0, errors.New("the final scan count is below the measured creation contribution; statistics were reset")
	}
	return scans - contribution, nil
}

func sameReset(a, b *time.Time) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Equal(*b)
}

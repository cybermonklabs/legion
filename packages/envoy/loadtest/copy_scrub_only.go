package main

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// copyScrubOnlyPrivacy says what a database holds after its scrub, whose last step masks the sessions'
// words (maskSessions).
const copyScrubOnlyPrivacy = "once its scrub has ended, its rows hold the titles and places of production's sessions and the names of session groups and tokens " +
	"only where somebody wrote one into a text of their own. " +
	"The disk still holds old row versions, index pages and log from before the scrub, which a superuser can read after the multiply too. " +
	"So keep the disk and each copy of it as closed as the dump of the source. A dump of the scrubbed database carries none of them"

// copyServerDatabases are the databases that a server has from its start.
var copyServerDatabases = []string{"postgres", "template0", "template1", "cloudsqladmin"}

// refuseDatabasesBeside ends a finished scrub with an error while its server holds a database beside own.
// Whoever copies the disk copies that one too, and the ranking copy is the source from before the scrub.
func refuseDatabasesBeside(ctx context.Context, probe copyTargetProbe, own string) error {
	held, err := probe.listDatabases(ctx)
	if err != nil {
		return err
	}
	held = slices.DeleteFunc(held, func(name string) bool { return name == own || slices.Contains(copyServerDatabases, name) })
	if len(held) == 0 {
		return nil
	}
	return fmt.Errorf("the scrub is done, and the disk still holds %s unscrubbed: drop them before the disk is copied, then run this again", strings.Join(held, ", "))
}

const copyRuleNoMultiple = "not chosen yet (-scrub-only); " + copyScrubOnlyPrivacy

func scrubOnlyCopyID(recoveryPoint time.Time) string {
	return "copy-" + recoveryPoint.UTC().Format("20060102T150405Z")
}

// defaultCopyID names a copy whose run gave no id. The id of a copy that ended after its scrub holds no
// multiple, so the run that chooses one finds the copy by its snapshot.
func (p copyProgress) defaultCopyID(ctx context.Context, snapshot time.Time, opts copyOptions) (string, error) {
	scrubbed := scrubOnlyCopyID(snapshot)
	if opts.ScrubOnly {
		return scrubbed, nil
	}
	held, err := heldCensuses(ctx, p.pool)
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(held, func(rec copyRecord) bool { return rec.CopyID == scrubbed }) {
		return scrubbed, nil
	}
	return copyIDFor(snapshot, opts.Multiple), nil
}

// sourceTaken says that a copy of this database began on a source with these times. Its age was judged
// then, and does not grow while the copy waits for its multiple.
func sourceTaken(ctx context.Context, pool *store.Pool, src copySource) (bool, error) {
	held, err := heldCensuses(ctx, pool)
	return slices.ContainsFunc(held, func(rec copyRecord) bool {
		return rec.Source.SnapshotTime.Equal(src.SnapshotTime) && rec.Source.BuildStartedAt.Equal(src.BuildStartedAt)
	}), err
}

func heldCensuses(ctx context.Context, pool *store.Pool) ([]copyRecord, error) {
	var held bool
	if err := pool.QueryRow(ctx, `select to_regclass('public.loadtest_copy_progress') is not null`).Scan(&held); err != nil || !held {
		return nil, err
	}
	rows, err := pool.Query(ctx, `select record from public.loadtest_copy_progress where step = $1 and record is not null`, copyStepCensus)
	if err != nil {
		return nil, fmt.Errorf("read the censuses that the database holds: %w", err)
	}
	censuses, err := pgx.CollectRows(rows, pgx.RowTo[copyRecord])
	if err != nil {
		return nil, fmt.Errorf("read the censuses that the database holds: %w", err)
	}
	return censuses, nil
}

// copyStart is the present as a copy records its start: whole seconds after the recovery point, so that
// a moved time keeps its fraction of a second.
func copyStart(recoveryPoint time.Time) time.Time {
	return recoveryPoint.Add(time.Duration(math.Floor(time.Since(recoveryPoint).Seconds())) * time.Second)
}

func (rec *copyRecord) requireMultiple(opts copyOptions) error {
	switch {
	case opts.ScrubOnly && rec.Multiple > 0:
		return fmt.Errorf("copy %q has the multiple %d, so it cannot end after its scrub: run it again without -scrub-only", rec.CopyID, rec.Multiple)
	case !opts.ScrubOnly && rec.Multiple == 0 && opts.Multiple < 1 && opts.Baselines == (copyBaselines{}):
		return fmt.Errorf("copy %q ended after its scrub and has no multiple, and this run gives none: go on with it with -multiple N, 1 or more, or with the three -baseline- flags", rec.CopyID)
	case rec.Multiple > 0 && opts.Multiple > 0 && opts.Multiple != rec.Multiple:
		return fmt.Errorf("copy %q has the multiple %d and this run gives -multiple %d: a copy takes its multiple once, so go on with -multiple %d, or copy a database that holds no multiple",
			rec.CopyID, rec.Multiple, opts.Multiple, rec.Multiple)
	}
	return nil
}

func (rec *copyRecord) chooseMultiple(opts copyOptions) error {
	if opts.ScrubOnly {
		rec.MultipleRule.Rule = copyRuleNoMultiple
		return nil
	}
	rec.MultipleRule.Rule, rec.MultipleRule.Floors, rec.Multiple = copyRuleGivenMultiple, copyFloors(opts.Baselines), opts.Multiple
	if rec.Multiple <= 0 {
		var err error
		if rec.Multiple, err = chooseCopyMultiple(rec.MultipleRule.Floors, rec.MultipleRule.SourceCounts); err != nil {
			return fmt.Errorf("choose the multiple: %w", err)
		}
		rec.MultipleRule.Rule = copyRuleSmallestMultiple
	}
	if opts.MaxMultiple > 0 && rec.Multiple > opts.MaxMultiple {
		return fmt.Errorf("the copy needs multiple %d (%s), above the %d the database's disk was sized for (-max-multiple): give the Postgres pod a claim for multiple %d",
			rec.Multiple, rec.MultipleRule.Rule, opts.MaxMultiple, rec.Multiple)
	}
	return nil
}

// multiplyScrubbed gives a copy that ended after its scrub this run's multiple, instance and start. The
// shift is counted from the new start alone, so the copy is as fresh as one made in a single run.
func (rec *copyRecord) multiplyScrubbed(opts copyOptions, target copyTargetInfo) error {
	if err := rec.chooseMultiple(opts); err != nil {
		return err
	}
	scrubbed := rec.StartedAt
	rec.ScrubStartedAt = &scrubbed
	rec.StartedAt = copyStart(rec.Clone.RecoveryPoint)
	rec.TimeShiftSeconds = rec.StartedAt.Sub(rec.Clone.RecoveryPoint).Seconds()
	rec.Clone.Instance, rec.Clone.Tier, rec.Clone.PostgresVersion = target.Instance, target.Tier, target.PostgresVersion
	return nil
}

// ownTimeSQL is a time of a rule with OwnTimes: $2 is the recovery point, and a later time is of a write
// on the copy. Where the copy was scrubbed in an earlier run, such a time from before this run's start,
// $3, moves by the $4 seconds between the two starts and keeps its age, up to $3 itself: a write hours
// into the scrub would otherwise lie in the future of a multiply that takes less.
func (rec *copyRecord) ownTimeSQL(col, shifted string) string {
	own := col
	if rec.ScrubStartedAt != nil {
		own = "case when " + col + " < $3 then least(" + col + " + make_interval(secs => $4), $3) else " + col + " end"
	}
	return "case when " + col + " > $2 then " + own + " else " + shifted + " end"
}

func (rec *copyRecord) ownTimeArgs() []any {
	args := []any{rec.Clone.RecoveryPoint}
	if rec.ScrubStartedAt != nil {
		args = append(args, rec.StartedAt, rec.StartedAt.Sub(*rec.ScrubStartedAt).Seconds())
	}
	return args
}

func requireMultipleChosen(rec *copyRecord) error {
	if rec == nil || rec.Multiple > 0 {
		return nil
	}
	return fmt.Errorf("copy %q is not complete: it ended after its scrub and has no multiple: go on with -copy-id %s and -multiple N, 1 or more", rec.CopyID, rec.CopyID)
}

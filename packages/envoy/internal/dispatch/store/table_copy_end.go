package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/poolguard"
)

const (
	tableCopyHeldWait = 250 * time.Millisecond
	tableCopyEndTries = 10
)

// End takes the steps that are left of the fill and then does each open text again, so that a build that
// reads the new table alone can serve. It also begins a fill that never began, for an installation that
// skipped the release with the copy, and compares nothing. Another process can take steps of the same copy
// meanwhile, and End waits for each of them. It does nothing where table_copies has no row of the copy.
//
// It goes over the open texts until a round leaves as many as it found, and open says how many that is.
// Those are texts that no build of them mends, or that an older server saved meanwhile: the job goes on with
// them. An error is one that ten tries of the same step gave.
func (j *TableCopyJob) End(ctx context.Context) (open int, err error) {
	ctx = WithBackgroundPass(poolguard.WithTransactionTracking(ctx))
	if err := j.each(ctx, j.fillStep); err != nil {
		if errors.Is(err, ErrTableCopyGone) {
			return 0, nil
		}
		return 0, fmt.Errorf("end the fill of the copy %s: %w", j.name, err)
	}
	for before := 0; ; before = open {
		if open, err = countTableCopyOpen(ctx, j.store.Pool, j.name, tableCopyAgain); err != nil {
			return 0, err
		}
		if open == 0 || before != 0 && open >= before {
			return open, nil
		}
		if err := j.each(ctx, j.tryOpenText); err != nil {
			return open, fmt.Errorf("do the open texts of the copy %s again: %w", j.name, err)
		}
	}
}

func (j *TableCopyJob) each(ctx context.Context, step func(context.Context) (bool, error)) error {
	for failed := 0; ; {
		more, err := step(ctx)
		switch {
		case err == nil && !more:
			return nil
		case err == nil:
			failed = 0
			continue
		case errors.Is(err, ErrTableCopyGone), ctx.Err() != nil:
			return err
		case errors.Is(err, ErrTableCopyHeld), errors.Is(err, errTableCopyMoved):
		default:
			if failed++; failed == tableCopyEndTries {
				return err
			}
			j.log.Warn("dispatch: a step of a table copy failed, and migrate tries it again", "copy", j.name, "error", tableCopyError(err))
		}
		if err := j.clock.Sleep(ctx, cmp.Or(j.interval, tableCopyHeldWait)); err != nil {
			return err
		}
	}
}

func (j *TableCopyJob) fillStep(ctx context.Context) (more bool, err error) {
	err = j.inBackground(ctx, func(ctx context.Context, tx pgx.Tx, work tableCopyWork) error {
		held, place, err := j.hold(ctx, tx, work)
		if err != nil {
			return err
		}
		if more, err = j.fillOn(ctx, tx, &held, &place); err != nil || !more {
			return err
		}
		return j.save(ctx, tx, held, place)
	})
	return more, err
}

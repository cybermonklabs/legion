package docs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	tableCopyTickBudget   = 20 * time.Second
	tableCopyAnalyzedAt   = 10_000
	tableCopyCompareEvery = 24 * time.Hour
	tableCopyCompareAgain = 10 * time.Minute
)

// TableCopy is the part that is its own of a one-time copy of old tables into a new one. Triggers take
// each new write over, and the job does the rest. Each call is one step, in a transaction that holds the
// row of the copy in table_copies and that the job commits. It is the opening of a store.BackgroundStep:
// where the lock of an owner is busy, the job rolls the transaction back, waits for the lock without that
// row and calls again. So a call changes nothing outside its transaction that a second call would miss,
// and returns the error of a lock as it got it, wrapped or not. place is where the step before it went
// to, and is empty at the start. The job logs the error of a step, so none holds a word of a text. Of a
// PostgreSQL error it logs the names of the code, the column and the constraint, since the message can
// quote a person's words.
//
// Fill copies the next batch of the texts that stood in the old tables before the triggers, and says how
// many it copied and whether it was the last one. Again copies one text whose copy failed or that a save
// left to the job, and takes it out of table_copy_open. A text that it cannot copy now stays there for
// the next round. Compare compares the next batch of texts on both sides.
type TableCopy interface {
	Fill(ctx context.Context, tx pgx.Tx, place json.RawMessage) (next json.RawMessage, texts int, done bool, err error)
	Again(ctx context.Context, tx pgx.Tx, item store.OpenTableCopyItem) error
	Compare(ctx context.Context, tx pgx.Tx, place json.RawMessage) (store.TableCopyCompared, error)
}

type tableCopyPlace struct {
	Fill  json.RawMessage `json:"fill,omitempty"`
	Texts int             `json:"texts,omitempty"`

	Compare   json.RawMessage  `json:"compare,omitempty"`
	Comparing bool             `json:"comparing,omitempty"`
	Unequal   bool             `json:"unequal,omitempty"`
	Counts    map[string]int64 `json:"counts,omitempty"`
	EndedAt   *time.Time       `json:"compare_ended_at,omitempty"`
}

type tableCopyJob struct {
	service *Service
	name    string
	copied  TableCopy
	clock   clock.Clock
	budget  time.Duration

	retryEvery, compareAgain time.Duration

	round     tableCopyRound
	nextRound time.Time
}

type tableCopyRound struct {
	after store.OpenTableCopyItem
	left  map[string]int
	last  string
}

// RunTableCopy runs the copy name, which is also the name of its new table, until ctx ends. Each step
// holds the row of the copy, so two processes never work on one batch, and the job takes no lease, which
// would cost each process a connection of its own. It fills the new table with the texts that stood in
// the old ones, tries each text again that a save could not copy, and compares both sides once the fill
// has ended and then once a day. Only a comparison that found no difference, left no text out and ends
// while no text is open sets compared_at, and every other one empties it. It waits while table_copies
// has no row of the copy.
//
// A tick goes on with the next batch for a while. A batch is a short transaction and a fill has very
// many, so a wait behind each would make up most of it. The fill analyzes the new table once it has some
// rows and again at its end, because the plans from before were made for an empty one.
//
// A nonzero interval, which only a test sets, takes the place of each wait.
func (s *Service) RunTableCopy(ctx context.Context, name string, copied TableCopy, interval time.Duration) {
	ctx = poolguard.WithTransactionTracking(ctx)
	job := s.newTableCopyJob(name, copied, clock.Real(), interval)
	for job.clock.Sleep(ctx, cmp.Or(interval, job.tick(ctx))) == nil {
	}
}

func (s *Service) newTableCopyJob(name string, copied TableCopy, now clock.Clock, interval time.Duration) *tableCopyJob {
	return &tableCopyJob{
		service: s, name: name, copied: copied, clock: now, budget: tableCopyTickBudget,
		retryEvery: cmp.Or(interval, BlockIndexReconcileInterval), compareAgain: cmp.Or(interval, tableCopyCompareAgain),
	}
}

func (j *tableCopyJob) tick(ctx context.Context) time.Duration {
	started := j.clock.Now()
	ctx = store.WithBackgroundPass(ctx)
	for {
		more, err := j.step(ctx)
		switch {
		case ctx.Err() != nil, errors.Is(err, store.ErrTableCopyGone), errors.Is(err, store.ErrTableCopyHeld):
			return BlockIndexReconcileInterval
		case err != nil:
			j.service.log().Error("dispatch: a step of a table copy failed", "copy", j.name, "error", tableCopyError(err))
			return BlockIndexReconcileInterval
		case !more:
			return BlockIndexReconcileInterval
		case j.clock.Now().Sub(started) >= j.budget:
			return blockIndexStep
		}
	}
}

func (j *tableCopyJob) inBackground(ctx context.Context, opening, work func(ctx context.Context, tx pgx.Tx) error) error {
	return j.service.store.Pool.InBackground(ctx, store.BackgroundStep{
		Name: "table-copies", Subject: j.name, Hold: -1,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error { return opening(ctx, tx) },
		Work:    work,
	})
}

func (j *tableCopyJob) step(ctx context.Context) (bool, error) {
	if !j.clock.Now().Before(j.nextRound) {
		if tried, err := j.tryOpenText(ctx); tried || err != nil {
			return true, err
		}
	}
	var more bool
	var held store.TableCopy
	err := j.inBackground(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		if held, err = store.HoldTableCopy(ctx, tx, j.name); err != nil {
			return err
		}
		var place tableCopyPlace
		if err := json.Unmarshal(held.Place, &place); err != nil {
			return fmt.Errorf("read the place of the copy %s: %w", j.name, err)
		}
		if held.CopiedAt == nil {
			more, err = true, j.fill(ctx, tx, &held, &place)
		} else if more, err = j.compareIsDue(ctx, tx, held, place); more {
			err = j.compare(ctx, tx, &held, &place)
		}
		if err != nil || !more {
			return err
		}
		if held.Place, err = json.Marshal(place); err != nil {
			return fmt.Errorf("write the place of the copy %s: %w", j.name, err)
		}
		return nil
	}, func(ctx context.Context, tx pgx.Tx) error {
		if !more {
			return nil
		}
		return held.Save(ctx, tx)
	})
	return more, err
}

func (j *tableCopyJob) tryOpenText(ctx context.Context) (bool, error) {
	var found bool
	var item store.OpenTableCopyItem
	err := j.inBackground(ctx, func(ctx context.Context, tx pgx.Tx) error {
		found = false
		if _, err := store.HoldTableCopy(ctx, tx, j.name); err != nil {
			return err
		}
		items, err := store.ReadTableCopyOpen(ctx, tx, j.name, []string{store.TableCopyFailed, store.TableCopyToBuild}, j.round.after, 1)
		if err != nil || len(items) == 0 {
			return err
		}
		found, item = true, items[0]
		return j.copied.Again(ctx, tx, item)
	}, func(context.Context, pgx.Tx) error { return nil })
	if ctx.Err() != nil || !found && err != nil {
		return false, err
	}
	if found {
		j.round.after = item
		if err != nil {
			if j.round.left == nil {
				j.round.left = map[string]int{}
			}
			j.round.left[tableCopyError(err)]++
			j.round.last = item.Kind + " " + item.ID
		}
		return true, nil
	}
	if len(j.round.left) > 0 {
		j.service.log().Error("dispatch: a table copy could not do texts again", "copy", j.name, "texts", j.round.left, "last", j.round.last)
	}
	j.round, j.nextRound = tableCopyRound{}, j.clock.Now().Add(j.retryEvery)
	return false, nil
}

func (j *tableCopyJob) fill(ctx context.Context, tx pgx.Tx, held *store.TableCopy, place *tableCopyPlace) error {
	next, texts, done, err := j.copied.Fill(ctx, tx, place.Fill)
	if err != nil {
		return err
	}
	now, before := j.clock.Now(), place.Texts
	if held.CopyStartedAt == nil {
		held.CopyStartedAt = &now
	}
	place.Fill, place.Texts = next, before+texts
	if done || before < tableCopyAnalyzedAt && place.Texts >= tableCopyAnalyzedAt {
		if _, err := tx.Exec(ctx, `analyze public.`+pgx.Identifier{j.name}.Sanitize()); err != nil {
			return fmt.Errorf("analyze %s: %w", j.name, err)
		}
	}
	if done {
		held.CopiedAt = &now
		j.service.log().Info("dispatch: a table copy is filled", "copy", j.name, "texts", place.Texts)
	}
	return nil
}

func (j *tableCopyJob) compareIsDue(ctx context.Context, tx pgx.Tx, held store.TableCopy, place tableCopyPlace) (bool, error) {
	if place.Comparing || place.EndedAt == nil {
		return true, nil
	}
	since := j.clock.Now().Sub(*place.EndedAt)
	if since >= tableCopyCompareEvery || held.ComparedAt != nil || since < j.compareAgain {
		return since >= tableCopyCompareEvery, nil
	}
	open, err := j.anyOpen(ctx, tx)
	return !open && err == nil, err
}

func (j *tableCopyJob) anyOpen(ctx context.Context, tx pgx.Tx) (bool, error) {
	open, err := store.ReadTableCopyOpen(ctx, tx, j.name,
		[]string{store.TableCopyFailed, store.TableCopyToBuild, store.TableCopyDiffers}, store.OpenTableCopyItem{}, 1)
	return len(open) > 0, err
}

func (j *tableCopyJob) compare(ctx context.Context, tx pgx.Tx, held *store.TableCopy, place *tableCopyPlace) error {
	now := j.clock.Now()
	if !place.Comparing {
		held.CompareStartedAt = &now
		place.Comparing, place.Compare, place.Unequal, place.Counts = true, nil, false, nil
	}
	if place.Counts == nil {
		place.Counts = map[string]int64{}
	}
	compared, err := j.copied.Compare(ctx, tx, place.Compare)
	if err != nil {
		return err
	}
	for index := range compared.Differs {
		compared.Differs[index].Why = store.TableCopyDiffers
	}
	if len(compared.Differs) > 0 {
		if err := store.MarkTableCopyOpen(ctx, tx, j.name, compared.Differs); err != nil {
			return err
		}
	}
	for _, equal := range compared.Equal {
		equal.Why = store.TableCopyDiffers
		if err := store.CloseTableCopyOpen(ctx, tx, j.name, equal); err != nil {
			return err
		}
	}
	for name, count := range compared.Counts {
		place.Counts[name] += count
	}
	place.Compare, place.Unequal = compared.Next, place.Unequal || compared.Waits || len(compared.Differs) > 0
	if !compared.Done {
		return nil
	}
	open, err := j.anyOpen(ctx, tx)
	if err != nil {
		return err
	}
	held.ComparedAt, held.Counts = nil, place.Counts
	if !place.Unequal && !open {
		held.ComparedAt = &now
	}
	j.service.log().Info("dispatch: a table copy is compared", "copy", j.name, "equal", held.ComparedAt != nil, "counts", place.Counts)
	*place = tableCopyPlace{Fill: place.Fill, Texts: place.Texts, EndedAt: &now}
	return nil
}

func tableCopyError(err error) string {
	var refused *pgconn.PgError
	if errors.As(err, &refused) {
		return strings.Join(strings.Fields(refused.Code+" "+refused.ColumnName+" "+refused.ConstraintName), " ")
	}
	return err.Error()
}

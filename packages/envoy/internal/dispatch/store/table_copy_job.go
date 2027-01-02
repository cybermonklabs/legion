package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	tableCopyHold         = 3 * time.Second
	tableCopyTickBudget   = 20 * time.Second
	tableCopyTickWait     = 2 * time.Second
	tableCopyIdleWait     = 30 * time.Second
	tableCopyAnalyzedAt   = 10_000
	tableCopyCompareEvery = 24 * time.Hour
	tableCopyCompareAgain = 10 * time.Minute
	tableCopySlowAgain    = 10 * time.Minute
	tableCopySlowLater    = time.Hour
)

// TableCopier is the part that is its own of a one-time copy of old tables into a new one. Triggers take
// each new write over, and a TableCopyJob does the rest. Each call is one step, in a transaction that
// holds the row of the copy in table_copies and that the job commits. It is the opening of a
// BackgroundStep: where the lock of an owner is busy, the job rolls the transaction back, waits for the
// lock without that row and calls again. So a call changes nothing outside its transaction that a second
// call would miss, and returns the error of a lock as it got it, wrapped or not. place is where the step
// before it went to, and is empty at the start. The job logs the error of a step, so none holds a word of
// a text. Of a PostgreSQL error it logs the names of the code, the column and the constraint, since the
// message can quote a person's words.
//
// Fill copies the next batch of the texts that stood in the old tables before the triggers, and says how
// many it copied and whether it was the last one. Again copies one text whose copy failed or that Fill or
// a save left to the job, and takes it out of table_copy_open. more says that it copied a part of a large text
// and left its mark, and the next step goes on with that text. Any other text whose mark it leaves waits
// for the next round. Compare compares the next batch of texts on both sides and holds up no save. Equal
// takes the lock that a save of one text takes and then says whether both sides of it are the same, and
// two sides without a row are. A step that keeps the lock of a save for three seconds is not stored, and
// the next one begins at the same place. So each call ends before that, and a Fill that cannot marks the
// text as to build or takes fewer texts.
type TableCopier interface {
	Fill(ctx context.Context, tx pgx.Tx, place json.RawMessage) (next json.RawMessage, texts int, done bool, err error)
	Again(ctx context.Context, tx pgx.Tx, item OpenTableCopyItem) (more bool, err error)
	Compare(ctx context.Context, tx pgx.Tx, place json.RawMessage) (TableCopyCompared, error)
	Equal(ctx context.Context, tx pgx.Tx, item OpenTableCopyItem) (bool, error)
}

type tableCopyPlace struct {
	Fill    json.RawMessage `json:"fill,omitempty"`
	Texts   int             `json:"texts,omitempty"`
	Analyze bool            `json:"analyze,omitempty"`

	Compare   json.RawMessage     `json:"compare,omitempty"`
	Comparing bool                `json:"comparing,omitempty"`
	Differs   []OpenTableCopyItem `json:"differs,omitempty"`
	Mark      *OpenTableCopyItem  `json:"mark,omitempty"`
	Unequal   bool                `json:"unequal,omitempty"`
	Counts    map[string]int64    `json:"counts,omitempty"`
	Stage     string              `json:"stage,omitempty"`
	EndedAt   *time.Time          `json:"compare_ended_at,omitempty"`
}

// TableCopyJob runs one copy of old tables into a new one.
type TableCopyJob struct {
	store   *Store
	name    string
	copied  TableCopier
	log     *slog.Logger
	clock   clock.Clock
	budget  time.Duration
	longest time.Duration

	interval, retryEvery, compareAgain time.Duration

	round     tableCopyRound
	nextRound time.Time
	slow      map[string]tableCopySlowText
	fillWaits bool

	stage string
	alone func(context.Context, Queryer) (bool, error)
}

type tableCopySlowText struct {
	tries int
	due   time.Time
}

type tableCopyRound struct {
	after OpenTableCopyItem
	left  map[string]int
	last  string
}

// NewTableCopyJob is the job of the copy name, which is also the name of its new table. A nonzero
// interval, which only a test sets, takes the place of each of its waits.
func (s *Store) NewTableCopyJob(name string, copied TableCopier, log *slog.Logger, now clock.Clock, interval time.Duration) *TableCopyJob {
	return &TableCopyJob{
		store: s, name: name, copied: copied, log: log, clock: now, budget: tableCopyTickBudget, longest: tableCopyHold, interval: interval,
		retryEvery: cmp.Or(interval, tableCopyIdleWait), compareAgain: cmp.Or(interval, tableCopyCompareAgain),
	}
}

// CompareAnewOnceAlone has the job empty compared_at and begin a new comparison once alone says that no
// other build serves any more. A comparison from before can have passed a text that a server of the build
// before saved after it, so it says nothing about what this build makes of both tables. It happens once for
// each stage, which names what changed with this build, and a comparison that runs at that moment begins
// again.
func (j *TableCopyJob) CompareAnewOnceAlone(stage string, alone func(context.Context, Queryer) (bool, error)) *TableCopyJob {
	j.stage, j.alone = stage, alone
	return j
}

func (j *TableCopyJob) beginStage(ctx context.Context, tx pgx.Tx, held *TableCopy, place *tableCopyPlace) (begun bool, err error) {
	if j.stage == "" || place.Stage == j.stage {
		return false, nil
	}
	if begun, err = j.alone(ctx, tx); err != nil {
		return false, fmt.Errorf("read whether another build still serves beside the copy %s: %w", j.name, err)
	}
	if begun {
		held.ComparedAt = nil
		*place = tableCopyPlace{Fill: place.Fill, Texts: place.Texts, Stage: j.stage, Counts: map[string]int64{}}
	}
	return begun, nil
}

// Run takes the steps of the copy until ctx ends. Each step holds the row of the copy, so two processes
// never work on one batch, and the job takes no lease, which would cost each process a connection of its
// own. It fills the new table with the texts that stood in the old ones, tries each text again that a
// save could not copy, and compares both sides once the fill has ended and then once a day. It waits
// while table_copies has no row of the copy. Until the fill has ended it takes its next step behind each
// text that is tried again, since saves can leave texts to the job faster than it copies them.
//
// A text whose copy runs into the time limit is tried again after ten minutes and then once an hour, since
// each try holds up the saves of its owner until the limit. Only the process knows that, so a new one
// tries the text at once.
//
// A comparison walks the texts of both sides and marks each one that is not the same. Then it goes over
// the marks of its own in table_copy_open, and takes away each whose text is the same under the lock of
// a save. Without that lock, a save between the reading and the delete could lose its only mark. Only a
// comparison that found no difference, left no text to a later one (TableCopyCompared.Waits) and ends
// while no text is open sets compared_at, and every other one empties it.
//
// A batch of the comparison only keeps its differences in the place of the copy, and each step behind it
// marks one of them, as MarkTableCopyOpen asks of a transaction without the lock of a save. Until then no
// row of table_copy_open tells of them, and none ever tells of a text that the comparison left to a later
// one. So the batch that finds either empties compared_at itself. The process can stop behind each step,
// and nobody may then read that the copy is equal.
//
// A tick goes on with the next batch for a while. A batch is a short transaction and a fill has very
// many, so a wait behind each would make up most of it. The fill analyzes the new table once it has some
// rows and again at its end, because the plans from before were made for an empty one. That is a step of
// its own, since an analyze can wait for another session and a batch holds the lock of a save.
func (j *TableCopyJob) Run(ctx context.Context) {
	ctx = poolguard.WithTransactionTracking(ctx)
	for j.clock.Sleep(ctx, cmp.Or(j.interval, j.tick(ctx))) == nil {
	}
}

func (j *TableCopyJob) tick(ctx context.Context) time.Duration {
	started := j.clock.Now()
	ctx = WithBackgroundPass(ctx)
	for {
		more, err := j.Step(ctx)
		switch {
		case ctx.Err() != nil, errors.Is(err, ErrTableCopyGone), errors.Is(err, ErrTableCopyHeld):
			return tableCopyIdleWait
		case err != nil:
			j.log.Error("dispatch: a step of a table copy failed", "copy", j.name, "error", tableCopyError(err))
			return tableCopyIdleWait
		case !more:
			return tableCopyIdleWait
		case j.clock.Now().Sub(started) >= j.budget:
			return tableCopyTickWait
		}
	}
}

var errTableCopyMoved = errors.New("store: another process changed what the step of a table copy has to do")

type tableCopyWork map[string]string

func (w tableCopyWork) same(what, found string) error {
	if before, tried := w[what]; tried && before != found {
		return errTableCopyMoved
	}
	w[what] = found
	return nil
}

func (w tableCopyWork) sameText(found []OpenTableCopyItem) error {
	text := ""
	if len(found) > 0 {
		text = found[0].text()
	}
	return w.same("text", text)
}

func (j *TableCopyJob) inBackground(ctx context.Context, do func(ctx context.Context, tx pgx.Tx, work tableCopyWork) error) error {
	work := tableCopyWork{}
	return j.store.Pool.InBackground(ctx, BackgroundStep{
		Name: "table-copies", Subject: j.name, Hold: j.longest, OneOwner: true,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error { return do(ctx, tx, work) },
		Work:    func(context.Context, pgx.Tx) error { return nil },
	})
}

func (j *TableCopyJob) hold(ctx context.Context, tx pgx.Tx, work tableCopyWork) (TableCopy, tableCopyPlace, error) {
	place := tableCopyPlace{Counts: map[string]int64{}}
	held, err := HoldTableCopy(ctx, tx, j.name)
	if err != nil {
		return held, place, err
	}
	if err := work.same("place", string(held.Place)); err != nil {
		return held, place, err
	}
	if err := json.Unmarshal(held.Place, &place); err != nil {
		return held, place, fmt.Errorf("read the place of the copy %s: %w", j.name, err)
	}
	return held, place, nil
}

func (j *TableCopyJob) save(ctx context.Context, tx pgx.Tx, held TableCopy, place tableCopyPlace) (err error) {
	if held.Place, err = json.Marshal(place); err != nil {
		return fmt.Errorf("write the place of the copy %s: %w", j.name, err)
	}
	return held.Save(ctx, tx)
}

// Step takes the next step of the copy and says whether another one is due now.
//
// A step that does not get a lock is tried again, and the later try asks for that lock before it reads
// anything. So the later try goes on only with the same place, the same text and the same owner. If
// another process changed one of them, the step ends or begins its turn again (BackgroundStep.OneOwner).
// Otherwise it would do work of its own under a lock that a save waits for.
func (j *TableCopyJob) Step(ctx context.Context) (bool, error) {
	more, err := j.step(ctx)
	if errors.Is(err, errTableCopyMoved) {
		return true, nil
	}
	return more, err
}

func (j *TableCopyJob) step(ctx context.Context) (bool, error) {
	if !j.fillWaits && !j.clock.Now().Before(j.nextRound) {
		if tried, err := j.tryOpenText(ctx); tried || err != nil {
			return true, err
		}
	}
	j.fillWaits = false
	var more bool
	var marked *OpenTableCopyItem
	err := j.inBackground(ctx, func(ctx context.Context, tx pgx.Tx, work tableCopyWork) error {
		more, marked = true, nil
		held, place, err := j.hold(ctx, tx, work)
		if err != nil {
			return err
		}
		working, err := j.fillOn(ctx, tx, &held, &place)
		if err == nil && !working {
			working, err = j.beginStage(ctx, tx, &held, &place)
		}
		switch {
		case err != nil, working:
		case len(place.Differs) > 0:
			err = MarkTableCopyOpen(ctx, tx, j.name, place.Differs[:1])
			place.Differs = place.Differs[1:]
		case place.Mark != nil:
			marked, err = j.compareMark(ctx, tx, work, &held, &place)
		default:
			if more, err = j.compareIsDue(ctx, tx, held, place); more {
				err = j.compare(ctx, tx, &held, &place)
			}
		}
		if err != nil || !more {
			return err
		}
		return j.save(ctx, tx, held, place)
	})
	if err != nil && marked != nil && ctx.Err() == nil {
		j.log.Error("dispatch: a table copy could not compare a text again", "copy", j.name,
			"text", marked.text(), "error", tableCopyError(err))
		err = j.passMark(ctx, *marked)
	}
	return more, err
}

func (j *TableCopyJob) tryOpenText(ctx context.Context) (bool, error) {
	var item *OpenTableCopyItem
	var failure string
	var more, filling bool
	err := j.inBackground(ctx, func(ctx context.Context, tx pgx.Tx, work tableCopyWork) error {
		item = nil
		held, err := HoldTableCopy(ctx, tx, j.name)
		if err != nil {
			return err
		}
		filling = held.CopiedAt == nil
		items, err := j.nextOpenText(ctx, tx)
		if err == nil {
			err = work.sameText(items)
		}
		if err != nil || len(items) == 0 {
			return err
		}
		item = &items[0]
		if more, err = j.copied.Again(ctx, tx, *item); err != nil || more {
			return err
		}
		failure, err = readTableCopyFailure(ctx, tx, j.name, *item)
		return err
	})
	if ctx.Err() != nil || item == nil && err != nil {
		return false, err
	}
	j.fillWaits = filling && item != nil
	if item != nil && more && err == nil {
		return true, nil
	}
	if item != nil {
		j.round.after = *item
		if err != nil {
			failure = tableCopyError(err)
		}
		if ReadSQLState(err).Is(pgerrcode.QueryCanceled) || tableCopyHeldTooLong(err) {
			LogSlowTableCopyItem(j.log, j.name, *item)
			j.tryLater(*item)
		}
		if failure != "" {
			if j.round.left == nil {
				j.round.left = map[string]int{}
			}
			j.round.left[failure]++
			j.round.last = item.text()
		}
		return true, nil
	}
	if len(j.round.left) > 0 {
		j.log.Error("dispatch: a table copy could not do texts again", "copy", j.name, "texts", j.round.left, "last", j.round.last)
	}
	j.round, j.nextRound = tableCopyRound{}, j.clock.Now().Add(j.retryEvery)
	return false, nil
}

func (j *TableCopyJob) nextOpenText(ctx context.Context, tx pgx.Tx) ([]OpenTableCopyItem, error) {
	for after := j.round.after; ; {
		items, err := ReadTableCopyOpen(ctx, tx, j.name, tableCopyAgain, after, 1)
		if err != nil || len(items) == 0 || !j.clock.Now().Before(j.slow[items[0].text()].due) {
			return items, err
		}
		after = items[0]
	}
}

func (j *TableCopyJob) tryLater(item OpenTableCopyItem) {
	if j.slow == nil {
		j.slow = map[string]tableCopySlowText{}
	}
	wait := tableCopySlowLater
	slow := j.slow[item.text()]
	if slow.tries++; slow.tries == 1 {
		wait = tableCopySlowAgain
	}
	slow.due = j.clock.Now().Add(cmp.Or(j.interval, wait))
	j.slow[item.text()] = slow
}

var tableCopyAgain = []string{TableCopyFailed, TableCopyToBuild}

func (j *TableCopyJob) fillOn(ctx context.Context, tx pgx.Tx, held *TableCopy, place *tableCopyPlace) (bool, error) {
	switch {
	case place.Analyze:
		place.Analyze = false
		return true, j.analyze(ctx, tx)
	case held.CopiedAt == nil:
		return true, j.fill(ctx, tx, held, place)
	}
	return false, nil
}

func (j *TableCopyJob) fill(ctx context.Context, tx pgx.Tx, held *TableCopy, place *tableCopyPlace) error {
	next, texts, done, err := j.copied.Fill(ctx, tx, place.Fill)
	if err != nil {
		return err
	}
	now, before := j.clock.Now(), place.Texts
	if held.CopyStartedAt == nil {
		held.CopyStartedAt = &now
	}
	place.Fill, place.Texts = next, before+texts
	place.Analyze = done || before < tableCopyAnalyzedAt && place.Texts >= tableCopyAnalyzedAt
	if done {
		held.CopiedAt = &now
		j.log.Info("dispatch: a table copy is filled", "copy", j.name, "texts", place.Texts)
	}
	return nil
}

func (j *TableCopyJob) analyze(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `analyze public.`+pgx.Identifier{j.name}.Sanitize()); err != nil {
		return fmt.Errorf("analyze %s: %w", j.name, err)
	}
	return nil
}

func (j *TableCopyJob) compareIsDue(ctx context.Context, tx pgx.Tx, held TableCopy, place tableCopyPlace) (bool, error) {
	if place.Comparing || place.EndedAt == nil {
		return true, nil
	}
	since := j.clock.Now().Sub(*place.EndedAt)
	if since >= tableCopyCompareEvery {
		return true, nil
	}
	if held.ComparedAt != nil || since < j.compareAgain {
		return false, nil
	}
	open, err := j.anyOpen(ctx, tx)
	return !open && err == nil, err
}

func (j *TableCopyJob) anyOpen(ctx context.Context, tx pgx.Tx) (bool, error) {
	open, err := ReadTableCopyOpen(ctx, tx, j.name,
		[]string{TableCopyFailed, TableCopyToBuild, TableCopyDiffers}, OpenTableCopyItem{}, 1)
	return len(open) > 0, err
}

func (j *TableCopyJob) compare(ctx context.Context, tx pgx.Tx, held *TableCopy, place *tableCopyPlace) error {
	if !place.Comparing {
		now := j.clock.Now()
		held.CompareStartedAt = &now
		place.Comparing = true
	}
	compared, err := j.copied.Compare(ctx, tx, place.Compare)
	if err != nil {
		return err
	}
	for index := range compared.Differs {
		if item := &compared.Differs[index]; item.Why != TableCopyToBuild {
			item.Why = TableCopyDiffers
		}
	}
	for name, count := range compared.Counts {
		place.Counts[name] += count
	}
	place.Compare, place.Differs = compared.Next, compared.Differs
	if compared.Waits || len(compared.Differs) > 0 {
		place.Unequal, held.ComparedAt = true, nil
	}
	if compared.Done {
		place.Mark = &OpenTableCopyItem{}
	}
	return nil
}

func (j *TableCopyJob) compareMark(ctx context.Context, tx pgx.Tx, work tableCopyWork, held *TableCopy, place *tableCopyPlace) (*OpenTableCopyItem, error) {
	marks, err := ReadTableCopyOpen(ctx, tx, j.name, []string{TableCopyDiffers}, *place.Mark, 1)
	if err == nil {
		err = work.sameText(marks)
	}
	if err != nil {
		return nil, err
	}
	if len(marks) == 0 {
		return nil, j.endComparison(ctx, tx, held, place)
	}
	item := marks[0]
	equal, err := j.copied.Equal(ctx, tx, item)
	if err != nil {
		return &item, err
	}
	place.Mark = &item
	if !equal {
		return nil, nil
	}
	return nil, CloseTableCopyOpen(ctx, tx, j.name, item)
}

func (j *TableCopyJob) passMark(ctx context.Context, item OpenTableCopyItem) error {
	return j.inBackground(ctx, func(ctx context.Context, tx pgx.Tx, work tableCopyWork) error {
		held, place, err := j.hold(ctx, tx, work)
		if err != nil || place.Mark == nil {
			return err
		}
		place.Mark = &item
		return j.save(ctx, tx, held, place)
	})
}

func (j *TableCopyJob) endComparison(ctx context.Context, tx pgx.Tx, held *TableCopy, place *tableCopyPlace) error {
	open, err := j.anyOpen(ctx, tx)
	if err != nil {
		return err
	}
	now := j.clock.Now()
	held.ComparedAt, held.Counts = nil, place.Counts
	if !place.Unequal && !open {
		held.ComparedAt = &now
	}
	j.log.Info("dispatch: a table copy is compared", "copy", j.name, "equal", held.ComparedAt != nil, "counts", place.Counts)
	*place = tableCopyPlace{Fill: place.Fill, Texts: place.Texts, Stage: place.Stage, EndedAt: &now}
	return nil
}

// LogSlowTableCopyItem names an item of the copy name whose copy ran into the time limit of a statement. A
// TableCopier calls it where its Fill leaves such an item to Again.
func LogSlowTableCopyItem(log *slog.Logger, name string, item OpenTableCopyItem) {
	log.Error("dispatch: a table copy took too long for a text", "copy", name, "text", item.text())
}

func tableCopyError(err error) string {
	var refused *pgconn.PgError
	if errors.As(err, &refused) {
		return strings.Join(strings.Fields(refused.Code+" "+refused.ColumnName+" "+refused.ConstraintName), " ")
	}
	if tableCopyHeldTooLong(err) {
		return "held too long"
	}
	return err.Error()
}

func tableCopyHeldTooLong(err error) bool {
	var ended *HoldEndedError
	return errors.As(err, &ended) || errors.Is(err, ErrTableCopyHeldTooLong)
}

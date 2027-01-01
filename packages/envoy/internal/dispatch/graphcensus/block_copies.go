package graphcensus

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	copyBatchRows  = 2000
	copyBatchTries = 5
)

var copiedKinds = []string{graphstore.AttributeProject, graphstore.AttributeVisibility}

var copiedRow = `from_kind = '` + refs.BlockNodeKind + `' and to_kind = '` + graphstore.KindValue + `' and ` + kindIn("kind", copiedKinds)

// ErrKeyFillHoldsCopies is a run that may not delete now, because the key fill of graph_tuples has begun or could begin.
var ErrKeyFillHoldsCopies = errors.New("the key fill of graph_tuples holds the run back")

// ErrCopiesDiffer is a run that found another state than the one it had judged or kept.
var ErrCopiesDiffer = errors.New("the run found a difference")

// ErrNoCopiesCompared is a run after which no document could be compared with what it read as before.
var ErrNoCopiesCompared = errors.New("the run compared no document")

// CopyCounts counts rows by their kind, project or visibility.
type CopyCounts map[string]int64

// KeptCopies counts the rows that stay for one reason, and names one block that has such a row.
type KeptCopies struct {
	Rows    CopyCounts `json:"rows"`
	Example string     `json:"example"`
}

// CopiesReport is what a run found among the project and visibility rows of blocks in graph_tuples. RunStart is the first
// start of the deletion, whose later rows it does not judge; it is zero where no deletion has begun. Goes is nil where the
// record of that start could not be read, so that nothing is known.
type CopiesReport struct {
	RunStart time.Time
	Batches  int64
	Goes     CopyCounts
	Stays    map[string]KeptCopies
	Compared bool
	Sampled  int
	LeftOut  int
}

func (r CopiesReport) deleted() (rows int64) {
	for _, count := range r.Goes {
		rows += count
	}
	return rows
}

// CopiesRun judges the project and visibility rows that blocks of documents hold in graph_tuples.
type CopiesRun struct {
	conn     *pgx.Conn
	clock    clock.Clock
	progress func(CopiesReport)
	rows     int
	between  func(context.Context) error
}

// NewCopiesRun is a run over conn that reports to progress after each batch.
func NewCopiesRun(conn *pgx.Conn, c clock.Clock, progress func(CopiesReport)) *CopiesRun {
	return &CopiesRun{conn: conn, clock: c, progress: progress, rows: copyBatchRows}
}

type copyPlace struct{ id, kind string }

type copyGroup struct {
	copyPlace
	rows []valueRow
}

func (g copyGroup) document() string {
	document, _, ofDocument := strings.Cut(g.id, "#")
	if !ofDocument {
		return ""
	}
	return document
}

// Report judges every row, or those up to the first start of Delete once there is one, and changes nothing.
func (r *CopiesRun) Report(ctx context.Context) (CopiesReport, error) {
	run, err := readCopiesRun(ctx, r.conn, "")
	if errors.Is(err, pgx.ErrNoRows) {
		run.top, err = highestSeq(ctx, r.conn)
	}
	if err != nil {
		return CopiesReport{}, err
	}
	report := CopiesReport{RunStart: run.started, Goes: CopyCounts{}, Stays: map[string]KeptCopies{}}
	for place, last := (copyPlace{}), false; !last; {
		if err := pgx.BeginTxFunc(ctx, r.conn, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			if err := boundCopyBatch(ctx, tx); err != nil {
				return err
			}
			groups, ends, err := r.nextCopies(ctx, tx, place)
			if err != nil {
				return err
			}
			if _, err := report.judge(ctx, tx, groups, run.top); err != nil {
				return err
			}
			if last = ends; !last {
				place = groups[len(groups)-1].copyPlace
			}
			return nil
		}); err != nil {
			return report, err
		}
		report.Batches++
		if !last {
			if err := r.rest(ctx, report, 0); err != nil {
				return report, err
			}
		}
	}
	return report, nil
}

// Delete deletes the rows that Report says would go, batch by batch, and then compares the store with what the first
// start kept in graph_copies_run. A later call goes on from the last committed batch.
func (r *CopiesRun) Delete(ctx context.Context) (CopiesReport, error) {
	committed, err := r.start(ctx)
	if err != nil {
		return committed, err
	}
	for {
		began := r.clock.Now()
		report, last, err := r.deleteBatch(ctx)
		if err != nil {
			return committed, err
		}
		committed = report
		if last {
			return r.compare(ctx, committed)
		}
		if err := r.rest(ctx, report, r.clock.Now().Sub(began)); err != nil {
			return report, err
		}
	}
}

func (r *CopiesRun) rest(ctx context.Context, report CopiesReport, pause time.Duration) error {
	if r.progress != nil {
		r.progress(report)
	}
	if r.between != nil {
		if err := r.between(ctx); err != nil {
			return err
		}
	}
	return r.clock.Sleep(ctx, pause)
}

func (r *CopiesRun) deleteBatch(ctx context.Context) (report CopiesReport, last bool, err error) {
	for try := 1; ; try++ {
		err = pgx.BeginFunc(ctx, r.conn, func(tx pgx.Tx) error {
			report, last, err = r.deleteBatchIn(ctx, tx)
			return err
		})
		if try == copyBatchTries || !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable, pgerrcode.DeadlockDetected) {
			return report, last, err
		}
		if err := r.clock.Sleep(ctx, time.Duration(try)*time.Second); err != nil {
			return report, last, err
		}
	}
}

func (r *CopiesRun) deleteBatchIn(ctx context.Context, tx pgx.Tx) (report CopiesReport, last bool, err error) {
	if err := boundCopyBatch(ctx, tx); err != nil {
		return report, false, err
	}
	run, err := readCopiesRun(ctx, tx, " for update")
	if err != nil {
		return report, false, err
	}
	report = run.report()
	if run.walked {
		return report, true, nil
	}
	if err := copiesMayGo(ctx, tx); err != nil {
		return report, false, err
	}
	groups, last, err := r.nextCopies(ctx, tx, run.place)
	if err != nil {
		return report, false, err
	}
	goes, err := report.judge(ctx, tx, groups, run.top)
	if err != nil {
		return report, false, err
	}
	report.Batches++
	if len(goes) > 0 {
		var judged []string
		for _, group := range groups {
			for _, row := range group.rows {
				judged = append(judged, row.whole)
			}
		}
		rows, err := tx.Query(ctx, `delete from graph_tuples where seq = any($1::bigint[]) and `+wholeRow+` = any($2::text[]) returning seq`, goes, judged)
		if err != nil {
			return report, false, fmt.Errorf("delete the copies of batch %d: %w", report.Batches, err)
		}
		deleted, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return report, false, fmt.Errorf("delete the copies of batch %d: %w", report.Batches, err)
		}
		if err := sameRows(goes, deleted); err != nil {
			return report, false, fmt.Errorf("batch %d, from %s to %s, is rolled back: %w",
				report.Batches, groups[0].id, groups[len(groups)-1].id, err)
		}
	}
	if len(groups) > 0 {
		run.place = groups[len(groups)-1].copyPlace
	}
	if _, err := tx.Exec(ctx, `
		update graph_copies_run
		set after_id = $1, after_kind = $2, batches = $3, deleted = $4, kept = $5, walked_at = case when $6::boolean then now() end
	`, run.place.id, run.place.kind, report.Batches, report.Goes, report.Stays, last); err != nil {
		return report, false, fmt.Errorf("record batch %d of copies: %w", report.Batches, err)
	}
	return report, last, nil
}

func boundCopyBatch(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', '2s', true), set_config('enable_seqscan', 'off', true), set_config('enable_sort', 'off', true)`); err != nil {
		return fmt.Errorf("bound a batch of copies: %w", err)
	}
	return nil
}

func sameRows(judged, deleted []int64) error {
	missed, other := map[int64]struct{}{}, []int64{}
	for _, seq := range judged {
		missed[seq] = struct{}{}
	}
	for _, seq := range deleted {
		if _, ok := missed[seq]; !ok {
			other = append(other, seq)
		}
		delete(missed, seq)
	}
	if len(missed) == 0 && len(other) == 0 {
		return nil
	}
	return fmt.Errorf("%w: of the rows it judged, %v were not deleted, and %v were deleted and not judged",
		ErrCopiesDiffer, slices.Sorted(maps.Keys(missed)), other)
}

func (r *CopiesRun) nextCopies(ctx context.Context, q store.Queryer, after copyPlace) (groups []copyGroup, last bool, err error) {
	groups, read, err := copiesWhere(ctx, q, `(from_id, kind) > ($1, $2) order by from_id, kind, seq desc limit $3`, after.id, after.kind, r.rows+1)
	if err != nil {
		return nil, false, err
	}
	if read <= r.rows {
		return groups, true, nil
	}
	if len(groups) > 1 {
		return groups[:len(groups)-1], false, nil
	}
	groups, _, err = copiesWhere(ctx, q, `from_id = $1 and kind = $2`, groups[0].id, groups[0].kind)
	return groups, false, err
}

func copiesWhere(ctx context.Context, q store.Queryer, where string, args ...any) (groups []copyGroup, read int, err error) {
	groups, read, err = valueRowsWhere(ctx, q, copiedRow+` and `+where, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("read a batch of copies: %w", err)
	}
	return groups, read, nil
}

const wholeRow = `md5(row(seq, from_kind, from_id, kind, to_kind, md5(to_id), extract(epoch from at), who, source_event, legacy_source_seq, asserted)::text)`

func valueRowsWhere(ctx context.Context, q store.Queryer, where string, args ...any) (groups []copyGroup, read int, err error) {
	rows, err := q.Query(ctx, `
		select from_id, kind, seq, at, source_event, to_id, asserted, `+wholeRow+` from graph_tuples where `+where, args...)
	if err != nil {
		return nil, 0, err
	}
	var place copyPlace
	var row valueRow
	tag, err := pgx.ForEachRow(rows, []any{&place.id, &place.kind, &row.seq, &row.at, &row.event, &row.value, &row.asserted, &row.whole}, func() error {
		if len(groups) == 0 || groups[len(groups)-1].copyPlace != place {
			groups = append(groups, copyGroup{copyPlace: place})
		}
		held := &groups[len(groups)-1]
		held.rows = append(held.rows, row)
		return nil
	})
	return groups, int(tag.RowsAffected()), err
}

func readDocumentRows(ctx context.Context, q store.Queryer, addresses []string) (map[copyPlace]documentRows, error) {
	rows, err := q.Query(ctx, `select id from graph_nodes where kind = $1 and id = any($2::text[])`, graphstore.KindArtifact, addresses)
	if err != nil {
		return nil, fmt.Errorf("read the documents of a batch of copies: %w", err)
	}
	nodes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the documents of a batch of copies: %w", err)
	}
	documents := map[copyPlace]documentRows{}
	for _, node := range nodes {
		for _, kind := range copiedKinds {
			documents[copyPlace{node, kind}] = documentRows{node: true}
		}
	}
	groups, _, err := valueRowsWhere(ctx, q, `from_kind = $1 and from_id = any($2::text[]) and to_kind = '`+graphstore.KindValue+`' and `+kindIn("kind", copiedKinds),
		graphstore.KindArtifact, addresses)
	if err != nil {
		return nil, fmt.Errorf("read what the documents of a batch of copies state: %w", err)
	}
	for _, group := range groups {
		document := documents[group.copyPlace]
		document.rows = append(document.rows, group.rows...)
		documents[group.copyPlace] = document
	}
	return documents, nil
}

func (r *CopiesReport) judge(ctx context.Context, q store.Queryer, groups []copyGroup, top int64) (goes []int64, err error) {
	addresses := make([]string, len(groups))
	for index, group := range groups {
		addresses[index] = group.document()
	}
	slices.Sort(addresses)
	documents, err := readDocumentRows(ctx, q, slices.Compact(addresses))
	if err != nil {
		return nil, err
	}
	for _, group := range groups {
		going, stays := judgeCopies(group.rows, documents[copyPlace{group.document(), group.kind}], top)
		goes = append(goes, going...)
		r.Goes[group.kind] += int64(len(going))
		for _, reason := range stays {
			kept, held := r.Stays[reason]
			if !held {
				kept = KeptCopies{Rows: CopyCounts{}, Example: group.id}
			}
			kept.Rows[group.kind]++
			r.Stays[reason] = kept
		}
	}
	return goes, nil
}

func highestSeq(ctx context.Context, q store.Queryer) (int64, error) {
	var top int64
	if err := q.QueryRow(ctx, `select coalesce(max(seq), 0) from graph_tuples`).Scan(&top); err != nil {
		return 0, fmt.Errorf("read the highest seq of graph_tuples: %w", err)
	}
	return top, nil
}

func copiesMayGo(ctx context.Context, q store.Queryer) error {
	var begun, ended, paused bool
	if err := q.QueryRow(ctx, `
		select coalesce(bool_or(f.started_at is not null), false), coalesce(bool_or(f.done_at is not null), false), c.paused
		from key_fill_control c left join key_fills f on f.table_name = 'graph_tuples'
		group by c.paused`).Scan(&begun, &ended, &paused); err != nil {
		return fmt.Errorf("read how far the key fill of graph_tuples is: %w", err)
	}
	switch {
	case ended:
		return nil
	case begun:
		return fmt.Errorf("%w: it has begun and not ended; start this command again once key_fills.done_at is set", ErrKeyFillHoldsCopies)
	case !paused:
		return fmt.Errorf("%w: it has not begun, and the key fills are not paused, so it could begin at any time; pause them, or start this command again once it has ended",
			ErrKeyFillHoldsCopies)
	}
	return nil
}

package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const compactTail = 2 * time.Minute

type compactRule struct {
	keep int
}

var tailRule = compactRule{}

// heldEditSQL selects the version and the time of the first stored edit that compaction leaves out so that
// the edits up to the end of the newest version stay apart from it, and no row where nothing is held. Its
// age stands in the text because readCompaction passes only the document and one argument.
var heldEditSQL = `
	select past.version, past.created_at from (` + firstEditPastVersionSQL + `
	) past
	where past.created_at >= now() - make_interval(secs => ` + strconv.Itoa(int(compactMaxTailAge/time.Second)) + `)
		and exists (select 1 from doc_updates kept where kept.artifact_id = $1 and kept.version < past.version)`

func (r compactRule) foldPointSQL() (string, any) {
	if r.keep > 0 {
		return `select (
			select version from doc_updates
			where artifact_id = $1 and version <= ` + headVersion + `
			order by version desc offset $2 limit 1
		)`, r.keep - 1
	}
	return `select max(version) from doc_updates
		where artifact_id = $1 and version <= ` + headVersion + `
			and created_at < now() - make_interval(secs => $2)
			and version < coalesce((select held.version from (` + heldEditSQL + `
			) held), ` + pastEveryEdit + `)`, compactTail.Seconds()
}

type compactOutcome int

const (
	compactNothing compactOutcome = iota
	compactCompacted
	compactDropped
	compactBusy
	compactUnfoldable
	compactElsewhere
)

type compactResult struct {
	outcome         compactOutcome
	deleted         int
	unfoldableRows  int
	unfoldableBytes int64
}

type rowVersion struct {
	version int64
	xmin    string
}

type foldedRow struct {
	rowVersion
	contentChanged bool
}

type compactFold struct {
	rows    []foldedRow
	bytes   int64
	state   []byte
	misread error
	landed  []guardedRange
}

func (f compactFold) point() rowVersion {
	return f.rows[len(f.rows)-1].rowVersion
}

func (f compactFold) unfoldable() compactResult {
	return compactResult{outcome: compactUnfoldable, unfoldableRows: len(f.rows), unfoldableBytes: f.bytes}
}

func (p *PgVersioned) compactRoom(ctx context.Context, room string, rule compactRule, wait bool) (compactResult, error) {
	if err := ctx.Err(); err != nil {
		return compactResult{}, err
	}
	pool, err := p.store.Pool.Compaction()
	if err != nil {
		return compactResult{}, err
	}
	refused := func(err error) (compactResult, error) {
		passed := p.passRoomLock(ctx, pool, room, wait)
		switch {
		case errors.Is(err, roomowner.ErrOwnedElsewhere):
			return compactResult{outcome: compactElsewhere}, passed
		case errors.Is(err, roomowner.ErrFenced):
			return compactResult{outcome: compactDropped}, passed
		case passed != nil:
			return compactResult{}, errors.Join(err, passed)
		}
		return compactResult{}, err
	}
	if _, err := p.judgeCompaction(ctx, pool, room); err != nil {
		return refused(err)
	}
	folded, ended, err := p.readCompaction(ctx, pool, room, rule)
	if err != nil {
		return refused(err)
	}
	if ended == compactUnfoldable {
		return folded.unfoldable(), p.passRoomLock(ctx, pool, room, wait)
	}
	if folded.rows == nil {
		return compactResult{outcome: ended}, p.passRoomLock(ctx, pool, room, wait)
	}
	var held roomowner.Held
	if folded.misread == nil {
		if held, err = p.takeCompactionRoom(ctx, pool, room); err != nil {
			return refused(err)
		}
		defer p.giveUpCompactedUnlessOpen(pool, room)
	}
	p.persistenceSeams.onCompactionFold(room)
	if folded.misread != nil {
		p.recordUnfoldable(room, folded.point(), folded.misread)
		return folded.unfoldable(), p.passRoomLock(ctx, pool, room, wait)
	}
	result, err := p.writeCompaction(ctx, pool, room, wait, held, folded)
	if err == nil && result.outcome == compactCompacted {
		p.forgetUnfoldable(room)
	}
	return result, err
}

func (p *PgVersioned) judgeCompaction(ctx context.Context, pool store.SeparatePool, room string) (roomowner.Claim, error) {
	var standing roomowner.Standing
	if err := runBackgroundTx(ctx, "read the owner of a document to compact", pool.Begin, func(ctx context.Context, tx pgx.Tx) (err error) {
		standing, err = roomowner.Read(ctx, tx, room)
		return err
	}); err != nil {
		return roomowner.Claim{}, err
	}
	return p.owners.JudgeStanding(ctx, standing)
}

func (p *PgVersioned) takeCompactionRoom(ctx context.Context, pool store.SeparatePool, room string) (roomowner.Held, error) {
	claim, err := p.judgeCompaction(ctx, pool, room)
	if err != nil {
		return roomowner.Held{}, err
	}
	var held roomowner.Held
	if err := runBackgroundTx(ctx, "take a document to compact", pool.Begin, func(ctx context.Context, tx pgx.Tx) (err error) {
		held, err = p.owners.Take(ctx, tx, claim)
		return err
	}); err != nil {
		p.owners.ForgetTake(held)
		return roomowner.Held{}, err
	}
	return held, nil
}

func (p *PgVersioned) giveUpCompactedUnlessOpen(pool store.SeparatePool, room string) {
	if p.openHere != nil && p.openHere(room) {
		return
	}
	ctx, cancel := duty.LeaseCall()
	defer cancel()
	if err := runBackgroundTx(ctx, "give up a compacted document", pool.Begin, func(ctx context.Context, tx pgx.Tx) error {
		return p.owners.Release(ctx, tx, room)
	}); err != nil {
		p.log().Warn("dispatch: give up a document that no room holds open", "room", room, "error", err)
	}
}

func (p *PgVersioned) passRoomLock(ctx context.Context, pool store.SeparatePool, room string, wait bool) error {
	if !wait {
		return nil
	}
	return p.withRoomTx(ctx, room, true, pool, store.ServerTransactionBound, func(_ context.Context, tx pgx.Tx) error {
		commitCtx, cancel := duty.LeaseCall()
		defer cancel()
		if err := tx.Commit(commitCtx); err != nil {
			return fmt.Errorf("pass the document room lock: %w", err)
		}
		return nil
	})
}

// compactionReadTimeout is the longest that one compaction reads and folds a document's history. It holds no lock that a
// write waits for.
const compactionReadTimeout = 5 * time.Minute

func (p *PgVersioned) readCompaction(ctx context.Context, pool store.SeparatePool, room string, rule compactRule) (compactFold, compactOutcome, error) {
	var folded compactFold
	var outcome compactOutcome
	err := store.Within(ctx, p.log(), compactionReadTimeout, "a compaction's read", func(ctx context.Context) (err error) {
		folded, outcome, err = p.readCompactionWithin(ctx, pool, room, rule)
		return err
	})
	return folded, outcome, err
}

func (p *PgVersioned) readCompactionWithin(ctx context.Context, pool store.SeparatePool, room string, rule compactRule) (compactFold, compactOutcome, error) {
	var folded compactFold
	ended := compactNothing
	var buffered [][]byte
	var readBack *crdt.Doc
	var cuts *guardedCuts
	var foldPoint int64
	foldRan := false
	defer func() {
		if buffered != nil {
			<-p.foldSlots
		}
	}()
	foldSnapshot := func(ctx context.Context, updates updateSource) error {
		p.persistenceSeams.onFold(room)
		foldRan = true
		var err error
		if folded.state, readBack, folded.misread, err = fold(ctx, updates, p.maxPendingItems); err != nil {
			return fmt.Errorf("fold compacted document updates: %w", err)
		}
		if folded.misread != nil || len(cuts.rows) == 0 {
			return nil
		}
		folded.state, folded.landed, err = cuts.keep(ctx, folded.state, readBack.StateVector())
		return err
	}
	read := func(ctx context.Context, tx pgx.Tx) error {
		query, argument := rule.foldPointSQL()
		var point *int64
		if err := tx.QueryRow(ctx, query, room, argument).Scan(&point); err != nil {
			return fmt.Errorf("read compaction fold point: %w", err)
		}
		if point == nil {
			return nil
		}
		rows, err := tx.Query(ctx, `
			select version, xmin::text, content_changed, octet_length(update)
			from doc_updates where artifact_id = $1 and version <= $2
			order by version asc
		`, room, *point)
		if err != nil {
			return fmt.Errorf("list compacted document updates: %w", err)
		}
		var toFold []foldedRow
		var total int64
		for rows.Next() {
			var row foldedRow
			var size int64
			if err := rows.Scan(&row.version, &row.xmin, &row.contentChanged, &size); err != nil {
				rows.Close()
				return fmt.Errorf("scan compacted document update: %w", err)
			}
			toFold = append(toFold, row)
			total += size
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("list compacted document updates: %w", err)
		}
		if len(toFold) < 2 {
			return nil
		}
		folded.rows = toFold
		folded.bytes = total
		if p.knownUnfoldable(room, folded.point()) {
			ended = compactUnfoldable
			return nil
		}
		cuts, err = readGuardedCuts(ctx, tx, room, *point)
		if err != nil {
			return err
		}
		through := persistence.Version(*point)
		foldPoint = *point
		if total > p.foldBuffer() {
			return foldSnapshot(ctx, storedUpdates(tx, room, through, cuts))
		}
		select {
		case p.foldSlots <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
		buffered = make([][]byte, 0, len(toFold))
		return eachUpdateThrough(ctx, tx, room, through, cuts, func(update []byte) error {
			buffered = append(buffered, update)
			return nil
		})
	}
	var err error
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= store.ServerTransactionBound {
		err = runBackgroundTx(ctx, "compaction read", func(ctx context.Context) (pgx.Tx, error) {
			return pool.Snapshot(ctx, 0)
		}, read)
	} else {
		err = func() error {
			tx, err := pool.Snapshot(ctx, compactionReadTimeout)
			if err != nil {
				return fmt.Errorf("begin compaction read: %w", err)
			}
			defer tx.Rollback(ctx)
			if err := read(ctx, tx); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}()
	}
	if err == nil && buffered != nil {
		err = foldSnapshot(ctx, memoryUpdates(buffered))
		buffered = nil
		<-p.foldSlots
	}
	switch {
	case errors.Is(err, ErrDocumentUnloadable):
		folded.misread = err
	case err != nil:
		return compactFold{}, compactNothing, err
	}
	if !foldRan || folded.misread != nil || len(cuts.parts) > 0 {
		return folded, ended, nil
	}
	merged, err := p.mergeDeleted(ctx, folded.state, readBack)
	if err != nil {
		if ctx.Err() != nil {
			return compactFold{}, compactNothing, fmt.Errorf("merge the deleted items of a compacted document: %w", err)
		}
		p.log().Warn(keptWithoutMerge, "room", room, "version", foldPoint, "error", err)
		return folded, ended, nil
	}
	folded.state = merged
	return folded, ended, nil
}

const keptWithoutMerge = "dispatch: a document's state does not read the same once its deleted items are merged; " +
	"compaction stores it without the merge"

func (p *PgVersioned) mergeDeleted(ctx context.Context, state []byte, readBack *crdt.Doc) ([]byte, error) {
	if parksOrGuards(readBack) {
		return state, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	before, err := contentOf(readBack)
	if errors.Is(err, ErrDocOutsideSchema) || errors.Is(err, ErrDocNewerContent) {
		return state, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the state: %w", err)
	}
	readBack = p.persistenceSeams.onHistoryMerge(readBack)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	crdt.RunGC(readBack)
	merged := crdt.EncodeStateAsUpdateV1(readBack, nil)
	readBack.Destroy()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	doc := newCappedDocumentCopy(p.maxPendingItems)
	if err := decodeStoredState(doc, merged); err != nil {
		return nil, fmt.Errorf("decode the merged state: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	after, err := contentOf(doc)
	if err != nil {
		return nil, fmt.Errorf("read the merged state: %w", err)
	}
	if err := before.differsFrom(after); err != nil {
		return nil, err
	}
	return merged, nil
}

type documentContent struct {
	snapshot *crdt.Snapshot
	tree     *pmdoc.Node
	margin   []byte
}

func contentOf(doc *crdt.Doc) (documentContent, error) {
	valid, err := treeOfUnshared(doc)
	if err != nil {
		return documentContent{}, err
	}
	margin, err := doc.GetMap(marksMapName).ToJSON()
	if err != nil {
		return documentContent{}, fmt.Errorf("read the margin records: %w", err)
	}
	return documentContent{snapshot: crdt.CaptureSnapshot(doc), tree: valid.Node(), margin: margin}, nil
}

func (c documentContent) differsFrom(other documentContent) error {
	switch {
	case !crdt.EqualSnapshots(c.snapshot, other.snapshot):
		return errors.New("the merged state holds other clocks or deleted ranges")
	case !c.tree.EqualWithBlockIDs(other.tree):
		return errors.New("the merged state reads as another tree")
	case !bytes.Equal(c.margin, other.margin):
		return errors.New("the merged state holds other margin records")
	}
	return nil
}

func (p *PgVersioned) writeCompaction(ctx context.Context, pool store.SeparatePool, room string, wait bool, held roomowner.Held, folded compactFold) (compactResult, error) {
	result := compactResult{outcome: compactDropped}
	point := folded.point()
	err := p.withRoomTx(ctx, room, wait, pool, store.ServerTransactionBound, func(ctx context.Context, tx pgx.Tx) error {
		if err := p.owners.Check(ctx, tx, held); errors.Is(err, roomowner.ErrFenced) {
			return nil
		} else if err != nil {
			return err
		}
		_, recovered, err := p.recoverPruneTx(ctx, tx, room)
		if err != nil {
			return err
		}
		if recovered {
			if err := tx.Commit(ctx); err != nil {
				return fmt.Errorf("commit recovered document prune: %w", err)
			}
			return nil
		}
		standing, err := standingRows(ctx, tx, room, point.version)
		if err != nil {
			return err
		}
		if !slices.EqualFunc(standing, folded.rows, func(stands rowVersion, read foldedRow) bool {
			return stands == read.rowVersion
		}) {
			return nil
		}
		var cursor int64
		if err := tx.QueryRow(ctx, `
			select coalesce((
				select doc_update_version from artifact_versions where artifact_id = $1 order by number desc limit 1
			), 0)
		`, room).Scan(&cursor); err != nil {
			return fmt.Errorf("read compactable document version cursor: %w", err)
		}
		contentChanged := false
		for _, row := range folded.rows {
			contentChanged = contentChanged || (row.version > cursor && row.contentChanged)
		}
		if len(folded.landed) > 0 {
			ended := landedMarksDelete(room, folded.landed)
			if _, err := tx.Exec(ctx, ended.sql, ended.args...); err != nil {
				return fmt.Errorf("%s: %w", ended.what, err)
			}
		}
		if _, err := tx.Exec(ctx, `
			update doc_updates set update = $3, content_changed = $4 where artifact_id = $1 and version = $2
		`, room, point.version, folded.state, contentChanged); err != nil {
			return fmt.Errorf("fold compacted document updates: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			delete from doc_updates where artifact_id = $1 and version < $2
		`, room, point.version); err != nil {
			return fmt.Errorf("delete compacted document updates: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			delete from doc_compaction_owed where artifact_id = $1
				and not exists (select 1 from doc_updates where artifact_id = $1 and version > $2)
		`, room, point.version); err != nil {
			return fmt.Errorf("delete compacted document's compaction entry: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit compact document: %w", err)
		}
		result = compactResult{outcome: compactCompacted, deleted: len(folded.rows) - 1}
		return nil
	})
	if errors.Is(err, errRoomLockBusy) {
		return compactResult{outcome: compactBusy}, nil
	}
	if err != nil {
		return compactResult{}, err
	}
	return result, nil
}

func standingRows(ctx context.Context, tx pgx.Tx, room string, version int64) ([]rowVersion, error) {
	rows, err := tx.Query(ctx, `
		select version, xmin::text from doc_updates
		where artifact_id = $1 and version <= $2
		order by version asc
	`, room, version)
	if err != nil {
		return nil, fmt.Errorf("reread compacted document updates: %w", err)
	}
	defer rows.Close()
	var standing []rowVersion
	for rows.Next() {
		var row rowVersion
		if err := rows.Scan(&row.version, &row.xmin); err != nil {
			return nil, fmt.Errorf("scan compacted document update: %w", err)
		}
		standing = append(standing, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reread compacted document updates: %w", err)
	}
	return standing, nil
}

func (p *PgVersioned) knownUnfoldable(room string, point rowVersion) bool {
	p.unfoldableMu.Lock()
	defer p.unfoldableMu.Unlock()
	known, ok := p.unfoldable[room]
	return ok && known == point
}

func (p *PgVersioned) recordUnfoldable(room string, point rowVersion, misread error) {
	p.unfoldableMu.Lock()
	known, ok := p.unfoldable[room]
	already := ok && known == point
	if !already {
		if p.unfoldable == nil {
			p.unfoldable = make(map[string]rowVersion)
		}
		p.unfoldable[room] = point
	}
	p.unfoldableMu.Unlock()
	if already {
		return
	}
	p.log().Warn(misreadWarning+"; compaction leaves them as stored",
		"room", room, "version", point.version, "error", misread)
}

func (p *PgVersioned) forgetUnfoldable(room string) {
	p.unfoldableMu.Lock()
	defer p.unfoldableMu.Unlock()
	delete(p.unfoldable, room)
}

func (p *PgVersioned) Compact(ctx context.Context, room string, keep int) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if keep <= 0 {
		return 0, nil
	}
	result, err := p.compactRoom(ctx, room, compactRule{keep: keep}, true)
	return result.deleted, err
}

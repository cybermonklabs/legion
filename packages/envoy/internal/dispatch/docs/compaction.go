package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/persistence"
)

const compactTail = 2 * time.Minute

type compactRule struct {
	keep int
}

var tailRule = compactRule{}

func (r compactRule) foldPointSQL() (string, any) {
	if r.keep > 0 {
		return `select (
			select version from doc_updates
			where artifact_id = $1 and version >= ` + historyFloor + ` and version <= ` + headVersion + `
			order by version desc offset $2 limit 1
		)`, r.keep - 1
	}
	return `select max(version) from doc_updates
		where artifact_id = $1 and version >= ` + historyFloor + ` and version <= ` + headVersion + `
			and created_at < now() - make_interval(secs => $2)`, compactTail.Seconds()
}

type compactOutcome int

const (
	compactNothing compactOutcome = iota
	compactCompacted
	compactDropped
	compactBusy
	compactUnfoldable
)

type compactResult struct {
	outcome compactOutcome
	deleted int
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
	state   []byte
	misread error
}

func (f compactFold) point() rowVersion {
	return f.rows[len(f.rows)-1].rowVersion
}

func (p *PgVersioned) compactRoom(ctx context.Context, room string, rule compactRule, wait bool) (compactResult, error) {
	if err := ctx.Err(); err != nil {
		return compactResult{}, err
	}
	pool, err := p.store.Pool.Compaction()
	if err != nil {
		return compactResult{}, err
	}
	folded, ended, err := p.readCompaction(ctx, pool, room, rule)
	if err != nil {
		if passed := p.passRoomLock(ctx, pool, room, wait); passed != nil {
			err = errors.Join(err, passed)
		}
		return compactResult{}, err
	}
	if folded.rows == nil {
		return compactResult{outcome: ended}, p.passRoomLock(ctx, pool, room, wait)
	}
	if p.duringCompactionFold != nil {
		p.duringCompactionFold(room)
	}
	if folded.misread != nil {
		p.recordUnfoldable(room, folded.point(), folded.misread)
		return compactResult{outcome: compactUnfoldable}, p.passRoomLock(ctx, pool, room, wait)
	}
	result, err := p.writeCompaction(ctx, pool, room, wait, folded)
	if err == nil && result.outcome == compactCompacted {
		p.forgetUnfoldable(room)
	}
	return result, err
}

func (p *PgVersioned) passRoomLock(ctx context.Context, pool *pgxpool.Pool, room string, wait bool) error {
	if !wait {
		return nil
	}
	return p.lockRoom(ctx, room, true, pool, func(*pgxpool.Conn) error { return nil })
}

func (p *PgVersioned) readCompaction(ctx context.Context, pool *pgxpool.Pool, room string, rule compactRule) (compactFold, compactOutcome, error) {
	var folded compactFold
	ended := compactNothing
	// The rows fold once the read's transaction has ended, so a fold holds no connection.
	if err := p.foldRead(ctx, pool, room, "compaction read", func(tx pgx.Tx) (foldLog, error) {
		ended = compactNothing
		query, argument := rule.foldPointSQL()
		var point *int64
		if err := tx.QueryRow(ctx, query, room, argument).Scan(&point); err != nil {
			return foldLog{}, fmt.Errorf("read compaction fold point: %w", err)
		}
		if point == nil {
			return foldLog{}, nil
		}
		rows, err := tx.Query(ctx, `
			select version, xmin::text, content_changed, octet_length(update)
			from doc_updates where artifact_id = $1 and version >= `+historyFloor+` and version <= $2
			order by version asc
		`, room, *point)
		if err != nil {
			return foldLog{}, fmt.Errorf("list compacted document updates: %w", err)
		}
		var listed []foldedRow
		var total int64
		for rows.Next() {
			var row foldedRow
			var size int64
			if err := rows.Scan(&row.version, &row.xmin, &row.contentChanged, &size); err != nil {
				rows.Close()
				return foldLog{}, fmt.Errorf("scan compacted document update: %w", err)
			}
			listed = append(listed, row)
			total += size
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return foldLog{}, fmt.Errorf("list compacted document updates: %w", err)
		}
		if len(listed) < 2 {
			return foldLog{}, nil
		}
		if p.knownUnfoldable(room, listed[len(listed)-1].rowVersion) {
			ended = compactUnfoldable
			return foldLog{}, nil
		}
		// No cuts: a compaction folds the guarded bytes raw, and each marker then names the fold
		// point's row, which keeps them (guardedCuts).
		return foldLog{through: persistence.Version(*point), rows: len(listed), bytes: total, compactionRows: listed}, nil
	}, func(snapshot foldLog, updates updateSource) error {
		folded.rows = snapshot.compactionRows
		var err error
		if folded.state, _, folded.misread, err = fold(updates, p.maxPendingItems); err != nil {
			return fmt.Errorf("fold compacted document updates: %w", err)
		}
		return nil
	}); err != nil {
		return compactFold{}, compactNothing, err
	}
	return folded, ended, nil
}

func (p *PgVersioned) writeCompaction(ctx context.Context, pool *pgxpool.Pool, room string, wait bool, folded compactFold) (compactResult, error) {
	result := compactResult{outcome: compactDropped}
	point := folded.point()
	err := p.lockRoom(ctx, room, wait, pool, func(conn *pgxpool.Conn) error {
		tx, err := conn.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin compact document: %w", err)
		}
		defer tx.Rollback(ctx)
		if err := lockDocumentRoom(ctx, tx, room); err != nil {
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
		if _, err := tx.Exec(ctx, `
			update doc_updates set update = $3, content_changed = $4 where artifact_id = $1 and version = $2
		`, room, point.version, folded.state, contentChanged); err != nil {
			return fmt.Errorf("fold compacted document updates: %w", err)
		}
		// Rows below the floor are a rebuild's superseded history, which the deleter takes in
		// bounded batches (deleteSupersededHistory); this one statement would take all of them.
		if _, err := tx.Exec(ctx, `
			delete from doc_updates where artifact_id = $1 and version >= `+historyFloor+` and version < $2
		`, room, point.version); err != nil {
			return fmt.Errorf("delete compacted document updates: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			delete from doc_compaction_owed where artifact_id = $1
				and not exists (select 1 from doc_updates where artifact_id = $1 and version >= `+historyFloor+` and version > $2)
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
		where artifact_id = $1 and version >= `+historyFloor+` and version <= $2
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

// Compact is ygo's VersionedPersistence compaction, under the keep-N rule: it folds the room's rows
// at or below the head into the keep-th newest of them (compactRoom), waiting for the room's lock.
// Dispatch schedules none of these; every compaction it runs is the tail rule's. An older build
// sharing the database runs its own binary's Compact, never this one. This stays for ygo's
// VersionedPersistence interface and for tests that ask for a fixed keep.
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

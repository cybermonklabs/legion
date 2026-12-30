package docs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// leaveDocumentIndex owes the document an index, wakes the pass at the commit, and owes the states of
// the document's checks: the trigger that owes them fires only for a write of their rows, and those
// keep the words from before the write until the pass.
func leaveDocumentIndex(ctx context.Context, tx pgx.Tx, artifactID string, rule int) error {
	return writeExec(ctx, tx, fmt.Sprintf("leave the block index of document %s to the pass", artifactID), leaveDocumentIndexStatement,
		artifactID, rule, BlockIndexOwedChannel)
}

var leaveDocumentIndexStatement = `
	with owing as (` + oweDocumentIndexStatement + ` returning artifact_id)
	select pg_notify($3, a.id::text),
	       check_states_owe(case when a.role = 'verification' or a.role is null and a.slug = 'verification-md' then a.issue_key end)
	from owing join artifacts a on a.id = owing.artifact_id
`

// BlockIndexOwedChannel names the document whose index a write left to the pass.
const BlockIndexOwedChannel = "dispatch_block_index_owed"

// blockIndexLoop is what the passes of one loop carry from one to the next.
type blockIndexLoop struct {
	service   *Service
	cursors   BlockIndexCursors
	logged    BlockIndexTick
	liveAhead liveAheadDocuments
}

func (s *Service) newBlockIndexLoop() *blockIndexLoop {
	return &blockIndexLoop{service: s, liveAhead: liveAheadDocuments{}}
}

func (l *blockIndexLoop) tick(ctx context.Context) time.Duration {
	var wait time.Duration
	wait, l.cursors = l.service.blockIndexTick(ctx, l.cursors, l.liveAhead, &l.logged)
	return wait
}

// passOverLeft indexes the documents that left names, and answers whether some of them need another pass.
func (l *blockIndexLoop) passOverLeft(ctx context.Context, left *LeftBlockIndexes) bool {
	named := left.take()
	tick := BlockIndexTick{Cursor: BlockIndexCursors{Unfinished: named}}
	if _, err := l.service.resumeUnfinished(ctx, &tick, l.liveAhead); err != nil {
		if ctx.Err() == nil {
			l.service.log().Error("dispatch: block index could not take the documents that writes left to it", "error", err)
		}
		left.add(named...)
		return true
	}
	left.add(tick.Cursor.Unfinished...)
	return len(tick.Cursor.Unfinished) > 0
}

// LeftBlockIndexes are the documents whose index a write left to the pass and that no pass of this
// process has taken yet. A name that BlockIndexOwedChannel loses costs its document only the wait for
// the next tick, which lists all that is owed.
type LeftBlockIndexes struct {
	mu        sync.Mutex
	documents map[string]struct{}
	wake      chan struct{}
}

func NewLeftBlockIndexes() *LeftBlockIndexes {
	return &LeftBlockIndexes{documents: map[string]struct{}{}, wake: make(chan struct{}, 1)}
}

// Notify takes the payload of BlockIndexOwedChannel.
func (l *LeftBlockIndexes) Notify(artifactID string) {
	l.add(artifactID)
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

func (l *LeftBlockIndexes) wakes() <-chan struct{} {
	if l == nil {
		return nil
	}
	return l.wake
}

func (l *LeftBlockIndexes) add(artifactIDs ...string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, id := range artifactIDs {
		l.documents[id] = struct{}{}
	}
}

func (l *LeftBlockIndexes) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	named := slices.Sorted(maps.Keys(l.documents))
	clear(l.documents)
	return named
}

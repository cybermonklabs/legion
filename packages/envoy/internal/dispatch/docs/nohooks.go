//go:build !testhooks

package docs

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/awareness"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/safedeletehooks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type roomSettleDue struct{}

func (*roomSettleDue) arm(clock.Clock, time.Duration) {}

type blockIndexSeams struct{}

func (*blockIndexSeams) afterWrite(_ string, result batchResult, err error) (batchResult, error) {
	return result, err
}

func (*blockIndexSeams) afterBatch(_ string, result batchResult) (batchResult, error) {
	return result, nil
}

type issueSeams struct{}

func (*issueSeams) beforeWake(string) {}

func (*issueSeams) afterMissingRecord(string) {}

func (*issueSeams) beforeSocketRecord(string) {}

type persistenceSeams struct{}

func (*persistenceSeams) onAppendCommit(string, []persistence.Version) {}

func (*persistenceSeams) onAppendCommitFailed(string, error) {}

func (*persistenceSeams) onAppendRollback(string, *pgxpool.Conn) {}

func (*persistenceSeams) onAppendRelease(string) {}

func (*persistenceSeams) onHistoryHeld(string) {}

func (*persistenceSeams) onPruneLock(string) {}

func (*persistenceSeams) onCompactionFold(string) {}

func (*persistenceSeams) onHistoryMerge(readBack *crdt.Doc) *crdt.Doc { return readBack }

func (*persistenceSeams) onFold(string) {}

type catchUpSeams struct{}

func (*catchUpSeams) noteRead(string) {}

func (*catchUpSeams) noteDecided(string) {}

type closeGateSeams struct{}

func (*closeGateSeams) onGateWait(string) {}

func (*closeGateSeams) countClosesOf(*Service) {}

func (*closeGateSeams) afterClose(_ string, err error) error { return err }

type deleteCloseSeams struct{}

func (*deleteCloseSeams) beforeDeleteClose(*safedeletehooks.Switches) {}

func (*deleteCloseSeams) afterDeleteCode(chosen deleteClose) deleteClose { return chosen }

type roundTripSeams struct{}

func (*roundTripSeams) onRoundTrip(time.Time, time.Time, bool) {}

// kept for one release: one-source-ref-repair
type oneSourceSeams struct{}

func (*oneSourceSeams) onSeedBatch(refs.OneSourceSeedBatch, *time.Duration) {}

type awarenessWindows struct{}

func (*Service) awarenessWindows() awarenessWindows { return awarenessWindows{} }

func (awarenessWindows) onWatch(string, *awareness.Awareness) {}

func (awarenessWindows) onSnapshot(string, *awareness.Awareness, []awarenessEntry) {}

func (awarenessWindows) onRecord(string, *awareness.Awareness, []awarenessEntry) {}

func (awarenessWindows) onAnswerRecord(string, *awareness.Awareness, []awarenessEntry) {}

func (awarenessWindows) onResolve(string, map[uint64]awarenessEntry) {}

func (awarenessWindows) onRaise(string, map[uint64]awarenessEntry) {}

func (*testHooks) nameSettlement(_ context.Context, _ *store.Pool, tx pgx.Tx, err error) (pgx.Tx, error) {
	return tx, err
}

func countDocumentRender(string) {}

func countStoredDecode(int) {}

func countBlockReadBack() {}

func (*Service) pauseBeforeToken(context.Context, string) {}

func (*Service) pauseAfterTokenRead(context.Context, string) {}

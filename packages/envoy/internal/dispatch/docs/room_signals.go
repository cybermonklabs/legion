package docs

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
)

// RoomSignals is what a transaction that no ledger knows announced to the rooms of its documents,
// for its writer to publish once that transaction's commit has returned
// (Service.PublishRoomSignals). A ledger's commit publishes the signals of the transaction it
// knows, so such a transaction is handed the zero value, which publishes nothing.
type RoomSignals struct {
	signals []roombus.Signal
}

// PublishRoomSignals tells the document rooms of every process, this one included, what a committed
// transaction announced. A change that rolled back must reach no room, so call it only once the
// commit has returned. It never blocks.
func (s *Service) PublishRoomSignals(sent RoomSignals) {
	for _, signal := range sent.signals {
		switch signal.Change {
		case roombus.ChangeHead:
			countRoomSyncSends(s.metered.syncSends, documentHeadChannel, 1)
			countRoomSyncSends(s.metered.syncSends, documentChangedChannel, 1)
		case roombus.ChangeRemoved, roombus.ChangeRetired:
			countRoomSyncSends(s.metered.syncSends, documentRemovedChannel, 1)
		}
		if signal.Change != roombus.ChangeHead {
			s.Signalled(context.Background(), signal)
		}
		s.roomBus.PublishSignal(signal)
	}
}

// IssueOpenChanged records that the ledger's transaction closed or reopened each issue of keys. Its
// commit sends one signal for each issue, however often the transaction names it.
func (l *Ledger) IssueOpenChanged(keys ...string) {
	for _, key := range keys {
		signal := roombus.Signal{Change: roombus.ChangeIssue, Issue: key}
		if !slices.Contains(l.signals, signal) {
			l.signals = append(l.signals, signal)
		}
	}
}

func (l *Ledger) publishSignals() {
	l.service.PublishRoomSignals(RoomSignals{signals: l.signals})
	l.signals = nil
}

func handRoomSignals(ctx context.Context, tx pgx.Tx, signal roombus.Signal) RoomSignals {
	ledger := ledgerFrom(ctx)
	if ledger == nil || tx == nil || !ledger.knows(tx) {
		return RoomSignals{signals: []roombus.Signal{signal}}
	}
	ledger.signals = append(ledger.signals, signal)
	return RoomSignals{}
}

func headSignal(room string, generation, head int64) roombus.Signal {
	return roombus.Signal{Room: room, Change: roombus.ChangeHead, Generation: generation, Head: uint64(head)}
}

func (p *PgVersioned) publishDocumentHead(room string, generation, head int64) {
	p.countDocumentChange()
	p.roomBus.PublishSignal(headSignal(room, generation, head))
}

func AnnounceDocumentRemoved(ctx context.Context, tx pgx.Tx, artifactID string) (RoomSignals, error) {
	if err := writeExec(ctx, tx, writeRoomStateWhat+" and announce the document's removal",
		announceDocumentRemovedStatement, artifactID, artifactID); err != nil {
		return RoomSignals{}, err
	}
	return handRoomSignals(ctx, tx, roombus.Signal{Room: artifactID, Change: roombus.ChangeRemoved}), nil
}

func announceDocumentRetired(ctx context.Context, tx pgx.Tx, artifactID string) (RoomSignals, error) {
	if err := writeExec(ctx, tx, "announce the document's retirement", announceDocumentRetiredStatement, artifactID); err != nil {
		return RoomSignals{}, err
	}
	return handRoomSignals(ctx, tx, roombus.Signal{Room: artifactID, Change: roombus.ChangeRetired}), nil
}

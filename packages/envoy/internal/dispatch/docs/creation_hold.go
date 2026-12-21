package docs

import (
	"cmp"
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/creationhold"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A server write that would give a document whose landed content holds no widened content its
// first (pmdoc.ContentSince, read off the tree the write decoded before it) reads the creation
// hold, creationhold.Read, in its own transaction before it raises the document's read floor:
// applyLiveOperation for every joined write, SeedText for a new document's seed, and
// RebuildDocument for a rebuild from supplied Markdown. A hold refuses the write with the hold
// (creationhold.HeldError), a read that fails refuses it with that failure (creationhold.ErrUnread),
// and either way nothing is stored and no floor is left. An allowed write's commit writes the
// landing line with the rows and numbers the read saw (Ledger.landFirstWidenedContent).

// CreationHoldRead is one of the three reads the creation hold is made of, numbered as
// creationhold.ReadFailing numbers them, which FailCreationHoldRead makes fail.
type CreationHoldRead int32

const (
	// CreationHoldFleetRead is the read of the live server processes (processes.Live).
	CreationHoldFleetRead CreationHoldRead = iota + 1
	// CreationHoldDeclarationsRead is the read of the Legion daemons' recorded declarations.
	CreationHoldDeclarationsRead
	// CreationHoldSettingsRead is the read of the daemons legion_settings names.
	CreationHoldSettingsRead
)

// FailCreationHoldRead makes the next read of the creation hold this service makes, whichever
// writer makes it, fail at read, once. It answers ErrTestHooksOff where the service carries no
// test hooks (Deps.TestHooks).
func (s *Service) FailCreationHoldRead(read CreationHoldRead) error {
	if s.hooks == nil {
		return ErrTestHooksOff
	}
	s.creationHoldFault.Store(int32(read))
	return nil
}

// creationHoldFailAt is the read of the creation hold this service's next read fails
// (creationhold.ReadFailing): the one a test armed (FailCreationHoldRead), for that read alone,
// and 0, none, where no test armed one.
func (s *Service) creationHoldFailAt() int {
	return int(s.creationHoldFault.Swap(0))
}

// judgeFirstWidenedContent answers a write that would give artifactID's document its first
// widened content by hold, the creation hold its transaction q read, and err, that read's failure:
// err where the read failed, the hold's refusal where it holds creation (CreationHeldError), and
// nil where it allows it, after which the transaction's commit writes the landing line
// (landFirstWidenedContent), at the time after the read, naming the route the request came by,
// or fallback for a write no route makes.
func (s *Service) judgeFirstWidenedContent(ctx context.Context, q store.Queryer, artifactID, fallback string, hold creationhold.Hold, err error) error {
	if err != nil {
		return err
	}
	if err := hold.Err(); err != nil {
		return &CreationHeldError{error: err, Through: q}
	}
	ledgerFrom(ctx).landFirstWidenedContent(artifactID, cmp.Or(accesslog.RouteOf(ctx), fallback), s.clock.Now(), hold)
	return nil
}

// CreationHeldError is a write the creation hold refused (a creationhold.HeldError, which it
// unwraps to), with Through, the transaction that read the hold. The caller's answer reads what
// its caller may be shown of the hold through it: that transaction holds the request's connection
// of the pool until the answer is written, and a second connection is refused (poolguard).
type CreationHeldError struct {
	error
	Through store.Queryer
}

func (e *CreationHeldError) Unwrap() error { return e.error }

// refuseFlooredReplacement refuses a whole-document replacement of artifactID's document, read
// through q, where the document has a read floor or current, the tree the replacement read (nil
// for a repair), holds widened content. A page that cannot read such a document, of the release
// before this one or of either release while both serve, offers that replacement as its repair,
// and the repair would delete what the document holds. So it is refused with the roll's conflict
// while the creation hold shows the roll, and with the hold read's failure where that read fails,
// whether or not the replacement names a precondition. At any time it is refused with the roll's
// conflict where a page sent it naming no precondition (fromPage, not conditioned): the release
// before this one's page resends a refused repair for up to a day, which would otherwise land
// after the roll forward, while this release's page names a precondition for a document it can
// read and an agent's replacement comes from no page.
func (s *Service) refuseFlooredReplacement(ctx context.Context, q store.Queryer, artifactID string, current *pmdoc.Node, conditioned, fromPage bool) error {
	if pmdoc.ContentSince(current) == 0 {
		floor, err := readFloorIn(ctx, q, artifactID)
		if err != nil || floor == 0 {
			return err
		}
	}
	rolled := func(at time.Time) error {
		return &CreationHeldError{error: &creationhold.HeldError{Hold: creationhold.Hold{At: at, Roll: true}}, Through: q}
	}
	if fromPage && !conditioned {
		return rolled(s.clock.Now())
	}
	hold, err := creationhold.ReadFailing(ctx, q, pmdoc.SchemaVersion(), s.clock.Now(), s.creationHoldFailAt())
	if err != nil {
		return err
	}
	if hold.Roll {
		return rolled(hold.At)
	}
	return nil
}

// revision is the build a line of this service names: the commit the image build stamped
// (Deps.BuildCommit), or what buildversion answers for any other build, as the storage guard's
// line names it.
func (s *Service) revision() string {
	return cmp.Or(s.buildCommit, buildversion.String())
}

// firstWidenedLanding is the first widened content a transaction gives a document, as the read of
// the creation hold that allowed it saw the hold.
type firstWidenedLanding struct {
	artifactID, writer string
	at                 time.Time
	hold               creationhold.Hold
}

// landFirstWidenedContent records that this transaction gives artifactID's document its first
// widened content, which writer wrote after hold, read at, allowed it: its commit writes the
// landing line (writeLandings). A second write of the same document in the transaction starts
// from that content, reads no hold and records nothing.
func (l *Ledger) landFirstWidenedContent(artifactID, writer string, at time.Time, hold creationhold.Hold) {
	if l == nil {
		return
	}
	for _, landed := range l.landings {
		if landed.artifactID == artifactID {
			return
		}
	}
	l.landings = append(l.landings, firstWidenedLanding{artifactID: artifactID, writer: writer, at: at, hold: hold})
}

// writeLandings writes, once this transaction has committed, the landing line of each document it
// gave its first widened content (creationhold.WriteLanding), to the service's landing logger.
func (l *Ledger) writeLandings() {
	for _, landed := range l.landings {
		creationhold.WriteLanding(l.service.landingLines(), l.service.revision(), landed.writer, landed.at, landed.hold)
	}
	l.landings = nil
}

// landingLines is the logger a landing line of the service is written to: Deps.LandingLog, or the
// service's own (log) where New was handed none.
func (s *Service) landingLines() *slog.Logger {
	if s != nil && s.landingLog != nil {
		return s.landingLog
	}
	return s.log()
}

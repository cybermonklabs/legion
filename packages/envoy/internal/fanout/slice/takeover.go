package slice

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrLossSign ends Take where ctx ends while a note of a loss sign stands, or while the look is not answered.
var ErrLossSign = errors.New("slice: a store shows a sign of loss")

// ErrLogSettings ends Take where ctx ends while the log's settings allow a removal other than by age.
var ErrLogSettings = errors.New("slice: the log's settings let it lose messages")

// Kept reads what a former owner has stored of a slice, and writes what a takeover must settle before a copy
// or a place: the stores' loss values, the place after a recovery, and a note of a loss sign. *state.State is
// one.
type Kept interface {
	Signs
	PlaceTimes
	ReadLoss(ctx context.Context, store string) (native.FanoutLoss, uint64, error)
	WriteLoss(ctx context.Context, store string, loss native.FanoutLoss, revision uint64) (state.Answer, error)
	WritePlace(ctx context.Context, slice int, place native.FanoutPlace, owner state.Owner) (state.Answer, error)
	ReadPlace(ctx context.Context, slice int) (native.FanoutPlace, uint64, error)
	Rows(ctx context.Context, slice int) iter.Seq2[state.Entry, error]
}

// Look judges the log at a slice's place, at the numbers that the slice knows, at the last one that the log's
// loss value has proved and at a behind mark; *look.Log is one.
type Look interface {
	Number(ctx context.Context, known look.Known) (look.Verdict, error)
	Compare(ctx context.Context, known func(look.Lead) []look.Known) (look.Compared, error)
	Limit(ctx context.Context, through uint64, at time.Time) (look.Known, look.Verdict, error)
	Mark(ctx context.Context, mark look.Known, place look.Place) (look.Look, error)
	Place(ctx context.Context, place look.Place) (look.Look, error)
	Start(ctx context.Context, entries look.Entries) (look.Start, error)
}

// Entries gives the stored list entries that a slice starts from, as the session records keep them: for each
// session of the slice, for each name whose replacement chain can lead into it, and for each name to which a
// handover of such a session leads, the newest entry at or below place, and every one above it that the records
// name. An error with an Unread() []string method names the sessions for which an entry could not be read,
// beside the entries that could.
type Entries interface {
	Entries(ctx context.Context, slice int, logID string, place uint64) ([]StoredList, error)
}

// Takeover is what Take reads from. Claim gives the slice's claim once its write has been answered. Look
// gives the look at the log under the identity that Take found. History is asked for a session whose row
// names only lists above the place, and for one whose row names a handover that Entries lacks; its error can
// name unread sessions as that of Entries does. Lists reads the entry that a row names and Entries lacks.
// Waits, which can be nil, hears what the slice owes as far as it is known before a Runner can answer, each time
// that Take comes further or tries again: with the cause in Stopped while Take waits for one. Finds, which can
// be nil too, hears each fault that Take meets, since no Runner counts it.
type Takeover struct {
	Claim          func(ctx context.Context, slice int) (state.Owner, error)
	Kept           Kept
	Look           func(stores Stores) Look
	History        History
	AnyEntry       look.Entries
	Entries        Entries
	Lists          ListDecoder
	Log, Mailboxes jetstream.JetStream
	Waits          func(Owing)
	Finds          func(Fault)
}

// Fault is a fault of fan-out's own state that a takeover meets.
type Fault int

const (
	// FormRefused is a stored row, mark or place that its own form refuses.
	FormRefused Fault = iota + 1
	// PlaceLost is a slice without a place that is no new slice.
	PlaceLost
)

func (d Takeover) finds(fault Fault) {
	if d.Finds != nil {
		d.Finds(fault)
	}
}

// Take claims a slice and reads what Run starts from. It reads nothing before the claim is answered: what a
// former owner stores between a reading and the claim would stay hidden from this one. Before a copy or a
// place can be written, it gives each store that needs one its loss value, and after a recovery it writes the
// slice's place anew. While the log's settings are unsafe, or a note of a loss sign stands, it says so in the
// slice's place, waits, and goes on by itself. It returns ErrStoreChanged where a store changes meanwhile.
func Take(ctx context.Context, cfg Config, d Takeover) (Start, error) {
	cfg = cfg.withDefaults()
	owner, err := d.Claim(ctx, cfg.Slice)
	if err != nil {
		return Start{}, err
	}
	start := Start{Owner: owner, Taken: time.Now()}
	start.steps.began = start.Taken
	if start.entries, err = newEntries(d.Mailboxes, cfg.Slice); err != nil {
		return Start{}, err
	}
	if start.bucket, err = bucketID(ctx, d); err != nil {
		return Start{}, err
	}
	if err := start.readPlace(ctx, cfg, d); err != nil {
		return Start{}, err
	}
	start.tell(d, "")
	log, err := start.awaitSettings(ctx, cfg, d)
	if err != nil {
		return Start{}, err
	}
	start.tell(d, "")
	start.LogTime = log.at.Add(-time.Since(start.Taken))
	if err := start.awaitLosses(ctx, cfg, d); err != nil {
		return Start{}, err
	}
	start.steps.done("stores")
	if err := start.readKept(ctx, cfg, d); err != nil {
		return Start{}, err
	}
	start.steps.done("rows")
	if err := start.awaitLook(ctx, cfg, d); err != nil {
		return Start{}, err
	}
	start.tell(d, "")
	start.dropEarlierStays()
	if err := start.oweUnderUnknownLog(ctx, d); err != nil {
		return Start{}, err
	}
	if err := start.readAges(ctx, cfg, d); err != nil {
		return Start{}, err
	}
	start.steps.done("ages")
	slog.InfoContext(ctx, "fanout: a slice is taken and begins", "slice", cfg.Slice, "log_seq", start.Place.LogSeq, "log_last", start.logLast,
		"rows", len(start.Rows), "lists", len(start.Lists), "copies", len(start.copies), "compared", len(start.compared), slog.GroupAttrs("took_ms", start.steps.took...))
	return start, nil
}

func (s *Start) readPlace(ctx context.Context, cfg Config, d Takeover) error {
	place, revision, err := d.Kept.ReadPlace(ctx, cfg.Slice)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		return nil
	case err != nil && revision != 0:
		slog.ErrorContext(ctx, "fanout: a slice's place is not readable, so the slice waits", "slice", cfg.Slice, "revision", revision, "error", err)
		d.finds(FormRefused)
		return err
	case err != nil:
		return err
	}
	s.Place, s.placed = place, true
	s.written, err = d.Kept.PlaceWritten(ctx, cfg.Slice)
	return err
}

func (s *Start) readKept(ctx context.Context, cfg Config, d Takeover) error {
	for {
		s.Rows, s.Behind, s.markWritten = make(map[string]Row), make(map[string]native.FanoutBehind), make(map[string]time.Time)
		err := s.readRows(ctx, cfg, d)
		if !errors.Is(err, state.ErrReadCutShort) {
			return err
		}
		slog.WarnContext(ctx, "fanout: a pass over a slice's rows was cut short and starts again", "slice", cfg.Slice, "error", err)
		select {
		case <-time.After(cfg.RetryEvery):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (s *Start) readRows(ctx context.Context, cfg Config, d Takeover) error {
	for entry, err := range d.Kept.Rows(ctx, cfg.Slice) {
		switch {
		case err != nil:
			return err
		case entry.Kind == state.BehindEntry && entry.Err != nil:
			slog.ErrorContext(ctx, "fanout: a mark is not readable, so its slice waits",
				"slice", cfg.Slice, "session", entry.Session, "revision", entry.Revision, "error", entry.Err)
			d.finds(FormRefused)
			return fmt.Errorf("slice: the mark of %s on revision %d: %w", entry.Session, entry.Revision, entry.Err)
		case entry.Kind == state.BehindEntry && entry.Ended:
			delete(s.Behind, entry.Session)
		case entry.Kind == state.BehindEntry:
			s.Behind[entry.Session], s.markWritten[entry.Session] = entry.Behind, entry.Written
		case entry.Err != nil:
			slog.ErrorContext(ctx, "fanout: a row is not readable and counts as missing",
				"slice", cfg.Slice, "session", entry.Session, "revision", entry.Revision, "error", entry.Err)
			d.finds(FormRefused)
			s.Rows[entry.Session] = Row{Revision: entry.Revision}
		default:
			s.Rows[entry.Session] = Row{Row: entry.Row, Revision: entry.Revision}
		}
	}
	return nil
}

func (s *Start) lookAtPlace(ctx context.Context, cfg Config, d Takeover, judge Look) (*native.FanoutSign, error) {
	logID, mailboxID := s.Stores.Log.ID(), s.Stores.Mailboxes.ID()
	if sign, err := s.lookAtLimit(ctx, judge); err != nil || sign != nil {
		return sign, err
	}
	if !s.placed {
		return nil, s.begin(ctx, cfg, d, judge)
	}
	if s.Place.LogID != logID || s.Place.MailboxID != mailboxID {
		if err := s.resumePlace(ctx, cfg, d); err != nil {
			return nil, err
		}
	}
	at, err := judge.Place(ctx, look.Place{
		Known: look.Known{LogID: s.Place.LogID, Seq: s.Place.LogSeq, StoredAt: s.Place.LogAt}, EmptyAt: s.Place.EmptyAt,
	})
	switch {
	case err != nil:
		return nil, err
	case at.Verdict == look.Uncounted:
		return nil, ErrStoreChanged
	case at.Verdict == look.Sign:
		return signOfPlace(s.Place, at.Store, nil), nil
	}
	s.Unread = at.Unread
	return s.lookFromStart(ctx, judge)
}

func (s *Start) lookFromStart(ctx context.Context, judge Look) (*native.FanoutSign, error) {
	start := look.StartOf(s.Place)
	if start.Seq == s.Place.LogSeq {
		return nil, nil
	}
	if start.Seq == s.Stores.Log.LossThrough {
		start.StoredAt = 0
	}
	at, err := judge.Place(ctx, look.Place{Known: start})
	switch {
	case err != nil:
		return nil, err
	case at.Verdict == look.Uncounted:
		return nil, ErrStoreChanged
	case at.Verdict == look.Sign:
		return signAt(start, ""), nil
	}
	s.Unread = at.Unread
	return nil, nil
}

func (s *Start) lookAtLimit(ctx context.Context, judge Look) (*native.FanoutSign, error) {
	log := s.Stores.Log
	s.limit = nil
	if start := look.StartOf(s.Place); log.LossThrough == 0 || s.placed && s.Place.LogID == log.ID() &&
		(start.Seq > log.LossThrough || start.Seq == log.LossThrough && start.Seq == s.Place.LogSeq) {
		return nil, nil
	}
	stands, sign, err := log.atLimit(ctx, judge)
	s.limit = stands
	return sign, err
}

// atLimit compares the last number that the log's loss value has proved. It gives the message that stands there, or the
// note of a loss.
func (s Store) atLimit(ctx context.Context, judge Look) (*look.Known, *native.FanoutSign, error) {
	stands, verdict, err := judge.Limit(ctx, s.LossThrough, s.At)
	switch {
	case err != nil:
		return nil, nil, err
	case verdict == look.Sign:
		return nil, signAt(look.Known{LogID: s.ID(), Seq: s.LossThrough, StoredAt: s.At.UnixNano()}, ""), nil
	case verdict == look.NoLoss:
		return &stands, nil, nil
	}
	return nil, nil, nil
}

func (s *Start) dropEarlierStays() {
	newest := newestPassed(s.Lists, s.Place.LogSeq)
	for session, mark := range s.Behind {
		list, ok := newest[session]
		switch {
		case !ok || list.Entry.Change == mark.Change:
		case mark.OwesSince == 0:
			delete(s.Behind, session)
		case list.Raw != nil:
			s.Behind[session] = native.FanoutBehind{
				LogID: s.Place.LogID, LogSeq: max(look.StartOf(s.Place).Seq+1, list.firstSeq()), List: list.Raw, ListLogSeq: list.Entry.Seq, ListLogID: s.Place.LogID,
				ListWriteID: list.Entry.WriteID, ListCountFrom: list.firstSeq(), Change: list.Entry.Change, Reason: mark.Reason, OwesSince: mark.OwesSince,
			}
		}
	}
}

// oweUnderUnknownLog sends each mark that counts under a log that the present one does not name, as after two
// recoveries, to the log's first message, by the lists that stand there. Its session is owed the gap, unless the log
// still holds everything from the marked message on. A mark that counts past what the present log has in common with
// the one before it owes the gap too: other messages can stand where counted ones were lost.
func (s *Start) oweUnderUnknownLog(ctx context.Context, d Takeover) error {
	var first *route.Message
	for session, mark := range s.Behind {
		of, complete := look.ParseIdentity(mark.LogID)
		through, known := s.Stores.Log.Bound(of)
		if known = known && complete; known && !countsPast(mark, through) {
			continue
		}
		if first == nil {
			m, err := firstMessage(ctx, d)
			if err != nil {
				return err
			}
			first = &m
		}
		if known || first.StoredAt == 0 || mark.LogAt < first.StoredAt {
			since := (&behind{mark: mark, written: s.markWritten[session]}).owedSince().Since
			mark.OwesSince = min(cmp.Or(mark.OwesSince, since), since)
		}
		if !known {
			mark.LogID, mark.LogSeq, mark.LogAt = s.Stores.Log.ID(), first.Seq, first.StoredAt
		}
		s.Behind[session] = mark
	}
	return nil
}

func countsPast(mark native.FanoutBehind, through uint64) bool {
	return mark.NewSession != nil && slices.ContainsFunc(mark.NewSession.Counts[:], func(name native.FanoutNameCount) bool {
		return name.Count > 0 && name.LastSeq > through
	})
}

// firstMessage is the log's first message by one read, since it can end between two. Of an empty log it gives the
// first number alone.
func firstMessage(ctx context.Context, d Takeover) (route.Message, error) {
	m, err := look.NewStreamLeader(d.Log, bus.Stream).Since(ctx, time.Unix(0, 0))
	if !errors.Is(err, nats.ErrMsgNotFound) {
		return m, err
	}
	log, err := storeOf(ctx, d.Log, bus.Stream)
	return route.Message{Seq: max(log.first, 1)}, err
}

func (s *Start) readAges(ctx context.Context, cfg Config, d Takeover) error {
	for {
		ages, err := readAges(ctx, d.Kept, clockNow())
		if err == nil {
			var next route.Message
			if next, err = messageAt(ctx, d, look.StartOf(s.Place).Seq+1); err == nil {
				s.ages, s.next = ages, next.StoredAt
				return nil
			}
		}
		slog.WarnContext(ctx, "fanout: when the places were last written is not readable", "slice", cfg.Slice, "error", err)
		if err := pause(ctx, cfg.RetryEvery); err != nil {
			return err
		}
	}
}

func newestPassed(lists []StoredList, place uint64) map[string]StoredList {
	newest := make(map[string]StoredList)
	for _, list := range lists {
		if list.Entry.Seq <= place && list.Entry.Seq >= newest[list.Entry.Session].Entry.Seq {
			newest[list.Entry.Session] = list
		}
	}
	return newest
}

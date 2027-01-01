package slice

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/look"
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
// session of the slice, and for each name whose replacement chain can lead into it, the newest entry at or
// below place, and every one above it that the records name. An error with an Unread() []string method names
// the sessions for which an entry could not be read, beside the entries that could.
type Entries interface {
	Entries(ctx context.Context, slice int, logID string, place uint64) ([]StoredList, error)
}

// Takeover is what Take reads from. Claim gives the slice's claim once its write has been answered. Look
// gives the look at the log under the identity that Take found. History is asked for a session whose row
// names only lists above the place; its error can name unread sessions as that of Entries does. Lists reads the
// entry that a row names and Entries lacks.
type Takeover struct {
	Claim          func(ctx context.Context, slice int) (state.Owner, error)
	Kept           Kept
	Look           func(stores Stores) Look
	History        History
	AnyEntry       look.Entries
	Entries        Entries
	Lists          ListDecoder
	Log, Mailboxes jetstream.JetStream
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
	if start.entries, err = newEntries(d.Mailboxes, cfg.Slice); err != nil {
		return Start{}, err
	}
	if start.bucket, err = bucketID(ctx, d); err != nil {
		return Start{}, err
	}
	if err := start.readPlace(ctx, cfg, d); err != nil {
		return Start{}, err
	}
	log, err := start.awaitSettings(ctx, cfg, d)
	if err != nil {
		return Start{}, err
	}
	start.LogTime = log.at.Add(-time.Since(start.Taken))
	if start.Stores, err = settleLosses(ctx, cfg, d); err != nil {
		return Start{}, err
	}
	if err := start.readKept(ctx, cfg, d); err != nil {
		return Start{}, err
	}
	if err := start.awaitLook(ctx, cfg, d); err != nil {
		return Start{}, err
	}
	start.dropEarlierStays()
	slog.InfoContext(ctx, "fanout: a slice is taken and begins", "slice", cfg.Slice, "log_seq", start.Place.LogSeq, "log_last", start.logLast)
	return start, nil
}

func (s *Start) readPlace(ctx context.Context, cfg Config, d Takeover) error {
	place, _, err := d.Kept.ReadPlace(ctx, cfg.Slice)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		return nil
	case err != nil:
		return err
	}
	s.Place, s.placed = place, true
	return nil
}

func (s *Start) readKept(ctx context.Context, cfg Config, d Takeover) error {
	for {
		s.Rows, s.Behind = make(map[string]Row), make(map[string]native.FanoutBehind)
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
			return fmt.Errorf("slice: the mark of %s on revision %d: %w", entry.Session, entry.Revision, entry.Err)
		case entry.Kind == state.BehindEntry && entry.Ended:
			delete(s.Behind, entry.Session)
		case entry.Kind == state.BehindEntry:
			s.Behind[entry.Session] = entry.Behind
		case entry.Err != nil:
			slog.ErrorContext(ctx, "fanout: a row is not readable and counts as missing",
				"slice", cfg.Slice, "session", entry.Session, "revision", entry.Revision, "error", entry.Err)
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
		return signAt(look.Known{LogID: logID, Seq: max(s.Place.LogSeq, 1), StoredAt: cmp.Or(s.Place.LogAt, at.Store.At.UnixNano())}, "", nil), nil
	}
	s.Unread = at.Unread
	return nil, nil
}

func (s *Start) lookAtLimit(ctx context.Context, judge Look) (*native.FanoutSign, error) {
	log := s.Stores.Log
	s.limit = nil
	if log.LossThrough == 0 || s.placed && s.Place.LogID == log.ID() && s.Place.LogSeq >= log.LossThrough {
		return nil, nil
	}
	stands, verdict, err := judge.Limit(ctx, log.LossThrough, log.At)
	switch {
	case err != nil:
		return nil, err
	case verdict == look.Sign:
		return signAt(look.Known{LogID: log.ID(), Seq: log.LossThrough, StoredAt: log.At.UnixNano()}, "", nil), nil
	case verdict == look.NoLoss:
		s.limit = &stands
	}
	return nil, nil
}

func (s *Start) dropEarlierStays() {
	newest := newestPassed(s.Lists, s.Place.LogSeq)
	for session, mark := range s.Behind {
		if list, ok := newest[session]; ok && list.Entry.Change != mark.Change {
			delete(s.Behind, session)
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

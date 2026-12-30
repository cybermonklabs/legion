package slice

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrLossSign ends Take where the log no longer holds the message at the slice's place, or has lost some that
// came after it. Nothing may be copied or passed until the loss is settled.
var ErrLossSign = errors.New("slice: the log shows a sign of loss at the slice's place")

// ErrLogSettings ends Take where the log's settings allow a removal other than by age.
var ErrLogSettings = errors.New("slice: the log's settings let it lose messages")

// Kept reads what a former owner has stored of a slice; *state.State is one.
type Kept interface {
	ReadPlace(ctx context.Context, slice int) (native.FanoutPlace, uint64, error)
	Rows(ctx context.Context, slice int) iter.Seq2[state.Entry, error]
}

// Look judges the log at a slice's place; *look.Log is one.
type Look interface {
	Place(ctx context.Context, place look.Place) (look.Look, error)
	Start(ctx context.Context, entries look.Entries) (look.Start, error)
}

// Entries gives the stored list entries that a slice starts from, as the session records keep them: for each
// session of the slice, and for each name whose replacement chain can lead into it, the newest entry at or
// below place, and every one above it that the records name.
type Entries interface {
	Entries(ctx context.Context, slice int, logID string, place uint64) ([]StoredList, error)
}

// Takeover is what Take reads from. Claim gives the slice's claim once its write has been answered.
type Takeover struct {
	Claim          func(ctx context.Context, slice int) (state.Owner, error)
	Kept           Kept
	Look           Look
	AnyEntry       look.Entries
	Entries        Entries
	Log, Mailboxes jetstream.JetStream
}

// Take claims a slice and reads what Run starts from. It reads nothing before the claim is answered: what a
// former owner stores between a reading and the claim would stay hidden from this one. It writes nothing. It
// returns ErrLogSettings before it reads anything of the slice, ErrLossSign where the look at the place shows
// a loss, and ErrStoreChanged where the place names another log or other mailboxes than those that stand.
func Take(ctx context.Context, cfg Config, d Takeover) (Start, error) {
	cfg = cfg.withDefaults()
	owner, err := d.Claim(ctx, cfg.Slice)
	if err != nil {
		return Start{}, err
	}
	start := Start{Owner: owner, Taken: time.Now()}
	log, err := storeOf(ctx, d.Log, bus.Stream)
	if err != nil {
		return Start{}, err
	}
	start.LogTime = log.at.Add(-time.Since(start.Taken))
	if err := logread.CheckSettings(log.config); err != nil {
		return Start{}, fmt.Errorf("%w: %w", ErrLogSettings, err)
	}
	if err := start.readKept(ctx, cfg, d); err != nil {
		return Start{}, err
	}
	if err := start.lookAtPlace(ctx, cfg, d, log); err != nil {
		return Start{}, err
	}
	start.Lists, err = d.Entries.Entries(ctx, cfg.Slice, start.Place.LogID, start.Place.LogSeq)
	if err != nil {
		return Start{}, fmt.Errorf("slice: the list entries of slice %d: %w", cfg.Slice, err)
	}
	start.dropEarlierStays()
	return start, nil
}

func (s *Start) readKept(ctx context.Context, cfg Config, d Takeover) error {
	place, _, err := d.Kept.ReadPlace(ctx, cfg.Slice)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
	case err != nil:
		return err
	default:
		s.Place, s.placed = place, true
	}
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

func (s *Start) lookAtPlace(ctx context.Context, cfg Config, d Takeover, log storeInfo) error {
	mailboxes, err := storeOf(ctx, d.Mailboxes, native.MailboxStream)
	if err != nil {
		return err
	}
	if !s.placed {
		began, err := d.Look.Start(ctx, d.AnyEntry)
		if err != nil {
			return err
		}
		if began.Lost {
			slog.ErrorContext(ctx, "fanout: a slice's place was lost, so it starts at the log's first message", "slice", cfg.Slice, "log_seq", began.Place.Seq)
		}
		s.Place = native.FanoutPlace{LogID: log.id, LogSeq: began.Place.Seq, LogAt: began.Place.StoredAt, MailboxID: mailboxes.id}
		s.Place.Began = &native.FanoutBegan{LogID: log.id}
		if !began.Lost {
			s.Place.Began.LogSeq = began.Place.Seq
		}
		return nil
	}
	if s.Place.LogID != log.id || s.Place.MailboxID != mailboxes.id {
		return ErrStoreChanged
	}
	at, err := d.Look.Place(ctx, look.Place{
		Known: look.Known{LogID: s.Place.LogID, Seq: s.Place.LogSeq, StoredAt: s.Place.LogAt}, EmptyAt: s.Place.EmptyAt,
	})
	switch {
	case err != nil:
		return err
	case at.Verdict == look.Sign:
		return fmt.Errorf("%w: slice %d, message %d", ErrLossSign, cfg.Slice, s.Place.LogSeq)
	case at.Verdict == look.Uncounted:
		return ErrStoreChanged
	}
	s.Unread = at.Unread
	return nil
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

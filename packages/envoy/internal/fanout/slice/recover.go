package slice

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// History gives the list entries that counted at an old number of the log, as the old-log pass asks for them.
type History interface {
	At(ctx context.Context, session string, mark native.FanoutBehind) ([]route.ListEntry, error)
}

func (s *Start) resumePlace(ctx context.Context, cfg Config, d Takeover) error {
	leader := look.NewStreamLeader(d.Log, bus.Stream)
	of, _ := look.ParseIdentity(s.Place.LogID)
	through, known := s.Stores.Log.Bound(of)
	seq := uint64(0)
	if known {
		seq = min(s.Place.LogSeq, through)
		if of != s.Stores.Log.Now {
			seq = min(seq, s.Stores.Resume)
		}
	}
	mailbox, _ := look.ParseIdentity(s.Place.MailboxID)
	right, _ := s.Stores.Mailboxes.Bound(mailbox)
	place := native.FanoutPlace{
		LogID: s.Stores.Log.ID(), LogSeq: seq, Began: s.Place.Began,
		MailboxID: s.Stores.Mailboxes.ID(), MailboxSeq: min(s.Place.MailboxSeq, right),
	}
	if place.Began == nil {
		place.Began = &native.FanoutBegan{LogID: place.LogID}
	}
	start := look.StartOf(s.Place)
	from := min(start.Seq, seq)
	switch {
	case from == through:
		start.StoredAt = s.Stores.Log.At.UnixNano()
	case from != start.Seq:
		stands, err := messageAt(ctx, d, from)
		if err != nil {
			return err
		}
		start.StoredAt = stands.StoredAt
	}
	read, _, err := readStretch(ctx, leader, from, seq)
	if err != nil {
		return err
	}
	place.LookSum, place.LookSeq, place.LookAt = read.sum, from, start.StoredAt
	if seq > 0 {
		at, err := leader.Get(ctx, seq)
		switch {
		case err == nil:
			place.LogAt = at.StoredAt
			place.NamedLogID, place.NamedSeq, place.NamedAt = place.LogID, seq, at.StoredAt
		case errors.Is(err, nats.ErrMsgNotFound):
			place.LogAt = s.LogTime.Add(time.Since(s.Taken) - look.Kept).UnixNano()
		default:
			return err
		}
	}
	slog.WarnContext(ctx, "fanout: the stores were recovered, so the slice goes on from an earlier place", "slice", cfg.Slice,
		"from_log_id", s.Place.LogID, "from", s.Place.LogSeq, "log_id", place.LogID, "to", seq, "mailbox_seq", place.MailboxSeq)
	return s.writeAtOnce(ctx, cfg, d, place)
}

func messageAt(ctx context.Context, d Takeover, seq uint64) (route.Message, error) {
	if seq == 0 {
		return route.Message{}, nil
	}
	m, err := look.NewStreamLeader(d.Log, bus.Stream).Get(ctx, seq)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return route.Message{}, nil
	}
	return m, err
}

func (s *Start) writeAtOnce(ctx context.Context, cfg Config, d Takeover, place native.FanoutPlace) error {
	for {
		answer, err := d.Kept.WritePlace(ctx, cfg.Slice, place, s.Owner)
		switch {
		case errors.Is(err, state.ErrOwnerNumberLowered):
			return err
		case answer.Outcome == state.Refused:
			return ErrClaimLost
		case err == nil && answer.Outcome == state.Stored:
			s.Place, s.written = place, time.Now()
			return nil
		}
		slog.WarnContext(ctx, "fanout: a slice's first place has no answer yet", "slice", cfg.Slice, "error", err)
		if err := pause(ctx, cfg.RetryEvery); err != nil {
			return err
		}
	}
}

func (s *Start) readEarlierLists(ctx context.Context, cfg Config, d Takeover) error {
	if d.History == nil {
		return nil
	}
	place := look.StartOf(s.Place).Seq
	passed := newestPassed(s.Lists, place)
	var mu sync.Mutex
	gets, at := errgroup.WithContext(ctx)
	gets.SetLimit(mailReads)
	for session, row := range s.Rows {
		if _, ok := passed[session]; ok || row.Row.List == nil || row.Row.List.LogID == s.Place.LogID && row.Row.List.LogSeq <= place {
			continue
		}
		gets.Go(func() error {
			entries, err := d.History.At(at, session, native.FanoutBehind{LogID: s.Place.LogID, LogSeq: place + 1})
			mu.Lock()
			defer mu.Unlock()
			if err = s.withoutUnread(at, cfg, err); err != nil {
				return fmt.Errorf("slice: the list of %s at message %d: %w", session, place, err)
			}
			for _, entry := range entries {
				if _, ok := passed[entry.Session]; !ok {
					s.Lists = append(s.Lists, StoredList{Entry: entry})
				}
			}
			return nil
		})
	}
	return gets.Wait()
}

func (c *core) underPresent(row native.FanoutRow) native.FanoutRow {
	row = cloneRow(row)
	if row.Copy != 0 && row.MailboxID != c.mailboxID {
		row = native.FanoutRow{
			LogID: row.LogID, FromChange: row.FromChange, FromListLogSeq: row.FromListLogSeq, RemovalSeq: row.RemovalSeq,
			ReadyOwed: row.ReadyOwed, SubagentBeforeList: row.SubagentBeforeList, List: row.List, PreviousList: row.PreviousList,
		}
	}
	if row.LogID == c.logID {
		return row
	}
	of, _ := look.ParseIdentity(row.LogID)
	through, _ := c.stores.Log.Bound(of)
	if owed := row.ReadyOwed; owed != nil && owed.LogSeq > through {
		row.ReadyOwed = &native.FanoutListID{LogSeq: max(through, 1), WriteID: owed.WriteID}
	}
	if row.LogSeq > through {
		gapAt := int64(0)
		if through != 0 {
			gapAt = cmp.Or(row.GapAt, row.StoredAt)
		}
		row.Gap, row.LogSeq, row.LogTime, row.GapAt = true, through, 0, gapAt
	}
	again := min(through, c.stores.Resume)
	row.RemovalSeq = min(row.RemovalSeq, again)
	if row.FromListLogSeq > again {
		row.FromChange, row.FromListLogSeq = 0, 0
	}
	row.LogID = c.logID
	return row
}

func (c *core) sourceUnderPresent(r copywrite.Result) copywrite.Result {
	r.Header.MailboxID = c.mailboxID
	if r.Header.LogID == c.logID {
		return r
	}
	of, _ := look.ParseIdentity(r.Header.LogID)
	through, _ := c.stores.Log.Bound(of)
	r.Header.LogID = c.logID
	if source := max(r.Header.LogSeq, r.Gap.LastLostLogSeq); source > through {
		r.Header.Kind, r.Header.LogSeq, r.Header.LogTime = native.SessionLiveGap, 0, 0
		r.Gap.LastLostLogSeq = through
	}
	return r
}

func (c *core) markUnderPresent(mark native.FanoutBehind) native.FanoutBehind {
	if mark.LogID != c.logID {
		owed := c.stores.Log.Owed(mark.LogID, mark.LogSeq, max(c.stores.Resume, 1))
		if owed != mark.LogSeq {
			mark.LogAt = 0
		}
		mark.LogID, mark.LogSeq = c.logID, owed
	}
	return mark
}

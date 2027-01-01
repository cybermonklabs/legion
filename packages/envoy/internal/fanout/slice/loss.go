package slice

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/copywrite"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/logread"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/state"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// ErrLossUnproven ends Take where a store's loss value is missing, copies stand, and neither a recovery nor a
// copy that is readable with each newer one says what the value was: another value would give another meaning
// to numbers that sessions hold.
var ErrLossUnproven = errors.New("slice: a store's loss value is missing and nothing says what it was")

const (
	recoveryBefore  = "envoy_recovery.before"
	recoveryThrough = "envoy_recovery.through"
	recoveryAt      = "envoy_recovery.at"
)

// Store is a store's complete identity and what it says of the one before.
type Store struct {
	look.Ancestry
	// At is the time up to which nothing of the store was lost under the loss value before.
	At time.Time
}

// ID is the store's present identity as copies, rows and places name it.
func (s Store) ID() string { return s.Now.String() }

// Stores are the log and the mailboxes under their complete identities. Resume is the log number from which
// a session is owed its mail where its stored position means nothing under the log's present identity.
type Stores struct {
	Log, Mailboxes Store
	Resume         uint64
}

type lossOf struct {
	name    string
	leader  *look.StreamLeader
	info    logread.Info
	before  string
	through uint64
	last    time.Time
	now     string
	older   string
}

type losses struct {
	cfg            Config
	d              Takeover
	log, mailboxes *lossOf
	copies, unread bool
}

func settleLosses(ctx context.Context, cfg Config, d Takeover) (Stores, error) {
	l := &losses{
		cfg: cfg, d: d,
		log:       &lossOf{name: native.FanoutLossStoreLog, leader: look.NewStreamLeader(d.Log, bus.Stream)},
		mailboxes: &lossOf{name: native.FanoutLossStoreMailboxes, leader: look.NewStreamLeader(d.Mailboxes, native.MailboxStream)},
	}
	for _, s := range []*lossOf{l.log, l.mailboxes} {
		if err := s.readInfo(ctx); err != nil {
			return Stores{}, err
		}
	}
	if err := l.readCopies(ctx); err != nil {
		return Stores{}, err
	}
	var stores Stores
	var err error
	if stores.Log, err = l.settle(ctx, l.log); err != nil {
		return Stores{}, err
	}
	if stores.Mailboxes, err = l.settle(ctx, l.mailboxes); err != nil {
		return Stores{}, err
	}
	stores.Resume, err = l.resume(ctx, stores)
	return stores, err
}

func (s *lossOf) readInfo(ctx context.Context) error {
	var err error
	if s.info, err = s.leader.Info(ctx); err != nil {
		return err
	}
	s.before = s.info.Config.Metadata[recoveryBefore]
	if text := s.info.Config.Metadata[recoveryThrough]; text != "" {
		if s.through, err = strconv.ParseUint(text, 10, 64); err != nil {
			return fmt.Errorf("slice: %s of the %s: %w", recoveryThrough, s.name, err)
		}
	}
	if s.last, err = time.Parse(time.RFC3339Nano, s.info.Config.Metadata[recoveryAt]); err != nil && s.before != "" {
		slog.WarnContext(ctx, "fanout: a recovery does not say when its store took its last entry, so nothing of the store counts as whole", "store", s.name, "error", err)
	}
	return nil
}

func (l *losses) readCopies(ctx context.Context) error {
	m := l.mailboxes
	mail, err := copywrite.NewMailboxes(l.d.Mailboxes, native.MailboxStream, l.d.Mailboxes.Options().DefaultTimeout)
	if err != nil {
		return err
	}
	for seq := m.info.Last; seq > 0 && seq >= m.info.First; seq-- {
		raw, err := mail.At(ctx, seq)
		if unread := errors.Is(err, bus.ErrUnreadableSubject); unread || errors.Is(err, nats.ErrMsgNotFound) {
			l.unread = l.unread || unread
			continue
		}
		if err != nil {
			return err
		}
		if !strings.HasPrefix(raw.Subject, native.SessionMailboxPrefix) {
			continue
		}
		l.copies = true
		header, err := native.ParseCopyHeader(raw.Header)
		if err != nil {
			continue
		}
		mailbox, _ := look.ParseIdentity(header.MailboxID)
		log, _ := look.ParseIdentity(header.LogID)
		switch {
		case mailbox.Stream != m.info.LogID:
			if m.older == "" {
				m.older, l.log.older = mailbox.Loss, log.Loss
			}
			if m.before == "" || m.now != "" || seq <= m.through {
				return nil
			}
		case m.now == "":
			m.now = mailbox.Loss
			if log.Stream == l.log.info.LogID {
				l.log.now = log.Loss
			}
			if m.before == "" || m.older != "" {
				return nil
			}
			seq = min(seq, m.through+1)
		}
	}
	return nil
}

func (l *losses) settle(ctx context.Context, s *lossOf) (Store, error) {
	for {
		key, revision, err := l.d.Kept.ReadLoss(ctx, s.name)
		if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
			return Store{}, err
		}
		missing := err != nil
		if !missing && key.StreamID == s.info.LogID && (s.now == "" || s.now == key.Value || s.now == key.Before) {
			return s.under(key), nil
		}
		next, err := l.next(ctx, s, key, missing)
		if err != nil {
			return Store{}, err
		}
		slog.WarnContext(ctx, "fanout: a store gets its loss value written", "store", s.name, "stream_id", next.StreamID,
			"adopted", next.Value == s.now, "first_use", missing && s.before == "" && s.now == "", "through", next.Through, "at", next.At)
		if err := l.write(ctx, s, next, revision); err != nil {
			return Store{}, err
		}
	}
}

func (l *losses) write(ctx context.Context, s *lossOf, next native.FanoutLoss, revision uint64) error {
	for {
		answer, err := l.d.Kept.WriteLoss(ctx, s.name, next, revision)
		switch {
		case errors.Is(err, bus.ErrUnreadableSubject):
			return err
		case errors.Is(err, bus.ErrSubjectExists), err == nil && answer.Outcome != state.Unknown:
			return nil
		}
		slog.WarnContext(ctx, "fanout: a loss value has no answer yet", "store", s.name, "error", err)
		if err := pause(ctx, l.cfg.RetryEvery); err != nil {
			return err
		}
	}
}

func (l *losses) next(ctx context.Context, s *lossOf, key native.FanoutLoss, missing bool) (native.FanoutLoss, error) {
	next := native.FanoutLoss{Value: id.New(), Before: key.Value, StreamID: s.info.LogID}
	if missing {
		next.Before = s.older
	}
	lost := look.Identity{Stream: cmp.Or(s.before, s.info.LogID), Loss: next.Before}.String()
	named := func(logID string) bool { return logID == lost }
	switch {
	case missing && l.unread:
		return next, fmt.Errorf("%w: the %s", ErrLossUnproven, s.name)
	case s.now != "" && s == l.log:
		through, at, verdict, err := l.proven(ctx, s)
		switch {
		case err != nil:
			return next, err
		case verdict == look.NoLoss:
			next.Value, next.Through, next.At = s.now, through, at
			return next, nil
		case verdict == look.Sign:
			next.Before, named = s.now, func(string) bool { return true }
		default:
			next.Value = s.now
		}
	case s.now != "":
		next.Value = s.now
	case missing && s.before == "" && l.copies:
		return next, fmt.Errorf("%w: the %s", ErrLossUnproven, s.name)
	case !missing && s.before == key.StreamID:
		var err error
		if next.Through, next.At, err = l.boundary(ctx, s, key); err != nil || next.At != 0 {
			return next, err
		}
	}
	at, err := l.beforePlaces(ctx, s, named)
	next.At = uint64(at.UnixMilli())
	return next, err
}

func (l *losses) proven(ctx context.Context, s *lossOf) (through, at uint64, verdict look.Verdict, err error) {
	id := look.Identity{Stream: s.info.LogID, Loss: s.now}
	var highest look.Known
	err = l.places(ctx, func(place native.FanoutPlace) {
		for _, known := range []look.Known{
			{LogID: place.LogID, Seq: place.LogSeq, StoredAt: place.LogAt},
			{LogID: place.NamedLogID, Seq: place.NamedSeq, StoredAt: place.NamedAt},
		} {
			if known.LogID == id.String() && known.Seq > highest.Seq && known.StoredAt > 0 {
				highest = known
			}
		}
	})
	if err != nil || highest.Seq == 0 {
		return 0, 0, look.Uncounted, err
	}
	verdict, err = l.d.Look(Stores{Log: Store{Ancestry: look.Ancestry{Now: id}}}).Number(ctx, highest)
	return highest.Seq, uint64(highest.StoredAt / 1e6), verdict, err
}

func (l *losses) firstLost(ctx context.Context, s *lossOf, lost string) (time.Time, error) {
	first := s.last
	if noted, err := l.earliestSign(ctx, lost); err != nil {
		return time.Time{}, err
	} else if noted != 0 {
		first = time.UnixMilli(int64(noted))
	}
	if s != l.log {
		return first, nil
	}
	err := l.places(ctx, func(place native.FanoutPlace) {
		start := lookStart(place)
		switch at := time.Unix(0, start.StoredAt); {
		case place.LogID != lost || first.IsZero():
		case start.Seq == 0 || start.StoredAt == 0:
			first = time.Time{}
		case at.Before(first):
			first = at
		}
	})
	return first, err
}

func (l *losses) boundary(ctx context.Context, s *lossOf, key native.FanoutLoss) (through, at uint64, err error) {
	lost, err := l.firstLost(ctx, s, look.Identity{Stream: key.StreamID, Loss: key.Value}.String())
	if err != nil || lost.IsZero() {
		return 0, 0, err
	}
	through = s.through
	after, err := s.leader.Since(ctx, lost.Add(-l.cfg.LossMargin))
	switch {
	case err == nil:
		through = min(through, after.Seq-1)
	case !errors.Is(err, nats.ErrMsgNotFound):
		return 0, 0, err
	}
	last, err := s.standing(ctx, through)
	if err != nil || last.Seq == 0 {
		return 0, 0, err
	}
	return through, uint64(last.StoredAt / 1e6), nil
}

func (s *lossOf) standing(ctx context.Context, through uint64) (route.Message, error) {
	for seq := min(through, s.info.Last); seq > 0 && seq >= s.info.First; seq-- {
		m, err := s.leader.Get(ctx, seq)
		if !errors.Is(err, nats.ErrMsgNotFound) {
			return m, err
		}
	}
	return route.Message{}, nil
}

func (l *losses) earliestSign(ctx context.Context, store string) (uint64, error) {
	var earliest uint64
	for slice := range native.FanoutSlices {
		sign, _, err := l.d.Kept.ReadSign(ctx, slice)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound):
		case err != nil:
			return 0, err
		case sign.Store == store && (earliest == 0 || sign.StoredAt < earliest):
			earliest = sign.StoredAt
		}
	}
	return earliest, nil
}

func (l *losses) places(ctx context.Context, each func(native.FanoutPlace)) error {
	for slice := range native.FanoutSlices {
		place, _, err := l.d.Kept.ReadPlace(ctx, slice)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound):
		case err != nil:
			return err
		default:
			each(place)
		}
	}
	return nil
}

func (l *losses) beforePlaces(ctx context.Context, s *lossOf, lost func(id string) bool) (time.Time, error) {
	var newest, earliest int64
	err := l.places(ctx, func(place native.FanoutPlace) {
		switch {
		case s == l.log && lost(place.LogID) && place.LogAt > 0:
			newest = max(newest, place.LogAt)
			if start := lookStart(place); start.StoredAt > 0 {
				earliest = min(cmp.Or(earliest, start.StoredAt), start.StoredAt)
			}
		case s == l.mailboxes && lost(place.MailboxID) && place.NamedSeq > 0:
			newest = max(newest, place.NamedAt)
		}
	})
	if err != nil || newest == 0 {
		return s.info.At.Add(-look.NoPlaceTells), err
	}
	at := time.Unix(0, newest).Add(-look.Kept)
	if start := time.Unix(0, earliest).Add(-l.cfg.LossMargin); earliest != 0 && start.Before(at) {
		at = start
	}
	return at, nil
}

func (l *losses) resume(ctx context.Context, stores Stores) (uint64, error) {
	if stores.Log.LossBefore == "" {
		return 0, nil
	}
	resume := stores.Log.LossThrough
	first, err := l.log.leader.Since(ctx, stores.Mailboxes.At)
	switch {
	case err == nil:
		resume = min(resume, first.Seq-1)
	case !errors.Is(err, nats.ErrMsgNotFound):
		return 0, err
	}
	return resume, nil
}

func (s *lossOf) under(key native.FanoutLoss) Store {
	return Store{
		Ancestry: look.Ancestry{
			Now: look.Identity{Stream: s.info.LogID, Loss: key.Value}, StreamBefore: s.before, StreamThrough: s.through,
			LossBefore: key.Before, LossThrough: key.Through,
		},
		At: time.UnixMilli(int64(key.At)),
	}
}

func pause(ctx context.Context, wait time.Duration) error {
	select {
	case <-time.After(wait):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

package slice

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// ErrLossUnproven ends Take where a store's loss value is missing, copies stand, and neither a recovery nor a
// copy that is readable with each newer one says what the value was: another value would give another meaning
// to numbers that sessions hold.
var ErrLossUnproven = errors.New("slice: a store's loss value is missing and nothing says what it was")

const (
	recoveryBefore  = "envoy_recovery.before"
	recoveryThrough = "envoy_recovery.through"
	recoveryAt      = "envoy_recovery.at"

	// A slice's newest wholeCopies copies say how far it had come, and wholeReads entries hold them where eight slices
	// have mail alike. A slice with less mail has a few of them or none there. Of all slices together, as many are
	// compared with the log before a new loss value.
	wholeCopies = 100
	wholeReads  = 4000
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
// a session of the slice is owed its mail where its stored position means nothing under the log's present identity.
type Stores struct {
	Log, Mailboxes Store
	Resume         uint64
}

type lossOf struct {
	name     string
	leader   *look.StreamLeader
	key      native.FanoutLoss
	revision uint64
	missing  bool
	info     logread.Info
	before   string
	through  uint64
	last     time.Time
	now      string
	older    look.Identity
}

type losses struct {
	cfg            Config
	d              Takeover
	log, mailboxes *lossOf
	copies, unread bool
	renewed        bool
}

// logLoss ends settleLosses where the mailboxes have a new identity and the log lost messages under its present one. The
// log's own new identity is still to come then, and a new loss value would hide the loss. sign is nil where a note
// stands already.
type logLoss struct{ sign *native.FanoutSign }

func (*logLoss) Error() string { return "slice: the log lost messages and has no new identity yet" }

func settleLosses(ctx context.Context, cfg Config, d Takeover) (Stores, error) {
	for {
		l, err := readLosses(ctx, cfg, d)
		if err != nil {
			return Stores{}, err
		}
		s := l.log
		if l.stands(s) {
			s = l.mailboxes
		}
		if l.stands(s) {
			stores := Stores{Log: l.log.under(l.log.key), Mailboxes: l.mailboxes.under(l.mailboxes.key)}
			stores.Resume, err = l.resume(ctx, stores)
			return stores, err
		}
		next, err := l.next(ctx, s)
		if err != nil {
			return Stores{}, err
		}
		slog.WarnContext(ctx, "fanout: a store gets its loss value written", "store", s.name, "stream_id", next.StreamID,
			"adopted", next.Value == s.now, "first_use", s.missing && s.before == "" && s.now == "", "through", next.Through, "at", next.At)
		if err := l.write(ctx, s, next); err != nil {
			return Stores{}, err
		}
	}
}

// readLosses reads the keys before the stores' identities, so that a key which another owner writes meanwhile is the
// older one here, and the write over it is refused. It reads the mailboxes' key first, since that is written last:
// where it is the new one, the log's is too. What the copies say counts only under the identities read before them.
func readLosses(ctx context.Context, cfg Config, d Takeover) (*losses, error) {
	l := &losses{
		cfg: cfg, d: d,
		log:       &lossOf{name: native.FanoutLossStoreLog, leader: look.NewStreamLeader(d.Log, bus.Stream)},
		mailboxes: &lossOf{name: native.FanoutLossStoreMailboxes, leader: look.NewStreamLeader(d.Mailboxes, native.MailboxStream)},
	}
	for _, s := range []*lossOf{l.mailboxes, l.log} {
		var err error
		s.key, s.revision, err = d.Kept.ReadLoss(ctx, s.name)
		if s.missing = errors.Is(err, nats.ErrKeyNotFound); err != nil && !s.missing {
			return nil, err
		}
	}
	for _, s := range []*lossOf{l.log, l.mailboxes} {
		if err := s.readInfo(ctx); err != nil {
			return nil, err
		}
	}
	if err := l.readCopies(ctx); err != nil {
		return nil, err
	}
	for _, s := range []*lossOf{l.log, l.mailboxes} {
		if now, err := s.leader.Info(ctx); err != nil {
			return nil, err
		} else if now.LogID != s.info.LogID {
			return nil, ErrStoreChanged
		}
	}
	l.renewed = !l.mailboxes.missing && l.mailboxes.now == "" && l.mailboxes.key.StreamID != l.mailboxes.info.LogID
	return l, nil
}

// renewal is the log's loss value under the mailboxes' present identity, behind the value before. Mailboxes with a new
// identity give the log a new value also where the log lost nothing, and every position in the log then counts as one
// of an earlier identity, which is how the slices go back to what the mailboxes lost. Every owner finds the same value.
// The log gets it in a recovery of both stores too, so alone it does not show that the log lost nothing.
func (l *losses) renewal(before string) string {
	return id.Keyed("the log's loss value under the mailboxes " + l.mailboxes.info.LogID + " after " + before)
}

func (l *losses) stands(s *lossOf) bool {
	return !s.missing && s.key.StreamID == s.info.LogID && (s.now == "" || s.now == s.key.Value || s.now == s.key.Before) &&
		(s != l.log || !l.renewed || s.key.Value == l.renewal(s.key.Before))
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
			if m.older == (look.Identity{}) {
				m.older, l.log.older = mailbox, log
			}
			if m.before == "" || m.now != "" || seq <= m.through {
				return nil
			}
		case m.now == "":
			m.now = mailbox.Loss
			if log.Stream == l.log.info.LogID {
				l.log.now = log.Loss
			}
			if m.before == "" || m.older != (look.Identity{}) {
				return nil
			}
			seq = min(seq, m.through+1)
		}
	}
	return nil
}

func (l *losses) write(ctx context.Context, s *lossOf, next native.FanoutLoss) error {
	for {
		answer, err := l.d.Kept.WriteLoss(ctx, s.name, next, s.revision)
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

// next is the value that the key of s gets. A value that the copies name counts as good up to the highest number proven
// under it. The one before it shares that only where the log lost nothing between the two, so where the mailboxes alone
// got a new identity and the log's stream kept its own: else another message can stand at a number that counts under it.
func (l *losses) next(ctx context.Context, s *lossOf) (native.FanoutLoss, error) {
	before := look.Identity{Stream: s.key.StreamID, Loss: s.key.Value}
	if s.missing {
		before = s.older
	}
	next := native.FanoutLoss{Value: id.New(), Before: before.Loss, StreamID: s.info.LogID}
	if s == l.log && l.renewed {
		next.Value = l.renewal(next.Before)
	}
	lost := look.Identity{Stream: cmp.Or(s.before, s.info.LogID), Loss: next.Before}.String()
	named := func(logID string) bool { return logID == lost }
	switch {
	case s.missing && l.unread:
		return next, fmt.Errorf("%w: the %s", ErrLossUnproven, s.name)
	case s.now != "" && s == l.log:
		highest, verdict, err := l.proven(ctx, look.Identity{Stream: s.info.LogID, Loss: s.now})
		switch {
		case err != nil:
			return next, err
		case verdict == look.NoLoss:
			if before.Stream != s.info.LogID || s.now != l.renewal(before.Loss) {
				next.Before = ""
			}
			next.Value, next.Through, next.At = s.now, highest.Seq, millis(highest.StoredAt)
			return next, nil
		case verdict == look.Sign:
			next.Before, named = s.now, func(string) bool { return true }
		default:
			next.Value = s.now
		}
	case s.now != "":
		next.Value = s.now
	case s.missing && s.before == "" && l.copies:
		return next, fmt.Errorf("%w: the %s", ErrLossUnproven, s.name)
	case !s.missing && s.before == s.key.StreamID:
		var err error
		if next.Through, next.At, err = l.boundary(ctx, s); err != nil || next.At != 0 {
			return next, err
		}
	case !s.missing && s.key.StreamID == s.info.LogID:
		if err := l.logWhole(ctx, s); err != nil {
			return next, err
		}
		next.Through = s.info.Last
		last, err := s.standing(ctx, next.Through)
		if err != nil || last.Seq != 0 {
			next.At = uint64(last.StoredAt / 1e6)
			return next, err
		}
	}
	at, err := l.beforePlaces(ctx, s, named)
	next.At = uint64(at.UnixMilli())
	return next, err
}

// logWhole compares the log with what still names a message of it, before a new loss value hides a loss: the number
// that the loss value has proved, and those that the places and the newest copies of every slice name. Each number
// counts for itself: where another message took the number of a lost one, a higher number shows nothing.
func (l *losses) logWhole(ctx context.Context, s *lossOf) error {
	log := s.under(s.key)
	noted, err := l.earliestSign(ctx, log.ID())
	switch {
	case err != nil:
		return err
	case noted != 0:
		return &logLoss{}
	}
	looks := l.d.Look(Stores{Log: log})
	if log.LossThrough != 0 {
		switch _, sign, err := log.atLimit(ctx, looks); {
		case err != nil:
			return err
		case sign != nil:
			return &logLoss{sign: sign}
		}
	}
	places, err := l.placed(ctx, log.ID())
	if err != nil {
		return err
	}
	named := make([]readMessage, len(places))
	for i, place := range places {
		named[i] = readMessage{Known: place}
	}
	if err := l.newestEntries(ctx, l.mailboxes.info.Last, func(raw *nats.RawStreamMsg) bool {
		r, err := resultOf(raw)
		if err == nil {
			named = append(named, namedBy(r, raw.Data, log.ID())...)
		}
		return err == nil && ofMessage(r.Header.Kind)
	}); err != nil {
		return err
	}
	_, sign, err := compareAtStart(ctx, looks, named)
	if sign != nil {
		return &logLoss{sign: sign}
	}
	return err
}

// proven compares the highest number that the places name under the log's identity id.
func (l *losses) proven(ctx context.Context, id look.Identity) (highest look.Known, verdict look.Verdict, err error) {
	named, err := l.placed(ctx, id.String())
	for _, known := range named {
		if known.Seq > highest.Seq {
			highest = known
		}
	}
	if err != nil || highest.Seq == 0 {
		return highest, look.Uncounted, err
	}
	verdict, err = l.d.Look(Stores{Log: Store{Ancestry: look.Ancestry{Now: id}}}).Number(ctx, highest)
	return highest, verdict, err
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
		start := look.StartOf(place)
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

func (l *losses) boundary(ctx context.Context, s *lossOf) (through, at uint64, err error) {
	lost, err := l.firstLost(ctx, s, look.Identity{Stream: s.key.StreamID, Loss: s.key.Value}.String())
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

func (l *losses) placed(ctx context.Context, logID string) ([]look.Known, error) {
	var named []look.Known
	err := l.places(ctx, func(place native.FanoutPlace) {
		for _, known := range []look.Known{
			{LogID: place.LogID, Seq: place.LogSeq, StoredAt: place.LogAt},
			{LogID: place.NamedLogID, Seq: place.NamedSeq, StoredAt: place.NamedAt},
		} {
			if known.LogID == logID && known.Seq > 0 && known.StoredAt > 0 {
				named = append(named, known)
			}
		}
	})
	return named, err
}

func (l *losses) beforePlaces(ctx context.Context, s *lossOf, lost func(id string) bool) (time.Time, error) {
	var newest, earliest int64
	err := l.places(ctx, func(place native.FanoutPlace) {
		switch {
		case s == l.log && lost(place.LogID) && place.LogAt > 0:
			newest = max(newest, place.LogAt)
			if start := look.StartOf(place); start.StoredAt > 0 {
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
	if resume < l.log.info.First {
		return resume, nil
	}
	behind, err := l.behindAt(ctx, stores)
	return min(resume, behind), err
}

// behindAt is the last log number that the slice had passed at the end of the mailboxes' whole part, where it was behind
// by more than the margin then, and else the highest number. The copies that it lost were of later messages, and the
// time of the loss does not tell it. The message of its highest copy is not passed, since another session can have lost
// a copy of it, but a copy of a message above the log's whole part shows that the slice had passed that part. A lower
// copy can be of a session that was behind alone, and of two that count alike the one stored last counts. A copy under a
// log that the present one does not name counts as of the log's first message.
func (l *losses) behindAt(ctx context.Context, stores Stores) (uint64, error) {
	type copied struct {
		seq, logSeq uint64
		logID       string
		late        time.Duration
	}
	var own []copied
	if err := l.newestEntries(ctx, min(stores.Mailboxes.LossThrough, l.mailboxes.info.Last), func(raw *nats.RawStreamMsg) bool {
		name, ok := mailboxSession(raw.Subject)
		if !ok || topology.FanoutSliceOf(name) != l.cfg.Slice {
			return false
		}
		header, err := native.ParseCopyHeader(raw.Header)
		if err != nil || !ofMessage(header.Kind) {
			return false
		}
		own = append(own, copied{raw.Sequence, header.LogSeq, header.LogID, raw.Time.Sub(time.Unix(0, header.LogTime))})
		return true
	}); err != nil {
		return 0, err
	}
	slices.SortFunc(own, func(a, b copied) int { return cmp.Compare(b.seq, a.seq) })
	var highest uint64
	var late time.Duration
	for i, c := range own[:min(len(own), wholeCopies)] {
		log, _ := look.ParseIdentity(c.logID)
		through, _ := stores.Log.Bound(log)
		if seq := min(max(c.logSeq, 1)-1, through); i == 0 || seq > highest {
			highest, late = seq, c.late
		}
	}
	if late <= l.cfg.LossMargin {
		return math.MaxUint64, nil
	}
	return highest, nil
}

// newestEntries gives take the entries of the mailboxes up to last, the newest first by the hundred, until it has
// counted wholeCopies of them.
func (l *losses) newestEntries(ctx context.Context, last uint64, take func(*nats.RawStreamMsg) bool) error {
	mail, err := newEntries(l.d.Mailboxes, l.cfg.Slice)
	if err != nil {
		return err
	}
	counted := 0
	counts := func(raw *nats.RawStreamMsg) {
		if take(raw) {
			counted++
		}
	}
	var missing []uint64
	floor := max(l.mailboxes.info.First, last-min(last, wholeReads)+1)
	for counted < wholeCopies && last >= floor {
		first := max(floor, last-min(last, wholeCopies)+1)
		lacks, err := mail.once(ctx, numbers(first, last), counts)
		if err != nil {
			return err
		}
		missing, last = append(missing, lacks...), first-1
	}
	return mail.again(ctx, missing, counts)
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

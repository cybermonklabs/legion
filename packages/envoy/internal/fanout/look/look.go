package look

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/logread"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	damagedTries = 20
	searchTries  = 3
)

// Store reads one stream at its leader, a message by its exact number; *logread.Reader is one.
type Store interface {
	Info(ctx context.Context) (logread.Info, error)
	Get(ctx context.Context, seq uint64) (route.Message, error)
}

// Leader names the stream's present lead; *StreamLeader is one.
type Leader interface {
	Leader(ctx context.Context) (Leadership, error)
}

// Entries says whether anything stands that a slice leaves behind once it has had a place: a session's
// list, end or handover in the log, as *StreamLeader reads it, or a row that
// names a list entry, or a mark.
type Entries interface {
	AnyEntry(ctx context.Context) (bool, error)
}

// Config sets a look's ages, clock and waits, each zero field to its default: Judge is NewJudge's,
// Clock the real one, SignPause (3 s) lies between two readings of a sign, Retry (1 s) between two
// tries of a copy or two questions to a search, and WrongRetry (30 s) between questions once the
// search has proved wrong. LeadSettles is the constant of that name, and Backlog (20,000) is how many
// numbers below the log's last one a first start begins. Loss is the store's loss value, which completes
// the identity that Info names.
type Config struct {
	Judge       Judge
	Clock       clock.Clock
	Loss        string
	SignPause   time.Duration
	Retry       time.Duration
	WrongRetry  time.Duration
	LeadSettles time.Duration
	Backlog     uint64
}

type reads struct {
	store  Store
	leader Leader
	cfg    Config
}

func newReads(store Store, leader Leader, cfg Config) reads {
	cfg.Judge = cmp.Or(cfg.Judge, NewJudge())
	cfg.SignPause = cmp.Or(cfg.SignPause, 3*time.Second)
	cfg.Retry = cmp.Or(cfg.Retry, time.Second)
	cfg.WrongRetry = cmp.Or(cfg.WrongRetry, 30*time.Second)
	cfg.LeadSettles = cmp.Or(cfg.LeadSettles, LeadSettles)
	cfg.Backlog = cmp.Or(cfg.Backlog, firstStartBacklog)
	if cfg.Clock == nil {
		cfg.Clock = clock.Real()
	}
	return reads{store: store, leader: leader, cfg: cfg}
}

func (r reads) bounds(ctx context.Context) (Bounds, error) {
	info, err := r.store.Info(ctx)
	if err != nil {
		return Bounds{}, err
	}
	id := info.LogID
	if r.cfg.Loss != "" {
		id += "." + r.cfg.Loss
	}
	return Bounds{ID: id, First: info.First, Last: info.Last, At: info.At}, nil
}

func (r reads) at(ctx context.Context, seq uint64) (*route.Message, Bounds, error) {
	var standing *route.Message
	if seq > 0 {
		m, err := r.store.Get(ctx, seq)
		if err == nil {
			standing = &m
		} else if !errors.Is(err, nats.ErrMsgNotFound) {
			return nil, Bounds{}, err
		}
	}
	store, err := r.bounds(ctx)
	return standing, store, err
}

func (r reads) confirm(ctx context.Context, read func(context.Context) (Look, error), open func(Verdict) bool) (Look, error) {
	first, err := read(ctx)
	if err != nil || !open(first.Verdict) {
		return first, err
	}
	for {
		led, err := r.leader.Leader(ctx)
		if err != nil {
			return Look{}, err
		}
		first, err = read(ctx)
		if err != nil || !open(first.Verdict) {
			return first, err
		}
		if err := r.cfg.Clock.Sleep(ctx, r.cfg.SignPause); err != nil {
			return Look{}, err
		}
		again, err := read(ctx)
		if err != nil || !open(again.Verdict) {
			return again, err
		}
		leads, err := r.leader.Leader(ctx)
		if err != nil {
			return Look{}, err
		}
		if leads == led && again.Verdict == first.Verdict {
			return again, nil
		}
	}
}

// Log looks at the log at its leader. Its caller has read the log's settings first: on a stream that
// lets a message leave other than by age, an absent one proves nothing.
type Log struct{ reads }

// NewLog looks at the log that store reads and leader names the lead of.
func NewLog(store Store, leader Leader, cfg Config) *Log {
	return &Log{newReads(store, leader, cfg)}
}

func knownOf(standing *route.Message, log Bounds) *Known {
	if standing == nil {
		return nil
	}
	return &Known{LogID: log.ID, Seq: standing.Seq, StoredAt: standing.StoredAt, Write: listentry.WriteOf(standing.Subject, standing.Header)}
}

// Number looks at one log number that fan-out knows, and returns a Sign only confirmed.
func (l *Log) Number(ctx context.Context, known Known) (Verdict, error) {
	look, err := l.confirm(ctx, func(ctx context.Context) (Look, error) {
		standing, log, err := l.at(ctx, known.Seq)
		if err != nil {
			return Look{}, err
		}
		return Look{Verdict: l.cfg.Judge.Number(known, knownOf(standing, log), log), Store: log}, nil
	}, func(v Verdict) bool { return v == Sign })
	return look.Verdict, err
}

// Place looks at a slice's place: at its message, and at the log's first number above it. A Sign and
// a range that ended by age are both returned only confirmed.
func (l *Log) Place(ctx context.Context, place Place) (Look, error) {
	return l.confirm(ctx, func(ctx context.Context) (Look, error) {
		standing, log, err := l.at(ctx, place.Seq)
		if err != nil {
			return Look{}, err
		}
		return l.cfg.Judge.Place(place, knownOf(standing, log), log), nil
	}, func(v Verdict) bool { return v == Sign || v == EndedByAge })
}

// Mark looks at a behind mark at its session's turn: it reads the log's first number, and only then
// looks at the slice's own place.
func (l *Log) Mark(ctx context.Context, mark Known, place Place) (Look, error) {
	first, err := l.bounds(ctx)
	if err != nil {
		return Look{}, err
	}
	look, err := l.Place(ctx, place)
	if err != nil {
		return Look{}, err
	}
	return Mark(mark, first, look), nil
}

// Start finds where a slice without a place begins. It reads the log's last number before it asks
// entries, so a list that comes in between only makes the slice begin too early.
func (l *Log) Start(ctx context.Context, entries Entries) (Start, error) {
	before, err := l.bounds(ctx)
	if err != nil {
		return Start{}, err
	}
	hadPlace, err := entries.AnyEntry(ctx)
	if err != nil {
		return Start{}, err
	}
	if hadPlace || before.Last <= l.cfg.Backlog {
		return l.cfg.Judge.Start(before, nil, hadPlace), nil
	}
	var backlog *route.Message
	for seq := before.Last - l.cfg.Backlog; backlog == nil && seq >= max(before.First, 1); seq-- {
		if backlog, _, err = l.at(ctx, seq); err != nil {
			return Start{}, err
		}
	}
	return l.cfg.Judge.Start(before, knownOf(backlog, before), hadPlace), nil
}

// Mailboxes looks at the mailboxes at their leader.
type Mailboxes struct{ reads }

// NewMailboxes looks at the mailboxes that store reads and leader names the lead of.
func NewMailboxes(store Store, leader Leader, cfg Config) *Mailboxes {
	return &Mailboxes{newReads(store, leader, cfg)}
}

func (m *Mailboxes) look(own Copy) func(context.Context) (Look, error) {
	return func(ctx context.Context) (Look, error) {
		message, mailboxes, err := m.at(ctx, own.Seq)
		if errors.Is(err, bus.ErrUnreadableSubject) {
			mailboxes, err = m.bounds(ctx)
		}
		if err != nil {
			return Look{}, err
		}
		var standing *Copy
		if message != nil {
			standing = &Copy{MailboxID: mailboxes.ID, Seq: message.Seq, StoredAt: message.StoredAt}
			rest, _ := strings.CutPrefix(message.Subject, native.SessionMailboxPrefix)
			standing.Session, _, _ = strings.Cut(rest, ".")
			if ids := message.Header[native.HeaderMessageID]; len(ids) > 0 {
				standing.MessageID = ids[0]
			}
		}
		return Look{Verdict: m.cfg.Judge.Copy(own, standing, mailboxes), Store: mailboxes}, nil
	}
}

// Copy looks at a session's own copy. One that the leader lists and cannot read is Missing too, since no
// reader gets it either. It tries a Missing one a Retry apart, until the leader has shown it missing
// twenty times, which makes it Damaged. It returns Above at once, so that the caller can hold every
// session's mailbox writes.
func (m *Mailboxes) Copy(ctx context.Context, own Copy) (Verdict, error) {
	for missing := 1; ; missing++ {
		look, err := m.confirm(ctx, m.look(own), func(v Verdict) bool { return v == Sign })
		if err != nil || look.Verdict != Missing {
			return look.Verdict, err
		}
		if missing == damagedTries {
			return Damaged, nil
		}
		if err := m.cfg.Clock.Sleep(ctx, m.cfg.Retry); err != nil {
			return Uncounted, err
		}
	}
}

// Search settles a search that named a lower number than own for the session's newest copy. It asks
// newest again, a Retry apart, and returns the first number that is not lower. While own still
// stands, a lower number is never returned: after the third in a row wrong is called once, for the
// alert, and the questions go on WrongRetry apart until ctx ends. Where own does not stand, it
// returns Copy's verdict on it with the number that the search named.
func (m *Mailboxes) Search(ctx context.Context, own Copy, newest func(context.Context) (uint64, error), wrong func()) (uint64, Verdict, error) {
	for lower := 1; ; lower++ {
		named, err := newest(ctx)
		if err != nil {
			return 0, Uncounted, err
		}
		if named >= own.Seq {
			return named, NoLoss, nil
		}
		verdict, err := m.Copy(ctx, own)
		if err != nil || verdict != NoLoss {
			return named, verdict, err
		}
		pause := m.cfg.Retry
		if lower >= searchTries {
			pause = m.cfg.WrongRetry
		}
		if lower == searchTries {
			wrong()
		}
		if err := m.cfg.Clock.Sleep(ctx, pause); err != nil {
			return 0, Uncounted, err
		}
	}
}

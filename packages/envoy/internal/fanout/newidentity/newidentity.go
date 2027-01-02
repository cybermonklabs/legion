// Package newidentity ends the stop of fan-out after a loss that no server can make good. It gives each store that
// fan-out has to take up anew another identity in place, which says up to which number the one before still counts.
// It copies nothing back.
package newidentity

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/signkey"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Margin is how long before the earliest noted message a store still counts as whole.
const Margin = 10 * time.Minute

// Note is a slice's note of a loss as it stands at Revision of Key.
type Note struct {
	Key      string
	Revision uint64
	NotedAt  time.Time
	Sign     native.FanoutSign
}

// Hub reaches the servers of each store. Notes gives every note that stands, and an error where it cannot tell.
type Hub struct {
	Log, Mailboxes topology.Requester
	Notes          func(context.Context) ([]Note, error)
}

// Renewal is the change of one store: its next identity and what it then says of the one before. Since is the time
// from which the store counts as damaged, and the zero time where it lost nothing.
type Renewal struct {
	Store    topology.Identity
	Next     string
	Recovery topology.Recovery
	Since    time.Time
}

// Plan is what ends the stop, in its order. It has no Renewals where every noted store has a new identity already.
//
// Every agent reads the log, so the log gets a new identity only where it lost messages itself. The mailboxes get
// one with it: fan-out then goes back no further than their last copy, and not to the start of the log. The log
// comes last, so that its note stops fan-out until both are done. After an interruption between the two, the
// mailboxes have an identity from before and no copy that names their present one, and only the log is left. A note
// that names their present identity proves a later loss of their own, so they then get another one all the same.
//
// A copy that is newer than a note and names the store otherwise proves that the note is about an earlier loss.
// A note about a stretch of the log does not say where in the stretch the loss is, so it counts from the start of
// the stretch.
//
// Stopped and Absent are the streams that ReadClosed passes over: those for which a note counts, and those that the
// closed servers do not hold.
type Plan struct {
	Notes           []Note
	Renewals        []Renewal
	Stopped, Absent []string

	reach func(stream string) topology.Requester
	notes func(context.Context) ([]Note, error)
}

func (h Hub) reach(stream string) topology.Requester {
	if stream == native.MailboxStream {
		return h.Mailboxes
	}
	return h.Log
}

type store struct {
	topology.Identity
	conn   topology.Requester
	copied copied
	notes  []Note
}

func (s *store) copiedAs() string {
	if s.Stream == native.MailboxStream {
		return s.copied.mailboxID
	}
	return s.copied.logID
}

// Read reads the notes and both stores and works out the plan. It changes nothing.
func Read(ctx context.Context, hub Hub) (*Plan, error) {
	plan := &Plan{reach: hub.reach, notes: hub.Notes}
	var err error
	if plan.Notes, err = hub.Notes(ctx); err != nil {
		return nil, fmt.Errorf("every note has to be readable first: %w", err)
	}
	if len(plan.Notes) == 0 {
		return nil, errors.New("no note of a loss stands, so there is nothing to end: /readyz of a replica of fan-out says what it waits for")
	}
	log, mailboxes := &store{conn: hub.Log}, &store{conn: hub.Mailboxes}
	if log.Identity, err = readIdentity(ctx, hub.Log, bus.Stream); err != nil {
		return nil, err
	}
	if mailboxes.Identity, err = readIdentity(ctx, hub.Mailboxes, native.MailboxStream); err != nil {
		return nil, err
	}
	copied, err := readCopied(ctx, hub.Mailboxes)
	if err != nil {
		return nil, err
	}
	for _, s := range []*store{log, mailboxes} {
		s.copied = copied
		if err := s.takeNotes(plan.Notes); err != nil {
			return nil, err
		}
	}
	stores := lost(log, mailboxes)
	if len(stores) == 0 && !slices.ContainsFunc(plan.Notes, func(n Note) bool { return log.replaced(n) || mailboxes.replaced(n) }) {
		return nil, errors.New("no note is about a store that these servers hold: see that NATS_URLS and NATIVE_NATS_URLS are those of fan-out, and else ask the owner of fan-out")
	}
	for _, s := range stores {
		renewal, err := s.renewal(ctx)
		if err != nil {
			return nil, fmt.Errorf("read the messages of %s: %w", s.Stream, err)
		}
		plan.Renewals = append(plan.Renewals, renewal)
	}
	return plan, nil
}

func lost(log, mailboxes *store) []*store {
	switch {
	case len(log.notes) == 0 && len(mailboxes.notes) == 0:
		return nil
	case len(log.notes) == 0:
		return []*store{mailboxes}
	case len(mailboxes.notes) == 0 && mailboxes.isFresh():
		return []*store{log}
	}
	return []*store{mailboxes, log}
}

func readIdentity(ctx context.Context, conn topology.Requester, stream string) (topology.Identity, error) {
	read, err := topology.ReadIdentity(ctx, conn, stream)
	if topology.IsMomentary(err) {
		return read, fmt.Errorf("%w: see that its servers are up, and run the command again in a minute", err)
	}
	return read, err
}

type copied struct {
	logID, mailboxID string
	at               time.Time
}

func readCopied(ctx context.Context, mailboxes topology.Requester) (copied, error) {
	newest, err := bus.LastValue(ctx, bus.JetStreamAPI{Requests: mailboxes}, native.MailboxStream, native.SessionMailboxPrefix+">", "")
	if err != nil {
		return copied{}, fmt.Errorf("read the newest session copy: %w", err)
	}
	if len(newest.Header) == 0 {
		return copied{}, nil
	}
	header, err := nats.DecodeHeadersMsg(newest.Header)
	if err != nil {
		return copied{}, fmt.Errorf("read the newest session copy: %w", err)
	}
	return copied{logID: header.Get(native.HeaderLogID), mailboxID: header.Get(native.HeaderMailboxID), at: newest.StoredAt}, nil
}

func (s *store) api() bus.JetStreamAPI { return bus.JetStreamAPI{Requests: s.conn} }

func (s *store) isFresh() bool { return s.Before != "" && signkey.StreamOf(s.copiedAs()) != s.ID }

func (s *store) replaced(n Note) bool {
	return s.Before != "" && signkey.StreamOf(n.Sign.Store) == s.Before
}

func (s *store) takeNotes(notes []Note) error {
	for _, n := range notes {
		isEarlier := signkey.StreamOf(s.copiedAs()) == s.ID && s.copiedAs() != n.Sign.Store && s.copied.at.After(n.NotedAt)
		if signkey.StreamOf(n.Sign.Store) != s.ID || isEarlier {
			continue
		}
		if len(s.notes) != 0 && s.notes[0].Sign.Store != n.Sign.Store {
			return fmt.Errorf("%s names the store %s and %s names it %s, and only one of them can be right: leave both notes, and ask the owner of fan-out", s.notes[0].Key, s.notes[0].Sign.Store, n.Key, n.Sign.Store)
		}
		s.notes = append(s.notes, n)
	}
	return nil
}

func (s *store) since() time.Time {
	earliest := s.notes[0].Sign.StoredAt
	for _, n := range s.notes {
		earliest = min(earliest, n.Sign.StoredAt)
		if n.Sign.LookAt != 0 {
			earliest = min(earliest, n.Sign.LookAt)
		}
	}
	return time.UnixMilli(int64(earliest)).Add(-Margin)
}

func (s *store) renewal(ctx context.Context) (Renewal, error) {
	r := Renewal{Store: s.Identity, Next: id.New(), Recovery: topology.Recovery{Before: s.ID}}
	through := s.Last
	if len(s.notes) != 0 {
		r.Since = s.since()
		first, err := bus.FirstValueSince(ctx, s.api(), s.Stream, r.Since)
		switch {
		case first.Seq != 0:
			through = first.Seq - 1
		case !errors.Is(err, bus.ErrNoMessage):
			return Renewal{}, err
		}
	}
	for seq := through; seq >= max(s.First, 1); seq-- {
		read, err := bus.ReadExactValue(ctx, s.api(), s.Stream, seq)
		switch {
		case read.Value.Seq != 0 && !r.Since.IsZero() && !read.Value.StoredAt.Before(r.Since):
			return Renewal{}, fmt.Errorf("message %d is from %s, and the search by time did not find it: run the command again", seq, read.Value.StoredAt.Format(time.RFC3339Nano))
		case read.Value.Seq != 0:
			r.Recovery.Through, r.Recovery.At = through, read.Value.StoredAt
			return r, nil
		case !errors.Is(err, bus.ErrNoMessage):
			return Renewal{}, err
		}
	}
	return r, nil
}

// Write carries the plan out, and tells each change once the store's leader shows it. It ends before a change where
// a note or the store's settings are no longer those of the plan. Read then gives the plan for what is left.
func (p *Plan) Write(ctx context.Context, tell func(Renewal)) error {
	for _, r := range p.Renewals {
		notes, err := p.notes(ctx)
		if err != nil {
			return fmt.Errorf("every note has to be readable: %w", err)
		}
		if !slices.EqualFunc(notes, p.Notes, func(a, b Note) bool { return a.Key == b.Key && a.Revision == b.Revision }) {
			return fmt.Errorf("%s stays as it is, since a note changed after it was read: run the command again", r.Store.Stream)
		}
		if err := r.Store.Renew(ctx, p.reach(r.Store.Stream), r.Next, r.Recovery); err != nil {
			advice := "run the command again"
			if errors.Is(err, topology.ErrSettingsChanged) {
				advice = "see that no topology run and no start of a listener is under way, and " + advice
			}
			return fmt.Errorf("%w: %s", err, advice)
		}
		tell(r)
	}
	return nil
}

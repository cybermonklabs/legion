package slice

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const copyStretch = 1000

type leftovers struct {
	entries look.Entries
	bucket  *look.StreamLeader
}

func (l leftovers) AnyEntry(ctx context.Context) (bool, error) {
	if stands, err := l.entries.AnyEntry(ctx); stands || err != nil {
		return stands, err
	}
	_, err := l.bucket.Newest(ctx, "$KV."+native.FanoutBucket+".behind.>")
	if !errors.Is(err, nats.ErrMsgNotFound) {
		return err == nil, err
	}
	return l.anyRowWithAList(ctx)
}

func (l leftovers) anyRowWithAList(ctx context.Context) (bool, error) {
	for from := uint64(1); ; from++ {
		seq, err := l.bucket.Next(ctx, "$KV."+native.FanoutBucket+".newest.>", from)
		if errors.Is(err, nats.ErrMsgNotFound) {
			return false, nil
		}
		var stored route.Message
		if err == nil {
			from = seq
			stored, err = l.bucket.Get(ctx, seq)
		}
		switch {
		case errors.Is(err, nats.ErrMsgNotFound):
			continue
		case errors.Is(err, bus.ErrUnreadableSubject):
			return true, nil
		case err != nil:
			return false, err
		}
		if row, err := native.DecodeFanoutRow(stored.Data); err != nil || row.List != nil {
			return true, nil
		}
	}
}

func (s *Start) begin(ctx context.Context, cfg Config, d Takeover, judge Look) error {
	began, err := judge.Start(ctx, leftovers{entries: d.AnyEntry, bucket: look.NewStreamLeader(d.Mailboxes, "KV_"+native.FanoutBucket)})
	if err != nil {
		return err
	}
	at := began.Place
	s.fresh = true
	s.Place = native.FanoutPlace{
		LogID: s.Stores.Log.ID(), LogSeq: at.Seq, LogAt: at.StoredAt, EmptyAt: at.EmptyAt, MailboxID: s.Stores.Mailboxes.ID(),
		Began: &native.FanoutBegan{LogID: s.Stores.Log.ID()},
	}
	if began.Lost {
		if !s.lost {
			d.finds(PlaceLost)
		}
		s.lost = true
		slog.ErrorContext(ctx, "fanout: a slice's place was lost, so it starts at the log's first message", "slice", cfg.Slice, "log_seq", at.Seq, "log_last", began.LogLast)
		return nil
	}
	s.Place.Began.LogSeq = at.Seq
	stands, err := messageAt(ctx, d, at.Seq)
	if err != nil {
		return err
	}
	s.Place.LookSum, s.Place.LookSeq, s.Place.LookAt = sumOf(nil, 0), at.Seq, stands.StoredAt
	return s.writeAtOnce(ctx, cfg, d, s.Place)
}

func (s *Start) readCopies(ctx context.Context, slice int, d Takeover) error {
	store, err := storeOf(ctx, d.Mailboxes, native.MailboxStream)
	switch {
	case err != nil:
		return err
	case store.id != s.Stores.Mailboxes.Now.Stream:
		return ErrStoreChanged
	case s.fresh && s.copiesRead == 0:
		if err := s.readNewestCopies(ctx, slice); err != nil {
			return err
		}
		s.copiesRead = store.last
	}
	take := func(raw *nats.RawStreamMsg) {
		if name, ok := mailboxSession(raw.Subject); ok && topology.FanoutSliceOf(name) == slice {
			if r, err := resultOf(raw); err == nil {
				s.copies = append(s.copies, namedBy(r, raw.Data, s.Stores.Log.ID())...)
				if s.stoodAt == nil {
					s.stoodAt = make(map[string]uint64)
				}
				s.stoodAt[name] = max(s.stoodAt[name], raw.Sequence)
			}
		}
	}
	for next := max(s.copiesRead+1, s.Place.MailboxSeq+1, store.first); next <= store.last; next = s.copiesRead + 1 {
		last := min(next+copyStretch-1, store.last)
		missing, err := s.entries.once(ctx, numbers(next, last), take)
		if err != nil {
			return err
		}
		s.missing, s.copiesRead = append(s.missing, missing...), last
	}
	if err := s.entries.again(ctx, s.missing, take); err != nil {
		return err
	}
	s.missing = nil
	return nil
}

func (s *Start) readNewestCopies(ctx context.Context, slice int) error {
	sessions, err := s.entries.sessions(ctx)
	if err != nil {
		return err
	}
	var mu sync.Mutex
	var copies []readMessage
	gets, at := errgroup.WithContext(ctx)
	gets.SetLimit(mailReads)
	for _, session := range sessions {
		if topology.FanoutSliceOf(session) != slice {
			continue
		}
		gets.Go(func() error {
			named, err := s.namedByNewest(at, session)
			mu.Lock()
			defer mu.Unlock()
			copies = append(copies, named...)
			return err
		})
	}
	if err := gets.Wait(); err != nil {
		return err
	}
	s.copies = append(s.copies, copies...)
	return nil
}

func (s *Start) namedByNewest(ctx context.Context, session string) ([]readMessage, error) {
	raw, err := s.entries.newest(ctx, session)
	if notGiven(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r, err := resultOf(raw)
	if err != nil {
		return nil, nil
	}
	if named := namedBy(r, raw.Data, s.Stores.Log.ID()); len(named) > 0 {
		return named, nil
	}
	floor, err := s.entries.floor(ctx, raw, nil)
	if err != nil || floor == nil {
		return nil, err
	}
	return namedBy(*floor, nil, s.Stores.Log.ID()), nil
}

func (s *Start) named() []readMessage {
	id, start := s.Stores.Log.ID(), look.StartOf(s.Place)
	above := start.Seq
	of := make(map[look.Known]readMessage)
	add := func(m readMessage) {
		if known, stands := of[m.Known]; m.LogID == id && m.Seq > 0 && (!stands || known.digest == "") {
			of[m.Known] = m
		}
	}
	addAbove := func(m readMessage) {
		if m.Seq > above {
			add(m)
		}
	}
	for _, m := range s.copies {
		add(m)
	}
	if s.limit != nil {
		add(readMessage{Known: *s.limit})
	}
	if s.Place.LogAt > 0 {
		add(readMessage{Known: look.Known{LogID: s.Place.LogID, Seq: s.Place.LogSeq, StoredAt: s.Place.LogAt}})
	}
	if start.StoredAt > 0 && start.Seq != s.Stores.Log.LossThrough {
		add(readMessage{Known: start})
	}
	if s.Place.NamedAt > 0 {
		addAbove(readMessage{Known: look.Known{LogID: s.Place.NamedLogID, Seq: s.Place.NamedSeq, StoredAt: s.Place.NamedAt}})
	}
	for _, row := range s.Rows {
		addAbove(readMessage{Known: look.Known{LogID: row.Row.LogID, Seq: row.Row.LogSeq, StoredAt: row.Row.LogTime}, gapAt: row.Row.GapAt})
		for _, list := range []*native.FanoutListEntry{row.Row.List, row.Row.PreviousList} {
			if list != nil {
				addAbove(readMessage{Known: knownList(*list)})
			}
		}
	}
	for _, mark := range s.Behind {
		if mark.LogAt > 0 {
			known := look.Known{LogID: mark.LogID, Seq: mark.LogSeq, StoredAt: mark.LogAt}
			if mark.LogSeq == mark.ListLogSeq && mark.LogID == mark.ListLogID {
				known.Write = mark.ListWriteID
			}
			addAbove(readMessage{Known: known})
		}
	}
	for _, list := range s.Lists {
		if list.Entry.StoredAt > 0 {
			addAbove(readMessage{Known: look.Known{LogID: id, Seq: list.ownSeq(), StoredAt: list.Entry.StoredAt, Write: list.Entry.WriteID}})
		}
	}
	return slices.Collect(maps.Values(of))
}

func (s *Start) lookAtCopies(ctx context.Context, slice int, d Takeover, judge Look) (*native.FanoutSign, error) {
	if s.placed && (s.Place.LogID != s.Stores.Log.ID() || s.Place.MailboxID != s.Stores.Mailboxes.ID()) {
		return nil, nil
	}
	if err := s.readCopies(ctx, slice, d); err != nil {
		return nil, err
	}
	fresh := s.copies[s.right:]
	_, sign, err := compareAtStart(ctx, judge, fresh)
	if err == nil {
		s.right = len(s.copies)
	}
	return sign, err
}

func compareAtStart(ctx context.Context, judge Look, named []readMessage) (look.Compared, *native.FanoutSign, error) {
	found, err := judge.Compare(ctx, func(look.Lead) []look.Known { return knownOf(named) })
	switch {
	case err != nil:
		return found, nil, err
	case found.Verdict == look.Uncounted:
		return found, nil, ErrStoreChanged
	case found.Verdict == look.Sign:
		return found, signOf(found.Known, named), nil
	}
	return found, nil, nil
}

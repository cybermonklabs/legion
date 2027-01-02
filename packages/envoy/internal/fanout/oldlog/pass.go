package oldlog

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Run makes one pass after another until ctx ends, another process sets the slice's old-log reader back,
// which gives logread.ErrSetBack, or the log is another one, which gives ErrLogChanged. After ErrSetBack
// the claim has to be checked before Run is called again. That Run goes on behind the last message that this
// one has settled for each session.
func (p *Pass) Run(ctx context.Context) error {
	ctx, end := context.WithCancelCause(ctx)
	var beside sync.WaitGroup
	defer beside.Wait()
	defer end(nil)
	p.pace.begin()
	beside.Go(func() { p.rewriteMarks(ctx) })
	beside.Go(func() { end(p.readOwn(ctx)) })
	for {
		err := p.await(ctx)
		if err == nil {
			err = p.pass(ctx)
		}
		if err != nil {
			return cmp.Or(context.Cause(ctx), err)
		}
	}
}

func (p *Pass) await(ctx context.Context) error {
	for len(p.waiting()) == 0 {
		p.date(ctx)
		retry := p.cfg.Clock.NewTimer(p.cfg.RetryEvery)
		select {
		case <-p.wake:
		case <-retry.C():
		case <-ctx.Done():
		}
		retry.Stop()
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
	}
	return nil
}

func (p *Pass) waiting() []*session {
	readable, now := p.d.RightsReadable(), p.cfg.Clock.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.arrived = nil
	var waiting []*session
	for _, s := range p.sessions {
		if s.waits(readable, now) {
			waiting = append(waiting, s)
		}
	}
	slices.SortFunc(waiting, func(a, b *session) int {
		return cmp.Or(cmp.Compare(a.after, b.after), cmp.Compare(a.from, b.from), cmp.Compare(a.name, b.name))
	})
	return waiting
}

func (p *Pass) pass(ctx context.Context) error {
	ofSlice := func(name string) bool { return topology.FanoutSliceOf(name) == p.cfg.Slice }
	routes := route.New(p.d.Lists, p.d.Visible, append(slices.Clone(p.d.Routing), route.TopicsOf(ofSlice))...)
	routes.Owns(func(name string) bool { return p.onPass(name) != nil })
	var from uint64
	var prepaid bool
	for _, s := range p.waiting() {
		if from != 0 && (s.from < from || s.from > from+p.cfg.JoinDistance) {
			continue
		}
		paid := s.prepaid
		if p.board(ctx, routes, s) && from == 0 {
			from, prepaid = s.from, paid
		}
	}
	if from == 0 {
		return nil
	}
	defer p.endPass()
	if !prepaid {
		if err := p.block(ctx); err != nil {
			return err
		}
	}
	reader, err := p.d.Open(ctx, from)
	if err != nil {
		slog.WarnContext(ctx, "fanout: the old log cannot be opened and is tried again", "slice", p.cfg.Slice, "from", from, "error", err)
		return p.pause(ctx)
	}
	defer func() { _ = reader.Close() }()
	p.beginPass()
	p.date(ctx)
	return p.read(ctx, routes, reader, from)
}

func (p *Pass) read(ctx context.Context, routes *route.State, reader Reader, next uint64) error {
	var read uint64
	var bytes int
	for {
		for ; bytes >= p.cfg.BlockBytes; bytes -= p.cfg.BlockBytes {
			if p.givesWay(next) {
				return nil
			}
			if err := p.block(ctx); err != nil {
				return err
			}
		}
		p.admit(ctx, routes, next)
		if next > read {
			var err error
			if read, err = p.handBack(ctx, next-1); err != nil {
				return err
			}
		}
		if p.empty() {
			return nil
		}
		if next > read {
			if err := p.pause(ctx); err != nil {
				return err
			}
			continue
		}
		m, err := p.next(ctx, reader)
		var hole *logread.Hole
		if errors.As(err, &hole) {
			p.lose(hole)
			return nil
		}
		if err != nil {
			return err
		}
		if m.LogID != p.stream {
			return ErrLogChanged
		}
		m.LogID = p.cfg.LogID
		p.d.Slice.Read(m)
		bytes += storedBytes(m)
		verdict, entry, err := p.apply(ctx, routes, m)
		if err != nil {
			return err
		}
		p.hand(m, verdict, entry)
		if entry != nil && entry.Kind == route.EntryHandover {
			p.follow(ctx, routes, m, *entry)
		}
		next = m.Seq + 1
	}
}

func (p *Pass) next(ctx context.Context, reader Reader) (route.Message, error) {
	for {
		m, err := reader.Next(ctx)
		var hole *logread.Hole
		if err == nil || errors.As(err, &hole) || errors.Is(err, logread.ErrSetBack) {
			return m, err
		}
		slog.WarnContext(ctx, "fanout: the old log cannot be read and is tried again", "slice", p.cfg.Slice, "error", err)
		if err := p.pause(ctx); err != nil {
			return route.Message{}, err
		}
	}
}

func (p *Pass) apply(ctx context.Context, routes *route.State, m route.Message) (route.Verdict, *route.ListEntry, error) {
	for {
		verdict, err := routes.Apply(m)
		if err == nil && strings.HasPrefix(m.Subject, native.SessionListPrefix) {
			var entry route.ListEntry
			if entry, err = p.d.Lists.DecodeList(m.Subject, m.Header, m.Data); err == nil {
				return verdict, &entry, nil
			}
		}
		if err == nil {
			return verdict, nil, nil
		}
		slog.ErrorContext(ctx, "fanout: a pass cannot route a message of the old log and waits at it", "slice", p.cfg.Slice, "log_seq", m.Seq, "error", err)
		if err := p.pause(ctx); err != nil {
			return route.Verdict{}, nil, err
		}
	}
}

// givesWay ends a pass for a session that is too far above it to join and near the slice's own place, since that one
// needs little of the log. The sessions of this pass then wait behind it.
func (p *Pass) givesWay(next uint64) bool {
	readable, now, near := p.d.RightsReadable(), p.cfg.Clock.Now(), p.d.Slice.Reached()
	p.mu.Lock()
	defer p.mu.Unlock()
	waits := false
	for _, s := range p.sessions {
		waits = waits || s.waits(readable, now) && s.from > next+p.cfg.JoinDistance && s.from+p.cfg.JoinDistance >= near
	}
	for _, s := range p.sessions {
		if waits && s.on {
			s.after = p.passes + 1
		}
	}
	return waits
}

func (p *Pass) admit(ctx context.Context, routes *route.State, next uint64) {
	readable, now := p.d.RightsReadable(), p.cfg.Clock.Now()
	p.mu.Lock()
	arrived := p.arrived
	p.arrived = nil
	near := slices.DeleteFunc(slices.Clone(arrived), func(s *session) bool {
		return !s.waits(readable, now) || s.from < next || s.from > next+p.cfg.JoinDistance
	})
	p.mu.Unlock()
	for _, s := range near {
		p.board(ctx, routes, s)
	}
	if len(arrived) > 0 {
		p.date(ctx)
	}
}

func (p *Pass) board(ctx context.Context, routes *route.State, s *session) bool {
	entries, err := p.listsOf(ctx, s)
	return p.boardBy(ctx, routes, s, entries, err)
}

func (p *Pass) listsOf(ctx context.Context, s *session) ([]route.ListEntry, error) {
	p.mu.Lock()
	var storedAt int64
	if s.from == s.mark.LogSeq {
		storedAt = s.mark.LogAt
	}
	mark := s.markAt(s.mark.LogID, s.from, storedAt, s.list)
	p.mu.Unlock()
	return p.d.History.At(ctx, s.name, mark)
}

// boardBy takes what History answered for the session from its next message on.
func (p *Pass) boardBy(ctx context.Context, routes *route.State, s *session, entries []route.ListEntry, err error) bool {
	if !p.takeLists(ctx, routes, s, entries, err) {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	s.on, s.noRights, s.prepaid, s.after = true, false, false, p.passes+1
	return true
}

func (p *Pass) takeLists(ctx context.Context, routes *route.State, s *session, entries []route.ListEntry, err error) bool {
	var unread *UnreadError
	if errors.As(err, &unread) {
		err = p.tellUnread(ctx, s, unread, entries)
	}
	if err != nil {
		p.again(ctx, s, "fanout: the lists of a session that is behind cannot be read and are tried again", err)
		return false
	}
	routes.Load(entries)
	return true
}

func (p *Pass) again(ctx context.Context, s *session, what string, err error) {
	slog.WarnContext(ctx, what, "slice", p.cfg.Slice, "session", s.name, "log_seq", s.from, "error", err)
	p.mu.Lock()
	defer p.mu.Unlock()
	s.notBefore = p.cfg.Clock.Now().Add(p.cfg.RetryEvery)
}

// follow reads the lists behind a handover that leads the chain of a boarded session to a name without an entry, since
// that name's entry can stand below the pass and say that the chain leads nowhere. It does the same for the session to
// which the handover leads, since the names that the other one had replaced now lead there too. It reads the chains of
// the session that handed over alone, since the record of the other can name a thousand that hand over next. A session
// of the pass hears of a name that cannot be read, and waits for its next pass where the read gives no answer.
func (p *Pass) follow(ctx context.Context, routes *route.State, m route.Message, handover route.ListEntry) {
	heir, _ := routes.End(handover.Session, m.StoredAt)
	follows := slices.DeleteFunc(p.boarded(), func(s *session) bool {
		end, ok := routes.End(s.name, m.StoredAt)
		unknown, inherits := !ok && end != s.name, s.name == heir && s.name != handover.Session
		return !unknown && !inherits || cmp.Or(handover.FirstSeq, m.Seq) < s.from
	})
	if len(follows) == 0 {
		return
	}
	entries, err := p.d.History.At(ctx, handover.Session, native.FanoutBehind{
		LogID: m.LogID, LogSeq: m.Seq + 1, List: m.Data, ListLogID: m.LogID, ListLogSeq: m.Seq, ListCountFrom: m.Seq, ListWriteID: handover.WriteID,
	})
	if err == nil {
		routes.Load(entries)
		return
	}
	for _, s := range follows {
		p.mu.Lock()
		s.on, s.from, s.fromAt = false, m.Seq+1, m.StoredAt
		p.mu.Unlock()
		p.boardBy(ctx, routes, s, entries, err)
	}
}

func (p *Pass) hand(m route.Message, verdict route.Verdict, entry *route.ListEntry) {
	p.mu.Lock()
	p.readSeq, p.readAt = m.Seq, m.StoredAt
	if entry != nil {
		if s := p.sessions[entry.Session]; s != nil && s.on && m.Seq > s.list.seq {
			s.list = listOf(m, *entry)
		}
	}
	p.mu.Unlock()
	p.give(m, verdict, p.owes)
}

func (p *Pass) give(m route.Message, verdict route.Verdict, owes func(name string, seq uint64) *session) {
	of := make(map[string]*owed)
	var names []string
	p.mu.Lock()
	for _, name := range verdict.Behind {
		if s := owes(name, m.Seq); s != nil {
			s.on, s.from, s.fromAt = false, m.Seq, m.StoredAt
			s.noRights, s.notBefore = true, p.cfg.Clock.Now().Add(p.cfg.RetryEvery)
		}
	}
	for _, c := range verdict.Copies {
		s := owes(c.Session, m.Seq)
		if s == nil {
			continue
		}
		o := of[c.Session]
		if o == nil {
			o = &owed{logID: m.LogID, seq: m.Seq, at: m.StoredAt, list: s.list}
			of[c.Session], names = o, append(names, c.Session)
			s.handed = append(s.handed, o)
		}
		o.copies = append(o.copies, c)
		s.unwritten++
	}
	for _, drop := range verdict.Dropped {
		if s := owes(drop.Session, m.Seq); s != nil && drop.Reason == route.DropUnreadable && of[s.name] == nil {
			o := &owed{logID: m.LogID, seq: m.Seq, at: m.StoredAt, list: s.list}
			of[s.name], names = o, append(names, s.name)
			s.handed = append(s.handed, o)
			s.unwritten++
		}
	}
	sessions := make([]*session, len(names))
	for i, name := range names {
		s := p.sessions[name]
		sessions[i] = s
		if s.unwritten >= p.cfg.Unwritten {
			s.on, s.from, s.fromAt = false, m.Seq+1, m.StoredAt
		}
	}
	p.mu.Unlock()
	for _, s := range sessions {
		o := of[s.name]
		p.d.Slice.Owed(s.name, s.turn, m, o.copies, func(err error) { p.stored(s, o, err) })
	}
}

func (p *Pass) stored(s *session, o *owed, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		p.dropLocked(s)
		return
	}
	o.done = true
	for len(s.handed) > 0 && s.handed[0].done {
		s.written = s.handed[0]
		s.unwritten -= max(len(s.written.copies), 1)
		s.written.copies = nil
		s.handed = s.handed[1:]
	}
	if len(s.handed) > 0 {
		return
	}
	if s.joined {
		p.dropLocked(s)
	}
	p.wakeUp(s)
}

func (p *Pass) handBack(ctx context.Context, through uint64) (uint64, error) {
	for _, s := range p.boarded() {
		joined, read, err := p.d.Slice.CaughtUp(ctx, s.name, s.turn, through)
		if ctx.Err() != nil {
			return 0, context.Cause(ctx)
		}
		if err == nil && !joined {
			return read, nil
		}
		p.mu.Lock()
		s.on, s.joined = false, joined
		if err != nil || len(s.handed) == 0 {
			p.dropLocked(s)
		}
		p.mu.Unlock()
	}
	return through, nil
}

func (p *Pass) lose(hole *logread.Hole) {
	for _, s := range p.boarded() {
		if s.from <= hole.Last {
			p.loseOf(s, &logread.Hole{First: max(hole.First, s.from), Last: hole.Last})
		}
	}
}

func (p *Pass) loseOf(s *session, hole *logread.Hole) {
	p.mu.Lock()
	p.dropLocked(s)
	p.mu.Unlock()
	p.d.Lost(s.name, s.turn, hole)
}

func (p *Pass) date(ctx context.Context) {
	p.mu.Lock()
	var oldest *session
	for _, s := range p.sessions {
		if s.late() && !s.joined && (oldest == nil || s.from < oldest.from) {
			oldest = s
		}
	}
	p.mu.Unlock()
	if oldest == nil || oldest.fromAt != 0 {
		return
	}
	at, err := p.d.StoredAt(ctx, oldest.from)
	if err != nil {
		slog.WarnContext(ctx, "fanout: the age of the oldest late copy is not readable", "slice", p.cfg.Slice, "log_seq", oldest.from, "error", err)
		return
	}
	p.mu.Lock()
	oldest.fromAt = at.UnixNano()
	p.mu.Unlock()
}

func (p *Pass) beginPass() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.passes++
}

func (p *Pass) endPass() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, s := range p.sessions {
		if s.on && p.readSeq >= s.from {
			s.from, s.fromAt = p.readSeq+1, p.readAt
		}
		s.on = false
	}
	p.readSeq, p.readAt = 0, 0
}

func (p *Pass) block(ctx context.Context) error {
	if err := p.pace.block(ctx); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.blocks++
	return nil
}

func (p *Pass) pause(ctx context.Context) error {
	if err := p.cfg.Clock.Sleep(ctx, p.cfg.RetryEvery); err != nil {
		return context.Cause(ctx)
	}
	return nil
}

func (p *Pass) onPass(name string) *session {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.owes(name, ^uint64(0))
}

func (p *Pass) owes(name string, seq uint64) *session {
	if s := p.sessions[name]; s != nil && s.on && seq >= s.from {
		return s
	}
	return nil
}

func (p *Pass) empty() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, s := range p.sessions {
		if s.on {
			return false
		}
	}
	return true
}

func (p *Pass) boarded() []*session {
	p.mu.Lock()
	defer p.mu.Unlock()
	var on []*session
	for _, s := range p.sessions {
		if s.on {
			on = append(on, s)
		}
	}
	slices.SortFunc(on, func(a, b *session) int { return cmp.Compare(a.name, b.name) })
	return on
}

func (p *Pass) dropLocked(s *session) {
	if p.sessions[s.name] == s {
		delete(p.sessions, s.name)
	}
}

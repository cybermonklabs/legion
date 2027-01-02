package slice

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const requestTimeout = 10 * time.Second

type core struct {
	r       *Runner
	d       Dependencies
	cfg     Config
	ctx     context.Context
	stop    context.CancelCauseFunc
	workers sync.WaitGroup
	entries *entries

	owner            state.Owner
	logID, mailboxID string
	route            *route.State
	asked            judgements
	ahead            *behindHandover
	sessions         map[string]*session
	front            *frontier

	arrived       []route.Message
	retrying      bool
	read, applied uint64
	log, mail     *reading
	limit         uint64
	full          fullWindow
	stand         *native.FanoutStop
	ending        *ending

	rowsOpen int
	rowQueue []*session

	short map[*session]bool

	placed        native.FanoutPlace
	placedMessage *route.Message
	written       bool
	passing       []uint64
	placeDue      bool
	stopCause     string
	holed         bool
	signed        bool
	noting        bool
	noted         int
	unlooked      bool
	held          bool
	watching      bool
	looked        *native.FanoutPlace
	lookedMessage *route.Message
	lastRead      readMessage
	reads         *reads
	stretch       *stretch
	mailServed    uint64
	clock         func() moment
	untold        map[*session]bool
	othersPassed  map[string]StoredList
	ages          *moment
	agesBusy      bool
	placeWritten  time.Time
	lookedAt      moment
	lostPlace     bool
	led           bool
	goodLead      look.Leadership
	compared      uint64
	readAll       bool
	stores        Stores
	bucket        string
	stoodSince    time.Time
	ownerBusy     bool
	unverified    bool
	renewal       bool
	marks         []markWrite

	began          *native.FanoutBegan
	taken, clockAt time.Time
	quiet, reading readLane
	changed        []changedRow
	storing        int
	storesChanged  bool

	mailRoom chan struct{}
	holdEnds bool
	holdLast uint64

	wakes     *wakes
	answering answering
	forged    forgedLine
	stoodAt   map[string]uint64
	step      time.Duration
}

type fullWindow struct {
	next            uint64
	since           moment
	madeRoom, waits bool
}

func newCore(r *Runner) *core {
	c := &core{
		step: requestTimeout,
		r:    r, d: r.d, cfg: r.cfg, sessions: make(map[string]*session), short: make(map[*session]bool), untold: make(map[*session]bool), clock: clockNow,
		quiet: readLane{limit: r.cfg.QuietReads}, reading: readLane{limit: r.cfg.RowWrites}, mailRoom: make(chan struct{}, r.cfg.Window),
	}
	c.wakes = newWakes(c, r.d.Wakes)
	return c
}

// judgements keeps what route asks about the message that it judges, since route itself goes on to later lists and
// chains, and a copy that waits can have to be judged once more by those of its own message.
type judgements struct {
	route.Visibility
	of map[string]route.Judgement
}

func (j judgements) Judge(asked route.Judgement) visible.Verdict {
	j.of[asked.Session] = asked
	return j.Visibility.Judge(asked)
}

func (c *core) run(parent context.Context, start Start) error {
	c.ctx, c.stop = context.WithCancelCause(parent)
	defer c.workers.Wait()
	defer c.stop(nil)
	var err error
	if c.entries, err = newEntries(c.d.Mailboxes, c.cfg.Slice); err != nil {
		return err
	}
	c.entries.step = c.step
	c.entries.goOnFrom(start.entries, func(seq uint64) {
		c.r.count.missing.Add(1)
		c.d.Writer.Missing(seq)
	})
	c.load(start)
	c.wakes.begin(start.Place)
	c.hold(c.taken)
	c.readLogFrom(c.read + 1)
	ticker := time.NewTicker(c.cfg.PlaceEvery)
	defer ticker.Stop()
	for {
		c.pump()
		select {
		case <-c.ctx.Done():
			return context.Cause(c.ctx)
		case <-ticker.C:
			c.tellForged()
			c.watch()
		case <-c.r.queue.wake:
			for _, event := range c.r.queue.take() {
				if c.ctx.Err() != nil {
					return context.Cause(c.ctx)
				}
				event()
			}
		}
	}
}

func (c *core) load(start Start) {
	c.owner, c.placed, c.began = start.Owner, start.Place, start.Place.Began
	c.taken, c.clockAt = start.Taken, start.LogTime
	if c.taken.IsZero() {
		c.taken = time.Now()
	}
	c.logID, c.mailboxID = start.Place.LogID, start.Place.MailboxID
	c.stores, c.bucket = start.Stores, start.bucket
	c.stretch, c.mailServed = newStretch(start.Place, start.Unread, start.next), start.Place.MailboxSeq
	if start.lost {
		c.mailServed = everyEntry
	}
	if start.written.IsZero() && !start.lost {
		start.written = time.Now()
	}
	c.lostPlace, c.placeWritten = start.lost, start.written
	now := c.clock()
	c.lookedAt = now.ago(now.wall.Sub(start.written))
	from, begins := c.stretch.start, start.Place
	begins.LogSeq, begins.LogAt = from.Seq, from.StoredAt
	c.read, c.applied = from.Seq, from.Seq
	c.front = newFrontier(begins)
	c.front.holding = true
	c.reads, c.compared, c.stoodAt = newReads(from.Seq, start.compared), start.copiesRead, start.stoodAt
	c.reads.add(readMessage{Known: from})
	c.reads.add(readMessage{Known: c.placedAt().Known})
	c.asked = judgements{Visibility: c.d.Visible, of: make(map[string]route.Judgement)}
	c.route = route.New(c.d.Lists, c.asked, append(slices.Clone(c.d.Routing), route.TopicsOf(c.owns))...)
	c.route.Owns(c.owns)
	for name, row := range start.Rows {
		s := c.session(name)
		s.row, s.revision, s.named = c.underPresent(row.Row), row.Revision, row.Row.List
		s.rowCopy = s.row.Copy
	}
	passed := newestPassed(start.Lists, start.Place.LogSeq)
	entries := c.lookAtLists(start, passed)
	for _, list := range start.Lists {
		entries = append(entries, list.Entry)
		if c.owns(list.Entry.Session) {
			c.session(list.Entry.Session).addList(list)
		}
	}
	c.route.Load(entries)
	c.route.Begin(from.Seq)
	c.listsStand(start)
	for name, list := range passed {
		if !c.owns(name) {
			continue
		}
		s := c.session(name)
		s.passed = &list
		if c.isNewer(s.row.List, list) {
			state.ApplyList(&s.row, c.accepted(list))
		}
	}
	for name, row := range start.Rows {
		if s := c.sessions[name]; row.Row.LogID != "" && compareRow(&row.Row, s.row, c.mailboxID) != standingOwn {
			c.changed = append(c.changed, changedRow{s: s, revision: row.Revision})
		}
	}
	lowered := c.front.add(from.Seq, from.StoredAt, 1)
	for name, mark := range start.Behind {
		s := c.session(name)
		s.behind = &behind{mark: c.markUnderPresent(mark), stored: true, written: start.markWritten[name]}
		if s.behind.written.IsZero() {
			s.behind.written = time.Now()
		}
		c.owesFromStart(s, lowered)
	}
	c.front.complete(lowered)
	c.passedOfOthers(passed)
	for name, mark := range start.Behind {
		if s := c.sessions[name]; mark.OwesSince != 0 {
			c.ask(s, look.Asked{Since: mark.OwesSince, Written: uint64(s.behind.written.UnixMilli())}, 0, nil)
			c.keepDebt(s)
		}
	}
	c.tellStoodStill(start.Unread)
	if start.ages.written != nil {
		c.takeAges(start.ages)
	}
	for name := range start.Behind {
		c.tellMarked(c.sessions[name])
	}
	c.tellNotReadable(start.NotReadable)
}

func (c *core) isNewer(named *native.FanoutListEntry, list StoredList) bool {
	return named == nil || named.LogID != c.logID || named.LogSeq < list.ownSeq()
}

func (c *core) accepted(list StoredList) native.FanoutListEntry {
	return native.FanoutListEntry{
		LogSeq: list.ownSeq(), WriteID: list.Entry.WriteID, FirstSeq: list.firstSeq(), WriteBefore: list.Entry.WriteBefore,
		StoredAt: list.Entry.StoredAt, LogID: c.logID, RecordsID: c.cfg.RecordsID,
	}
}

func (c *core) owns(session string) bool { return topology.FanoutSliceOf(session) == c.cfg.Slice }

func (c *core) session(name string) *session {
	s := c.sessions[name]
	if s == nil {
		s = &session{name: name, tell: true}
		c.sessions[name] = s
	}
	return s
}

func (c *core) work(do func(context.Context) func()) { c.workFor(requestTimeout, do) }

func (c *core) workFor(limit time.Duration, do func(context.Context) func()) {
	c.workers.Add(1)
	go func() {
		defer c.workers.Done()
		ctx, cancel := context.WithTimeout(c.ctx, limit)
		defer cancel()
		c.r.queue.put(do(ctx))
	}()
}

func (c *core) walk(do func(context.Context) func()) {
	c.workers.Add(1)
	go func() {
		defer c.workers.Done()
		c.r.queue.put(do(c.ctx))
	}()
}

func (c *core) later(event func()) {
	time.AfterFunc(c.cfg.RetryEvery, func() { c.r.queue.put(event) })
}

func (c *core) pump() {
	c.makeRoom()
	if limit := c.front.p.LogSeq + uint64(c.cfg.Window); limit != c.limit {
		c.limit = limit
		select {
		case <-c.log.room:
		default:
		}
		c.log.room <- limit
	}
	c.pumpOwner()
	c.pumpEnding()
}

func (c *core) makeRoom() {
	from := c.front.p.LogSeq
	if c.read < from+uint64(c.cfg.Window) || len(c.short) > 0 {
		return
	}
	if c.full.next != from+1 {
		c.full.next, c.full.since, c.full.madeRoom = from+1, c.clock(), false
	}
	if c.full.madeRoom {
		return
	}
	if rest := c.cfg.FullFor - c.clock().since(c.full.since); rest > 0 {
		if !c.full.waits {
			c.full.waits = true
			time.AfterFunc(rest, func() { c.r.queue.put(func() { c.full.waits = false }) })
		}
		return
	}
	c.full.madeRoom = true
	half := from + uint64(c.cfg.Window+1)/2
	for _, s := range c.sessions {
		if s.holdsUpTo(half) {
			c.fallBehind(s, windowFull)
		}
	}
}

func (c *core) readLog(in *reading, next uint64, process string) {
	defer c.workers.Done()
	var reader *logread.Reader
	closeReader := func() {
		if reader != nil {
			_ = reader.Close()
			reader = nil
		}
	}
	defer closeReader()
	for limit := uint64(0); ; {
		for next > limit {
			select {
			case limit = <-in.room:
			case <-in.ctx.Done():
				return
			}
		}
		var m route.Message
		var err error
		if reader == nil {
			reader, err = logread.OpenDurable(in.ctx, c.d.Log, bus.Stream, topology.FanoutLogReaderName(c.cfg.Slice), next,
				logread.WithWindow(min(c.cfg.Window, logread.DefaultWindow)))
		}
		if err == nil {
			m, err = reader.Next(in.ctx)
		}
		var hole *logread.Hole
		switch {
		case err == nil:
			next = m.Seq + 1
			c.r.holds.logDue(m.Seq)
			c.r.queue.put(func() {
				if c.log == in {
					c.arrive(m)
				}
			})
		case in.ctx.Err() != nil:
			return
		case errors.As(err, &hole):
			c.r.queue.put(func() {
				if c.log == in {
					c.hole(hole)
				}
			})
			return
		default:
			slog.WarnContext(c.ctx, "fanout: a slice's log reader is opened again", "slice", c.cfg.Slice, "next", next, "error", err)
			closeReader()
			if errors.Is(err, logread.ErrSetBack) && c.anotherOwns(process) {
				c.stop(ErrClaimLost)
				return
			}
			select {
			case <-time.After(c.cfg.RetryEvery):
			case <-in.ctx.Done():
				return
			}
		}
	}
}

func (c *core) anotherOwns(process string) bool {
	ctx, cancel := context.WithTimeout(c.ctx, requestTimeout)
	defer cancel()
	owner, err := c.d.State.ReadOwner(ctx, c.cfg.Slice)
	return (err == nil || errors.Is(err, nats.ErrKeyNotFound)) && owner.Process != process
}

func (c *core) arrive(m route.Message) {
	c.r.count.read.Add(1)
	if m.LogID != c.stores.Log.Now.Stream {
		c.stop(ErrStoreChanged)
		return
	}
	m.LogID = c.logID
	c.read, c.lastRead = m.Seq, readMessage{Known: look.Known{LogID: c.logID, Seq: m.Seq, StoredAt: m.StoredAt}, m: &m}
	c.reads.add(c.lastRead)
	c.stretch.take(c.lastRead.Known)
	c.arrived = append(c.arrived, m)
	if !c.retrying {
		c.apply()
	}
}

func (c *core) apply() {
	for len(c.arrived) > 0 {
		if c.ahead != nil {
			c.readAhead()
			return
		}
		c.retrying = false
		m := c.arrived[0]
		if err := c.message(m); err != nil {
			slog.ErrorContext(c.ctx, "fanout: a slice cannot route a message and waits at it", "slice", c.cfg.Slice, "log_seq", m.Seq, "error", err)
			c.waitAtMessage()
			return
		}
		c.arrived[0] = route.Message{}
		c.arrived = c.arrived[1:]
	}
	c.retrying = false
	c.causes()
}

func (c *core) waitAtMessage() {
	c.retrying = true
	c.causes()
	c.later(c.apply)
}

// behindHandover is a handover of session in message m, behind which stand names that route does not know: names
// further on, or names that session had replaced.
type behindHandover struct {
	session string
	m       route.Message
	asked   bool
}

// readAhead reads the entries behind the last handover before the next message is routed. It reads the chains of the
// session that handed over alone, since the successor's record can name a thousand others that hand over next. An
// entry below the slice's start can say that the chain leads nowhere, and then the mail stays with that session. Each
// read has its own limit and all together have none. Where a name cannot be read, the session at the chain's end is
// told, since it can lose that name's mail, and where the end is not known the one that handed over.
func (c *core) readAhead() {
	if c.ahead.asked {
		return
	}
	c.ahead.asked = true
	session, m := c.ahead.session, c.ahead.m
	c.walk(func(ctx context.Context) func() {
		entries, err := c.listsBehind(ctx, session, m)
		return func() {
			var unread unreadNames
			switch {
			case errors.As(err, &unread):
				slog.ErrorContext(c.ctx, "fanout: a handover leads to a list that cannot be read", "slice", c.cfg.Slice, "session", session, "log_seq", m.Seq, "error", err)
			case err != nil:
				slog.ErrorContext(c.ctx, "fanout: a slice cannot read the lists behind a handover and waits at it", "slice", c.cfg.Slice, "session", session, "log_seq", m.Seq, "error", err)
				c.ahead.asked = false
				c.waitAtMessage()
				return
			}
			c.route.Load(entries)
			c.route.Begin(m.Seq)
			c.ahead = nil
			told, known := c.route.End(session, m.StoredAt)
			if !known {
				told = session
			}
			if unread != nil && c.owns(told) {
				c.tellNotReadable([]string{told})
			}
			c.apply()
		}
	})
}

// listsBehind gives the handover in m for the session's own list, so the session's record has to name neither.
func (c *core) listsBehind(ctx context.Context, session string, m route.Message) ([]route.ListEntry, error) {
	handover, err := c.d.Lists.DecodeList(m.Subject, m.Header, m.Data)
	if err != nil {
		return nil, err
	}
	return c.d.History.At(ctx, session, native.FanoutBehind{
		LogID: m.LogID, LogSeq: m.Seq + 1, List: m.Data, ListLogID: m.LogID, ListLogSeq: m.Seq, ListCountFrom: m.Seq, ListWriteID: handover.WriteID,
	})
}

func (c *core) message(m route.Message) error {
	listed, named := strings.CutPrefix(m.Subject, native.SessionListPrefix)
	var list StoredList
	onList := named && c.owns(listed)
	if onList {
		var err error
		if list, err = decodeList(c.d.Lists, m); err != nil {
			return err
		}
	}
	clear(c.asked.of)
	before, led := c.route.End(listed, m.StoredAt)
	verdict, err := c.route.Apply(m)
	if err != nil {
		return err
	}
	c.applied = m.Seq
	if named && c.d.History != nil {
		end, ok := c.route.End(listed, m.StoredAt)
		if renewed := led && end == before; end != listed && (!ok || c.owns(end) && !renewed) {
			c.ahead = &behindHandover{session: listed, m: m}
		}
	}
	if verdict.Forged != "" {
		c.refusedAsForged(m, verdict.Forged)
	}
	c.r.count.noBorder.Store(int64(c.route.Counts().NoBorder))
	work := c.front.add(m.Seq, m.StoredAt, 1)
	work.m = &m
	if onList {
		s := c.session(listed)
		s.keepList(list)
		if s.row.List == nil {
			s.entry, s.judged = &list, false
		}
		if c.isNewer(s.row.List, list) {
			state.ApplyList(&s.row, c.accepted(list))
		}
		if missing := s.missing; missing != nil && missing.at == m.Seq {
			s.missing = nil
			gap := native.FanoutGap{Reason: native.FanoutGapListMissing, LastLostLogSeq: missing.last, Since: c.sincePlace()}
			if o := c.ownGap(s, list, gap, m, work); o != nil {
				s.open = append(s.open, o)
			}
		}
		c.passing = append(c.passing, m.Seq)
		c.listRead(s, list, m, work)
		work.open++
		c.rowOwed(s, due{work: work})
		c.send(s)
	}
	for _, name := range verdict.BeforeList {
		if s := c.session(name); s.row.SubagentBeforeList == nil {
			s.row.SubagentBeforeList = &native.FanoutSubagentBeforeList{LogSeq: m.Seq, StoredAt: m.StoredAt}
			if s.row.LogID == "" {
				s.row.LogID = m.LogID
			}
			work.open++
			c.rowOwed(s, due{work: work})
		}
	}
	for name, copies := range bySession(m, verdict.Copies) {
		for _, o := range copies {
			o.rights, o.replaced = c.asked.of[name].Rights, c.asked.of[name].Replaced
		}
		c.takeLive(c.session(name), work, copies)
	}
	var impossible error
	for _, drop := range verdict.Dropped {
		if drop.Reason == route.DropUnreadable {
			impossible = drop.Err
			s := c.session(drop.Session)
			c.takeLive(s, work, c.noCopy(s, m))
		}
	}
	if impossible != nil {
		slog.ErrorContext(c.ctx, "fanout: no copy can be made of a message, so each of its sessions is told of it", "slice", c.cfg.Slice, "log_seq", m.Seq, "error", impossible)
	}
	for _, name := range verdict.Behind {
		s := c.session(name)
		c.takeLive(s, work, []*openCopy{{m: m, unjudged: true}})
		if s.behind == nil || s.behind.joined {
			c.fallBehind(s, rightsUnreadable)
		}
	}
	c.front.complete(work)
	return nil
}

// takeBack leaves nothing in the writer but what it is writing, so no copy goes out of its queue while the slice
// stands still, or on the next connections as it was judged on these.
func (c *core) takeBack() {
	for _, s := range c.sessions {
		if s.sent != nil {
			c.d.Writer.TakeBack(s.name)
		}
	}
}

func (c *core) outdate() {
	for _, s := range c.sessions {
		for _, o := range s.open {
			o.stale = ofMessage(o.copy.Kind)
		}
	}
}

// judgeAgain puts in place of the session's first open copy, which was judged on ended connections, what its
// message gives now. Mail of the old log is asked of its pass again.
func (c *core) judgeAgain(s *session, o *openCopy) error {
	if o.owed != nil {
		c.startAgain(s)
		return nil
	}
	verdict, err := c.verdictAgain(s, o)
	if err != nil {
		return err
	}
	switch {
	case len(verdict.Copies) > 0:
		o.copy, o.stale = verdict.Copies[0], false
		return nil
	case len(verdict.Behind) > 0:
		o.unjudged = true
		c.fallBehind(s, rightsUnreadable)
		return nil
	}
	if len(verdict.Dropped) > 0 && verdict.Dropped[0].Reason == route.DropUnreadable {
		if told := c.noCopy(s, o.m); len(told) > 0 {
			told[0].work = o.work
			s.open[0] = told[0]
			return nil
		}
	}
	s.open = s.open[1:]
	c.complete(s, due{work: o.work})
	return nil
}

// verdictAgain is route's answer for the message of o and its session alone, by the list and the chain that first
// brought the message there. An exact topic stands for the ones of that list, which are not kept.
func (c *core) verdictAgain(s *session, o *openCopy) (route.Verdict, error) {
	own := route.ListEntry{
		Session: s.name, Kind: route.EntryList, Topics: []string{contracts.PublicForm(o.m.Subject)},
		Rights: o.rights, Change: o.copy.Change, FirstSeq: o.copy.ListSeq, Seq: o.m.Seq,
	}
	entries := []route.ListEntry{own}
	for i, name := range slices.Backward(o.replaced) {
		entries = append(entries, route.ListEntry{Session: name, Kind: route.EntryHandover, Successor: entries[len(entries)-1].Session, FirstSeq: uint64(i) + 1, Seq: o.m.Seq})
	}
	again := route.New(c.d.Lists, c.d.Visible, c.d.Routing...)
	again.Owns(func(session string) bool { return session == s.name })
	again.Load(entries)
	return again.Apply(o.m)
}

func (c *core) takeLive(s *session, work *logWork, copies []*openCopy) {
	st := s.starting()
	if st == nil && s.behind != nil && s.behind.stored && !s.behind.joined {
		return
	}
	for _, o := range copies {
		o.work, o.own = work, st != nil && st.list.Entry.Seq == o.m.Seq
		work.open++
		s.open = append(s.open, o)
	}
	c.send(s)
}

type storeInfo struct {
	id          string
	first, last uint64
	at          time.Time
	config      jetstream.StreamConfig
}

func storeOf(ctx context.Context, js jetstream.JetStream, stream string) (storeInfo, error) {
	info, err := logread.ReadInfo(ctx, js, stream)
	return storeBy(info), err
}

func awaitStore(ctx context.Context, js jetstream.JetStream, stream string) (storeInfo, error) {
	info, err := logread.AwaitInfo(ctx, js, stream)
	return storeBy(info), err
}

func storeBy(info logread.Info) storeInfo {
	return storeInfo{id: info.LogID, first: info.First, last: info.Last, at: info.At, config: info.Config}
}

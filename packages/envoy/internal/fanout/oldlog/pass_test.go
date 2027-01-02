package oldlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/logread"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

var began = time.Date(2027, 1, 4, 9, 0, 0, 0, time.UTC)

func sessionOf(slice, n int) string {
	for i := 0; ; i++ {
		name := "session-" + strconv.Itoa(i)
		if topology.FanoutSliceOf(name) != slice {
			continue
		}
		if n == 0 {
			return name
		}
		n--
	}
}

func listBody(t testing.TB, session, before string, topics ...string) []byte {
	t.Helper()
	body, err := json.Marshal(fanouttest.FixtureListEntry{Session: session, Kind: route.EntryList, Topics: topics, Context: fanouttest.FixtureContext(session), Change: 1, WriteBefore: before})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func mailBody(t testing.TB, subject, text string) []byte {
	t.Helper()
	body, err := json.Marshal(listenerwire.Envelope{EventID: text, Source: "agent", SourceEventID: text, Topic: subject, DedupeKey: text, IssuedAt: began.UnixMilli(), PayloadSummary: text, TraceID: text})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

type fixtureHistory struct{ failing map[string]int }

func (h fixtureHistory) At(_ context.Context, session string, mark native.FanoutBehind) ([]route.ListEntry, error) {
	if h.failing[session] > 0 {
		h.failing[session]--
		return nil, errors.New("the log cannot be read")
	}
	entry, err := fanouttest.FixtureLists{}.DecodeList("", map[string][]string{fanouttest.FixtureListWriteHeader: {mark.ListWriteID}}, mark.List)
	entry.Seq = mark.ListCountFrom
	return []route.ListEntry{entry}, err
}

const memoryLogID = "log.loss"

type memoryLog struct {
	t        testing.TB
	mu       sync.Mutex
	messages []route.Message
	hole     *logread.Hole
	setBack  bool
	opened   []uint64
	writes   int
	listed   map[string]string
}

func (l *memoryLog) add(subject string, header map[string][]string, body []byte) uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	seq := uint64(len(l.messages) + 1)
	l.messages = append(l.messages, route.Message{LogID: "log", Seq: seq, StoredAt: began.Add(time.Duration(seq) * time.Second).UnixNano(), Subject: subject, Header: header, Data: body})
	return seq
}

func (l *memoryLog) list(session string, topics ...string) uint64 {
	l.writes++
	write, before := fmt.Sprintf("%032x", l.writes), l.listed[session]
	l.listed[session] = write
	return l.add(native.SessionListPrefix+session, map[string][]string{fanouttest.FixtureListWriteHeader: {write}}, listBody(l.t, session, before, topics...))
}

func (l *memoryLog) mail(session string) uint64 {
	subject := contracts.AgentTopicPrefix + session
	return l.add(subject, nil, mailBody(l.t, subject, fmt.Sprintf("mail-%d", len(l.messages)+1)))
}

func (l *memoryLog) markAt(seq, listSeq uint64, reason string) native.FanoutBehind {
	l.mu.Lock()
	defer l.mu.Unlock()
	list := l.messages[listSeq-1]
	return native.FanoutBehind{
		LogID: memoryLogID, LogSeq: seq, LogAt: l.messages[seq-1].StoredAt, List: list.Data, ListLogSeq: listSeq, ListLogID: memoryLogID,
		ListWriteID: list.Header[fanouttest.FixtureListWriteHeader][0], ListCountFrom: listSeq, Change: 1, Reason: reason,
	}
}

func (l *memoryLog) storedAt(seq uint64) time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return time.Unix(0, l.messages[seq-1].StoredAt)
}

func (l *memoryLog) open(_ context.Context, from uint64) (Reader, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.opened = append(l.opened, from)
	return &memoryReader{log: l, next: from}, nil
}

type memoryReader struct {
	log  *memoryLog
	next uint64
}

func (r *memoryReader) Next(ctx context.Context) (route.Message, error) {
	r.log.mu.Lock()
	hole, stored, setBack := r.log.hole, r.next <= uint64(len(r.log.messages)), r.log.setBack
	r.log.mu.Unlock()
	switch {
	case setBack:
		return route.Message{}, logread.ErrSetBack
	case hole != nil && r.next >= hole.First && r.next <= hole.Last:
		return route.Message{}, &logread.Hole{First: r.next, Last: hole.Last}
	case !stored:
		<-ctx.Done()
		return route.Message{}, ctx.Err()
	}
	r.next++
	r.log.mu.Lock()
	defer r.log.mu.Unlock()
	return r.log.messages[r.next-2], nil
}

func (r *memoryReader) Close() error { return nil }

type handedCopy struct {
	turn, seq uint64
	id        string
	done      func(error)
}

type storedMark struct {
	mark native.FanoutBehind
	at   time.Time
}

type memorySlice struct {
	mu      sync.Mutex
	clock   *clocktest.Fake
	applied uint64
	asked   int
	onAsk   func(asked int)
	apart   bool
	held    map[string]bool
	turns   map[string]uint64
	handed  map[string][]handedCopy
	live    map[string]uint64
	marks   []storedMark
	read    []uint64
}

func newMemorySlice(clock *clocktest.Fake) *memorySlice {
	return &memorySlice{clock: clock, held: map[string]bool{}, turns: map[string]uint64{}, handed: map[string][]handedCopy{}, live: map[string]uint64{}}
}

func (s *memorySlice) Read(m route.Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.read = append(s.read, m.Seq)
}

func (s *memorySlice) Owed(session string, turn uint64, m route.Message, copies []route.Copy, done func(error)) {
	s.mu.Lock()
	s.handed[session] = append(s.handed[session], handedCopy{turn: turn, seq: m.Seq, id: copies[0].MessageID, done: done})
	held := s.held[session]
	s.mu.Unlock()
	if !held {
		done(nil)
	}
}

func (s *memorySlice) CaughtUp(_ context.Context, session string, turn, through uint64) (bool, uint64, error) {
	s.mu.Lock()
	s.asked++
	asked, onAsk := s.asked, s.onAsk
	s.mu.Unlock()
	if onAsk != nil {
		onAsk(asked)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case turn < s.turns[session]:
		return false, 0, errors.New("an older turn")
	case through < s.applied || s.apart:
		return false, s.applied, nil
	}
	s.live[session] = through
	return true, s.applied, nil
}

func (s *memorySlice) RewriteBehind(_ context.Context, _ string, mark native.FanoutBehind) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.marks = append(s.marks, storedMark{mark: mark, at: s.clock.Now()})
	return nil
}

func (s *memorySlice) hold(session string, held bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.held[session] = held
}

func (s *memorySlice) sent(session string) []handedCopy {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.handed[session])
}

func (s *memorySlice) seqs(session string) []uint64 {
	var seqs []uint64
	for _, h := range s.sent(session) {
		seqs = append(seqs, h.seq)
	}
	return seqs
}

func (s *memorySlice) liveFrom(session string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.live[session]
}

func (s *memorySlice) readBefore() []uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.read)
}

func (s *memorySlice) rewritten() []storedMark {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.marks)
}

type rights struct {
	mu       sync.Mutex
	unread   string
	listed   bool
	readable bool
}

func (r *rights) Judge(j route.Judgement) visible.Verdict {
	r.mu.Lock()
	defer r.mu.Unlock()
	if j.Session == r.unread && !r.readable {
		return visible.Verdict{Answer: visible.NotNow}
	}
	return visible.Verdict{Answer: visible.Whole}
}

func (r *rights) read() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.listed
}

func (r *rights) set(listed, readable bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.listed, r.readable = listed, readable
}

type lostRange struct {
	session     string
	turn        uint64
	first, last uint64
}

type passRig struct {
	*Pass
	t       *testing.T
	clock   *clocktest.Fake
	log     *memoryLog
	slice   *memorySlice
	rights  *rights
	history fixtureHistory
	lost    chan lostRange
}

func newPassRig(t *testing.T, cfg Config) *passRig {
	t.Helper()
	clock := clocktest.New(began.Add(time.Hour))
	r := &passRig{
		t: t, clock: clock, log: &memoryLog{t: t, listed: map[string]string{}}, slice: newMemorySlice(clock), rights: &rights{listed: true, readable: true},
		history: fixtureHistory{failing: map[string]int{}}, lost: make(chan lostRange, 8),
	}
	cfg.Clock, cfg.LogID = clock, memoryLogID
	r.Pass = New(cfg, Dependencies{
		Open: r.log.open, StoredAt: func(_ context.Context, seq uint64) (time.Time, error) { return r.log.storedAt(seq), nil },
		Lists: fanouttest.FixtureLists{}, Visible: r.rights, History: r.history, Slice: r.slice,
		RightsReadable: r.rights.read,
		Lost: func(session string, turn uint64, hole *logread.Hole) {
			r.lost <- lostRange{session: session, turn: turn, first: hole.First, last: hole.Last}
		},
	})
	return r
}

func (r *passRig) run() {
	r.t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(r.t))
	ended := make(chan error, 1)
	go func() { ended <- r.Run(ctx) }()
	r.t.Cleanup(func() {
		cancel()
		if err := <-ended; !errors.Is(err, context.Canceled) {
			r.t.Errorf("the passes ended with %v", err)
		}
	})
}

func (r *passRig) join(session string, mark native.FanoutBehind, turn uint64) {
	r.t.Helper()
	r.slice.mu.Lock()
	r.slice.turns[session] = max(r.slice.turns[session], turn)
	r.slice.mu.Unlock()
	if err := r.Join(session, mark, turn); err != nil {
		r.t.Fatal(err)
	}
}

func (r *passRig) until(what string, holds func() bool) {
	r.t.Helper()
	drive(r.t, r.clock, what, holds)
}

// drive judges and moves the clock only while the pass and its mark writer both wait on it, so that
// nothing is under way at either moment.
func drive(t testing.TB, clock *clocktest.Fake, what string, holds func() bool) {
	t.Helper()
	testwait.Eventually(t, what, func() bool {
		switch {
		case !bothWait(clock.Armed()):
			return false
		case holds():
			return true
		}
		advance(clock)
		return false
	})
}

func bothWait(armed []time.Time) bool { return len(armed) >= 2 }

func advance(clock *clocktest.Fake) {
	clock.AdvanceWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		if !bothWait(armed) {
			return now, false
		}
		return armed[0], true
	})
}

func driveToEnd(t testing.TB, clock *clocktest.Fake, ended <-chan error, or func() bool) (err error) {
	t.Helper()
	testwait.Eventually(t, "the set-back to end the run", func() bool {
		select {
		case err = <-ended:
			return true
		default:
		}
		if or() {
			return true
		}
		advance(clock)
		return false
	})
	return err
}

func (r *passRig) isLive(sessions ...string) func() bool {
	return func() bool {
		return !slices.ContainsFunc(sessions, func(session string) bool { return r.slice.liveFrom(session) == 0 })
	}
}

func (r *passRig) exchange(first, second string, each int) (listed []uint64, mail map[string][]uint64) {
	listed = []uint64{r.log.list(first), r.log.list(second)}
	mail = map[string][]uint64{}
	for range each {
		mail[first] = append(mail[first], r.log.mail(first))
		mail[second] = append(mail[second], r.log.mail(second))
	}
	r.slice.applied = uint64(len(r.log.messages))
	return listed, mail
}

func TestNearSessionJoinsTheRunningPassAndOthersWaitForItsEnd(t *testing.T) {
	r := newPassRig(t, Config{JoinDistance: 6, BlockBytes: 1000})
	names := []string{sessionOf(0, 0), sessionOf(0, 1), sessionOf(0, 2), sessionOf(0, 3)}
	first, near, far, passed := names[0], names[1], names[2], names[3]
	listed, mail := map[string]uint64{}, map[string][]uint64{}
	for _, name := range names {
		listed[name] = r.log.list(name)
	}
	for range 10 {
		for _, name := range names {
			mail[name] = append(mail[name], r.log.mail(name))
		}
	}
	r.slice.applied = uint64(len(r.log.messages))
	join := func(name string, from int) {
		mail[name] = mail[name][from:]
		r.join(name, r.log.markAt(mail[name][0], listed[name], native.FanoutBehindMailWaited), 1)
	}
	join(first, 1)
	r.run()
	r.until("the first pass to wait for its second block", func() bool { return len(r.slice.seqs(first)) > 0 })
	at := r.slice.seqs(first)[0]
	join(near, 2)
	join(far, 5)
	join(passed, 0)
	if start := mail[near][0]; start <= at || start > at+6 {
		t.Fatalf("the near session starts at %d, the pass stands at %d", start, at)
	}
	r.until("the near session to be live", r.isLive(first, near))
	if sent := r.slice.seqs(far); len(sent) != 0 {
		t.Fatalf("a far session got %v on the running pass", sent)
	}
	if v := r.Values(); v.Passes != 1 {
		t.Fatalf("the near session took %d passes, want the running one", v.Passes)
	}
	r.until("every session to be live", r.isLive(names...))
	for _, name := range names {
		if sent := r.slice.seqs(name); !slices.Equal(sent, mail[name]) {
			t.Errorf("%s got %v, want %v", name, sent, mail[name])
		}
	}
	if opened, want := r.log.opened, []uint64{mail[first][0], mail[passed][0], mail[far][0]}; !slices.Equal(opened, want) {
		t.Errorf("passes began at %v, want %v", opened, want)
	}
}

func TestASessionThatJoinsAfterThePassReadItsRenewalGetsItsTopicMail(t *testing.T) {
	const topic = "notifications.team.alpha"
	r := newPassRig(t, Config{BlockBytes: 1000})
	first, joins := sessionOf(0, 0), sessionOf(0, 1)
	listedFirst, listedJoins := r.log.list(first), r.log.list(joins, topic)
	start := r.log.mail(first)
	renewal := r.log.list(joins, topic)
	for range 10 {
		r.log.mail(first)
	}
	followed := r.log.add(topic, nil, mailBody(t, topic, "followed"))
	r.slice.applied = uint64(len(r.log.messages))
	r.join(first, r.log.markAt(start, listedFirst, native.FanoutBehindMailWaited), 1)
	r.run()
	r.until("the pass to read the renewal", func() bool { return slices.Contains(r.slice.readBefore(), renewal) })
	if slices.Contains(r.slice.readBefore(), followed) {
		t.Fatal("the pass has read all before the session joins")
	}
	r.join(joins, r.log.markAt(followed, listedJoins, native.FanoutBehindMailWaited), 1)
	r.until("both sessions to be live", r.isLive(first, joins))
	if sent := r.slice.seqs(joins); !slices.Equal(sent, []uint64{followed}) {
		t.Errorf("%s got %v, want the message on its topic at %d", joins, sent, followed)
	}
	if v := r.Values(); v.Passes != 1 {
		t.Errorf("it took %d passes, want the session on the running one", v.Passes)
	}
}

func TestSessionLeavesAtItsUnwrittenLimit(t *testing.T) {
	r := newPassRig(t, Config{Unwritten: 3})
	slow, other := sessionOf(0, 0), sessionOf(0, 1)
	listed, mail := r.exchange(slow, other, 7)
	r.slice.hold(slow, true)
	r.join(slow, r.log.markAt(mail[slow][0], listed[0], native.FanoutBehindCopiesInLine), 1)
	r.join(other, r.log.markAt(mail[other][0], listed[1], native.FanoutBehindMailWaited), 1)
	r.run()
	r.until("the other session to be live", r.isLive(other))
	for range 5 {
		r.clock.Advance(time.Second)
	}
	if sent := r.slice.seqs(slow); !slices.Equal(sent, mail[slow][:3]) {
		t.Fatalf("a session with 3 unwritten copies was handed %v, want %v", sent, mail[slow][:3])
	}
	if v, want := r.Values(), r.log.storedAt(mail[slow][0]); v.Late != want.UnixNano() || v.Behind != 1 || v.OnPass != 0 {
		t.Fatalf("values %+v, want one session off the pass whose oldest late message was stored at %s", v, want)
	}
	r.slice.hold(slow, false)
	for _, h := range r.slice.sent(slow) {
		h.done(nil)
	}
	r.until("the slow session to be live", r.isLive(slow))
	if sent := r.slice.seqs(slow); !slices.Equal(sent, mail[slow]) {
		t.Fatalf("over two turns a session was handed %v, want %v", sent, mail[slow])
	}
	if v := r.Values(); v.Passes != 2 || v.Behind != 0 || v.Late != 0 {
		t.Fatalf("values after the last copy: %+v", v)
	}
}

func TestUnreadableRightsHoldOnlyTheirSession(t *testing.T) {
	r := newPassRig(t, Config{})
	private, other := sessionOf(0, 0), sessionOf(0, 1)
	listed, mail := r.exchange(private, other, 4)
	r.rights.unread = private
	r.rights.set(false, false)
	r.slice.hold(other, true)
	r.join(private, r.log.markAt(mail[private][0], listed[0], native.FanoutBehindRightsNotReadable), 1)
	r.join(other, r.log.markAt(mail[other][0], listed[1], native.FanoutBehindMailWaited), 1)
	r.run()
	r.until("the other session to be live", r.isLive(other))
	late := func(passes uint64) {
		t.Helper()
		if v, want := r.Values(), r.log.storedAt(mail[private][0]); v.Late != want.UnixNano() || v.Passes < passes || v.OnPass != 0 {
			t.Fatalf("a wait for unreadable rights: %+v, want the message stored at %s late after %d passes", v, want, passes)
		}
		if sent := r.slice.seqs(private); len(sent) != 0 {
			t.Fatalf("a session without readable rights was handed %v", sent)
		}
	}
	late(1)
	r.rights.set(true, false)
	r.until("a pass to meet the unreadable rights", func() bool { v := r.Values(); return v.Passes >= 2 && v.OnPass == 0 })
	late(2)
	r.rights.set(true, true)
	r.until("the session with readable rights to be live", r.isLive(private))
	for name, want := range mail {
		if sent := r.slice.seqs(name); !slices.Equal(sent, want) {
			t.Errorf("%s was handed %v, want %v", name, sent, want)
		}
	}
	if v := r.Values(); v.Late != 0 || v.Behind != 1 {
		t.Errorf("mail that waited counts as late once it is handed over: %+v", v)
	}
}

func TestMarkFollowsTheLastWrittenCopyOnceAMinute(t *testing.T) {
	r := newPassRig(t, Config{})
	name := sessionOf(0, 0)
	listed := r.log.list(name)
	first, second := r.log.mail(name), r.log.mail(name)
	relisted, third := r.log.list(name), r.log.mail(name)
	r.slice.applied, r.slice.apart = third, true
	r.slice.hold(name, true)
	joined := r.clock.Now()
	r.join(name, r.log.markAt(first, listed, native.FanoutBehindCopiesInLine), 1)
	r.run()
	r.until("all three copies to be handed over", func() bool { return len(r.slice.seqs(name)) == 3 })
	sent := r.slice.sent(name)
	if got, want := r.slice.readBefore(), []uint64{first, second, relisted, third}; !slices.Equal(got, want) {
		t.Fatalf("the slice heard of the messages %v that the pass read, want %v", got, want)
	}
	sent[1].done(nil)
	sent[0].done(nil)
	r.until("the mark to be written", func() bool { return len(r.slice.rewritten()) == 1 })
	r.clock.Advance(3 * time.Minute)
	r.until("the marks to be looked at again", func() bool { return true })
	marks := r.slice.rewritten()
	want := r.log.markAt(second, listed, native.FanoutBehindCopiesInLine)
	if len(marks) != 1 || !sameMark(marks[0].mark, want) || marks[0].at.Sub(joined) < time.Minute {
		t.Fatalf("marks with the third copy unwritten: %+v, want one at %d at least a minute after %s", marks, second, joined)
	}
	sent[2].done(nil)
	r.until("the mark to be written again", func() bool { return len(r.slice.rewritten()) == 2 })
	marks = r.slice.rewritten()
	if want := r.log.markAt(third, relisted, native.FanoutBehindCopiesInLine); !sameMark(marks[1].mark, want) || marks[1].at.Sub(marks[0].at) < time.Minute {
		t.Fatalf("the second mark: %+v, want %+v at least a minute after %s", marks[1], want, marks[0].at)
	}
}

func TestARunAfterASetBackGoesOnBehindWhatThePassHasSettled(t *testing.T) {
	r := newPassRig(t, Config{})
	name := sessionOf(0, 0)
	listed := r.log.list(name)
	first := r.log.mail(name)
	r.log.mail(sessionOf(0, 1))
	relisted := r.log.list(name)
	r.slice.applied, r.slice.apart = relisted, true
	r.slice.hold(name, true)
	r.join(name, r.log.markAt(first, listed, native.FanoutBehindCopiesInLine), 1)
	ended := make(chan error, 1)
	go func() { ended <- r.Run(testwait.Context(t)) }()
	r.until("the pass to have read all that the slice has", func() bool {
		r.slice.mu.Lock()
		defer r.slice.mu.Unlock()
		return r.slice.asked >= 2
	})
	setBack := func(back bool) {
		r.log.mu.Lock()
		r.log.setBack = back
		r.log.mu.Unlock()
		r.slice.mu.Lock()
		r.slice.applied = relisted + 1
		r.slice.mu.Unlock()
	}
	setBack(true)
	if err := driveToEnd(t, r.clock, ended, func() bool { return false }); !errors.Is(err, logread.ErrSetBack) {
		t.Fatalf("a reader that was set back ended the run with %v", err)
	}
	next := r.log.mail(name)
	setBack(false)
	r.run()
	wait := r.clock.Now().Add(10 * time.Second)
	r.until("the next run to wait for the copy that is not stored yet", func() bool { return r.clock.Now().After(wait) })
	if opened := r.log.opened; !slices.Equal(opened, []uint64{first}) {
		t.Fatalf("with a copy still unwritten the passes began at %v, want only the first at %d", opened, first)
	}
	r.slice.sent(name)[0].done(nil)
	r.until("the next message to be handed over", func() bool { return len(r.slice.seqs(name)) >= 2 })
	if got, opened := r.slice.seqs(name), r.log.opened; !slices.Equal(got, []uint64{first, next}) || !slices.Equal(opened, []uint64{first, next}) {
		t.Fatalf("over a set-back behind message %d the session was handed %v by passes from %v, want %v from both", relisted, got, opened, []uint64{first, next})
	}
	r.slice.sent(name)[1].done(nil)
	r.until("the mark to be written", func() bool { return len(r.slice.rewritten()) == 1 })
	if got, want := r.slice.rewritten()[0].mark, r.log.markAt(next, relisted, native.FanoutBehindCopiesInLine); !sameMark(got, want) {
		t.Fatalf("the mark after the set-back is %+v, want %+v with the list that counts there", got, want)
	}
}

func sameMark(got, want native.FanoutBehind) bool {
	a, errA := got.Encode()
	b, errB := want.Encode()
	return errA == nil && errB == nil && string(a) == string(b)
}

func TestGivenBackMessageStartsAgainAtTheMark(t *testing.T) {
	r := newPassRig(t, Config{})
	name := sessionOf(0, 0)
	listed := r.log.list(name)
	mail := []uint64{r.log.mail(name), r.log.mail(name), r.log.mail(name)}
	r.slice.applied = mail[2]
	r.slice.hold(name, true)
	r.join(name, r.log.markAt(mail[0], listed, native.FanoutBehindCopiesInLine), 1)
	r.run()
	r.until("the first turn to be handed over", func() bool { return len(r.slice.seqs(name)) == 3 })
	first := r.slice.sent(name)
	first[0].done(errors.New("given back"))
	r.join(name, r.log.markAt(mail[0], listed, native.FanoutBehindCopiesInLine), 2)
	r.join(name, r.log.markAt(mail[2], listed, native.FanoutBehindCopiesInLine), 1)
	first[1].done(nil)
	first[2].done(errors.New("given back"))
	r.until("the second turn to be handed over", func() bool { return len(r.slice.seqs(name)) == 6 })
	second := r.slice.sent(name)[3:]
	for i, h := range second {
		if h.turn != 2 || h.seq != mail[i] {
			t.Fatalf("the second turn was handed %+v, want message %d", h, mail[i])
		}
	}
	r.clock.Advance(2 * time.Minute)
	r.until("the marks to be looked at", func() bool { return true })
	if marks := r.slice.rewritten(); len(marks) != 0 {
		t.Fatalf("an answer to an earlier turn moved the mark: %+v", marks)
	}
	for _, h := range second {
		h.done(nil)
	}
	r.until("the session to be served", func() bool { return r.Values().Behind == 0 })
}

func TestHandOverFollowsWhatTheSliceReads(t *testing.T) {
	r := newPassRig(t, Config{})
	name := sessionOf(0, 0)
	listed := r.log.list(name)
	mail := []uint64{r.log.mail(name), r.log.mail(name)}
	r.slice.applied = mail[1]
	r.slice.onAsk = func(asked int) {
		if asked == 2 || asked == 3 {
			mail = append(mail, r.log.mail(name))
			r.slice.mu.Lock()
			r.slice.applied = mail[len(mail)-1]
			r.slice.mu.Unlock()
		}
	}
	r.join(name, r.log.markAt(mail[0], listed, native.FanoutBehindMailWaited), 1)
	r.run()
	r.until("the session to be live", r.isLive(name))
	if sent, live := r.slice.seqs(name), r.slice.liveFrom(name); !slices.Equal(sent, mail) || live != mail[3] {
		t.Fatalf("handed over at %d with %v, want %d with %v", live, sent, mail[3], mail)
	}
	entries, err := r.history.At(t.Context(), name, r.log.markAt(mail[0], listed, native.FanoutBehindMailWaited))
	if err != nil {
		t.Fatal(err)
	}
	main := route.New(fanouttest.FixtureLists{}, fanouttest.FixtureVisibility{})
	main.Load(entries)
	message := r.log.messages[mail[0]-1]
	message.LogID = memoryLogID
	verdict, err := main.Apply(message)
	if err != nil || len(verdict.Copies) != 1 {
		t.Fatalf("the main reading gives %+v: %v", verdict, err)
	}
	if got, want := r.slice.sent(name)[0].id, verdict.Copies[0].MessageID; got != want {
		t.Fatalf("a message has the id %s on a pass and %s on the main reading", got, want)
	}
}

func TestAnotherLogEndsThePasses(t *testing.T) {
	r := newPassRig(t, Config{})
	name := sessionOf(0, 0)
	listed := r.log.list(name)
	r.join(name, r.log.markAt(r.log.mail(name), listed, native.FanoutBehindMailWaited), 1)
	r.log.messages[1].LogID, r.slice.applied = "another", 2
	ended := make(chan error, 1)
	go func() { ended <- r.Run(testwait.Context(t)) }()
	r.until("the pass to wait for its first block", func() bool { return r.Values().OnPass == 1 })
	r.clock.Advance(time.Minute)
	if err := testwait.Receive(t, "the passes to end", ended); !errors.Is(err, ErrLogChanged) {
		t.Fatalf("a message of another log ended the passes with %v", err)
	}
	if sent := r.slice.seqs(name); len(sent) != 0 {
		t.Fatalf("mail of another log was handed over: %v", sent)
	}
}

func TestLostMailGoesBackToTheSlice(t *testing.T) {
	r := newPassRig(t, Config{})
	hurt, other := sessionOf(0, 0), sessionOf(0, 1)
	listed, mail := r.exchange(hurt, other, 5)
	r.log.hole = &logread.Hole{First: mail[hurt][1], Last: mail[hurt][2]}
	r.join(hurt, r.log.markAt(mail[hurt][0], listed[0], native.FanoutBehindMailWaited), 1)
	r.join(other, r.log.markAt(mail[other][2], listed[1], native.FanoutBehindMailWaited), 1)
	r.run()
	var lost lostRange
	r.until("the lost mail to be told", func() bool {
		select {
		case lost = <-r.lost:
			return true
		default:
			return false
		}
	})
	if want := (lostRange{session: hurt, turn: 1, first: mail[hurt][1], last: mail[hurt][2]}); lost != want {
		t.Fatalf("lost %+v, want %+v", lost, want)
	}
	r.until("the session above the hole to be live", r.isLive(other))
	if r.isLive(hurt)() {
		t.Fatal("a session with lost mail went live before the slice dealt with the loss")
	}
	r.join(hurt, r.log.markAt(mail[hurt][3], listed[0], native.FanoutBehindMailWaited), 2)
	r.until("the session with lost mail to be live", r.isLive(hurt))
	if sent, want := r.slice.seqs(hurt), []uint64{mail[hurt][0], mail[hurt][3], mail[hurt][4]}; !slices.Equal(sent, want) {
		t.Fatalf("around the hole a session was handed %v, want %v", sent, want)
	}
	if sent, want := r.slice.seqs(other), mail[other][2:]; !slices.Equal(sent, want) {
		t.Fatalf("above the hole a session was handed %v, want %v", sent, want)
	}
}

func TestJoinRefusesAndListsAreReadAgain(t *testing.T) {
	r := newPassRig(t, Config{})
	name, other := sessionOf(0, 0), sessionOf(0, 1)
	listed, mail := r.exchange(name, other, 2)
	good := r.log.markAt(mail[name][0], listed[0], native.FanoutBehindMailWaited)
	unnumbered, older := good, good
	unnumbered.LogSeq, older.LogID = 0, "log.before"
	for _, refused := range []struct {
		session string
		mark    native.FanoutBehind
	}{{"", good}, {sessionOf(1, 0), good}, {name, unnumbered}, {name, older}} {
		if err := r.Join(refused.session, refused.mark, 1); err == nil {
			t.Fatalf("session %q joined at %d of %s", refused.session, refused.mark.LogSeq, refused.mark.LogID)
		}
	}
	r.history.failing[name] = 2
	r.join(name, good, 1)
	r.join(other, r.log.markAt(mail[other][0], listed[1], native.FanoutBehindMailWaited), 1)
	r.run()
	r.until("the session with readable lists to be live", r.isLive(other))
	if r.isLive(name)() {
		t.Fatal("a session went live without its lists")
	}
	r.until("the session to be live once its lists are read", r.isLive(name))
	if sent := r.slice.seqs(name); !slices.Equal(sent, mail[name]) {
		t.Fatalf("handed %v, want %v", sent, mail[name])
	}
}

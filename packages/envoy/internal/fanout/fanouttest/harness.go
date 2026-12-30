package fanouttest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/fanout/unanswered"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// ReplicaConfig is what RunReplica runs: one replica that owns every slice of the rig at URLs and
// reads its log from LogFirst through LogLast as fast as it can.
type ReplicaConfig struct {
	URLs              []string
	Process           string
	LogFirst, LogLast uint64
	Marks             []uint64
	InstructionsFrom  time.Time
	GiveUp            time.Duration
	// Known is when each session got its newest copy before LogFirst, in nanoseconds since 1970, as its
	// row tells it to a slice's new owner.
	Known map[string]int64
	// Rows are the rows that stand in the bucket at the replica's start, as a slice's new owner reads them.
	// Without one, a session's first writes take it that the bucket holds no row and the mailbox no copy.
	Rows map[string]StandingRow
	// QuietOpen is how many copies to quiet sessions are under way at a time; 0 is the writer's own.
	QuietOpen int
	// TimesFrom is the first number of the log whose stored time the replica records, and with Reads each
	// slice records when it had each from there on.
	TimesFrom uint64
	Reads     bool
	// Pause makes the slices read no further while more than KeptBytes of copies wait. Without it the
	// replica stops itself there.
	Pause bool

	keptBytes int64
	lookAhead uint64
	mail      func(jetstream.JetStream) jetstream.JetStream
}

// StandingRow is a session's row in the bucket, the revision under which the next one replaces it, and the
// number that the server gave the newest copy in the session's mailbox, or 0 for none. The row can be older
// than that copy, so the replica goes on from Newest and not from the row's own number.
type StandingRow struct {
	Row      native.FanoutRow
	Revision uint64
	Newest   uint64
}

// LookAhead is how far past its place a slice reads.
const LookAhead = 10_000

const placeEvery = time.Second

// SliceRun is what one slice did: when its place passed each mark, and its counts.
type SliceRun struct {
	Slice         int              `json:"slice"`
	Done          bool             `json:"done"`
	Seconds       float64          `json:"seconds"`
	Marks         []MarkPass       `json:"marks"`
	Read          int64            `json:"read"`
	Copies        int64            `json:"copies"`
	CopyErrors    int64            `json:"copy_errors"`
	Rows          int64            `json:"rows"`
	RowRefusals   int64            `json:"row_refusals"`
	RowUnknown    int64            `json:"row_unknown"`
	RowSettles    int64            `json:"row_settles"`
	Places        int64            `json:"places"`
	PlaceRefusals int64            `json:"place_refusals"`
	PlaceUnknown  int64            `json:"place_unknown"`
	Forged        int64            `json:"forged"`
	Dropped       map[string]int64 `json:"dropped"`
	Behind        int64            `json:"behind"`
	BeforeList    int64            `json:"before_list"`
	LogDropped    uint64           `json:"log_dropped"`
	MarkedBehind  map[string]int64 `json:"marked_behind"`
	StillBehind   int64            `json:"still_behind"`
	KeptPeakBytes int64            `json:"kept_peak_bytes"`
	// KeptBy is what each session's waiting copies held where the slice first paused or the replica
	// stopped itself for its memory, and PausedSeconds how long it read no further for that.
	KeptBy        map[string]int64 `json:"kept_by,omitempty"`
	PausedSeconds float64          `json:"paused_seconds"`
	// Reads is when the slice had each message from TimesFrom on, in nanoseconds after Started.
	Reads []int64 `json:"reads,omitempty"`
	// Passed is how far the slice's place had come each time that the slice was about to write it, about
	// once a second.
	Passed []PlacePassed `json:"passed,omitempty"`
	Route  route.Counts  `json:"route"`
	Err    string        `json:"err,omitempty"`
	// Notes are the slice's waits for a missing answer, its requests that ended at their limit, and its log
	// reader's new starts and unknown errors. OwnerReads is how often it read its owner's key after a
	// refusal or a wait.
	Notes      []Note `json:"notes,omitempty"`
	OwnerReads int64  `json:"owner_reads"`
}

// Note is one unanswered.Note, At nanoseconds after the run's Started, about What: the log, or the copy,
// row, place, behind mark, its end or the owner's key that a slice wrote or read.
type Note struct {
	Kind    unanswered.Kind `json:"kind"`
	What    string          `json:"what"`
	Session string          `json:"session,omitempty"`
	At      int64           `json:"at"`
	Took    int64           `json:"took,omitempty"`
	Tries   int             `json:"tries,omitempty"`
	Err     string          `json:"err,omitempty"`
}

// ReplicaRun is what RunReplica did.
type ReplicaRun struct {
	MailboxID string     `json:"mailbox_id"`
	LogID     string     `json:"log_id"`
	Started   time.Time  `json:"started"`
	Seconds   float64    `json:"seconds"`
	Slices    []SliceRun `json:"slices"`
	// StandingRows is how many rows the replica knew at its start, and StandingCopies of how many sessions
	// it knew the number of their newest copy.
	StandingRows   int `json:"standing_rows"`
	StandingCopies int `json:"standing_copies"`
	// LogTimes is when the log stored each message from TimesFrom on, in nanoseconds after Started.
	TimesFrom uint64  `json:"times_from,omitempty"`
	LogTimes  []int64 `json:"log_times,omitempty"`
	// Writes are the writes of copies, in the order of their answers.
	Writes []CopyWrite `json:"writes,omitempty"`
	// RowWrites are the writes of rows.
	RowWrites []RowWrite `json:"row_writes,omitempty"`
	// Stopped is why the run ended before its end, or empty, and StoppedAt when the replica stopped itself
	// for its memory, in nanoseconds after Started; 0 where something else stopped the run, at StoppedOutside.
	Stopped        string    `json:"stopped,omitempty"`
	StoppedAt      int64     `json:"stopped_at,omitempty"`
	StoppedOutside time.Time `json:"stopped_outside,omitzero"`
}

// CopyWrite is one write of the copy of the log's number LogSeq to Session: when it was sent, in
// nanoseconds after the run's Started, and after how many nanoseconds it ended: with the store's answer,
// or where it Failed with none or because the server Refused it.
type CopyWrite struct {
	Session string `json:"session"`
	LogSeq  uint64 `json:"log_seq"`
	At      int64  `json:"at"`
	Took    int64  `json:"took"`
	Failed  bool   `json:"failed,omitempty"`
	Refused bool   `json:"refused,omitempty"`
}

// PlacePassed is the log's number LogSeq up to which a slice's place had come, At nanoseconds after the
// run's Started.
type PlacePassed struct {
	At     int64  `json:"at"`
	LogSeq uint64 `json:"log_seq"`
}

// RowWrite is one write of Session's row for the copy or the list of the log's number LogSeq: when it was
// sent, in nanoseconds after the run's Started, and after how many nanoseconds it ended: with the store's
// answer, or where it Failed with a refusal or none.
type RowWrite struct {
	Session string `json:"session"`
	LogSeq  uint64 `json:"log_seq"`
	At      int64  `json:"at"`
	Took    int64  `json:"took"`
	Failed  bool   `json:"failed,omitempty"`
}

type timedMail struct {
	jetstream.JetStream
	started time.Time
	mu      sync.Mutex
	writes  []CopyWrite
}

func (m *timedMail) PublishMsg(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	began := time.Now()
	ack, err := m.JetStream.PublishMsg(ctx, msg, opts...)
	w := CopyWrite{Session: mailboxSession(msg.Subject), At: began.Sub(m.started).Nanoseconds(), Took: time.Since(began).Nanoseconds(), Failed: err != nil}
	w.LogSeq, _ = strconv.ParseUint(msg.Header.Get(native.HeaderLogSeq), 10, 64)
	var refusal *jetstream.APIError
	w.Refused = errors.As(err, &refusal)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.writes = append(m.writes, w)
	return ack, err
}

// RunReplica owns each of the native.FanoutSlices slices and runs it: the log from LogFirst by
// logread, each message through route.Apply for the slice's own sessions, each copy through one
// copywrite.Writer for the replica, each stored copy's row by state.WriteRow, and the place by
// state.WritePlace on the owner key the slice took, at most once a second and only past messages
// whose copies and rows are all stored or whose session has a stored behind mark. A slice that can
// read no further marks the sessions that hold its place. It checks the log's settings (logread.CheckSettings)
// before it reads. The fixture leaves the optional source check off, as on the replayed day.
func RunReplica(ctx context.Context, cfg ReplicaConfig) (ReplicaRun, error) {
	var run ReplicaRun
	connect := func(role string) (*nats.Conn, error) {
		return nats.Connect(strings.Join(cfg.URLs, ","), nats.Name("fanout-pace "+cfg.Process+" "+role), nats.MaxReconnects(-1))
	}
	logConn, err := connect("log")
	if err != nil {
		return run, err
	}
	defer logConn.Close()
	mailConn, err := connect("mailbox")
	if err != nil {
		return run, err
	}
	defer mailConn.Close()
	stateConn, err := connect("state")
	if err != nil {
		return run, err
	}
	defer stateConn.Close()

	logJS, err := jetstream.New(logConn)
	if err != nil {
		return run, err
	}
	logStream, err := openStream(ctx, logJS, bus.Stream)
	if err != nil {
		return run, err
	}
	if err := logread.CheckSettings(logStream.CachedInfo().Config); err != nil {
		return run, err
	}
	mailJS, err := jetstream.New(mailConn)
	if err != nil {
		return run, err
	}
	mailbox, err := openStream(ctx, mailJS, native.MailboxStream)
	if err != nil {
		return run, err
	}
	run.MailboxID = mailbox.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey]
	stateJS, err := stateConn.JetStream()
	if err != nil {
		return run, err
	}
	kv, err := bus.OpenKeyValue(ctx, stateConn, stateJS, native.FanoutBucket)
	if err != nil {
		return run, err
	}
	states := state.New(kv)
	if cfg.mail != nil {
		mailJS = cfg.mail(mailJS)
	}
	mail := &timedMail{JetStream: mailJS}
	runs := make([]*sliceRun, native.FanoutSlices)
	writer := copywrite.New(mail, copywrite.Config{
		MailboxID: run.MailboxID, QuietOpen: cfg.QuietOpen,
		Owned: func(session string) error {
			s := runs[topology.FanoutSliceOf(session)]
			_, err := s.standing(s.ctx)
			return err
		},
		Noted: func(session string, n unanswered.Note) { runs[topology.FanoutSliceOf(session)].note(session, n) },
	})
	for session, at := range cfg.Known {
		writer.Known(session, cfg.Rows[session].Newest, at)
	}
	if cfg.lookAhead == 0 {
		cfg.lookAhead = LookAhead
	}
	if cfg.keptBytes == 0 {
		cfg.keptBytes = KeptBytes
	}

	timed, cancel := context.WithTimeout(ctx, cfg.GiveUp)
	defer cancel()
	runCtx, stopAll := context.WithCancelCause(timed)
	defer stopAll(nil)
	marks := slices.Sorted(slices.Values(cfg.Marks))
	for n := range runs {
		owner, answer, err := states.TakeOwner(ctx, n, cfg.Process, 0)
		if err != nil || answer.Outcome != state.Stored {
			return run, fmt.Errorf("take slice %d: %+v: %w", n, answer, err)
		}
		reader, err := logread.Open(ctx, logJS, bus.Stream, cfg.LogFirst, logread.WithNotes(func(note unanswered.Note) { runs[n].note("", note) }))
		if err != nil {
			return run, fmt.Errorf("open slice %d's log: %w", n, err)
		}
		defer reader.Close()
		info, err := reader.Info(ctx)
		if err != nil {
			return run, fmt.Errorf("read slice %d's log: %w", n, err)
		}
		run.LogID = info.LogID
		st := route.New(FixtureLists{}, FixtureVisibility{}, route.InstructionsFrom(cfg.InstructionsFrom))
		st.Owns(func(session string) bool { return topology.FanoutSliceOf(session) == n })
		runs[n] = &sliceRun{
			n: n, cfg: cfg, states: states, writer: writer, owner: owner, reader: reader, logID: info.LogID, mailboxID: run.MailboxID, route: st,
			result: SliceRun{Slice: n, Dropped: map[string]int64{}},
		}
	}
	started := time.Now()
	run.Started, mail.started = started, started
	for _, stands := range cfg.Rows {
		if stands.Revision != 0 {
			run.StandingRows++
		}
		if stands.Newest != 0 {
			run.StandingCopies++
		}
	}
	kept := &keptCopies{bound: cfg.keptBytes, pause: cfg.Pause, stop: func(err error) {
		if context.Cause(runCtx) == nil {
			run.StoppedAt = time.Since(started).Nanoseconds()
		}
		stopAll(err)
	}}
	times := &logTimes{from: cfg.TimesFrom, started: started.UnixNano()}
	var wg sync.WaitGroup
	for _, s := range runs {
		s.front = newFrontier(started, cfg.LogFirst, cfg.LogLast, marks)
		s.rows = &rowWriter{slice: s, sessions: map[string]*rowSession{}}
		s.lines = newLines(s, kept)
		s.times = times
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.run(runCtx)
		}()
	}
	wg.Wait()
	run.Seconds = time.Since(started).Seconds()
	closing, stop := context.WithTimeout(ctx, 30*time.Second)
	defer stop()
	if err := writer.Close(closing); err != nil {
		return run, fmt.Errorf("close the copy writer: %w", err)
	}
	run.TimesFrom, run.LogTimes = cfg.TimesFrom, times.stored
	run.Writes = mail.writes
	for _, s := range runs {
		run.Slices = append(run.Slices, s.report())
		run.RowWrites = append(run.RowWrites, s.rows.written()...)
	}
	if cause := context.Cause(runCtx); errors.Is(cause, errKept) {
		run.Stopped = cause.Error()
	}
	return run, nil
}

func openStream(ctx context.Context, js jetstream.JetStream, name string) (jetstream.Stream, error) {
	return unanswered.Ask(ctx, js.Options().DefaultTimeout, func(ctx context.Context) (jetstream.Stream, error) { return js.Stream(ctx, name) })
}

type sliceRun struct {
	n      int
	cfg    ReplicaConfig
	states *state.State
	writer *copywrite.Writer
	// claim is held across each write under owner's number and across each change of it, so that the slice's
	// own new claim refuses none of its writes.
	claim     sync.Mutex
	owner     state.Owner
	reader    *logread.Reader
	logID     string
	mailboxID string
	route     *route.State
	front     *frontier
	rows      *rowWriter
	lines     *lines

	ctx    context.Context
	cancel context.CancelCauseFunc

	read, copies, copyErrors, rowsWritten, rowRefusals, rowUnknown, rowSettles atomic.Int64
	places, placeRefusals, placeUnknown, ownerReads                            atomic.Int64

	noting sync.Mutex
	notes  []Note

	times  *logTimes
	result SliceRun
}

// logTimes are the times at which the log stored its messages, taken from the slice that has each first.
type logTimes struct {
	from    uint64
	started int64

	mu     sync.Mutex
	stored []int64
}

func (l *logTimes) have(seq uint64, storedAt int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if seq == l.from+uint64(len(l.stored)) {
		l.stored = append(l.stored, storedAt-l.started)
	}
}

func (s *sliceRun) fail(err error) { s.cancel(err) }

func (s *sliceRun) run(parent context.Context) {
	s.ctx, s.cancel = context.WithCancelCause(parent)
	defer s.cancel(nil)
	placed := make(chan struct{})
	go func() {
		defer close(placed)
		s.place()
	}()
	err := s.readLog()
	if err == nil {
		select {
		case <-s.front.done:
			err = s.lines.wait(s.ctx)
		case <-s.ctx.Done():
		}
	}
	s.front.stop()
	<-placed
	s.lines.report(&s.result)
	s.result.Done = s.front.passedAll() && s.result.StillBehind == 0
	s.result.Seconds = time.Since(s.front.start).Seconds()
	if cause := context.Cause(s.ctx); cause != nil && !errors.Is(cause, context.Canceled) && !s.result.Done {
		s.result.Err = cause.Error()
	} else if err != nil {
		s.result.Err = err.Error()
	}
}

func (s *sliceRun) readLog() error {
	for seq := s.cfg.LogFirst; seq <= s.cfg.LogLast; seq++ {
		if err := s.awaitRoom(seq); err != nil {
			return err
		}
		m, err := s.reader.Next(s.ctx)
		if err != nil {
			return fmt.Errorf("slice %d: read the log at %d: %w", s.n, seq, err)
		}
		if m.Seq != seq {
			return fmt.Errorf("slice %d: the log gave %d in place of %d", s.n, m.Seq, seq)
		}
		s.read.Add(1)
		s.front.have(m.Seq)
		if s.cfg.TimesFrom != 0 && m.Seq >= s.cfg.TimesFrom {
			s.times.have(m.Seq, m.StoredAt)
			if s.cfg.Reads {
				s.result.Reads = append(s.result.Reads, time.Since(s.front.start).Nanoseconds())
			}
		}
		verdict, err := s.route.Apply(m)
		if err != nil {
			return fmt.Errorf("slice %d: route %d: %w", s.n, m.Seq, err)
		}
		s.count(verdict)
		var list *standingList
		if session, ok := strings.CutPrefix(m.Subject, native.SessionListPrefix); ok && s.owns(session) {
			writes := m.Header[FixtureListWriteHeader]
			list = &standingList{raw: m.Data, entry: native.FanoutListEntry{LogSeq: m.Seq, FirstSeq: m.Seq, StoredAt: m.StoredAt, LogID: m.LogID, RecordsID: FixtureRecordsID}}
			if len(writes) > 0 {
				list.entry.WriteID = writes[0]
			}
		}
		s.lines.add(m, list, verdict.Copies)
		if list != nil {
			session := strings.TrimPrefix(m.Subject, native.SessionListPrefix)
			if stands := s.cfg.Rows[session].Row.List; stands != nil && *stands == list.entry {
				s.front.settle(m.Seq, 0)
			} else {
				s.rows.enqueue(session, rowChange{seq: m.Seq, list: &list.entry})
			}
		}
		for _, c := range verdict.Copies {
			s.writer.Send(c, m, func(r copywrite.Result) {
				if r.Err != nil || r.Answer.Outcome != copywrite.Stored {
					s.copyErrors.Add(1)
					s.fail(fmt.Errorf("slice %d: copy of %d to %s not stored (%+v): %w", s.n, m.Seq, c.Session, r.Answer, r.Err))
					return
				}
				s.copies.Add(1)
				s.front.stored(r.Answer.Seq)
				s.rows.enqueue(c.Session, rowChange{seq: m.Seq, copy: &r})
			})
		}
	}
	return nil
}

func (s *sliceRun) awaitRoom(seq uint64) error {
	if err := s.lines.awaitMemory(s.ctx); err != nil {
		return err
	}
	for {
		passed, moved := s.front.at()
		if seq <= passed+s.cfg.lookAhead {
			return nil
		}
		s.lines.markThrough(passed + s.cfg.lookAhead/2)
		select {
		case <-moved:
		case <-s.ctx.Done():
			return context.Cause(s.ctx)
		}
	}
}

func (s *sliceRun) count(v route.Verdict) {
	if v.Forged != "" {
		s.result.Forged++
	}
	for _, d := range v.Dropped {
		s.result.Dropped[d.Reason]++
	}
	s.result.Behind += int64(len(v.Behind))
	s.result.BeforeList += int64(len(v.BeforeList))
}

func (s *sliceRun) place() {
	ticker := time.NewTicker(placeEvery)
	defer ticker.Stop()
	var written uint64
	write := func(ctx context.Context) {
		passed, logAt, mailbox, named, namedAt := s.front.place()
		if passed == written || passed < s.cfg.LogFirst {
			return
		}
		place := native.FanoutPlace{LogID: s.logID, LogSeq: passed, LogAt: logAt, MailboxID: s.mailboxID, MailboxSeq: mailbox, NamedSeq: named, NamedAt: namedAt}
		if named != 0 {
			place.NamedLogID = s.logID
		}
		err := s.underClaim(ctx, "place", "", func(ctx context.Context) (state.Answer, error) {
			answer, err := s.states.WritePlace(ctx, s.n, place, s.owner)
			switch answer.Outcome {
			case state.Refused:
				s.placeRefusals.Add(1)
			case state.Unknown:
				s.placeUnknown.Add(1)
			}
			return answer, err
		})
		switch {
		case err == nil:
			s.places.Add(1)
			written = passed
		case errors.Is(err, errLost), errors.Is(err, errRefused):
			s.fail(err)
		}
	}
	for {
		select {
		case <-ticker.C:
			passed, _, _, _, _ := s.front.place()
			s.result.Passed = append(s.result.Passed, PlacePassed{At: time.Since(s.front.start).Nanoseconds(), LogSeq: passed})
			write(s.ctx)
		case <-s.front.stopped:
			if errors.Is(context.Cause(s.ctx), errLost) {
				return
			}
			final, stop := context.WithTimeout(context.Background(), 10*time.Second)
			write(final)
			stop()
			return
		}
	}
}

func (s *sliceRun) report() SliceRun {
	r := s.result
	r.Marks = s.front.marksPassed()
	r.Read, r.Copies, r.CopyErrors = s.read.Load(), s.copies.Load(), s.copyErrors.Load()
	r.Rows, r.RowRefusals, r.RowUnknown, r.RowSettles = s.rowsWritten.Load(), s.rowRefusals.Load(), s.rowUnknown.Load(), s.rowSettles.Load()
	r.Places, r.PlaceRefusals, r.PlaceUnknown = s.places.Load(), s.placeRefusals.Load(), s.placeUnknown.Load()
	r.LogDropped = s.reader.Dropped()
	s.noting.Lock()
	r.Notes, r.OwnerReads = slices.Clone(s.notes), s.ownerReads.Load()
	s.noting.Unlock()
	r.Route = s.route.Counts()
	return r
}

type frontier struct {
	mu       sync.Mutex
	moved    chan struct{}
	start    time.Time
	last     uint64
	base     uint64
	head     int
	open     []frontEntry
	passed   uint64
	logAt    int64
	copies   int64
	mailbox  uint64
	rowless  []uint64
	rowed    map[uint64]bool
	named    uint64
	namedAt  int64
	marks    []uint64
	had      map[uint64]float64
	reached  []MarkPass
	done     chan struct{}
	stopped  chan struct{}
	stopOnce sync.Once
}

type frontEntry struct {
	open, copies int32
	storedAt     int64
	copyMax      uint64
}

func newFrontier(start time.Time, first, last uint64, marks []uint64) *frontier {
	f := &frontier{start: start, last: last, base: first, passed: first - 1, marks: marks, rowed: map[uint64]bool{}, had: map[uint64]float64{},
		moved: make(chan struct{}), done: make(chan struct{}), stopped: make(chan struct{})}
	for len(f.reached) < len(marks) && marks[len(f.reached)] <= f.passed {
		f.reached = append(f.reached, MarkPass{Seq: marks[len(f.reached)]})
	}
	return f
}

func (f *frontier) add(open, copies int, storedAt int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.open = append(f.open, frontEntry{open: int32(open), copies: int32(copies), storedAt: storedAt})
	f.advanceLocked()
}

func (f *frontier) stored(copy uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rowless = append(f.rowless, copy)
	slices.Sort(f.rowless)
}

func (f *frontier) settle(seq, copy uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e := &f.open[f.head+int(seq-f.base)]
	e.open--
	if copy != 0 {
		e.copyMax = max(e.copyMax, copy)
		f.rowed[copy] = true
	}
	f.advanceLocked()
}

func (f *frontier) advanceLocked() {
	moved := false
	for f.head < len(f.open) && f.open[f.head].open == 0 {
		e := f.open[f.head]
		f.head++
		f.base++
		f.passed++
		f.logAt = e.storedAt
		f.copies += int64(e.copies)
		f.mailbox = max(f.mailbox, e.copyMax)
		if e.copies > 0 {
			f.named, f.namedAt = f.passed, e.storedAt
		}
		for len(f.reached) < len(f.marks) && f.marks[len(f.reached)] <= f.passed {
			seq := f.marks[len(f.reached)]
			f.reached = append(f.reached, MarkPass{Seq: seq, Had: f.had[seq], Seconds: time.Since(f.start).Seconds(), Copies: f.copies})
		}
		moved = true
	}
	if !moved {
		return
	}
	if f.head > 1<<16 {
		f.open = append(f.open[:0], f.open[f.head:]...)
		f.head = 0
	}
	close(f.moved)
	f.moved = make(chan struct{})
	if f.passed >= f.last {
		select {
		case <-f.done:
		default:
			close(f.done)
		}
	}
}

func (f *frontier) at() (passed uint64, moved <-chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.passed, f.moved
}

// have records when the slice has a marked message.
func (f *frontier) have(seq uint64) {
	if _, marked := slices.BinarySearch(f.marks, seq); !marked {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.had[seq] = time.Since(f.start).Seconds()
}

// rowStored takes the row of a copy whose message the place no longer waits for.
func (f *frontier) rowStored(copy uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rowed[copy] = true
	f.mailbox = max(f.mailbox, copy)
}

func (f *frontier) place() (passed uint64, logAt int64, mailbox, named uint64, namedAt int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for len(f.rowless) > 0 && f.rowed[f.rowless[0]] {
		delete(f.rowed, f.rowless[0])
		f.rowless = f.rowless[1:]
	}
	mailbox = f.mailbox
	if len(f.rowless) > 0 && f.rowless[0] <= mailbox {
		mailbox = f.rowless[0] - 1
	}
	return f.passed, f.logAt, mailbox, f.named, f.namedAt
}

func (f *frontier) passedAll() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.passed >= f.last
}

func (f *frontier) stop() { f.stopOnce.Do(func() { close(f.stopped) }) }

func (f *frontier) marksPassed() []MarkPass {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := slices.Clone(f.reached)
	for _, m := range f.marks[len(f.reached):] {
		had, ok := f.had[m]
		if !ok {
			had = -1
		}
		out = append(out, MarkPass{Seq: m, Had: had, Seconds: -1})
	}
	return out
}

type rowWriter struct {
	slice    *sliceRun
	mu       sync.Mutex
	sessions map[string]*rowSession
	writes   []RowWrite
}

func (w *rowWriter) written() []RowWrite {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writes
}

func (w *rowWriter) time(session string, seq uint64, began time.Time, stored bool) {
	write := RowWrite{Session: session, LogSeq: seq, At: began.UnixNano() - w.slice.times.started, Took: time.Since(began).Nanoseconds(), Failed: !stored}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.writes = append(w.writes, write)
}

type rowSession struct {
	row      native.FanoutRow
	revision uint64
	history  []uint64
	queue    []rowChange
	busy     bool
}

type rowChange struct {
	seq  uint64
	copy *copywrite.Result
	list *native.FanoutListEntry
}

func (w *rowWriter) enqueue(session string, change rowChange) {
	w.mu.Lock()
	rs := w.sessions[session]
	if rs == nil {
		stands := w.slice.cfg.Rows[session]
		rs = &rowSession{row: stands.Row, revision: stands.Revision, history: slices.Clone(stands.Row.Steps)}
		rs.row.Steps = slices.Clone(stands.Row.Steps)
		if stands.Newest != 0 {
			rs.row.Copy = stands.Newest
		}
		w.sessions[session] = rs
	}
	rs.queue = append(rs.queue, change)
	start := !rs.busy
	rs.busy = true
	w.mu.Unlock()
	if start {
		go w.drain(session, rs)
	}
}

func (w *rowWriter) drain(session string, rs *rowSession) {
	s := w.slice
	for {
		w.mu.Lock()
		if len(rs.queue) == 0 {
			rs.busy = false
			w.mu.Unlock()
			return
		}
		change := rs.queue[0]
		rs.queue = rs.queue[1:]
		w.mu.Unlock()
		rs.apply(change)
		if err := w.write(session, change.seq, rs); err != nil {
			s.fail(err)
			return
		}
		s.rowsWritten.Add(1)
		if change.copy == nil {
			s.front.settle(change.seq, 0)
			continue
		}
		s.lines.stored(session, change.seq, change.copy.Answer.Seq)
	}
}

const stepsMax = native.FanoutStepsMax

func (rs *rowSession) apply(change rowChange) {
	if change.list != nil {
		rs.row.PreviousList, rs.row.List = rs.row.List, change.list
		rs.row.LogID = change.list.LogID
		return
	}
	r := change.copy
	if r.Answer.Seq <= rs.row.Copy {
		return
	}
	logSeq := r.Header.LogSeq
	gap := r.Header.Kind == native.SessionLiveGap
	if gap {
		logSeq = 0
		if rs.row.Copy == 0 || (rs.row.LogID == r.Header.LogID && rs.row.Change == r.Header.Change) {
			logSeq = r.Gap.LastLostLogSeq
		}
	}
	if rs.row.Copy != 0 {
		rs.history = append([]uint64{rs.row.Copy}, rs.history[:min(len(rs.history), stepsMax-1)]...)
	}
	rs.row.Steps = append(rs.row.Steps[:0], rs.history...)
	if len(rs.history) < stepsMax {
		rs.row.Steps = append(rs.row.Steps, r.Before)
	}
	rs.row.Copy, rs.row.StoredAt = r.Answer.Seq, r.At
	rs.row.Gap, rs.row.LogTime = gap, r.Header.LogTime
	rs.row.MailboxID, rs.row.LogID, rs.row.LogSeq = r.Header.MailboxID, r.Header.LogID, logSeq
	rs.row.MessageID, rs.row.Change = r.Header.MessageID, r.Header.Change
}

func (w *rowWriter) write(session string, seq uint64, rs *rowSession) error {
	s := w.slice
	return s.stand(s.ctx, "row", session, func() (state.Answer, error) {
		began := time.Now()
		answer, err := s.states.WriteRow(s.ctx, s.n, session, rs.row, rs.revision)
		w.time(session, seq, began, err == nil && answer.Outcome == state.Stored)
		switch answer.Outcome {
		case state.Stored:
			rs.revision = answer.Seq
		case state.Refused:
			s.rowRefusals.Add(1)
		default:
			s.rowUnknown.Add(1)
			s.rowSettles.Add(1)
		}
		return answer, err
	}, func(refused bool) error {
		if refused {
			// The row carries no number of the owner's key, so its own number is read before the key is: a new
			// owner that takes the slice after that and writes the row makes this write a refused one.
			revision, err := answered(s.ctx, s, "row", session, func() (uint64, error) {
				_, revision, err := s.states.ReadRow(s.ctx, s.n, session)
				return revision, err
			})
			if err != nil {
				return fmt.Errorf("slice %d: read %s's row at the leader: %w", s.n, session, err)
			}
			s.rowSettles.Add(1)
			rs.revision = revision
		}
		_, err := s.standing(s.ctx)
		return err
	})
}

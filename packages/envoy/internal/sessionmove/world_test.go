package sessionmove_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/sessionmove/sessionmovetest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	session   = "ses_moved"
	oldLogins = 12 * time.Minute

	callsOfARun = 5000
	taken       = "notifications.github.example.app.pull.7"
	malformed   = "notifications.example.a..b"
)

var (
	morning   = time.Date(2026, 3, 2, 10, 2, 11, 0, time.UTC)
	errDown   = errors.New("no answer")
	errNewer  = errors.New("the record changed since it was read")
	otherMove = strings.Repeat("e", 32)
)

type cutMode int

const (
	diesBefore cutMode = iota
	diesAfter
	losesTheAnswer
	getsThroughLate
)

func (m cutMode) String() string {
	return []string{"dies before", "dies after", "loses the answer of", "dies, and gets through late,"}[m]
}

type died struct{}

type world struct {
	t     testing.TB
	clock *ownTime

	*sessionmovetest.SignIn

	raw        []byte
	revision   uint64
	unreadable error
	unwritten  error
	damaged    bool
	pathSilent time.Time
	acted      bool
	decoded    native.Transfer
	decodedAt  uint64

	log               string
	first, last       uint64
	settled           uint64
	stay, topicsStay  uint64
	told              sessionmove.Told
	consumer          bool
	noted             bool
	topics            []string
	lanes             map[string]sessionmove.Lane
	placeErr, listErr error
	lookErr           error
	changing          bool
	misses            int
	permitted         time.Time
	listenerTakes     time.Duration
	idsHanded         int
	deletes           int

	newSide sessionmove.NewSide
	always  func()
	events  []*event
	befores map[string]func()
	trace   []string
	cutAt   int
	mode    cutMode
	late    []func()
}

type ownTime struct {
	*clocktest.Fake
	asleep func()
}

func (c *ownTime) Sleep(ctx context.Context, d time.Duration) error {
	if do := c.asleep; do != nil {
		c.asleep = nil
		do()
	}
	if ctx.Err() == nil {
		c.Advance(d)
	}
	return ctx.Err()
}

type event struct {
	when func() bool
	do   func()
}

func newWorld(t testing.TB) *world {
	w := &world{
		t: t, clock: &ownTime{Fake: clocktest.New(morning)},
		log: "log-one", first: 100, last: 900, settled: 480, consumer: true, topics: []string{taken, malformed},
		listenerTakes: 20 * time.Second,
	}
	w.SignIn = sessionmovetest.NewSignIn(func() time.Time { return w.clock.Now() }, oldLogins)
	return w
}

func (w *world) newID() string {
	w.idsHanded++
	return fmt.Sprintf("%032x", w.idsHanded)
}

var timeOfDay = regexp.MustCompile(`\d\d:\d\d:\d\dZ`)

func withoutTimes(progress string) string { return timeOfDay.ReplaceAllString(progress, "TIME") }

func (w *world) before(name string, do func()) {
	if w.befores == nil {
		w.befores = map[string]func(){}
	}
	w.befores[name] = do
}

func (w *world) on(when func() bool, do func()) { w.events = append(w.events, &event{when, do}) }

func (w *world) record() native.Transfer {
	if w.raw == nil || w.decodedAt == w.revision {
		return w.decoded
	}
	record, err := native.DecodeTransfer(w.raw)
	if err != nil && !w.damaged {
		w.t.Fatalf("the stored record does not decode: %v\n%s", err, w.raw)
	}
	w.decoded, w.decodedAt = record, w.revision
	return record
}

func (w *world) step(step native.TransferStep) func() bool {
	return func() bool { return w.raw != nil && w.record().Step == step }
}

func (w *world) asks(to native.Side) func() bool {
	return func() bool {
		if w.raw == nil {
			return false
		}
		request := w.record().Request
		return request != nil && request.To == to
	}
}

func (w *world) settle() {
	if w.always != nil {
		defer w.always()
	}
	for i := 0; i < len(w.events); i++ {
		if e := w.events[i]; e.when != nil && e.when() {
			e.when = nil
			e.do()
		}
	}
	if w.raw == nil {
		return
	}
	switch record := w.record(); {
	case !record.Delete:
		w.permitted = time.Time{}
	case w.permitted.IsZero():
		w.permitted = w.clock.Now()
	case w.consumer && w.clock.Now().Sub(w.permitted) >= w.listenerTakes:
		if record.Change.Start == nil {
			w.t.Error("the listener was told to delete the consumer before its place was stored")
		}
		w.consumer = false
		w.deletes++
	}
}

func (w *world) call(name string, do func()) error {
	w.settle()
	if do := w.befores[name]; do != nil {
		delete(w.befores, name)
		do()
	}
	if w.trace = append(w.trace, name); len(w.trace) > callsOfARun {
		w.t.Fatalf("the run has not ended after %d calls and %s, and its last one was to %s", callsOfARun, w.clock.Now().Sub(morning), name)
	}
	if len(w.trace) != w.cutAt {
		do()
		return nil
	}
	switch w.mode {
	case diesBefore:
		panic(died{})
	case diesAfter:
		do()
		panic(died{})
	case getsThroughLate:
		w.late = append(w.late, do)
		panic(died{})
	}
	do()
	return errDown
}

func (w *world) deliverLate() {
	for _, do := range w.late {
		do()
	}
	w.late = nil
}

func (w *world) cannotSay() bool { return w.clock.Now().Before(w.pathSilent) }

func (w *world) Read(_ context.Context, _ string) (path sessionmove.Path, err error) {
	lost := w.call("read the path", func() {
		if path, err = w.State(); w.cannotSay() {
			path.Path = sessionmove.PathUnknown
		}
	})
	if lost != nil {
		return sessionmove.Path{}, lost
	}
	return path, err
}

func (w *world) Change(_ context.Context, _ string, request sessionmove.Request) (answer sessionmove.Answer, err error) {
	lost := w.call("ask for "+string(request.To), func() { answer, err = w.Judge(request) })
	if lost != nil {
		return sessionmove.Answer{}, lost
	}
	return answer, err
}

type operator struct {
	*world
	sessionmove.Operator
}

func (o operator) Read(ctx context.Context, id string) (sessionmove.Path, error) {
	return o.world.Read(ctx, id)
}

func (o operator) NewLink(_ context.Context, _ string, path native.Side, after string) (link string, err error) {
	lost := o.call("ask for a new link", func() { link, err = o.Fence(path, after) })
	if lost != nil {
		return "", lost
	}
	return link, err
}

type records struct {
	*world
	sessionmove.Records
}

func (r records) Read(_ context.Context, _ string) (entry sessionmove.Entry, err error) {
	lost := r.call("read the record", func() {
		if err = r.unreadable; err == nil && r.raw != nil {
			entry = sessionmove.ReadEntry(session, r.raw, r.revision)
		}
	})
	if lost != nil {
		return sessionmove.Entry{}, lost
	}
	return entry, err
}

func (r records) Write(_ context.Context, record native.Transfer, revision uint64) (stored uint64, err error) {
	raw, encodeErr := native.EncodeTransfer(record)
	if encodeErr != nil {
		r.t.Errorf("the run writes a record that nobody can read: %v", encodeErr)
		return 0, encodeErr
	}
	if record.State == native.TransferClosed && r.cannotSay() {
		r.t.Errorf("the run closes the record while the sign-in service cannot say the path: %s", raw)
	}
	lost := r.call("write the record at "+string(record.Step), func() {
		if err = cmp.Or(r.unreadable, r.unwritten); err != nil {
			return
		}
		if revision != r.revision {
			err = errNewer
			return
		}
		if r.record().Kept && record.State == native.TransferOpen && !record.Delete && !record.Kept {
			r.t.Error("the open record no longer says that the old consumer stands")
		}
		r.revision++
		r.raw, stored = raw, r.revision
	})
	if lost != nil {
		return 0, lost
	}
	return stored, err
}

func (r records) Writable(_ context.Context, _ string) (err error) {
	lost := r.call("ask for the right to write", func() {
		if err = r.unreadable; err == nil && errors.Is(r.unwritten, sessionmove.ErrDenied) {
			err = r.unwritten
		}
	})
	return cmp.Or(lost, err)
}

type oldSide struct{ *world }

func (o oldSide) Look(_ context.Context, _ string) (state sessionmove.OldState, err error) {
	lost := o.call("look at the old side", func() {
		state = sessionmove.OldState{Log: o.log, First: o.first, PlaceErr: o.placeErr, ListErr: o.listErr, Topics: slices.Clone(o.topics), Lanes: o.lanes, TopicsStay: o.topicsStay, Told: o.told}
		switch {
		case o.placeErr != nil:
		case o.changing:
			state.PlaceErr = sessionmove.ErrChanging
		case o.consumer:
			state.Place = &sessionmove.Place{Seq: o.settled, Source: native.StartSourceServer, Stay: o.stay}
		case o.noted:
			state.Place = &sessionmove.Place{Seq: o.settled, Source: native.StartSourceNote, Stay: o.stay}
		default:
			state.Lost = native.FloorUnknownConsumerMissing
		}
	})
	if err = cmp.Or(lost, o.lookErr); err != nil {
		return sessionmove.OldState{}, err
	}
	return state, nil
}

func (o oldSide) Gone(_ context.Context, _ string) (gone bool, err error) {
	lost := o.call("ask whether the consumer is gone", func() {
		gone = !o.consumer || o.misses > 0
		o.misses = max(o.misses-1, 0)
	})
	return gone && lost == nil, lost
}

func (o oldSide) CanName(sessionID string) bool { return !strings.Contains(sessionID, "/") }

func (o oldSide) Brings(_, topic string) bool { return topic != everything }

type output struct {
	sessionmove.Result
	progress string
	died     bool
}

func (w *world) mover(progress *strings.Builder) sessionmove.Mover {
	return sessionmove.Mover{Records: records{world: w}, OldSide: oldSide{w}, NewSide: w.newSide, SignIn: w, Operator: operator{world: w}, Clock: w.clock, NewID: w.newID, Progress: progress}
}

func (w *world) run(ctx context.Context, command sessionmove.Command) output {
	command.Session = session
	return w.runs(func(m sessionmove.Mover) sessionmove.Result { return m.Run(ctx, command) })
}

func (w *world) repairs(ctx context.Context, command sessionmove.Repair) output {
	command.Session = session
	return w.runs(func(m sessionmove.Mover) sessionmove.Result { return m.Repair(ctx, command) })
}

func (w *world) runs(do func(sessionmove.Mover) sessionmove.Result) (out output) {
	var progress strings.Builder
	defer func() {
		out.progress = progress.String()
		if gone := recover(); gone != nil {
			if _, cut := gone.(died); !cut {
				panic(gone)
			}
			out.died = true
		}
	}()
	out.Result = do(w.mover(&progress))
	return out
}

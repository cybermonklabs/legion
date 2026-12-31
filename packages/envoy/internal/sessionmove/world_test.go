package sessionmove_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	session   = "ses_moved"
	oldLogins = 12 * time.Minute
	taken     = "notifications.github.example.app.pull.7"
	malformed = "notifications.example.a..b"
)

var (
	morning   = time.Date(2026, 3, 2, 10, 2, 11, 0, time.UTC)
	errDown   = errors.New("no answer")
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

type madeChange struct {
	sessionmove.Change
	from native.Side
}

// world is what a run can reach: the sign-in service as its document says, the records, the old side
// and a listener that deletes the old consumer when the record permits it.
type world struct {
	t     testing.TB
	clock *ownTime

	path     string
	link     string
	programs []native.Side
	offered  bool
	oldEnded bool
	changes  []madeChange
	refusals map[string]string
	answers  func(request *sessionmove.Request) error

	raw        []byte
	revision   uint64
	unreadable error
	damaged    bool
	decoded    native.Transfer
	decodedAt  uint64

	log                 string
	first, last         uint64
	settled             uint64
	consumer            bool
	noted               bool
	topics              []string
	lanes               map[string]sessionmove.Lane
	placeErr, listErr   error
	changing            bool
	permitted           time.Time
	listenerTakes       time.Duration
	requests, idsHanded int
	deletes             int
	links               int

	events  []*event
	befores map[string]func()
	trace   []string
	cutAt   int
	mode    cutMode
	late    []func()
}

// ownTime is a clock that a sleep moves on, so a run waits for nothing.
type ownTime struct{ *clocktest.Fake }

func (c *ownTime) Sleep(ctx context.Context, d time.Duration) error {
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
		t: t, clock: &ownTime{clocktest.New(morning)},
		path: "legacy", programs: []native.Side{native.SideLegacy, native.SideNative}, offered: true, refusals: map[string]string{},
		log: "log-one", first: 100, last: 900, settled: 480, consumer: true, topics: []string{taken, malformed},
		listenerTakes: 20 * time.Second,
	}
	w.link = w.newLink()
	return w
}

func (w *world) newLink() string {
	w.links++
	return fmt.Sprintf("%064x", w.links)
}

func (w *world) newID() string {
	w.idsHanded++
	return fmt.Sprintf("%032x", w.idsHanded)
}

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
	w.trace = append(w.trace, name)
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

func (w *world) ended(c madeChange) bool { return w.clock.Now().Sub(c.At) >= oldLogins }

func (w *world) change(transfer string, from, to native.Side) {
	w.link, w.path = w.newLink(), string(to)
	w.changes = append(w.changes, madeChange{sessionmove.Change{TransferID: transfer, Place: uint64(len(w.changes) + 1), Link: w.link, At: w.clock.Now(), Side: to}, from})
}

func (w *world) Read(_ context.Context, _ string) (path sessionmove.Path, err error) {
	lost := w.call("read the path", func() {
		if w.answers != nil {
			if err = w.answers(nil); err != nil {
				return
			}
		}
		path = sessionmove.Path{Path: w.path, Link: w.link, Programs: w.programs, Offered: w.offered}
		for _, c := range w.changes {
			c.Ended = w.ended(c)
			path.Changes = append(path.Changes, c.Change)
		}
	})
	if lost != nil {
		return sessionmove.Path{}, lost
	}
	return path, err
}

func (w *world) Change(_ context.Context, _ string, request sessionmove.Request) (answer sessionmove.Answer, err error) {
	lost := w.call("ask for "+string(request.To), func() { answer, err = w.judge(request) })
	if lost != nil {
		return sessionmove.Answer{}, lost
	}
	return answer, err
}

func (w *world) judge(request sessionmove.Request) (sessionmove.Answer, error) {
	w.requests++
	if w.answers != nil {
		if err := w.answers(&request); err != nil {
			return sessionmove.Answer{}, err
		}
	}
	moved := false
	for _, c := range w.changes {
		moved = moved || c.TransferID == request.TransferID
		if c.TransferID == request.TransferID && c.Side == request.To {
			c.Ended = w.ended(c)
			return sessionmove.Answer{Path: w.path, Change: c.Change}, nil
		}
	}
	refuse := func(code string, keep bool) (sessionmove.Answer, error) {
		if keep {
			w.refusals[request.TransferID] = code
		}
		return sessionmove.Answer{}, &sessionmove.Refused{Code: code, Path: w.path}
	}
	from := native.SideLegacy
	if request.To == native.SideLegacy {
		from = native.SideNative
	}
	if code := w.refusals[request.TransferID]; code != "" {
		return refuse(code, false)
	}
	switch newest := len(w.changes) - 1; {
	case w.path == sessionmove.PathNone:
		return refuse("no_path", true)
	case w.path != string(from) || w.link != request.After:
		return refuse("other_path", true)
	case newest >= 0 && w.changes[newest].TransferID != request.TransferID && !w.ended(w.changes[newest]):
		return refuse("change_open", false)
	case w.oldEnded && request.To == native.SideLegacy:
		return refuse("old_path_ended", false)
	case !slices.Contains(w.programs, request.To):
		return refuse("program_too_old", !moved)
	case request.To == native.SideNative && !w.offered:
		return refuse("not_offered", !moved)
	}
	w.change(request.TransferID, from, request.To)
	return sessionmove.Answer{Path: w.path, Change: w.changes[len(w.changes)-1].Change}, nil
}

type records struct{ *world }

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
	lost := r.call("write the record at "+string(record.Step), func() {
		if err = r.unreadable; err != nil {
			return
		}
		if revision != r.revision {
			err = sessionmove.ErrRevision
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

type oldSide struct{ *world }

func (o oldSide) Look(_ context.Context, _ string) (state sessionmove.OldState, err error) {
	lost := o.call("look at the old side", func() {
		state = sessionmove.OldState{Log: o.log, First: o.first, PlaceErr: o.placeErr, ListErr: o.listErr, Changing: o.changing, Topics: slices.Clone(o.topics), Lanes: o.lanes}
		switch {
		case o.placeErr != nil:
		case o.consumer:
			state.Place = &sessionmove.Place{Seq: o.settled, Source: native.StartSourceServer}
		case o.noted:
			state.Place = &sessionmove.Place{Seq: o.settled, Source: native.StartSourceNote}
		default:
			state.Lost = native.FloorUnknownConsumerMissing
		}
	})
	if lost != nil {
		return sessionmove.OldState{}, lost
	}
	return state, nil
}

func (o oldSide) Gone(_ context.Context, _ string) (gone bool, err error) {
	lost := o.call("ask whether the consumer is gone", func() { gone = !o.consumer })
	return gone && lost == nil, lost
}

type output struct {
	sessionmove.Result
	progress string
	died     bool
}

func (w *world) mover(progress *strings.Builder) sessionmove.Mover {
	return sessionmove.Mover{Records: records{w}, OldSide: oldSide{w}, SignIn: w, Clock: w.clock, NewID: w.newID, Progress: progress}
}

func (w *world) run(ctx context.Context, command sessionmove.Command) (out output) {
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
	command.Session = session
	out.Result = w.mover(&progress).Run(ctx, command)
	return out
}

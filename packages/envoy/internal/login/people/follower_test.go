package people_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

var errNoDispatch = errors.New("no Dispatch here")

type answering func(accesswire.Question) (accesswire.Answer, error)

type followed struct {
	applying
	clock    *clocktest.Fake
	asked    chan accesswire.Question
	answers  chan answering
	log      *logtest.Recorder
	registry *metrics.Registry
	stop     context.CancelFunc
	ended    chan struct{}
}

func follow(t *testing.T, a applying) *followed {
	t.Helper()
	fake := clocktest.New(time.Unix(1_800_000_000, 0))
	f := followBy(t, a, fake)
	f.clock = fake
	return f
}

func followBy(t *testing.T, a applying, clk clock.Clock) *followed {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	f := &followed{
		applying: a, asked: make(chan accesswire.Question, 64),
		answers: make(chan answering), log: &logtest.Recorder{}, registry: metrics.New(), stop: stop, ended: make(chan struct{}),
	}
	follower := &people.Follower{Store: a.store, Keys: a.keys, Clock: clk, Log: slog.New(f.log), Metrics: people.NewMetrics(f.registry), Ask: func(asking context.Context, question accesswire.Question) (accesswire.Answer, error) {
		f.asked <- question
		select {
		case answer := <-f.answers:
			return answer(question)
		case <-asking.Done():
			return accesswire.Answer{}, asking.Err()
		}
	}}
	go func() {
		defer close(f.ended)
		follower.Run(ctx)
	}()
	t.Cleanup(func() {
		stop()
		testwait.ReceiveInCleanup(t, "the follower to end", f.ended)
	})
	return f
}

func (f *followed) question(t *testing.T) accesswire.Question {
	t.Helper()
	select {
	case question := <-f.asked:
		return question
	case <-f.ended:
		t.Fatal("continued-polling: the follower ended before its next question")
		return accesswire.Question{}
	case <-testwait.Context(t).Done():
		t.Fatal("fresh-question: no next serialized question reached Dispatch")
		return accesswire.Question{}
	}
}

func (f *followed) waits(t *testing.T, wait time.Duration) {
	t.Helper()
	until := f.clock.Now().Add(wait)
	testwait.Until(t, "the signed wait before the next question", func() ([]time.Time, bool) {
		if len(f.asked) > 0 {
			t.Fatal("signed-wait: another question went out before the wait ended")
		}
		select {
		case <-f.ended:
			t.Fatal("continued-polling: the follower ended instead of waiting")
		default:
		}
		armed := f.clock.Armed()
		return armed, slices.ContainsFunc(armed, until.Equal)
	})
}

func (f *followed) round(t *testing.T, wait time.Duration, answer answering) accesswire.Question {
	t.Helper()
	question := f.question(t)
	f.answers <- answer
	f.waits(t, wait)
	return question
}

func (f *followed) list(number int64, body []byte) answering {
	return func(question accesswire.Question) (accesswire.Answer, error) {
		return f.signer.Answer(question, number, body, accesswire.MaxWait)
	}
}

func unanswered(accesswire.Question) (accesswire.Answer, error) {
	return accesswire.Answer{}, errNoDispatch
}

func (f *followed) contactRows(t *testing.T) int {
	t.Helper()
	return scalar[int](t, f.store.Pool, `select count(*) from nats_cuts where kind = $1`, people.KindContact)
}

func (f *followed) ageContact(t *testing.T) {
	t.Helper()
	execute(t, f.store.Pool, `update dispatch_access_state set contact_at = contact_at - interval '11 minutes', begun_contact_at = begun_contact_at - interval '11 minutes'`)
}

func TestTheFollowerAsksOneFreshQuestionAtATime(t *testing.T) {
	t.Parallel()
	f := follow(t, applyFixture(t, true))
	first := f.question(t)
	if first.Record.Number() != 0 {
		t.Fatalf("first-question: names the list %d, want none", first.Record.Number())
	}
	f.clock.Advance(accesswire.MaxWait)
	testwait.Quiet(t, "one-at-a-time: a second question beside the open one", f.asked, 100*time.Millisecond,
		"the loop is parked in the open question, and nothing that it does later shows that it asked no other one")
	f.answers <- func(question accesswire.Question) (accesswire.Answer, error) {
		return f.signer.Answer(question, 10, accessList(t, true), 700*time.Millisecond)
	}
	f.waits(t, 700*time.Millisecond)
	if state := readApplied(t, f.applying); state.Source.Record.Number() != 10 || !state.Usable {
		t.Fatalf("applied-answer: the state is %+v, want list 10 and a usable contact", state)
	}
	f.clock.Advance(700 * time.Millisecond)
	second := f.round(t, accesswire.MaxWait, f.list(11, accessList(t, true)))
	if second.Challenge == first.Challenge || second.Record.Number() != 10 {
		t.Fatalf("fresh-question: the next one names list %d with the challenge %q after %q, want list 10 and another challenge", second.Record.Number(), second.Challenge, first.Challenge)
	}
	f.clock.Advance(accesswire.MaxWait)
	if third := f.question(t); third.Record.Number() != 11 {
		t.Fatalf("fresh-question: after a new number for the same list the question names %d, want 11", third.Record.Number())
	}
}

func TestAQuestionWithoutAUsableAnswerWaitsAndMovesNoDeadline(t *testing.T) {
	t.Parallel()
	a, stranger := applyFixture(t, true), applyFixture(t, true)
	apply(t, a, 10, accessList(t, true))
	before := readApplied(t, a)
	f := follow(t, a)
	for _, row := range []struct {
		name   string
		answer answering
	}{
		{"no-answer", unanswered},
		{"unknown", func(question accesswire.Question) (accesswire.Answer, error) {
			return f.signer.Unknown(question, accesswire.MaxWait)
		}},
		{"another-key", func(question accesswire.Question) (accesswire.Answer, error) {
			return stranger.signer.Answer(question, 11, accessList(t, false), accesswire.MaxWait)
		}},
		{"another-question", func(accesswire.Question) (accesswire.Answer, error) {
			return f.signer.Answer(accesswire.NewQuestion(accesswire.Record{}), 11, accessList(t, false), accesswire.MaxWait)
		}},
	} {
		f.round(t, accesswire.MaxWait, row.answer)
		if state := readApplied(t, a); !state.ContactAt.Equal(before.ContactAt) || state.Generation != before.Generation || state.Source.Record.Number() != 10 {
			t.Fatalf("%s: the state is %+v, want list 10 and the contact of %s untouched", row.name, state, before.ContactAt)
		}
		f.clock.Advance(accesswire.MaxWait)
	}
	f.round(t, accesswire.MaxWait, f.list(10, accessList(t, true)))
	if state := readApplied(t, a); !state.ContactAt.After(before.ContactAt) {
		t.Fatalf("recovered: the contact is still %s once Dispatch answers again", state.ContactAt)
	}
}

func TestTheFollowerAsksAgainAfterAnAnswerThatAnotherCopyOvertook(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name             string
		stored, answered int64
	}{
		{"late", 12, 11},
		{"list-missing", 11, 12},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := applyFixture(t, true)
			asked := accessList(t, true)
			apply(t, a, 10, asked)
			f := follow(t, a)
			first := f.question(t)
			apply(t, a, row.stored, accessList(t, false))
			before := readApplied(t, a)
			f.answers <- f.list(row.answered, asked)
			f.waits(t, accesswire.MaxWait)
			if state := readApplied(t, a); state.Generation != before.Generation || !state.ContactAt.Equal(before.ContactAt) {
				t.Fatalf("%s: the state is %+v, want %+v untouched", row.name, state, before)
			}
			f.clock.Advance(accesswire.MaxWait)
			if next := f.question(t); next.Record.Number() != row.stored || next.Challenge == first.Challenge {
				t.Fatalf("%s: the next question names list %d, want the stored %d and another challenge", row.name, next.Record.Number(), row.stored)
			}
		})
	}
}

func TestTheFollowersContactCountsFromTheSend(t *testing.T) {
	t.Parallel()
	f := follow(t, applyFixture(t, true))
	f.question(t)
	open := scalar[time.Time](t, f.store.Pool, `select clock_timestamp()`)
	f.answers <- f.list(10, accessList(t, true))
	f.waits(t, accesswire.MaxWait)
	if state := readApplied(t, f.applying); state.ContactAt.IsZero() || state.ContactAt.After(open) {
		t.Fatalf("contact-from-send: the contact is %s, want one from before %s, when the question was open", state.ContactAt, open)
	}
}

func TestTheFollowerBeginsWaitingCutsBeforeItAsks(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, true)
	stuck := errors.New("nothing looks yet")
	a.store.StartCuts = func(context.Context, []int64) error { return stuck }
	p := pending(t, a)
	left, err := a.store.Apply(t.Context(), p, answerFor(t, a, p, 10, accessList(t, false)), a.keys)
	if !errors.Is(err, stuck) || len(left.Cuts) == 0 {
		t.Fatalf("the process that leaves its cuts behind applied %+v, %v, want cuts and the error of their start", left, err)
	}
	var ready atomic.Bool
	began := make(chan []int64, 1)
	a.store.StartCuts = func(_ context.Context, cuts []int64) error {
		if !ready.Load() {
			return stuck
		}
		began <- slices.Clone(cuts)
		return nil
	}
	f := follow(t, a)
	for range 3 {
		until := f.clock.Now().Add(accesswire.MaxWait)
		testwait.Until(t, "cuts-before-confirmation: a wait or an early question", func() (int, bool) {
			asked := len(f.asked)
			return asked, asked > 0 || slices.ContainsFunc(f.clock.Armed(), until.Equal)
		})
		if asked := len(f.asked); asked != 0 {
			t.Fatalf("cuts-before-confirmation: %d questions went out while the cuts had not begun", asked)
		}
		f.clock.Advance(accesswire.MaxWait)
	}
	f.waits(t, accesswire.MaxWait)
	ready.Store(true)
	f.clock.Advance(accesswire.MaxWait)
	if question := f.question(t); question.Record.Number() != 10 {
		t.Fatalf("resumed: the question names list %d, want 10", question.Record.Number())
	}
	if cuts := testwait.Receive(t, "the cuts of the dead process to begin", began); !slices.Equal(cuts, left.Cuts) {
		t.Fatalf("resumed: the cuts %v began, want %v", cuts, left.Cuts)
	}
}

func TestTheFollowerStoresALostContactOnce(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, true)
	apply(t, a, 10, accessList(t, true))
	f := follow(t, a)
	for epoch := range 2 {
		f.ageContact(t)
		for range 3 {
			f.round(t, accesswire.MaxWait, unanswered)
			if rows := f.contactRows(t); rows != epoch+1 {
				t.Fatalf("one-row-an-epoch: %d rows of a lost contact, want %d", rows, epoch+1)
			}
			f.clock.Advance(accesswire.MaxWait)
		}
		if state := readApplied(t, a); state.Usable {
			t.Fatalf("lost-contact: the state is %+v, want no usable contact", state)
		}
		f.round(t, accesswire.MaxWait, f.list(10, accessList(t, true)))
		if state := readApplied(t, a); !state.Usable {
			t.Fatalf("contact-again: the state is %+v, want it usable once Dispatch has answered", state)
		}
		f.clock.Advance(accesswire.MaxWait)
	}
}

func TestAnAnswerThatContradictsIsToldAtOnceAndChangesNothing(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, true)
	apply(t, a, 10, accessList(t, true))
	before := readApplied(t, a)
	f := follow(t, a)
	f.round(t, accesswire.MaxWait, f.list(9, accessList(t, false)))
	state, err := a.store.Read(testwait.Context(t), a.keys)
	if err != nil || state.Generation != before.Generation || state.Hash != before.Hash || !state.ContactAt.Equal(before.ContactAt) {
		t.Fatalf("contradiction-applied: the state is %+v, %v, want %+v untouched", state, err, before)
	}
	if !slices.ContainsFunc(f.log.Records(), func(line slog.Record) bool { return line.Level == slog.LevelError }) {
		t.Fatal("contradiction-told: no error was logged for an answer that an operator has to learn of")
	}
}

func TestTheFollowerGoesOnWithTheCutOff(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, false)
	a.store.StartCuts = nil
	f := follow(t, a)
	f.round(t, accesswire.MaxWait, f.list(10, accessList(t, true)))
	f.clock.Advance(accesswire.MaxWait)
	f.round(t, accesswire.MaxWait, f.list(11, accessList(t, false)))
	lost := readApplied(t, a)
	if waiting := scalar[int](t, a.store.Pool, `select cardinality(pending_cuts) from dispatch_access_state`); lost.Source.Record.Number() != 11 || waiting == 0 {
		t.Fatalf("cut-off: the state is %+v with %d waiting cuts, want list 11 and its cuts waiting", lost, waiting)
	}
	f.clock.Advance(accesswire.MaxWait)
	if question := f.round(t, accesswire.MaxWait, f.list(11, accessList(t, false))); question.Record.Number() != 11 {
		t.Fatalf("cut-off: the next question names %d, want 11", question.Record.Number())
	}
	if state := readApplied(t, a); !state.ContactAt.After(lost.ContactAt) || !state.Usable {
		t.Fatalf("cut-off: the contact is %+v, want one confirmed after %s", state, lost.ContactAt)
	}
}

func TestTheFollowerHoldsNoDatabaseLockWhileItAsks(t *testing.T) {
	t.Parallel()
	f := follow(t, applyFixture(t, true))
	f.question(t)
	tx, err := f.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(t.Context(), `select one from dispatch_access_state for update nowait`); err != nil {
		t.Fatalf("network-without-lock: the open question holds the access-state row: %v", err)
	}
}

func TestAQuestionThatHangsLeavesTimeForTheNextOne(t *testing.T) {
	t.Parallel()
	f := follow(t, applyFixture(t, true))
	first := f.question(t)
	f.clock.Advance(3 * time.Second)
	f.waits(t, accesswire.MaxWait)
	f.clock.Advance(accesswire.MaxWait)
	if next := f.question(t); next.Challenge == first.Challenge {
		t.Fatalf("hanging-question: the challenge %q was used again", next.Challenge)
	}
}

func TestTheFollowerTellsAFailureOnceAndItsEndOnce(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, true)
	apply(t, a, 10, accessList(t, true))
	f := follow(t, a)
	unknown := func(question accesswire.Question) (accesswire.Answer, error) {
		return f.signer.Unknown(question, accesswire.MaxWait)
	}
	good, contradicts := f.list(10, accessList(t, true)), f.list(9, accessList(t, false))
	for i, step := range []struct {
		answer answering
		told   []slog.Level
	}{
		{good, nil},
		{unanswered, []slog.Level{slog.LevelWarn}},
		{unknown, nil},
		{unanswered, nil},
		{contradicts, []slog.Level{slog.LevelError}},
		{contradicts, nil},
		{good, []slog.Level{slog.LevelInfo}},
		{good, nil},
		{unknown, []slog.Level{slog.LevelWarn}},
	} {
		before := len(f.log.Records())
		f.round(t, accesswire.MaxWait, step.answer)
		var told []slog.Level
		for _, line := range f.log.Records()[before:] {
			told = append(told, line.Level)
		}
		if !slices.Equal(told, step.told) {
			t.Fatalf("told-once: step %d logged %v, want %v", i, told, step.told)
		}
		f.clock.Advance(accesswire.MaxWait)
	}
}

func TestTheFollowerEndsWithItsContext(t *testing.T) {
	t.Parallel()
	for name, reach := range map[string]func(*testing.T, *followed){
		"while it asks":  func(t *testing.T, f *followed) { f.question(t) },
		"while it waits": func(t *testing.T, f *followed) { f.round(t, accesswire.MaxWait, unanswered) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := follow(t, applyFixture(t, true))
			reach(t, f)
			f.stop()
			testwait.Receive(t, "the follower to end with its context", f.ended)
		})
	}
}

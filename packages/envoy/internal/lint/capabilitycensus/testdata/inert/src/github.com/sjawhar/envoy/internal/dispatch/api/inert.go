package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/plantinert"
)

// handleInertForms runs, after the route's forms, a queue of one step that refuses nothing. The
// queue's Run calls every step any caller of Add passes, the late route's refusal among them, but
// on this route the queue holds only the step this handler adds.
func (s *server) handleInertForms(w http.ResponseWriter, r *http.Request) {
	if err := checkInertForms(r.Context(), r, r.Header.Get("State")); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var queue plantinert.Queue
	queue.Add(func() error { return nil })
	if err := queue.Run(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := sendQueued(queueNothing); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, nil)
}

func (s *server) handleInertLate(w http.ResponseWriter, r *http.Request) {
	var queue plantinert.Queue
	queueLateClosed(&queue, r.Header.Get("State"))
	if err := queue.Run(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	for range (lateStates{s: s, w: w, r: r}).States {
	}
	WriteJSON(w, http.StatusOK, nil)
}

func (s *server) judgeInertLate(input string) (*ruleAtCall, error) {
	return nil, refuseLateClosed(input)
}

func queueLateClosed(queue *plantinert.Queue, state string) {
	queue.Add(func() error { return refuseLateClosed(state) })
}

func refuseLateClosed(state string) error {
	if state == "late" {
		return errorf(apicode.IssueClosed, "the issue closed late")
	}
	return nil
}

// lateStates visits the late route's states. States refuses a state that closed while ranged and
// writes that refusal itself, so the range in handleInertLate, which calls States, reaches a rule
// the route's judge does not.
type lateStates struct {
	s *server
	w http.ResponseWriter
	r *http.Request
}

func (l lateStates) States(yield func(string) bool) {
	if l.r.Header.Get("State") == "ranged" {
		l.s.writeHandlerError(l.w, l.r, errorf(apicode.IssueClosed, "the issue closed while ranged"))
		return
	}
	yield("open")
}

func (s *server) judgeInertForms(input string) (*ruleAtCall, error) {
	if err := checkInertForms(context.Background(), stepPath{"state": input}, input); err != nil {
		return nil, err
	}
	return nil, nil
}

// checkInertForms runs, before the one rule the route decides, each call through a func value or
// an interface that runs nothing a rule reads: plantinert's forms, read from its summary, and the
// two of package api below (pathValues and stampedOnce). Its rule's argument comes from a generic
// function of another package instantiated in place (cmp.Or[string]), a static call.
func checkInertForms(ctx context.Context, path pathValues, state string) error {
	if err := plantinert.Bounded(ctx); err != nil {
		return err
	}
	if err := plantinert.Watched(ctx); err != nil {
		return err
	}
	if err := plantinert.NewClock().Stale(time.Time{}); err != nil {
		return err
	}
	if err := plantinert.Names([]string{state}); err != nil {
		return err
	}
	if plantinert.Count([]string{state}) == 0 || plantinert.Late(time.Time{}) || plantinert.Ordered(state, "") ||
		plantinert.Depth([]string{state}) == 0 || plantinert.Earliest([]string{state}) {
		return nil
	}
	if err := plantinert.Timed(ctx, plantinert.NewTimeouts()); err != nil {
		return err
	}
	if err := plantinert.TimedFrom(plantinert.WithTimeouts(ctx, plantinert.NewTimeouts())); err != nil {
		return err
	}
	if err := stampedOnce(state); err != nil {
		return err
	}
	if err := plantinert.Relayed(ctx); err != nil {
		return err
	}
	if err := plantinert.NewClient(plantinert.Options()).Run(); err != nil {
		return err
	}
	if err := new(plantinert.Gate).Pass(); err != nil {
		return err
	}
	if err := plantinert.NewHook(allowState).Run(state); err != nil {
		return err
	}
	if err := plantinert.HookOf(allowStateToo).Run(state); err != nil {
		return err
	}
	if plantinert.NewProbe(anyProbe.(func(string) error)).Run(state) != nil {
		return nil
	}
	if err := plantinert.Loaded(); err != nil {
		return err
	}
	if err := plantinert.RunAll(state, allowState, func(string) error { return nil }); err != nil {
		return err
	}
	if err := plantinert.RunSpread(state); err != nil {
		return err
	}
	if err := plantinert.RunPassed(state, allowStateToo); err != nil {
		return err
	}
	bells := new(plantinert.Bells)
	bells.Add(func() {})
	bells.Ring()
	if plantinert.CheckEach(state, allowState, anyProbe.(func(string) error)) != nil {
		return nil
	}
	if err := plantinert.RunGated(); err != nil {
		return err
	}
	if (plantinert.Ticker{}).Ticked() == "" {
		return nil
	}
	relayHooks{}.read()
	subscribeOnce(new(plantinert.Fanout[string]))
	retry := pageRetry()
	plantinert.NewPager(retry).Page()
	plantinert.AllOf(plantinert.Step, func() {})()
	plantinert.RunSteps()
	plantinert.RunIndexed()
	runEach(plantinert.Step)
	new(server).retryEach(plantinert.Step, "retry", "attempt", 1)
	new(plantinert.Settings).Apply()
	new(plantinert.Hold).Run()
	_ = plantinert.Anchored(plantinert.Mark{})
	hub := new(plantinert.Hub)
	hub.Handle("state", noteState)
	hub.Notify("state", state)
	viewers := plantinert.NewViewers()
	viewers.Subscribe(state, 1, noteState)
	viewers.Publish(state, state)
	board := new(plantinert.Board)
	board.Pin(state, 1, noteState)
	board.Show(state, state)
	plantinert.Toll(plantinert.Tones{})
	if plantinert.OnceBounded() != nil || plantinert.Shaped(ctx, state) != nil || plantinert.Pinged(ctx, state) != nil {
		return nil
	}
	if plantinert.Attempt(ctx) != nil || plantinert.Released(ctx) != nil || plantinert.LoadedTwice() != nil || plantinert.ReadPage() != nil || plantinert.RunPaged() != nil {
		return nil
	}
	plantinert.Kept(state)
	plantinert.HeldOutside(plantinert.NewReleaser())
	plantinert.Chimed(plantinert.NewChime())
	if err := tieredChecks[0]["closed"](state); err != nil {
		return err
	}
	return refuseClosedForm(cmp.Or[string](path.PathValue("state"), state))
}

// tieredChecks holds the route's rule in a map inside a slice: a call finds it by a key, which the
// census does not read, so the judge's walk does not follow it by its name, and reports the call.
var tieredChecks = []map[string]func(string) error{{"closed": refuseClosedForm}}

func refuseClosedForm(state string) error {
	if state == "closed" {
		return errorf(apicode.IssueClosed, "the issue is closed")
	}
	return nil
}

// pathValues is a planned step's path or a request: each wildcard of the route's pattern by name.
// Its one type of the module, stepPath, runs nothing a rule reads, and its other values are
// requests, of a type outside the module.
type pathValues interface {
	PathValue(name string) string
}

type stepPath map[string]string

func (path stepPath) PathValue(name string) string { return path[name] }

// stamper reads the time through a field that only time.Now is written to.
type stamper struct{ now func() time.Time }

var defaultStamper = stamper{now: time.Now}

var errUnstamped = errors.New("no time to stamp the state with")

func stampedOnce(state string) error {
	if state == "" && defaultStamper.now().IsZero() {
		return errUnstamped
	}
	return nil
}

func allowState(state string) error { return nil }

func allowStateToo(state string) error { return nil }

func noteState(state string) {}

// anyProbe holds what NewProbe is passed, read back by a type assertion, which no walk can read.
var anyProbe any = allowState

// relayHooks' around is a test seam that answers what to run once a read ends, and read runs what
// it answers: the result of a call through a seam calls nothing either.
type relayHooks struct{ around func() func() }

func (h relayHooks) read() {
	var ended func()
	if h.around != nil {
		ended = h.around()
	}
	if ended != nil {
		ended()
	}
}

// subscribeOnce cancels what a method of a generic type answers.
func subscribeOnce(fanout *plantinert.Fanout[string]) {
	_, cancel := fanout.Subscribe()
	cancel()
}

// pageRetry answers a literal that runs the ask it is given through askPage. The literal is a
// value, run through the field NewPager stores it in, so its parameter is read at the call that
// runs it (Pager.Page's), though a walk can meet the literal with pageRetry before that call.
func pageRetry() func(ask func()) {
	return func(ask func()) { askPage(ask) }
}

func askPage(ask func()) { ask() }

// runEach runs, from a literal, each function its variadic parameter holds.
func runEach(fns ...func()) {
	run := func() {
		for _, fn := range fns {
			fn()
		}
	}
	run()
}

// retryEach runs write, which its call by name passes before more arguments than the method
// declares parameters, its variadic one taking the rest.
func (s *server) retryEach(write func(), message string, attrs ...any) { write() }

// sendQueued runs what its parameter queue returns: the result of a call through a parameter,
// read through the functions each call of sendQueued passes (queueNothing).
func sendQueued(queue func() func() error) error {
	apply := queue()
	return apply()
}

func queueNothing() func() error { return func() error { return nil } }

// parkedQueue keeps a Queue past the run that made it, which Census.RequestScoped's claim for
// plantinert.Queue forbids, so the census reports it.
var parkedQueue *plantinert.Queue

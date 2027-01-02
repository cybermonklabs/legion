// Package goingagent plans the command bar's runs in the agent process. It holds no Dispatch data
// and no secret of Dispatch: every read and every write of Dispatch runs in the server, as the
// person, over the server's socket. The agent calls the writing model and keeps the loop.
package goingagent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"runtime/metrics"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const (
	// RunSlots is the number of runs one server's agent works on at once.
	RunSlots = 4

	claimPause  = time.Second
	endTime     = stuckGrace - time.Second
	retryPause  = 500 * time.Millisecond
	tries       = 3
	stuckGrace  = 10 * time.Second
	stuckLimit  = 3
	claimMemory = 70

	onlyReply    = "I can only make changes for now. Say what to change."
	refusedReply = "I could not turn that into a change. Say it in other words, with the issue's key."
)

// Wire is the server, as the agent reaches it.
type Wire interface {
	Hello(ctx context.Context, request agentwire.HelloRequest) (agentwire.HelloAnswer, error)
	Claim(ctx context.Context, request agentwire.ClaimRequest) (agentwire.ClaimAnswer, error)
	Renew(ctx context.Context, request agentwire.RenewRequest) (agentwire.RenewAnswer, error)
	Step(ctx context.Context, request agentwire.StepRequest) (agentwire.StepAnswer, error)
	Frames(ctx context.Context, request agentwire.FramesRequest) (agentwire.FramesAnswer, error)
	Call(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error)
	End(ctx context.Context, request agentwire.EndRequest) error
}

// Writer writes the words of a plan that the person did not give, within the bound of the run's
// level, and says what the call spent: its tokens and the time it waited for the model pacer.
type Writer interface {
	Write(ctx context.Context, bound changeplan.Bound, system, input string) (changeplan.Written, error)
}

// Proser writes the words of an answer within the bound of the run's level, calls onText with
// each piece as the model writes it, and says how many tokens that took.
type Proser interface {
	Prose(ctx context.Context, bound going.Bound, system, input string, onText func(string) error) (going.Prosed, error)
}

// Agent works on the runs one server hands it.
type Agent struct {
	Wire        Wire
	Writer      Writer
	Proser      Proser
	Catalogue   *goingapi.Catalogue
	Log         *slog.Logger
	Clock       clock.Clock
	Instance    string
	Slots       int
	MemoryLimit uint64

	mu      sync.Mutex
	held    map[attempt]*held
	giving  []agentwire.Lease
	stuck   int
	stopped bool
	wake    context.CancelFunc
}

type attempt struct {
	run, token string
}

type held struct {
	cancel  context.CancelCauseFunc
	by      time.Time
	calling time.Time
}

func (a *Agent) log() *slog.Logger {
	if a.Log != nil {
		return a.Log
	}
	return slog.Default()
}

func (a *Agent) clock() clock.Clock {
	if a.Clock != nil {
		return a.Clock
	}
	return clock.Real()
}

func (a *Agent) now() time.Time {
	return a.clock().Now()
}

func (a *Agent) slots() int {
	if a.Slots > 0 {
		return a.Slots
	}
	return RunSlots
}

// Run says hello, keeps one renewal waiting, and works on the runs the server gives it until ctx
// ends or the agent gives up on its own goroutines: runs the server stopped that still work
// stuckGrace after their context ended, and runs whose model call has not returned stuckGrace
// after its deadline, whose leases it gives up. An agent that gave up returns at once, without
// waiting for the goroutines that ignored their context; Stuck then says so. A claim the server
// answered with no run starts the next no sooner than claimPause after it was asked, and a failed
// claim waits claimPause after its answer. Each run the agent holds wakes the waiting renewal, so
// that the next renewal names the run and the server can tell the agent at once that it stopped.
func (a *Agent) Run(ctx context.Context) error {
	if a.Instance == "" {
		a.Instance = uuid.NewString()
	}
	a.mu.Lock()
	a.held = make(map[attempt]*held)
	a.mu.Unlock()
	if _, err := a.Wire.Hello(ctx, agentwire.HelloRequest{Instance: a.Instance}); err != nil {
		return err
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var renewing duty.Work
	renewing.Go(func() { a.renewals(ctx, stop) })
	defer renewing.Wait()
	var working duty.Work
	gate := make(chan struct{}, a.slots())
	for ctx.Err() == nil {
		select {
		case gate <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
		if a.pressed() {
			<-gate
			if a.clock().Sleep(ctx, claimPause) != nil {
				break
			}
			continue
		}
		asked := a.now()
		claim, err := a.claim(ctx)
		if err != nil || claim.Run == nil {
			<-gate
			pause := claimPause
			if err != nil && ctx.Err() == nil {
				a.log().Warn("dispatch: claim a command-bar run", apirefusal.LogFields(err)...)
			} else {
				pause -= a.now().Sub(asked)
			}
			if a.clock().Sleep(ctx, pause) != nil {
				break
			}
			continue
		}
		run := *claim.Run
		working.Go(func() {
			defer func() { <-gate }()
			defer a.survive("work on a command-bar run", run.ID, func() {})
			a.Work(ctx, run)
		})
	}
	if !a.Stuck() {
		working.Wait()
	}
	return nil
}

func (a *Agent) claim(ctx context.Context) (claim agentwire.ClaimAnswer, err error) {
	defer a.survive("claim a command-bar run", "", func() {
		err = &agentwire.Error{Code: apicode.AgentCallPanicked.FrameName(), Message: "the claim of a command-bar run panicked"}
	})
	return a.Wire.Claim(ctx, agentwire.ClaimRequest{Instance: a.Instance})
}

func (a *Agent) survive(doing, run string, then func()) {
	if recovered := recover(); recovered != nil {
		a.log().Error("dispatch: "+doing+" panicked", "run", run, "panic_type", fmt.Sprintf("%T", recovered), "stack", string(debug.Stack()))
		then()
	}
}

func (a *Agent) renewals(ctx context.Context, stop context.CancelFunc) {
	defer a.survive("renew the command-bar leases", "", stop)
	for ctx.Err() == nil {
		call, woken := a.renewal(ctx)
		leases, given := a.renewable()
		if a.Stuck() {
			woken()
			a.giveUp(ctx, given)
			stop()
			return
		}
		answer, err := a.Wire.Renew(call, agentwire.RenewRequest{Instance: a.Instance, Leases: leases, Given: given, Health: a.health()})
		woke := call.Err() != nil && ctx.Err() == nil
		woken()
		if err != nil {
			a.giveLater(given)
			if ctx.Err() != nil || !woke && a.clock().Sleep(ctx, claimPause) != nil {
				return
			}
			continue
		}
		for _, run := range answer.Stopped {
			a.give(run, nil)
		}
		for _, run := range answer.Lost {
			a.give(run, nil)
		}
		for _, refused := range answer.Refused {
			a.give(refused.Run, refusedError(refused))
		}
		if !woke && len(leases) == 0 && len(given) == 0 && len(answer.Stopped) == 0 && len(answer.Lost) == 0 && len(answer.Refused) == 0 {
			if a.clock().Sleep(ctx, retryPause) != nil {
				return
			}
		}
	}
}

func (a *Agent) renewal(ctx context.Context) (context.Context, context.CancelFunc) {
	call, woken := context.WithCancel(ctx)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.wake = woken
	return call, woken
}

func (a *Agent) giveUp(ctx context.Context, given []agentwire.Lease) {
	if len(given) == 0 {
		return
	}
	giving, done := context.WithTimeout(context.WithoutCancel(ctx), endTime)
	defer done()
	if _, err := a.Wire.Renew(giving, agentwire.RenewRequest{Instance: a.Instance, Given: given, Health: a.health()}); err != nil {
		a.log().Error("dispatch: give up the leases of stuck command-bar runs", apirefusal.LogFields(err)...)
	}
}

func (a *Agent) giveLater(given []agentwire.Lease) {
	if len(given) == 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.giving = append(a.giving, given...)
}

func refusedError(refused agentwire.RefusedRun) *agentwire.Error {
	if refused.Error != nil {
		return refused.Error
	}
	return &agentwire.Error{Code: apicode.AgentGrantEnded.FrameName(), Message: "the server no longer serves this run"}
}

func (a *Agent) renewable() (leases, given []agentwire.Lease) {
	a.mu.Lock()
	now := a.now()
	var cancels []context.CancelCauseFunc
	for at, lease := range a.held {
		switch {
		case lease.by.IsZero() && !lease.calling.IsZero() && now.After(lease.calling.Add(stuckGrace)):
			a.stuck++
			delete(a.held, at)
			a.giving = append(a.giving, agentwire.Lease{Run: at.run, LeaseToken: at.token})
			cancels = append(cancels, lease.cancel)
			a.log().Error("dispatch: a command-bar run's model call passed its deadline and did not return, so the agent gives up its lease",
				"run", at.run, "deadline", lease.calling, "stuck", a.stuck)
		case lease.by.IsZero():
			leases = append(leases, agentwire.Lease{Run: at.run, LeaseToken: at.token})
		case now.After(lease.by):
			a.stuck++
			delete(a.held, at)
			a.log().Error("dispatch: a command-bar run ignored its context", "run", at.run, "stuck", a.stuck)
		}
	}
	if a.stuck >= stuckLimit && !a.stopped {
		a.stopped = true
		a.log().Error("dispatch: the agent gives up its goroutines and exits", "stuck", a.stuck)
	}
	given, a.giving = a.giving, nil
	a.mu.Unlock()
	for _, cancel := range cancels {
		cancel(nil)
	}
	return leases, given
}

func (a *Agent) hold(run, token string, cancel context.CancelCauseFunc) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.held == nil {
		a.held = make(map[attempt]*held)
	}
	a.held[attempt{run: run, token: token}] = &held{cancel: cancel}
	if a.wake != nil {
		a.wake()
	}
}

func (a *Agent) give(run string, cause error) {
	a.mu.Lock()
	var given []context.CancelCauseFunc
	for at, lease := range a.held {
		if at.run == run && lease.by.IsZero() {
			lease.by = a.now().Add(stuckGrace)
			given = append(given, lease.cancel)
		}
	}
	a.mu.Unlock()
	for _, cancel := range given {
		cancel(cause)
	}
}

func (a *Agent) forget(run, token string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.held, attempt{run: run, token: token})
}

func (a *Agent) calling(run, token string, deadline time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if lease := a.held[attempt{run: run, token: token}]; lease != nil {
		lease.calling = a.now().Add(deadline)
	}
}

func (a *Agent) called(run, token string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if lease := a.held[attempt{run: run, token: token}]; lease != nil {
		lease.calling = time.Time{}
	}
}

func (a *Agent) health() agentwire.Health {
	a.mu.Lock()
	working, stuck := len(a.held), a.stuck
	a.mu.Unlock()
	health := agentwire.RuntimeHealth()
	health.MemoryLimitBytes, health.Working, health.StuckGoroutines = a.limit(), working, stuck
	return health
}

// Stuck says that the agent gave up on goroutines that ignored their context, so the process is to
// exit and the server is to start it again.
func (a *Agent) Stuck() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.stopped
}

func (a *Agent) pressed() bool {
	limit := a.limit()
	if limit == 0 {
		return false
	}
	return heldMemory()*100 >= limit*claimMemory
}

func heldMemory() uint64 {
	samples := []metrics.Sample{{Name: totalMemory}, {Name: releasedMemory}}
	metrics.Read(samples)
	if samples[0].Value.Kind() != metrics.KindUint64 || samples[1].Value.Kind() != metrics.KindUint64 {
		return 0
	}
	total, released := samples[0].Value.Uint64(), samples[1].Value.Uint64()
	if released > total {
		return 0
	}
	return total - released
}

func (a *Agent) limit() uint64 {
	if a.MemoryLimit != 0 {
		return a.MemoryLimit
	}
	if under := read(memoryLimit); under != 0 && under < 1<<62 {
		return under
	}
	return 0
}

const (
	totalMemory    = "/memory/classes/total:bytes"
	releasedMemory = "/memory/classes/heap/released:bytes"
	memoryLimit    = "/gc/gomemlimit:bytes"
)

func read(name string) uint64 {
	sample := []metrics.Sample{{Name: name}}
	metrics.Read(sample)
	if sample[0].Value.Kind() != metrics.KindUint64 {
		return 0
	}
	return sample[0].Value.Uint64()
}

func refusalOf(err error) *agentwire.Error {
	if err == nil {
		return nil
	}
	var refusal *agentwire.Error
	if errors.As(err, &refusal) {
		return refusal
	}
	return &agentwire.Error{Code: apicode.AgentCallFailed.FrameName(), Message: "the server did not answer"}
}

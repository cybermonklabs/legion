package goingagent

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
)

var (
	errWaits         = errors.New("the plan waits for its person again")
	errRowsUnwritten = errors.New("the approved changes are not all written")
)

// Work is one turn of one run. NewWork builds it for a run the server handed over.
type Work struct {
	a         *Agent
	run       agentwire.ClaimedRun
	step      int
	tokens    int
	agentPage int
}

// NewWork builds the work of one claimed run, with the steps it already saved counted.
func NewWork(a *Agent, run agentwire.ClaimedRun) *Work {
	w := &Work{a: a, run: run, agentPage: a.AgentPage}
	for _, saved := range run.History {
		w.step = max(w.step, saved.Step)
	}
	return w
}

// Work works one turn of a run the server handed over, and ends the turn with what it reached.
func (a *Agent) Work(process context.Context, run agentwire.ClaimedRun) {
	started := a.now()
	ctx, cancel := context.WithTimeout(process, a.runTime())
	defer cancel()
	a.hold(run.ID, run.LeaseToken, cancel, started.Add(a.runTime()+stuckGrace))
	defer a.forget(run.ID)
	w := NewWork(a, run)
	state, err := w.do(ctx)
	if process.Err() != nil || errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, errWaits) {
		return
	}
	if errors.Is(err, errRowsUnwritten) {
		a.log().Warn("dispatch: approved command-bar changes wait to be written", "run", run.ID, "error", err)
		a.finish(ctx, agentwire.EndRequest{Run: run.ID, LeaseToken: run.LeaseToken, State: agentwire.StateUnfinished})
		return
	}
	end := agentwire.EndRequest{Run: run.ID, LeaseToken: run.LeaseToken, State: state,
		Used: agentwire.Budget{WorkingMS: a.now().Sub(started).Milliseconds(), Tokens: w.tokens}}
	if err != nil {
		end.State, end.Reason = ending(err)
		a.log().Warn("dispatch: a command-bar change did not finish", "run", run.ID, "state", end.State, "error", err)
	}
	a.finish(ctx, end)
}

func (a *Agent) work(ctx context.Context, run agentwire.ClaimedRun) { a.Work(ctx, run) }

func (a *Agent) finish(ctx context.Context, end agentwire.EndRequest) {
	ending, done := context.WithTimeout(context.WithoutCancel(ctx), endTime)
	defer done()
	if err := a.Wire.End(ending, end); err != nil {
		if refusal := refusalOf(err); refusal.Code != agentwire.CodeStaleLease {
			a.log().Error("dispatch: end a command-bar run", "run", end.Run, "error", refusal)
		}
	}
}

func (w *Work) request(kind string) agentwire.CallRequest {
	return agentwire.CallRequest{Run: w.run.ID, LeaseToken: w.run.LeaseToken, Step: w.step + 1, Call: 1, Kind: kind}
}

func (w *Work) call(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, *agentwire.Error) {
	answer, err := w.a.Wire.Call(ctx, request)
	return answer, refusalOf(err)
}

func (w *Work) retried(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, *agentwire.Error) {
	for try := 1; ; try++ {
		answer, refusal := w.call(ctx, request)
		if refusal == nil || refusal.Code != agentwire.CodeCallFailed || try == tries || pauseFor(ctx, retryPause) != nil {
			return answer, refusal
		}
	}
}

func (w *Work) do(ctx context.Context) (state string, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			w.a.log().Error("dispatch: planning a change panicked", "run", w.run.ID, "stack", string(debug.Stack()))
			err = &agentwire.Error{Code: agentwire.CodeCallPanicked, Message: fmt.Sprint(recovered)}
		}
	}()
	if len(w.run.Rows) != 0 {
		return w.carryOut(ctx)
	}
	switch w.run.Plan {
	case agentwire.PlanWaiting:
		return agentwire.StateWaiting, nil
	case agentwire.PlanMade:
		return agentwire.StateDone, nil
	}
	if w.run.Replied {
		return agentwire.StateDone, nil
	}
	if w.run.Line == agentwire.LineAsk || w.run.Line == agentwire.LineFile {
		return agentwire.StateDone, w.Reply(ctx, onlyReply)
	}
	return w.propose(ctx)
}

func (w *Work) carryOut(ctx context.Context) (string, error) {
	first := w.step + 1
	for _, row := range w.run.Rows {
		request := w.request(agentwire.KindRoute)
		request.Step, request.Row, request.Tool, request.Arguments = first+row.Row, &row.PlanRow, row.Tool, row.Arguments
		refusal := w.write(ctx, request)
		switch {
		case refusal == nil || refusal.Code == agentwire.CodeRowSkipped:
		case refusal.Code == agentwire.CodeRowWaits:
			return "", errWaits
		case passing(refusal):
			return "", fmt.Errorf("%w: change %d: %w", errRowsUnwritten, row.Row+1, refusal)
		default:
			return "", refusal
		}
	}
	return agentwire.StateDone, nil
}

func (w *Work) write(ctx context.Context, request agentwire.CallRequest) *agentwire.Error {
	started := w.a.now()
	for pause := retryPause; ; pause = min(2*pause, longestPause) {
		_, refusal := w.call(ctx, request)
		switch {
		case refusal == nil || !passing(refusal) || request.Last:
			return refusal
		case w.a.now().Sub(started) < w.a.rowTime():
			if pauseFor(ctx, pause) != nil {
				return refusal
			}
		default:
			request.Last = true
		}
	}
}

func passing(refusal *agentwire.Error) bool {
	return refusal.Code == agentwire.CodeCallFailed || refusal.Code == agentwire.CodeSignInUnavailable
}

func (w *Work) propose(ctx context.Context) (string, error) {
	asked := changeplan.Request{Words: w.run.Words, Person: w.run.Person, Now: w.a.now(), Restricted: w.run.Restricted}
	if w.run.Page != nil {
		asked.Issue, asked.Project = w.run.Page.Issue, w.run.Page.Project
	}
	for _, turn := range w.run.Earlier {
		asked.Earlier = append(asked.Earlier, changeplan.Turn{Words: turn.Words, Reply: turn.Reply, Done: turn.Done, Dropped: turn.Dropped})
	}
	outcome, err := changeplan.Plan(ctx, w, asked)
	if err != nil {
		return "", err
	}
	if outcome.Proposal == nil {
		return agentwire.StateDone, w.Reply(ctx, outcome.Question)
	}
	request := w.request(agentwire.KindPlan)
	request.Proposal = outcome.Proposal
	_, refusal := w.retried(ctx, request)
	switch {
	case refusal == nil:
		return agentwire.StateWaiting, nil
	case refusal.Code == agentwire.CodeCallRefused:
		w.a.log().Warn("dispatch: a planned change was refused", "run", w.run.ID, "error", refusal)
		return agentwire.StateDone, w.Reply(ctx, refusedReply)
	default:
		return "", refusal
	}
}

// Reply shows the person the words the bar answers with, and saves them as a step.
func (w *Work) Reply(ctx context.Context, words string) error {
	return w.show(ctx, "Replied", replyFrame, map[string]string{"text": words})
}

const replyFrame = "reply"

func ending(err error) (state, reason string) {
	var refusal *agentwire.Error
	var fault changeplan.ModelFault
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return agentwire.StateFailed, "MODEL_CALL_TIME: the change was not planned in time"
	case errors.As(err, &fault):
		return agentwire.StateFailed, faultCode(fault.Fault) + ": " + string(fault.Fault)
	case !errors.As(err, &refusal):
		return agentwire.StateFailed, agentwire.CodeCallFailed
	case refusal.Code == agentwire.CodeGrantEnded && refusal.Reason != "":
		return agentwire.StateStopped, refusal.Reason
	case refusal.Code == agentwire.CodeCallBudget, refusal.Code == agentwire.CodeTimeBudget:
		return agentwire.StateStopped, refusal.Code
	case refusal.Code == agentwire.CodeCallPanicked:
		return agentwire.StateFailed, "AGENT_KILLED: planning the change panicked"
	}
	return agentwire.StateFailed, refusal.Code
}

func faultCode(fault agentloop.Fault) string {
	switch fault {
	case agentloop.FaultTime:
		return "MODEL_CALL_TIME"
	case agentloop.FaultRefusal:
		return "MODEL_REFUSED"
	case agentloop.FaultContentFilter:
		return "MODEL_CONTENT_FILTER"
	}
	return "MODEL_FAILED"
}

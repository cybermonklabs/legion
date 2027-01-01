package goingagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

var (
	errWaits         = errors.New("the plan waits for its person again")
	errRowsUnwritten = errors.New("the approved changes are not all written")
)

type rowUnwritten struct {
	change  int
	refusal *agentwire.Error
}

func (e rowUnwritten) Error() string {
	return fmt.Sprintf("%v: change %d: %v", errRowsUnwritten, e.change, e.refusal)
}

func (e rowUnwritten) Unwrap() []error { return []error{errRowsUnwritten, e.refusal} }

// RefusalLogFields names the approved change that waits.
func (e rowUnwritten) RefusalLogFields() []any { return []any{"change", e.change} }

const (
	codeModelCallTime      = "MODEL_CALL_TIME"
	codeModelRefused       = "MODEL_REFUSED"
	codeModelContentFilter = "MODEL_CONTENT_FILTER"
	codeModelFailed        = "MODEL_FAILED"
	codeAgentKilled        = "AGENT_KILLED"
	codeOutputTokens       = "OUTPUT_TOKEN_BUDGET"

	replyFrame = "reply"
	savedNote  = "Noted what was read"
)

// EndCodes are the reasons an agent ends a run with. The server writes the words of each, and
// refuses an end that names any other reason.
var EndCodes = []string{
	codeModelCallTime, codeModelRefused, codeModelContentFilter, codeModelFailed, codeAgentKilled,
	apicode.AgentCallFailed.FrameName(), apicode.AgentCallRefused.FrameName(),
	apicode.AgentCallBudget.FrameName(), codeOutputTokens,
	apicode.AgentGrantEnded.FrameName(), apicode.AgentWriteNotApproved.FrameName(), apicode.AgentTooLarge.FrameName(),
	"SESSION_ENDED", "SIGN_IN_EXPIRED", "TOKEN_REVOKED", "TOKEN_EXPIRED", "MEMBERSHIP_ENDED", "SOURCE_LOST",
}

// Work is one turn of one run. NewWork builds it for a run the server handed over. Its counters
// are what the turn spends; the planner's reads run in parallel, so each is atomic.
type Work struct {
	a       *Agent
	run     agentwire.ClaimedRun
	step    int
	open    int
	tokens  atomic.Int64
	model   atomic.Int64
	pace    atomic.Int64
	tool    atomic.Int64
	calls   atomic.Int64
	unsaved atomic.Bool

	mu      sync.Mutex
	offered map[string]string

	holding bool
	held    []heldRead
	looked  map[string]agentloop.Decision

	sightMu sync.Mutex
	seen    *memberSight
}

// NewWork builds the work of one claimed run, with the steps it already saved counted. Its sources
// wait to be saved until its first model step.
func NewWork(a *Agent, run agentwire.ClaimedRun) *Work {
	w := &Work{a: a, run: run}
	w.calls.Store(int64(run.BudgetUsed.Calls))
	w.unsaved.Store(true)
	for _, saved := range run.History {
		w.step = max(w.step, saved.Step)
	}
	return w
}

// Work works one turn of a run the server handed over, and ends the turn with what it reached. A
// run the server refused at a renewal ends with that refusal.
func (a *Agent) Work(process context.Context, run agentwire.ClaimedRun) {
	started := a.now()
	ctx, stop := context.WithCancelCause(process)
	defer stop(nil)
	a.hold(run.ID, run.LeaseToken, stop)
	defer a.forget(run.ID, run.LeaseToken)
	w := NewWork(a, run)
	state, err := w.do(ctx)
	var refused *agentwire.Error
	lost := errors.As(context.Cause(ctx), &refused)
	if process.Err() != nil || !lost && errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, errWaits) {
		return
	}
	if lost && err != nil {
		err = refused
	}
	end := agentwire.EndRequest{Run: run.ID, LeaseToken: run.LeaseToken, State: state, Used: w.used(started)}
	switch {
	case errors.Is(err, errRowsUnwritten):
		a.log().Warn("dispatch: approved command-bar changes wait to be written", append([]any{"run", run.ID}, apirefusal.LogFields(err)...)...)
		end.State = agentwire.StateUnfinished
	case err != nil:
		end.State, end.Reason = ending(err)
		a.log().Warn("dispatch: a command-bar change did not finish",
			append([]any{"run", run.ID, "state", end.State, "reason", end.Reason}, apirefusal.LogFields(err)...)...)
	}
	a.finish(ctx, end)
}

func (w *Work) used(started time.Time) agentwire.Budget {
	return agentwire.Budget{
		WorkingMS: w.a.now().Sub(started).Milliseconds(),
		Tokens:    int(w.tokens.Load()),
		ModelMS:   time.Duration(w.model.Load()).Milliseconds(),
		PaceMS:    time.Duration(w.pace.Load()).Milliseconds(),
		ToolMS:    time.Duration(w.tool.Load()).Milliseconds(),
	}
}

func (w *Work) took(counter *atomic.Int64, started time.Time) {
	counter.Add(int64(w.a.now().Sub(started)))
}

func (a *Agent) finish(ctx context.Context, end agentwire.EndRequest) {
	ending, done := context.WithTimeout(context.WithoutCancel(ctx), endTime)
	defer done()
	if err := a.Wire.End(ending, end); err != nil {
		if refusal := refusalOf(err); refusal.Code != apicode.AgentStaleLease.FrameName() {
			a.log().Error("dispatch: end a command-bar run", append([]any{"run", end.Run}, apirefusal.LogFields(refusal)...)...)
		}
	}
}

func (w *Work) request(kind string) agentwire.CallRequest {
	return agentwire.CallRequest{Run: w.run.ID, LeaseToken: w.run.LeaseToken, Step: w.step + 1, Call: 1, Kind: kind}
}

func (w *Work) call(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, *agentwire.Error) {
	switch fits, err := agentwire.RequestFits(agentwire.CallCall, request); {
	case err != nil:
		return agentwire.CallAnswer{}, refusalOf(err)
	case !fits:
		return agentwire.CallAnswer{}, &agentwire.Error{Code: apicode.AgentTooLarge.FrameName(),
			Message: fmt.Sprintf("the %s request would pass the %d bytes a call may send", request.Kind, agentwire.RequestLimit(agentwire.CallCall))}
	}
	answer, err := w.a.Wire.Call(ctx, request)
	return answer, refusalOf(err)
}

func (w *Work) retried(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, *agentwire.Error) {
	for try := 1; ; try++ {
		answer, refusal := w.call(ctx, request)
		if refusal == nil || refusal.Code != apicode.AgentCallFailed.FrameName() || try == tries || w.a.clock().Sleep(ctx, retryPause) != nil {
			return answer, refusal
		}
	}
}

func (w *Work) do(ctx context.Context) (state string, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			w.a.log().Error("dispatch: planning a change panicked", "run", w.run.ID, "stack", string(debug.Stack()))
			err = &agentwire.Error{Code: apicode.AgentCallPanicked.FrameName(), Message: "planning the change panicked"}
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
	if w.run.Carry != nil {
		return w.keep(ctx, changeplan.Outcome{Proposal: w.run.Carry})
	}
	if w.run.Kind == agentwire.RunNewIssue {
		return w.file(ctx)
	}
	switch {
	case w.run.Line == agentwire.LineAsk, w.run.Line == "" && w.run.Kind == "":
		return w.answerSettled(ctx)
	case w.run.Line == agentwire.LineFile:
		return agentwire.StateDone, w.Reply(ctx, onlyReply)
	}
	asks := false
	if w.run.Line == agentwire.LineDo {
		if asks, err = w.asksToo(ctx); err != nil {
			return "", err
		}
	}
	return w.planThenAnswer(ctx, asks)
}

func (w *Work) carryOut(ctx context.Context) (string, error) {
	var ends time.Time
	if w.run.LastClaim {
		ends = w.a.now().Add(w.a.lastClaimTime())
	}
	first := w.step + 1
	for i, row := range w.run.Rows {
		request := w.request(agentwire.KindRoute)
		request.Step, request.Row, request.Tool, request.Arguments = first+row.Row, &row.PlanRow, row.Tool, row.Arguments
		refusal := w.write(ctx, request, ends, len(w.run.Rows)-i)
		w.step = max(w.step, request.Step)
		switch {
		case refusal == nil || refusal.Code == apicode.AgentRowSkipped.FrameName():
		case refusal.Code == apicode.AgentRowWaits.FrameName():
			return "", errWaits
		case passing(refusal):
			return "", rowUnwritten{change: row.Row + 1, refusal: refusal}
		default:
			return "", refusal
		}
	}
	if w.run.RowsWait {
		return agentwire.StateWaiting, nil
	}
	return agentwire.StateDone, nil
}

func (w *Work) write(ctx context.Context, request agentwire.CallRequest, ends time.Time, left int) *agentwire.Error {
	started := w.a.now()
	defer w.took(&w.tool, started)
	if !ends.IsZero() && !w.a.now().Before(ends) {
		request.Last, request.Untried = true, true
		keeping, stop := context.WithTimeout(ctx, storeTime)
		defer stop()
		_, refusal := w.call(keeping, request)
		return refusal
	}
	tries, final := ctx, ctx
	if !ends.IsZero() {
		share := ends.Sub(w.a.now()) / time.Duration(left)
		var stopTries, stopFinal context.CancelFunc
		tries, stopTries = w.a.clock().WithTimeout(ctx, share/2)
		defer stopTries()
		final, stopFinal = w.a.clock().WithTimeout(ctx, share)
		defer stopFinal()
	}
	backoff := retry.Backoff{Base: retryPause, Cap: longestPause}
	for attempt := 1; ; attempt++ {
		calling := tries
		if request.Last {
			calling = final
		}
		request.WithinMS = 0
		if end, bounded := calling.Deadline(); bounded {
			request.WithinMS = max(end.Sub(w.a.now()).Milliseconds(), 1)
		}
		if request.Last && request.WithinMS > 0 {
			var stop context.CancelFunc
			calling, stop = context.WithTimeout(ctx, time.Duration(request.WithinMS)*time.Millisecond+storeTime)
			defer stop()
		}
		_, refusal := w.call(calling, request)
		if refusal == nil || !passing(refusal) || request.Last {
			return refusal
		}
		if refusal.Reason != "" {
			named := *refusal
			request.Named = &named
		}
		switch {
		case w.a.now().Sub(started) < w.a.rowTime() && w.a.clock().Sleep(tries, backoff.Ceiling(attempt)) == nil:
		case !w.run.LastClaim || errors.Is(ctx.Err(), context.Canceled):
			return refusal
		default:
			request.Last = true
		}
	}
}

func (w *Work) noteLost(ctx context.Context, outcome changeplan.Outcome, state string) string {
	if err := outcome.NoteLost(ctx, w); err != nil {
		w.a.log().Warn("dispatch: the part of a request that no plan row makes was not judged", append([]any{"run", w.run.ID}, apirefusal.LogFields(err)...)...)
	}
	return state
}

func passing(refusal *agentwire.Error) bool {
	return refusal.Code == apicode.AgentCallFailed.FrameName() || refusal.Code == apicode.AgentSignInUnavailable.FrameName()
}

func (w *Work) runRequest() changeplan.Request {
	request := changeplan.Request{Words: w.run.Words, Person: w.run.Person, Now: w.a.now()}
	if page := w.run.Page; page != nil {
		request.Page = going.Page{Path: page.Path, Project: page.Project, Issue: page.Issue, Block: page.Block, Session: page.Session}
		request.Selected = page.Issues
	}
	for _, turn := range w.run.Earlier {
		request.Earlier = append(request.Earlier, changeplan.Turn{Words: turn.Words, Reply: turn.Reply, Done: turn.Done, Dropped: turn.Dropped, Outside: turn.Outside,
			Question: turn.Question})
	}
	return request
}

func (w *Work) asked(ctx context.Context) (changeplan.Request, error) {
	asked := w.runRequest()
	if page := w.run.Page; page != nil {
		selection, err := w.selection(ctx, page)
		if err != nil {
			return changeplan.Request{}, err
		}
		if selection != "" {
			asked.Selection, asked.Blocks = selection, page.Blocks
		}
	}
	return asked, nil
}

func (w *Work) plan(ctx context.Context) (changeplan.Outcome, error) {
	asked, err := w.asked(ctx)
	if err != nil {
		return changeplan.Outcome{}, err
	}
	if len(w.run.Earlier) == 0 {
		asked.Line = w.run.LineAnswers
	}
	var catalogue goingapi.Catalogue
	if w.a.Catalogue != nil {
		catalogue = *w.a.Catalogue
	}
	return changeplan.PlanChosen(ctx, w, asked, catalogue)
}

func (w *Work) propose(ctx context.Context) (string, error) {
	outcome, err := w.plan(ctx)
	if err != nil {
		return "", err
	}
	return w.keep(ctx, outcome)
}

func (w *Work) file(ctx context.Context) (string, error) {
	if w.filesAsPlan(ctx) {
		return w.propose(ctx)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	asked, err := w.asked(ctx)
	if err != nil {
		return "", err
	}
	outcome, err := changeplan.File(ctx, w, asked)
	if err != nil {
		return "", err
	}
	if outcome.Proposal != nil {
		outcome.Proposal.Filed = true
	}
	return w.keep(ctx, outcome)
}

func (w *Work) filesAsPlan(ctx context.Context) bool {
	reading, err := w.lineReading(ctx)
	if err != nil {
		return false
	}
	first, decided := question.FirstLine(reading)
	return decided && first == question.LineDo
}

func (w *Work) keep(ctx context.Context, outcome changeplan.Outcome) (string, error) {
	if outcome.Proposal == nil {
		return agentwire.StateDone, w.Reply(ctx, outcome.Question)
	}
	if err := w.saveSources(ctx); err != nil {
		return "", err
	}
	request := w.request(agentwire.KindPlan)
	request.Proposal = outcome.Proposal
	answer, refusal := w.retried(ctx, request)
	switch {
	case refusal == nil:
		var plan agentwire.PlanAnswer
		if err := json.Unmarshal(answer.Body, &plan); err != nil {
			return "", fmt.Errorf("the kept plan: %w", err)
		}
		w.step = request.Step
		if len(plan.Run) == 0 {
			return w.noteLost(ctx, outcome, agentwire.StateWaiting), nil
		}
		w.run.Rows, w.run.RowsWait = plan.Run, plan.RowsWait
		state, err := w.carryOut(ctx)
		if err != nil {
			return state, err
		}
		return w.noteLost(ctx, outcome, state), nil
	case refusal.Code == apicode.AgentCallRefused.FrameName():
		w.a.log().Warn("dispatch: a planned change was refused", append([]any{"run", w.run.ID}, apirefusal.LogFields(refusal)...)...)
		return agentwire.StateDone, w.Reply(ctx, refusedReply)
	default:
		return "", refusal
	}
}

// Reply shows the person the words the bar answers with, and saves them as a step.
func (w *Work) Reply(ctx context.Context, words string) error {
	return w.show(ctx, "Replied", replyFrame, map[string]string{"text": words})
}

// Starts shows the person the line of a read of the plan as it begins, in the present tense, as
// the reads of a question show theirs; the Note that follows ends the line.
func (w *Work) Starts(ctx context.Context, label string) error {
	step, err := questionWork{w}.starts(ctx, label)
	if err == nil {
		w.open = step
	}
	return err
}

// Note shows the person one line about what the run just did, in the past tense, and saves it as a
// step. It ends the line of the read that Starts began, where one is open.
func (w *Work) Note(ctx context.Context, label string) error {
	ended := question.EndedStep(label, 0, 0, question.Read{Status: http.StatusOK})
	if w.open != 0 {
		ended.Step, ended.Call, w.open = w.open, 1, 0
	}
	encoded, err := json.Marshal(ended)
	if err != nil {
		return err
	}
	return w.modelStep(ctx, label, agentwire.Frame{Name: question.FrameStep, Data: encoded})
}

func (w *Work) show(ctx context.Context, note, frame string, data map[string]string) error {
	encoded, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return w.modelStep(ctx, note, agentwire.Frame{Name: frame, Data: encoded})
}

func (w *Work) saveSources(ctx context.Context) error {
	if !w.unsaved.Load() {
		return nil
	}
	return w.modelStep(ctx, savedNote)
}

func (w *Work) modelStep(ctx context.Context, note string, frames ...agentwire.Frame) error {
	w.unsaved.Store(false)
	w.step++
	_, err := w.a.Wire.Step(ctx, agentwire.StepRequest{Run: w.run.ID, LeaseToken: w.run.LeaseToken, Step: w.step,
		Kind: agentwire.StepModel, Body: json.RawMessage(`{}`), Note: note, Frames: frames})
	if refusal := refusalOf(err); refusal != nil {
		w.unsaved.Store(true)
		return refusal
	}
	return nil
}

func ending(err error) (state, reason string) {
	var refusal *agentwire.Error
	var fault changeplan.ModelFault
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return agentwire.StateStopped, codeModelCallTime
	case errors.As(err, &fault) && fault.Fault == agentloop.FaultLength:
		return agentwire.StateStopped, codeOutputTokens
	case errors.As(err, &fault) && fault.Fault == agentloop.FaultTime:
		return agentwire.StateStopped, codeModelCallTime
	case errors.As(err, &fault):
		return agentwire.StateFailed, faultCode(fault.Fault)
	case !errors.As(err, &refusal):
		return agentwire.StateFailed, apicode.AgentCallFailed.FrameName()
	case refusal.Code == apicode.AgentGrantEnded.FrameName() && refusal.Reason != "" && endKnown(refusal.Reason):
		return agentwire.StateStopped, refusal.Reason
	case refusal.Code == apicode.AgentCallBudget.FrameName():
		return agentwire.StateStopped, refusal.Code
	case refusal.Code == apicode.AgentCallPanicked.FrameName():
		return agentwire.StateFailed, codeAgentKilled
	case refusal.Code != "" && endKnown(refusal.Code):
		return agentwire.StateFailed, refusal.Code
	}
	return agentwire.StateFailed, apicode.AgentCallFailed.FrameName()
}

func endKnown(code string) bool {
	return slices.Contains(EndCodes, code)
}

func faultCode(fault agentloop.Fault) string {
	switch fault {
	case agentloop.FaultTime:
		return codeModelCallTime
	case agentloop.FaultRefusal:
		return codeModelRefused
	case agentloop.FaultContentFilter:
		return codeModelContentFilter
	}
	return codeModelFailed
}

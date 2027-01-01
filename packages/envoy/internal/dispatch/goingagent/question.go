package goingagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

type questionWork struct{ *Work }

var _ question.Run = questionWork{}

// Question is the work as the answer of a question sees its run.
func (w *Work) Question() question.Run { return questionWork{w} }

// answerSettled answers a run that has no line, or the line ask. It first reads the line of its
// words with the first line's judgment: words that ask for a change go on to a plan, and to an
// answer after it when they also ask something. A run on the line ask whose line's questions are
// not all answered asks the rest in the answer's first decision, as that decision reads the words
// alone too; when they ask for a change, that answer ends before it shows anything, and the plan
// comes first.
func (w *Work) answerSettled(ctx context.Context) (string, error) {
	ask, missing := w.lineAsk()
	if w.run.Line != agentwire.LineAsk || len(missing) == 0 {
		reading, err := w.lineRead(ctx, ask, missing)
		if err != nil {
			return "", err
		}
		line, settled, err := w.settle(ctx, reading)
		if err != nil {
			return "", err
		}
		if line == agentwire.LineDo {
			return w.planThenAnswer(ctx, settled.Answers)
		}
		return w.answerWith(ctx, question.Request{})
	}
	asks := false
	_, err := w.answerWith(ctx, question.Request{Settle: &question.Settle{State: ask.State, Questions: missing,
		Read: func(ctx context.Context, found map[string]agentloop.Decision) (question.Settled, error) {
			w.holdLine(found, missing)
			w.looked = found
			line, settled, err := w.settle(ctx, ask.Read(w.run.LineAnswers))
			if line == agentwire.LineDo {
				asks = settled.Answers
				return question.Settled{}, err
			}
			return settled, err
		}}})
	if errors.Is(err, question.ErrUnasked) {
		return w.planThenAnswer(ctx, asks)
	}
	if err != nil {
		return "", err
	}
	return agentwire.StateDone, nil
}

// settle takes the line of the run's words from the reading of the command bar's first line
// judgment, records it on the run, and says what the answer does. A first line of do or file is
// do. A run with no line whose words the judgment could not read goes on as do, and a run asked as
// ask stays ask.
func (w *Work) settle(ctx context.Context, reading question.Reading) (string, question.Settled, error) {
	if err := ctx.Err(); err != nil {
		return "", question.Settled{}, err
	}
	first, decided := question.FirstLine(reading)
	line := agentwire.LineAsk
	if decided && (first == question.LineDo || first == question.LineFile) || !decided && w.run.Line == "" {
		line = agentwire.LineDo
	}
	if line != w.run.Line {
		request := w.request(agentwire.KindLine)
		request.Line = line
		if _, refusal := w.retried(ctx, request); refusal != nil {
			return "", question.Settled{}, refusal
		}
	}
	if line == agentwire.LineAsk {
		return line, question.Settled{Answers: true}, nil
	}
	return line, question.Settled{Answers: w.asksBeside(reading), ThenPlan: true}, nil
}

// asksBeside says whether words that ask for a change also ask something to answer. Words that
// correct a plan, or answer what the bar asked for it, ask for no text to read: what they say of
// a text is how the plan's own should read.
func (w *Work) asksBeside(reading question.Reading) bool {
	if reading.Asked == nil {
		return false
	}
	if last := len(w.run.Earlier) - 1; last >= 0 {
		if turn := w.run.Earlier[last]; !turn.Question && !turn.Done && !turn.Dropped {
			return reading.Asked.Question
		}
	}
	return reading.Asked.Asks
}

// lineRequest is the run's words on its page, as the command bar's line route reads them: with no
// earlier turn and no ticked issue, which that route is not given.
func (w *Work) lineRequest() changeplan.Request {
	request := w.runRequest()
	request.Earlier, request.Selected = nil, nil
	return request
}

// lineReading is the reading of the first line of the run's words on its page. It reads the
// answers the run holds, those the line route read for the same words on the same page or the
// run's own, and asks AskLine's decision once for any question they miss, holding its answers
// for the plan.
func (w *Work) lineReading(ctx context.Context) (question.Reading, error) {
	ask, missing := w.lineAsk()
	return w.lineRead(ctx, ask, missing)
}

func (w *Work) lineAsk() (changeplan.LineAsk, map[string]agentloop.Question) {
	ask := changeplan.AskLine(w.lineRequest())
	missing := map[string]agentloop.Question{}
	for id, asked := range ask.Questions {
		if _, held := w.run.LineAnswers[id]; !held {
			missing[id] = asked
		}
	}
	return ask, missing
}

func (w *Work) lineRead(ctx context.Context, ask changeplan.LineAsk, missing map[string]agentloop.Question) (question.Reading, error) {
	if len(missing) != 0 {
		state, err := json.Marshal(ask.State)
		if err != nil {
			return question.Reading{}, err
		}
		found, err := w.Decide(ctx, state, missing)
		if err != nil {
			return question.Reading{}, err
		}
		w.holdLine(found, missing)
	}
	return ask.Read(w.run.LineAnswers), nil
}

func (w *Work) holdLine(found map[string]agentloop.Decision, asked map[string]agentloop.Question) {
	if w.run.LineAnswers == nil {
		w.run.LineAnswers = map[string]agentloop.Decision{}
	}
	for id := range asked {
		if answer, held := found[id]; held {
			w.run.LineAnswers[id] = answer
		}
	}
}

// asksToo says whether the words of a run on the line do also ask something to answer, from its
// first line, and false when the run already answered it.
func (w *Work) asksToo(ctx context.Context) (bool, error) {
	if w.run.Answered || w.run.Shown {
		return !w.run.Answered, nil
	}
	reading, err := w.lineReading(ctx)
	if err != nil {
		return false, err
	}
	return w.asksBeside(reading), nil
}

// planThenAnswer plans the change the run's words ask for first, then answers what they also ask
// with the model calls the plan left, and then keeps the plan. The plan keeps its calls: the
// answer bounds itself by the calls left, an answer that finds none left is not given, and one
// that the run's bound of calls ends leaves the plan kept.
func (w *Work) planThenAnswer(ctx context.Context, asks bool) (string, error) {
	outcome, err := w.plan(ctx)
	if err != nil {
		return "", err
	}
	answered := w.run.Answered
	if !answered && (asks || w.run.Shown) && w.callsRemain() {
		beside := question.Request{ThenPlan: outcome.Proposal != nil || !outcome.NoChange, Plan: planWords(outcome.Proposal)}
		if outcome.Proposal == nil && !outcome.NoChange {
			beside.PlanAsks = outcome.Question
		}
		_, err := w.answerWith(ctx, beside)
		var refusal *agentwire.Error
		switch {
		case errors.As(err, &refusal) && refusal.Code == apicode.AgentCallBudget.FrameName():
			w.a.log().Warn("dispatch: the answer beside a plan ran out of model calls", "run", w.run.ID)
		case err != nil:
			return "", err
		default:
			answered = true
		}
	}
	if outcome.Proposal == nil && outcome.NoChange && answered {
		return agentwire.StateDone, nil
	}
	return w.keep(ctx, outcome)
}

func planWords(proposal *agentwire.PlanProposal) string {
	if proposal == nil {
		return ""
	}
	lines := []string{proposal.Summary}
	for _, change := range proposal.Changes {
		lines = append(lines, string(change.Arguments))
	}
	return strings.Join(lines, "\n")
}

func (w *Work) callsRemain() bool {
	left, bounded := questionWork{w}.CallsLeft()
	return !bounded || left > 0
}

func (w *Work) answerWith(ctx context.Context, request question.Request) (string, error) {
	asked := w.runRequest()
	request.Words, request.Now, request.Shown, request.Level, request.Looked = w.run.Words, asked.Now, w.run.Shown, w.run.Level, w.looked
	request.Issue, request.Project, request.Path = asked.Page.Issue, asked.Page.Project, asked.Page.Path
	for _, turn := range w.run.Earlier {
		request.Earlier = append(request.Earlier, question.Turn{Words: turn.Words, Answer: turn.Reply, Withheld: turn.Withheld})
	}
	if w.a.Catalogue != nil {
		request.Reads = changeplan.QuestionReads(*w.a.Catalogue, asked)
	}
	if _, err := question.Answer(ctx, questionWork{w}, request); err != nil {
		var fault going.ProseFault
		if errors.As(err, &fault) {
			return "", changeplan.ModelFault{Fault: fault.Fault, Detail: "the words of an answer"}
		}
		return "", err
	}
	return agentwire.StateDone, nil
}

func (w questionWork) Get(ctx context.Context, label, path string) (question.Read, error) {
	arguments, refused := readCall(path)
	if refused != nil {
		return w.notSent(path, refused), nil
	}
	read := heldRead{label: label, path: path, tool: agentwire.ToolDispatch, arguments: arguments, step: w.step + 1, call: len(w.held) + 1}
	if !w.holding {
		step, err := w.starts(ctx, label)
		if err != nil {
			return question.Read{}, err
		}
		read.step, read.call, read.shown = step, 1, true
	}
	answer, refusal := w.readAnswer(ctx, path)
	return w.answered(ctx, read, answer, refusal)
}

const readsAtOnce = 4

// GetEach reads the paths side by side, at most four at a time, and saves and shows each read as
// Get does, in the order of paths.
func (w questionWork) GetEach(ctx context.Context, labels, paths []string) ([]question.Read, error) {
	reads := make([]question.Read, len(paths))
	var sending []int
	var held []heldRead
	for at, path := range paths {
		arguments, refused := readCall(path)
		if refused != nil {
			reads[at] = w.notSent(path, refused)
			continue
		}
		sending = append(sending, at)
		held = append(held, heldRead{label: labels[at], path: path, tool: agentwire.ToolDispatch, arguments: arguments})
	}
	if w.holding || len(sending) < 2 {
		for _, at := range sending {
			read, err := w.Get(ctx, labels[at], paths[at])
			if err != nil {
				return nil, err
			}
			reads[at] = read
		}
		return reads, nil
	}
	if err := w.saveSources(ctx); err != nil {
		return nil, err
	}
	for n := range held {
		held[n].step, held[n].call, held[n].shown = w.step+1+n, 1, true
		if err := w.Show(ctx, question.FrameStep, question.StartedStep(held[n].label, held[n].step, 1)); err != nil {
			return nil, err
		}
	}
	answers := make([]agentwire.CallAnswer, len(held))
	refusals := make([]*agentwire.Error, len(held))
	slots := make(chan struct{}, readsAtOnce)
	var reading duty.Work
	for n, at := range sending {
		reading.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			answers[n], refusals[n] = w.readAnswer(ctx, paths[at])
		})
	}
	reading.Wait()
	for n, at := range sending {
		read, err := w.answered(ctx, held[n], answers[n], refusals[n])
		if err != nil {
			for _, left := range held[n+1:] {
				if _, shown := w.ended(ctx, left, nil); shown != nil {
					return nil, shown
				}
			}
			return nil, err
		}
		reads[at] = read
	}
	return reads, nil
}

func (w questionWork) notSent(path string, refused *agentwire.Error) question.Read {
	w.a.log().Warn("dispatch: a question's read was not sent", "run", w.run.ID, "path", withoutQuery(path), "refusal_code", refused.Code)
	return question.Read{Unread: readRefusals[apicode.AgentBadRequest.FrameName()]}
}

// withoutQuery is a read's path without its query and fragment, which can hold the person's words.
func withoutQuery(path string) string {
	if end := strings.IndexAny(path, "?#"); end >= 0 {
		return path[:end]
	}
	return path
}

func (w questionWork) answered(ctx context.Context, read heldRead, answer agentwire.CallAnswer, refusal *agentwire.Error) (question.Read, error) {
	switch {
	case ctx.Err() != nil:
		return question.Read{}, ctx.Err()
	case refusal != nil && readRefusals[refusal.Code] != "":
		if wrongCalls[refusal.Code] {
			w.a.log().Warn("dispatch: the server refused a question's read", "run", w.run.ID, "path", withoutQuery(read.path), "refusal_code", refusal.Code)
		}
		return w.unread(ctx, read, refusalAnswer(refusal), readRefusals[refusal.Code])
	case refusal != nil:
		return w.ended(ctx, read, refusal)
	case answer.Status == 0 || answer.Status >= http.StatusInternalServerError && answer.Status != http.StatusServiceUnavailable:
		return w.unread(ctx, read, answer, "Dispatch could not answer it now")
	}
	read.answer = answer
	switch keepable, err := w.keepable(read); {
	case err != nil:
		return question.Read{}, err
	case !keepable:
		tooLarge := &agentwire.Error{Code: apicode.AgentTooLarge.FrameName(),
			Message: fmt.Sprintf("its saved step would pass the %d bytes a step may take", agentwire.RequestLimit(agentwire.CallStep))}
		return w.unread(ctx, read, refusalAnswer(tooLarge), readRefusals[tooLarge.Code])
	}
	if w.holding {
		w.held = append(w.held, read)
		return question.Read{Status: answer.Status, Body: answer.Body, Cut: answer.Cut}, nil
	}
	return w.savedRead(ctx, read)
}

var readRefusals = map[string]string{
	apicode.AgentTooLarge.FrameName():    "its answer is too large to read",
	apicode.AgentCallFailed.FrameName():  "Dispatch could not answer it now",
	apicode.AgentCallRefused.FrameName(): "Dispatch refused it",
	apicode.AgentBadRequest.FrameName():  "Dispatch refused it",
	apicode.AgentUnknownTool.FrameName(): "Dispatch refused it",
}

var wrongCalls = map[string]bool{apicode.AgentBadRequest.FrameName(): true, apicode.AgentUnknownTool.FrameName(): true}

func refusalAnswer(refusal *agentwire.Error) agentwire.CallAnswer {
	body, _ := json.Marshal(map[string]string{"code": refusal.Code, "message": refusal.Message})
	return agentwire.CallAnswer{Body: body}
}

func (w questionWork) unread(ctx context.Context, read heldRead, answer agentwire.CallAnswer, why string) (question.Read, error) {
	read.answer, read.why = answer, why
	if w.holding {
		w.held = append(w.held, read)
		return question.Read{Status: answer.Status, Unread: why}, nil
	}
	saved, err := w.savedRead(ctx, read)
	if err != nil {
		return question.Read{}, err
	}
	return question.Read{Step: saved.Step, Status: answer.Status, Unread: why}, nil
}

type heldRead struct {
	label, path, tool, why string
	arguments              json.RawMessage
	answer                 agentwire.CallAnswer
	step, call             int
	shown                  bool
}

func (w questionWork) starts(ctx context.Context, label string) (int, error) {
	if err := w.saveSources(ctx); err != nil {
		return 0, err
	}
	step := w.step + 1
	return step, w.Show(ctx, question.FrameStep, question.StartedStep(label, step, 1))
}

func (w questionWork) ended(ctx context.Context, read heldRead, err error) (question.Read, error) {
	if read.shown && ctx.Err() == nil {
		frame := question.StepData{Label: read.label, Step: read.step, Call: read.call, State: question.StepDone}
		var unread question.OutsideUnread
		if errors.As(err, &unread) {
			frame = question.EndedStep(read.label, read.step, read.call, question.Read{Unread: unread.Reason})
		}
		if shown := w.Show(ctx, question.FrameStep, frame); shown != nil {
			return question.Read{}, shown
		}
	}
	return question.Read{}, err
}

func (w questionWork) Hold() { w.holding = true }

// CallsLeft is the run's bound of model calls less the calls it made: those counted when the run
// was claimed and each call sent since, or the count the server gave with a decision where that is
// more. A run that names no bound has none.
func (w questionWork) CallsLeft() (int, bool) {
	if w.run.CallLimit <= 0 {
		return 0, false
	}
	return max(w.run.CallLimit-int(w.calls.Load()), 0), true
}

func (w questionWork) Release(ctx context.Context, keep bool) error {
	held := w.held
	w.holding, w.held = false, nil
	if !keep {
		return nil
	}
	for _, read := range held {
		if _, err := w.savedRead(ctx, read); err != nil {
			return err
		}
	}
	return nil
}

var outsideUnread = map[string]bool{
	apicode.AgentRepositoryUnmapped.FrameName(): true,
	apicode.AgentGitHubUnavailable.FrameName():  true,
	apicode.AgentGitHubUnset.FrameName():        true,
	apicode.AgentAddressRefused.FrameName():     true,
	apicode.AgentWebFailed.FrameName():          true,
	apicode.AgentSearchUnavailable.FrameName():  true,
	apicode.AgentSearchFailed.FrameName():       true,
}

func (w questionWork) Outside(ctx context.Context, label string, read question.OutsideRead) (question.Read, error) {
	request := w.request(read.Kind)
	var arguments map[string]string
	switch read.Kind {
	case question.OutsideGitHub:
		request.Path, request.Query = read.Path, read.Query
		arguments = map[string]string{"path": read.Path, "query": read.Query}
	case question.OutsideWeb:
		request.URL = read.URL
		arguments = map[string]string{"url": read.URL}
	case question.OutsideWebSearch:
		request.Query = read.Query
		arguments = map[string]string{"query": read.Query}
	default:
		return question.Read{}, &agentwire.Error{Code: apicode.AgentBadRequest.FrameName(), Message: fmt.Sprintf("%q is no read outside Dispatch", read.Kind)}
	}
	saved, err := json.Marshal(arguments)
	if err != nil {
		return question.Read{}, err
	}
	step, err := w.starts(ctx, label)
	if err != nil {
		return question.Read{}, err
	}
	request.Step = step
	outside := heldRead{label: label, tool: read.Kind, arguments: saved, step: step, call: 1, shown: true}
	answer, refusal := w.retried(ctx, request)
	switch {
	case refusal != nil && outsideUnread[refusal.Code]:
		return w.ended(ctx, outside, question.OutsideUnread{Reason: refusal.Message,
			Unset: refusal.Code == apicode.AgentSearchUnavailable.FrameName() || refusal.Code == apicode.AgentGitHubUnset.FrameName()})
	case refusal != nil:
		return w.ended(ctx, outside, refusal)
	case ctx.Err() != nil:
		return question.Read{}, ctx.Err()
	case answer.Cut && len(answer.Body) == 0:
		return w.ended(ctx, outside, question.OutsideUnread{Reason: fmt.Sprintf("its answer was longer than the %d bytes the server reads", agentwire.CallBodyLimit)})
	}
	if answer.Unsaved {
		w.unsaved.Store(true)
	}
	outside.answer = answer
	switch keepable, err := w.keepable(outside); {
	case err != nil:
		return question.Read{}, err
	case !keepable:
		return w.ended(ctx, outside, question.OutsideUnread{Reason: fmt.Sprintf("its saved step would pass the %d bytes a step may take",
			agentwire.RequestLimit(agentwire.CallStep))})
	}
	return w.savedRead(ctx, outside)
}

func (w questionWork) savedRead(ctx context.Context, read heldRead) (question.Read, error) {
	if err := w.saveSources(ctx); err != nil {
		return question.Read{}, err
	}
	request, err := w.toolStep(read, w.step+1)
	if err != nil {
		return question.Read{}, err
	}
	w.step++
	_, err = w.a.Wire.Step(ctx, request)
	if refusal := refusalOf(err); refusal != nil {
		return question.Read{}, refusal
	}
	return question.Read{Step: w.step, Status: read.answer.Status, Body: read.answer.Body, Cut: read.answer.Cut}, nil
}

func (w questionWork) toolStep(read heldRead, step int) (agentwire.StepRequest, error) {
	body, err := agentwire.SavedResultBody(read.tool, read.arguments, step, 1, read.answer.Status, read.answer.Body, read.answer.Cut)
	if err != nil {
		return agentwire.StepRequest{}, err
	}
	frame, err := json.Marshal(question.EndedStep(read.label, read.step, read.call,
		question.Read{Status: read.answer.Status, Body: read.answer.Body, Unread: read.why}))
	if err != nil {
		return agentwire.StepRequest{}, err
	}
	return agentwire.StepRequest{Run: w.run.ID, LeaseToken: w.run.LeaseToken, Step: step, Kind: agentwire.StepTool, Body: body,
		Note: read.label, Frames: []agentwire.Frame{{Name: question.FrameStep, Data: frame}}}, nil
}

func (w questionWork) keepable(read heldRead) (bool, error) {
	request, err := w.toolStep(read, math.MaxInt)
	if err != nil {
		return false, err
	}
	return agentwire.RequestFits(agentwire.CallStep, request)
}

func (w questionWork) Write(ctx context.Context, system, input string, onText func(string) error) (string, error) {
	if proser := w.a.Proser; proser != nil {
		return w.checked(ctx, input, going.ProseTime, func(ctx context.Context, bound going.Bound, piece func()) (changeplan.Written, error) {
			pieces := onText
			if onText != nil {
				pieces = func(text string) error {
					piece()
					return onText(text)
				}
			}
			prosed, err := proser.Prose(ctx, bound, system, input, pieces)
			return changeplan.Written{Words: prosed.Words, Tokens: prosed.Tokens, Paced: prosed.Paced}, err
		})
	}
	return w.Work.Write(ctx, system, input)
}

func (w questionWork) Draw(ctx context.Context, block going.RunBlock) (going.BlockData, error) {
	spec, err := json.Marshal(block)
	if err != nil {
		return going.BlockData{}, err
	}
	request := w.request(agentwire.KindBlock)
	request.Block = spec
	answer, refusal := w.retried(ctx, request)
	if refusal != nil {
		if refusal.Code == apicode.AgentBlockRefused.FrameName() {
			return going.BlockData{}, question.BlockRefusal{Reason: refusal.Message}
		}
		return going.BlockData{}, refusal
	}
	var drawn going.BlockData
	if err := json.Unmarshal(answer.Body, &drawn); err != nil {
		return going.BlockData{}, err
	}
	return drawn, w.Show(ctx, question.FrameStep, question.StepData{Label: "Counted " + strings.ToLower(block.Title[:1]) + block.Title[1:]})
}

func (w questionWork) Show(ctx context.Context, frame string, data any) error {
	encoded, err := json.Marshal(data)
	if err != nil {
		return err
	}
	shown := agentwire.Frame{Name: frame, Data: encoded}
	if frame == question.FrameReply {
		return w.modelStep(ctx, "Replied", shown)
	}
	if err := w.saveSources(ctx); err != nil {
		return err
	}
	_, err = w.a.Wire.Frames(ctx, agentwire.FramesRequest{Run: w.run.ID, LeaseToken: w.run.LeaseToken, Frames: []agentwire.Frame{shown}})
	if refusal := refusalOf(err); refusal != nil {
		return refusal
	}
	return nil
}

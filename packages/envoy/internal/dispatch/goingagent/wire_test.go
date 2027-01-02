package goingagent

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

type event struct {
	call   *agentwire.CallRequest
	step   *agentwire.StepRequest
	frames *agentwire.FramesRequest
	end    *agentwire.EndRequest
}

func (e event) String() string {
	switch {
	case e.call != nil && readOf(*e.call) != "":
		return "read " + readOf(*e.call)
	case e.call != nil && e.call.Row != nil:
		return fmt.Sprintf("write row %d", e.call.Row.Row)
	case e.call != nil:
		return "call " + e.call.Kind
	case e.step != nil:
		return "step " + e.step.Kind + ": " + e.step.Note
	case e.frames != nil:
		names := make([]string, len(e.frames.Frames))
		for i, frame := range e.frames.Frames {
			names[i] = frame.Name
		}
		return "frames " + strings.Join(names, ",")
	case e.end != nil:
		return "end " + e.end.State + " " + e.end.Reason
	}
	return "nothing"
}

func readOf(request agentwire.CallRequest) string {
	if request.Tool != agentwire.ToolDispatch || request.Row != nil {
		return ""
	}
	call, err := goingapi.ParseCall(request.Arguments)
	if err != nil || call.Method != http.MethodGet {
		return ""
	}
	query := url.Values{}
	for key, sent := range call.Query {
		query[key] = sent
	}
	if len(query) == 0 {
		return call.Path
	}
	return call.Path + "?" + query.Encode()
}

type fakeWire struct {
	answer func(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error)
	claim  func(ctx context.Context) (agentwire.ClaimAnswer, error)
	renew  func(ctx context.Context, request agentwire.RenewRequest) (agentwire.RenewAnswer, error)
	ended  chan agentwire.EndRequest

	mu     sync.Mutex
	events []event
}

func (f *fakeWire) record(e event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, e)
}

func (f *fakeWire) seen() []event {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.events)
}

func (f *fakeWire) said() []string {
	var said []string
	for _, e := range f.seen() {
		said = append(said, e.String())
	}
	return said
}

func (f *fakeWire) Hello(context.Context, agentwire.HelloRequest) (agentwire.HelloAnswer, error) {
	return agentwire.HelloAnswer{}, nil
}

func (f *fakeWire) Claim(ctx context.Context, _ agentwire.ClaimRequest) (agentwire.ClaimAnswer, error) {
	if f.claim != nil {
		return f.claim(ctx)
	}
	return agentwire.ClaimAnswer{}, nil
}

func (f *fakeWire) Renew(ctx context.Context, request agentwire.RenewRequest) (agentwire.RenewAnswer, error) {
	if f.renew != nil {
		return f.renew(ctx, request)
	}
	return agentwire.RenewAnswer{}, nil
}

func (f *fakeWire) Step(_ context.Context, request agentwire.StepRequest) (agentwire.StepAnswer, error) {
	f.record(event{step: &request})
	return agentwire.StepAnswer{}, nil
}

func (f *fakeWire) Frames(_ context.Context, request agentwire.FramesRequest) (agentwire.FramesAnswer, error) {
	f.record(event{frames: &request})
	return agentwire.FramesAnswer{}, nil
}

func (f *fakeWire) Call(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
	f.record(event{call: &request})
	answer, err := agentwire.CallAnswer{Status: 200}, error(nil)
	if f.answer != nil {
		answer, err = f.answer(ctx, request)
	}
	if request.Kind == agentwire.KindDecision && request.Decision != nil && err == nil && answer.Decision != nil && answer.Decision.Fault == "" {
		decisionsAsked.note(f, request)
	}
	return answer, err
}

type askedDecisions struct {
	mu      sync.Mutex
	asked   map[string]bool
	repeats []string
}

var decisionsAsked askedDecisions

func (a *askedDecisions) note(wire *fakeWire, request agentwire.CallRequest) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.asked == nil {
		a.asked = map[string]bool{}
	}
	for id, question := range request.Decision.Questions {
		asked, err := json.Marshal(question)
		if err != nil {
			a.repeats = append(a.repeats, fmt.Sprintf("run %s: %s cannot be read: %v", request.Run, id, err))
			continue
		}
		key := fmt.Sprintf("%p\x00%s\x00%s\x00%s\x00%s", wire, request.Run, id, request.Decision.State, asked)
		if a.asked[key] {
			a.repeats = append(a.repeats, fmt.Sprintf("run %s asked %s again against the same state %s", request.Run, id, request.Decision.State))
		}
		a.asked[key] = true
	}
}

func (a *askedDecisions) twice() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.repeats)
}

func (f *fakeWire) End(_ context.Context, request agentwire.EndRequest) error {
	f.record(event{end: &request})
	if f.ended != nil {
		f.ended <- request
	}
	return nil
}

type fakeClock struct {
	clock.Clock
	mu  sync.Mutex
	now time.Time
}

func newClock() *fakeClock {
	return &fakeClock{Clock: clock.Real(), now: time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(by time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(by)
}

func decided(yes map[string]bool, choices map[string]string, request *agentwire.DecisionRequest) *agentwire.DecisionAnswer {
	answers := make(map[string]agentloop.Decision, len(request.Questions))
	for id, question := range request.Questions {
		decision := agentloop.Decision{Choice: choices[id], Confidence: 1}
		var offered map[string]string
		if question.Type == "choice" && decision.Choice == "" && json.Unmarshal(question.Criteria, &offered) == nil {
			decision.Choice = slices.Sorted(maps.Keys(offered))[0]
			for _, silent := range []string{"unchanged", "none", "nobody", "any", "open"} {
				if _, held := offered[silent]; held {
					decision.Choice = silent
					break
				}
			}
		}
		if yes[id] {
			decision.Noul = 1
		}
		if decision.Choice != "" {
			decision.Probabilities = map[string]float64{decision.Choice: 1}
		}
		answers[id] = decision
	}
	return &agentwire.DecisionAnswer{Answers: answers}
}

func body(t interface{ Fatal(...any) }, value any) []byte {
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

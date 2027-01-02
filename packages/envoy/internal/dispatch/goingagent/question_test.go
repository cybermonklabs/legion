package goingagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
)

// TestAQuestionsReadIsOneDispatchCallOfItsPath: a question's read is sent, and saved as its step,
// as a call of the one dispatch tool a plan row names too: method GET, the path, and the query.
func TestAQuestionsReadIsOneDispatchCallOfItsPath(t *testing.T) {
	t.Parallel()
	const path = "/api/v2/issues/DEMO-1/comments?limit=5&offset=10"
	const label = "Read the comments on DEMO-1"
	const call = `{"method":"GET","path":"/api/v2/issues/DEMO-1/comments","query":{"limit":"5","offset":"10"}}`
	comments := `{"items":[{"body":"It shipped."}],"total":11}`
	wire := &fakeWire{}
	wire.answer = func(_ context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
		if request.Tool != agentwire.ToolDispatch || string(request.Arguments) != call {
			t.Errorf("a read sent as %q %s, want %q %s", request.Tool, request.Arguments, agentwire.ToolDispatch, call)
			return agentwire.CallAnswer{Status: 500}, nil
		}
		return agentwire.CallAnswer{Status: 200, Body: []byte(comments), Unsaved: true}, nil
	}
	run := agentwire.ClaimedRun{ID: "run-question", LeaseToken: "lease-question", History: []agentwire.SavedStep{{Step: 4, Kind: agentwire.StepModel}}}
	asked := NewWork(&Agent{Wire: wire}, run).Question()
	read, err := asked.Get(t.Context(), label, path)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(wire.said(), "\n"), strings.Join([]string{"step model: " + savedNote, "frames " + question.FrameStep, "read " + path, "step model: " + savedNote, "step tool: " + label}, "\n"); got != want {
		t.Fatalf("the read did\n%s\nwant\n%s", got, want)
	}
	seen := wire.seen()
	if started := seen[1].frames.Frames[0].Data; string(started) != `{"label":"Reading the comments on DEMO-1","step":6,"call":1,"state":"running"}` {
		t.Errorf("the read showed %s as it started, want its label in the present tense as step 6, call 1, running", started)
	}
	tool := seen[len(seen)-1].step
	if tool.Step != 7 || read.Step != 7 || read.Status != 200 || string(read.Body) != comments {
		t.Errorf("the read saved step %d and answered %+v, want step 7 with the comments", tool.Step, read)
	}
	if len(tool.Frames) != 1 || tool.Frames[0].Name != question.FrameStep || string(tool.Frames[0].Data) != `{"label":"`+label+`","step":6,"call":1,"state":"done"}` {
		t.Errorf("the step shows %+v, want one step frame with its label, done, as the step and call it started", tool.Frames)
	}
	saved, err := agentwire.ReadSavedResult(tool.Body)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Tool != agentwire.ToolDispatch || saved.Call != 1 || saved.Status != 200 || string(saved.Body) != comments {
		t.Errorf("the saved result = %+v, want the comments as call 1 of %s", saved, agentwire.ToolDispatch)
	}
	if string(saved.Arguments) != call {
		t.Errorf("the saved arguments = %s, want the call %s", saved.Arguments, call)
	}
	before := len(wire.seen())
	for _, refused := range []string{
		"https://example.com/api/v2/issues",
		"//example.com/api/v2/issues",
		"/web/issues/DEMO-1",
		"/api/v2/issues?q=%zz",
		"%zz",
	} {
		read, err := asked.Get(t.Context(), label, refused)
		if err != nil || read.Unread != "Dispatch refused it" || read.Step != 0 || len(read.Body) != 0 {
			t.Errorf("a read of %q = %+v, %v, want a read that did not answer, unsent, and the run going on", refused, read, err)
		}
	}
	if after := wire.seen(); len(after) != before {
		t.Errorf("a refused read reached the server: %s", after[before:])
	}
}

func TestAQuestionsReadIsLoggedByItsPathAndRefusalCodeWithoutThePersonsWords(t *testing.T) {
	t.Parallel()
	const words = "quasar rainfall tuesday"
	const label = "Searched Dispatch for “" + words + "”"
	refused := &agentwire.Error{Code: apicode.AgentBadRequest.FrameName(), Message: `"/api/v2/search-results?q=quasar+rainfall+tuesday" is no read of this server`}
	for _, tc := range []struct {
		name, path string
		refusal    *agentwire.Error
	}{
		{"a read that is not sent", "/api/v2/search-results?q=quasar+rainfall+tuesday%zz", nil},
		{"a read the server refuses", "/api/v2/search-results?q=quasar+rainfall+tuesday", refused},
		{"a read with words after a fragment mark", "https://example.com/api/v2/search-results#quasar+rainfall+tuesday", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var logged bytes.Buffer
			wire := &fakeWire{answer: func(context.Context, agentwire.CallRequest) (agentwire.CallAnswer, error) {
				if tc.refusal != nil {
					return agentwire.CallAnswer{}, tc.refusal
				}
				return agentwire.CallAnswer{Status: 200, Body: []byte(`{"items":[]}`)}, nil
			}}
			agent := &Agent{Wire: wire, Log: slog.New(slog.NewJSONHandler(&logged, nil))}
			read, err := NewWork(agent, agentwire.ClaimedRun{ID: "run-logged", LeaseToken: "lease-logged"}).Question().Get(t.Context(), label, tc.path)
			if err != nil {
				t.Fatal(err)
			}
			if read.Unread == "" {
				t.Errorf("the read answered %+v, want it unread", read)
			}
			var line map[string]any
			for _, held := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
				var one map[string]any
				if err := json.Unmarshal([]byte(held), &one); err != nil {
					t.Fatalf("the log line %q does not read: %v", held, err)
				}
				if msg, _ := one["msg"].(string); strings.Contains(msg, "a question's read") {
					line = one
				}
			}
			if line == nil {
				t.Fatalf("the log holds %q, want a line on the read", logged.String())
			}
			path, _, _ := strings.Cut(strings.Split(tc.path, "#")[0], "?")
			if line["run"] != "run-logged" || line["path"] != path || line["refusal_code"] != apicode.AgentBadRequest.FrameName() {
				t.Errorf("the log line is %v, want the run, the path %s and the refusal code %s", line, path, apicode.AgentBadRequest.FrameName())
			}
			for _, word := range strings.Fields(words) {
				if strings.Contains(logged.String(), word) {
					t.Errorf("the log line holds %q of the person's words: %s", word, logged.String())
				}
			}
		})
	}
}

func TestARefusedReadIsASavedStepThatSaysWhyAndOnlyARefusalOfTheRunEndsIt(t *testing.T) {
	t.Parallel()
	const label = "Read the saved views"
	for _, c := range []struct {
		name   string
		answer agentwire.CallAnswer
		code   string
		unread string
		status int
	}{
		{name: "an answer too large to keep", code: apicode.AgentTooLarge.FrameName(), unread: "its answer is too large to read"},
		{name: "a call that failed", code: apicode.AgentCallFailed.FrameName(), unread: "Dispatch could not answer it now"},
		{name: "a call that was refused", code: apicode.AgentCallRefused.FrameName(), unread: "Dispatch refused it"},
		{name: "a call the server does not take", code: apicode.AgentBadRequest.FrameName(), unread: "Dispatch refused it"},
		{name: "a tool the server does not have", code: apicode.AgentUnknownTool.FrameName(), unread: "Dispatch refused it"},
		{name: "an answer cut short", answer: agentwire.CallAnswer{Status: 200, Body: []byte(`{"items":[`), Cut: true}, status: 200},
		{name: "a fault of the server", answer: agentwire.CallAnswer{Status: 500, Body: []byte(`{"code":"INTERNAL"}`)}, unread: "Dispatch could not answer it now", status: 500},
		{name: "no status", answer: agentwire.CallAnswer{}, unread: "Dispatch could not answer it now"},
		{name: "a busy server", answer: agentwire.CallAnswer{Status: 503, Body: []byte(`{"code":"ENVOY_UNAVAILABLE"}`)}, status: 503},
		{name: "no access", answer: agentwire.CallAnswer{Status: 403, Body: []byte(`{"code":"FORBIDDEN"}`)}, status: 403},
		{name: "nothing there", answer: agentwire.CallAnswer{Status: 404, Body: []byte(`{"code":"NOT_FOUND"}`)}, status: 404},
	} {
		for _, holding := range []bool{false, true} {
			wire := &fakeWire{}
			wire.answer = func(context.Context, agentwire.CallRequest) (agentwire.CallAnswer, error) {
				if c.code != "" {
					return agentwire.CallAnswer{}, &agentwire.Error{Code: c.code, Message: "refused for the test"}
				}
				return c.answer, nil
			}
			run := agentwire.ClaimedRun{ID: "run-refused", LeaseToken: "lease-refused", History: []agentwire.SavedStep{{Step: 2, Kind: agentwire.StepModel}}}
			asked := NewWork(&Agent{Wire: wire}, run).Question()
			if holding {
				asked.Hold()
			}
			read, err := asked.Get(t.Context(), label, "/api/v2/saved-views?limit=50")
			if err != nil {
				t.Errorf("%s (holding %t) ended the answer with %v, want a read that did not answer", c.name, holding, err)
				continue
			}
			if read.Unread != c.unread || read.Status != c.status {
				t.Errorf("%s (holding %t) answered unread %q, status %d, want %q, %d", c.name, holding, read.Unread, read.Status, c.unread, c.status)
			}
			if read.Cut != c.answer.Cut || c.answer.Cut && string(read.Body) != string(c.answer.Body) {
				t.Errorf("%s (holding %t) gave the answer the body %q, cut %t, want %q, cut %t", c.name, holding, read.Body, read.Cut, c.answer.Body, c.answer.Cut)
			}
			if c.unread != "" && len(read.Body) != 0 {
				t.Errorf("%s (holding %t) gave the answer the body %s of a read that did not answer", c.name, holding, read.Body)
			}
			if holding {
				if err := asked.Release(t.Context(), true); err != nil {
					t.Fatal(err)
				}
			}
			seen := wire.seen()
			tool := seen[len(seen)-1].step
			if tool == nil || tool.Kind != agentwire.StepTool || tool.Note != label {
				t.Errorf("%s (holding %t) did %v, want a saved step of the read", c.name, holding, wire.said())
				continue
			}
			if !holding && read.Step != tool.Step {
				t.Errorf("%s answered step %d, want the saved step %d", c.name, read.Step, tool.Step)
			}
			saved, err := agentwire.ReadSavedResult(tool.Body)
			if err != nil {
				t.Fatal(err)
			}
			if c.answer.Cut && (string(saved.Body) != string(c.answer.Body) || !saved.Cut) {
				t.Errorf("%s saved %+v, want a cut answer with its first part", c.name, saved)
			}
			if c.code != "" && !strings.Contains(string(saved.Body), c.code) {
				t.Errorf("%s saved the body %s, want the code of the refusal", c.name, saved.Body)
			}
		}
	}
	for _, code := range []string{apicode.AgentGrantEnded.FrameName(), apicode.AgentStaleLease.FrameName(), apicode.AgentCallBudget.FrameName()} {
		wire := &fakeWire{}
		wire.answer = func(context.Context, agentwire.CallRequest) (agentwire.CallAnswer, error) {
			return agentwire.CallAnswer{}, &agentwire.Error{Code: code, Message: "refused for the test"}
		}
		asked := NewWork(&Agent{Wire: wire}, agentwire.ClaimedRun{ID: "run-ended", LeaseToken: "lease-ended"}).Question()
		var refusal *agentwire.Error
		if _, err := asked.Get(t.Context(), label, "/api/v2/saved-views"); !errors.As(err, &refusal) || refusal.Code != code {
			t.Errorf("a read refused with %s answered %v, want the refusal that ends the run", code, err)
		}
		for _, e := range wire.seen() {
			if e.step != nil && e.step.Kind == agentwire.StepTool {
				t.Errorf("a read refused with %s saved the step %s", code, e.step.Note)
			}
		}
	}
}

// TestAReadWhoseStepWouldPassTheStepLimitIsSavedAsTooLargeAndTheRunGoesOn: a read whose answer
// makes the step that saves it, at the widest step number, one byte longer than a step's frame may
// be (agentwire.RequestLimit of a step) is saved as a read that did not answer, TOO_LARGE with its
// sentence, in a step the wire takes, and the answer goes on; one byte shorter, the read is saved
// whole, in a step the wire takes.
func TestAReadWhoseStepWouldPassTheStepLimitIsSavedAsTooLargeAndTheRunGoesOn(t *testing.T) {
	t.Parallel()
	const label = "Read the roster"
	const path = "/api/v2/users?limit=200&offset=0"
	limit := agentwire.RequestLimit(agentwire.CallStep)
	frameOf := func(t *testing.T, step agentwire.StepRequest) int {
		t.Helper()
		body, err := json.Marshal(step)
		if err != nil {
			t.Fatal(err)
		}
		frame, err := json.Marshal(agentwire.Request{Version: agentwire.Version, Secret: make([]byte, agentwire.SecretSize), Call: agentwire.CallStep, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		return len(frame)
	}
	read := func(t *testing.T, answer []byte) (question.Read, agentwire.StepRequest) {
		t.Helper()
		wire := &fakeWire{}
		wire.answer = func(context.Context, agentwire.CallRequest) (agentwire.CallAnswer, error) {
			return agentwire.CallAnswer{Status: 200, Body: answer}, nil
		}
		got, err := NewWork(&Agent{Wire: wire}, agentwire.ClaimedRun{ID: "run-large", LeaseToken: "lease-large"}).Question().Get(t.Context(), label, path)
		if err != nil {
			t.Fatalf("a read of %d bytes ended the answer with %v, want the answer to go on", len(answer), err)
		}
		seen := wire.seen()
		tool := seen[len(seen)-1].step
		if tool == nil || tool.Kind != agentwire.StepTool || tool.Note != label {
			t.Fatalf("a read of %d bytes did %v, want a saved step of the read", len(answer), wire.said())
		}
		if sent := frameOf(t, *tool); sent > limit {
			t.Errorf("a read of %d bytes was saved in a step of %d bytes, which the wire refuses past %d", len(answer), sent, limit)
		}
		return got, *tool
	}
	widest := func(t *testing.T, step agentwire.StepRequest, answer []byte) int {
		t.Helper()
		saved, err := agentwire.ReadSavedResult(step.Body)
		if err != nil {
			t.Fatal(err)
		}
		step.Step = math.MaxInt
		if step.Body, err = agentwire.SavedResultBody(saved.Tool, saved.Arguments, math.MaxInt, saved.Call, 200, answer, false); err != nil {
			t.Fatal(err)
		}
		return frameOf(t, step)
	}
	_, small := read(t, []byte("x"))
	room := limit - widest(t, small, []byte("x")) + 1

	under := bytes.Repeat([]byte("x"), room-1)
	got, step := read(t, under)
	if frame := widest(t, step, under); frame != limit-1 {
		t.Fatalf("the answer one byte under the limit makes a step of %d bytes at the widest step number, want %d", frame, limit-1)
	}
	saved, err := agentwire.ReadSavedResult(step.Body)
	if err != nil {
		t.Fatal(err)
	}
	if got.Unread != "" || !bytes.Equal(got.Body, under) || !bytes.Equal(saved.Body, under) {
		t.Errorf("a read one byte under the step limit answered unread %q with %d bytes and saved %d bytes, want the whole %d bytes read and saved",
			got.Unread, len(got.Body), len(saved.Body), len(under))
	}

	over := bytes.Repeat([]byte("x"), room+1)
	if frame := widest(t, step, over); frame != limit+1 {
		t.Fatalf("the answer one byte over the limit makes a step of %d bytes at the widest step number, want %d", frame, limit+1)
	}
	got, step = read(t, over)
	if saved, err = agentwire.ReadSavedResult(step.Body); err != nil {
		t.Fatal(err)
	}
	if got.Unread != "its answer is too large to read" || len(got.Body) != 0 || !strings.Contains(string(saved.Body), `"code":"`+apicode.AgentTooLarge.FrameName()+`"`) {
		t.Errorf("a read one byte over the step limit answered unread %q with %d bytes and saved %.200s, want a read that did not answer, saved as %s",
			got.Unread, len(got.Body), saved.Body, apicode.AgentTooLarge.FrameName())
	}
}

func TestReadsOfEachRecordThatAreRefusedDoNotEndTheAnswerAndTheOthersAreRead(t *testing.T) {
	t.Parallel()
	paths := []string{"/api/v2/projects/P1/access", "/web/projects/P2", "/api/v2/projects/P3/access", "/api/v2/projects/P4/access"}
	labels := []string{"Read who may see P1", "Read who may see P2", "Read who may see P3", "Read who may see P4"}
	wire := &fakeWire{}
	wire.answer = func(_ context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
		if readOf(request) == paths[2] {
			return agentwire.CallAnswer{}, &agentwire.Error{Code: apicode.AgentBadRequest.FrameName(), Message: "refused for the test"}
		}
		return agentwire.CallAnswer{Status: 200, Body: []byte(`{"read":"` + readOf(request) + `"}`)}, nil
	}
	run := agentwire.ClaimedRun{ID: "run-refused-each", LeaseToken: "lease-refused-each", History: []agentwire.SavedStep{{Step: 4, Kind: agentwire.StepModel}}}
	reads, err := NewWork(&Agent{Wire: wire}, run).Question().GetEach(t.Context(), labels, paths)
	if err != nil {
		t.Fatalf("a refused read ended the answer: %v", err)
	}
	want := []string{`6 200 {"read":"/api/v2/projects/P1/access"} ""`, `0 0  "Dispatch refused it"`, `7 0  "Dispatch refused it"`, `8 200 {"read":"/api/v2/projects/P4/access"} ""`}
	var got []string
	for _, read := range reads {
		got = append(got, fmt.Sprintf("%d %d %s %q", read.Step, read.Status, read.Body, read.Unread))
	}
	if !slices.Equal(got, want) {
		t.Errorf("the reads answered\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, e := range wire.seen() {
		if e.call != nil && strings.Contains(string(e.call.Arguments), "/web/") {
			t.Errorf("a path that is no read of the server was sent: %s", e.call.Arguments)
		}
	}
}

func TestAReplyIsAModelStepAndOtherWordsAFrame(t *testing.T) {
	t.Parallel()
	wire := &fakeWire{}
	run := agentwire.ClaimedRun{ID: "run-show", LeaseToken: "lease-show"}
	shown := NewWork(&Agent{Wire: wire}, run).Question()
	if err := shown.Show(t.Context(), question.FrameText, question.TextData{Text: "Two issues "}); err != nil {
		t.Fatal(err)
	}
	if err := shown.Show(t.Context(), question.FrameText, question.TextData{Text: "are open."}); err != nil {
		t.Fatal(err)
	}
	if err := shown.Show(t.Context(), question.FrameReply, map[string]string{"text": "Two issues are open.", "then": question.ThenPlan}); err != nil {
		t.Fatal(err)
	}
	want := []string{"step model: " + savedNote, "frames text", "frames text", "step model: Replied"}
	if got := wire.said(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("the run showed\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	seen := wire.seen()
	reply := seen[3].step
	if len(reply.Frames) != 1 || reply.Frames[0].Name != question.FrameReply || string(reply.Body) != `{}` || reply.Step != 2 {
		t.Errorf("the reply step = %+v, want step 2 with one reply frame and an empty body", reply)
	}
	if text := seen[1].frames; text.Run != run.ID || text.LeaseToken != run.LeaseToken || string(text.Frames[0].Data) != `{"text":"Two issues "}` {
		t.Errorf("the text frame = %+v", text)
	}
}

func TestAnOutsideReadIsSavedAsAToolStepThatShowsOnlyItsLabel(t *testing.T) {
	t.Parallel()
	const label = "Searched the web for “ferry timetables”"
	results := `{"results":[{"title":"Timetables","url":"https://ferry.example/times","text":"The 7:15 boat runs daily."}]}`
	wire := &fakeWire{}
	wire.answer = func(_ context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
		switch {
		case request.Kind == agentwire.KindWebSearch && request.Query == "ferry timetables":
			return agentwire.CallAnswer{Status: 200, Body: []byte(results)}, nil
		case request.Kind == agentwire.KindGitHub && request.Path == "/repos/acme/ferry/pulls/7" && request.Query == "per_page=30":
			return agentwire.CallAnswer{Status: 200, Cut: true}, nil
		case request.Kind == agentwire.KindWeb && request.URL == "http://10.0.0.1/":
			return agentwire.CallAnswer{}, &agentwire.Error{Code: apicode.AgentAddressRefused.FrameName(), Message: "the address is not public"}
		case request.Kind == agentwire.KindWebSearch && request.Query == "no provider":
			return agentwire.CallAnswer{}, &agentwire.Error{Code: apicode.AgentSearchUnavailable.FrameName(), Message: "this server has no web search"}
		case request.Kind == agentwire.KindGitHub && request.Path == "/repos/acme/ferry":
			return agentwire.CallAnswer{}, &agentwire.Error{Code: apicode.AgentGitHubUnset.FrameName(), Message: "this server holds no GitHub App"}
		case request.Kind == agentwire.KindWeb:
			return agentwire.CallAnswer{}, &agentwire.Error{Code: apicode.AgentGrantEnded.FrameName(), Message: "the person signed out"}
		}
		t.Errorf("an unexpected call %+v", request)
		return agentwire.CallAnswer{Status: 500}, nil
	}
	run := agentwire.ClaimedRun{ID: "run-outside", LeaseToken: "lease-outside", History: []agentwire.SavedStep{{Step: 2, Kind: agentwire.StepModel}}}
	asked := NewWork(&Agent{Wire: wire}, run).Question()
	read, err := asked.Outside(t.Context(), label, question.OutsideRead{Kind: question.OutsideWebSearch, Query: "ferry timetables"})
	if err != nil || read.Step != 4 || read.Status != 200 || string(read.Body) != results {
		t.Fatalf("the search answered step %d, status %d, %v, want step 4 with the results", read.Step, read.Status, err)
	}
	if got, want := strings.Join(wire.said(), "\n"), strings.Join([]string{"step model: " + savedNote, "frames " + question.FrameStep, "call " + agentwire.KindWebSearch, "step tool: " + label}, "\n"); got != want {
		t.Fatalf("the search did\n%s\nwant\n%s", got, want)
	}
	if started := wire.seen()[1].frames.Frames[0].Data; string(started) != `{"label":"Searching the web for “ferry timetables”","step":4,"call":1,"state":"running"}` {
		t.Errorf("the search showed %s as it started, want its label in the present tense as step 4, call 1, running", started)
	}
	tool := wire.seen()[3].step
	if tool.Kind != agentwire.StepTool || tool.Step != 4 || len(tool.Frames) != 1 || string(tool.Frames[0].Data) != `{"label":"`+label+`","step":4,"call":1,"state":"done"}` {
		t.Fatalf("the search's step = %+v, want a tool step that shows its label alone, done", tool)
	}
	saved, err := agentwire.ReadSavedResult(tool.Body)
	if err != nil || saved.Tool != agentwire.KindWebSearch || string(saved.Arguments) != `{"query":"ferry timetables"}` || string(saved.Body) != results {
		t.Errorf("the saved search = %+v, %v", saved, err)
	}
	for name, outside := range map[string]struct {
		read  question.OutsideRead
		unset bool
	}{
		"a GitHub answer cut to nothing": {question.OutsideRead{Kind: question.OutsideGitHub, Path: "/repos/acme/ferry/pulls/7", Query: "per_page=30"}, false},
		"a refused address":              {question.OutsideRead{Kind: question.OutsideWeb, URL: "http://10.0.0.1/"}, false},
		"a search with no provider":      {question.OutsideRead{Kind: question.OutsideWebSearch, Query: "no provider"}, true},
		"a GitHub read with no App":      {question.OutsideRead{Kind: question.OutsideGitHub, Path: "/repos/acme/ferry"}, true},
	} {
		before := len(wire.seen())
		var unread question.OutsideUnread
		if _, err := asked.Outside(t.Context(), "Read it", outside.read); !errors.As(err, &unread) || unread.Reason == "" || unread.Unset != outside.unset {
			t.Errorf("%s answered %v (unset %t), want the reason it was not read, unset %t", name, err, unread.Unset, outside.unset)
		}
		if after := wire.said()[before:]; strings.Join(after, "\n") != strings.Join([]string{"frames " + question.FrameStep, "call " + string(outside.read.Kind), "frames " + question.FrameStep}, "\n") {
			t.Errorf("%s did %v, want its start, its call and its end, and no step", name, after)
		}
	}
	var refusal *agentwire.Error
	if _, err := asked.Outside(t.Context(), "Read it", question.OutsideRead{Kind: question.OutsideWeb, URL: "https://ferry.example/"}); !errors.As(err, &refusal) || refusal.Code != apicode.AgentGrantEnded.FrameName() {
		t.Errorf("a refusal of the run answered %v, want %s", err, apicode.AgentGrantEnded.FrameName())
	}
	before := len(wire.seen())
	if _, err := asked.Outside(t.Context(), "Read it", question.OutsideRead{Kind: "ftp"}); !errors.As(err, &refusal) || refusal.Code != apicode.AgentBadRequest.FrameName() || len(wire.seen()) != before {
		t.Errorf("a kind of read the server has not answered %v after %d calls", err, len(wire.seen())-before)
	}
}

func TestARunWithNoLineOrTheLineAskSettlesItsOwn(t *testing.T) {
	t.Parallel()
	reads := map[string]string{
		"/api/v2/projects?limit=200&offset=0": `{"items":[{"key":"DEMO","name":"Demo"}],"total":1}`,
		"/api/v2/users?limit=200&offset=0":    `{"items":[],"total":0}`,
		"/api/v2/issues/DEMO-1":               `{"key":"DEMO-1","title":"The export page","status":"todo"}`,
		"/api/v2/projects/DEMO/labels":        `{"labels":["wontfix"]}`,
	}
	change := map[string]bool{"op:label_add": true}
	asks := map[string]bool{"asks": true}
	both := map[string]bool{"asks": true, "op:label_add": true}
	for _, tc := range []struct {
		name    string
		line    string
		words   string
		wants   string
		yes     map[string]bool
		settled string
		plans   bool
		replies bool
	}{
		{"no line and words that ask only for a change", "", "label DEMO-1 wontfix", question.LineDo, change, agentwire.LineDo, true, false},
		{"no line and words that ask", "", "what is DEMO-1 about", question.LineAsk, asks, agentwire.LineAsk, false, true},
		{"the line ask and words that ask", agentwire.LineAsk, "what is DEMO-1 about", question.LineAsk, asks, "", false, true},
		{"the line ask and words that ask and change", agentwire.LineAsk, "what is DEMO-1 about, and label it wontfix", question.LineDo, both, agentwire.LineDo, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wire := &fakeWire{}
			wire.answer = func(_ context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
				switch {
				case request.Kind == agentwire.KindDecision:
					return agentwire.CallAnswer{Status: 200, Decision: decided(tc.yes, map[string]string{"wants": tc.wants, "add:DEMO-1": "wontfix"}, request.Decision)}, nil
				case request.Kind == agentwire.KindPlan:
					return agentwire.CallAnswer{Status: 200, Body: []byte(`{"plan":1,"rows":[{"row":0,"tool":"dispatch","arguments":{}}]}`)}, nil
				case request.Kind == agentwire.KindGrant && request.Prose:
					return agentwire.CallAnswer{Status: 200, Bound: &agentwire.ProseBound{OutputTokens: 4000, Effort: "low"}}, nil
				case readOf(request) != "":
					if answer, known := reads[readOf(request)]; known {
						return agentwire.CallAnswer{Status: 200, Body: []byte(answer)}, nil
					}
					return agentwire.CallAnswer{Status: 404, Body: []byte(`{"code":"NOT_FOUND"}`)}, nil
				}
				return agentwire.CallAnswer{Status: 200}, nil
			}
			writer := &boundWriter{written: changeplan.Written{Words: "DEMO-1 is about the export page."}}
			run := agentwire.ClaimedRun{ID: "run-line", LeaseToken: "lease-line", Words: tc.words, Line: tc.line, Person: "person@example.com",
				Page: &agentwire.RunPage{Issue: "DEMO-1"}}
			(&Agent{Wire: wire, Writer: writer}).Work(t.Context(), run)
			said := wire.said()
			var lines []string
			for _, e := range wire.seen() {
				if e.call != nil && e.call.Kind == agentwire.KindLine {
					lines = append(lines, e.call.Line)
				}
			}
			if want := slices.DeleteFunc([]string{tc.settled}, func(line string) bool { return line == "" }); !slices.Equal(lines, want) {
				t.Errorf("the run recorded the lines %q, want %q:\n%s", lines, want, strings.Join(said, "\n"))
			}
			plan, replied := slices.Index(said, "call "+agentwire.KindPlan), slices.Index(said, "step model: Replied")
			if plan >= 0 != tc.plans || replied >= 0 != tc.replies || tc.plans && tc.replies && replied > plan {
				t.Errorf("the run planned at %d and replied at %d, want a plan %t and a reply %t before it:\n%s", plan, replied, tc.plans, tc.replies, strings.Join(said, "\n"))
			}
			if tc.plans && !tc.replies && slices.ContainsFunc(wire.seen(), func(e event) bool { return e.frames != nil && !startsOnly(e.frames.Frames) }) {
				t.Errorf("a run whose words ask only for a change showed frames beside the starts of its reads:\n%s", strings.Join(said, "\n"))
			}
			var decisions []map[string]agentloop.Question
			for _, e := range wire.seen() {
				if e.call != nil && e.call.Kind == agentwire.KindDecision {
					decisions = append(decisions, e.call.Decision.Questions)
				}
			}
			if len(decisions) == 0 {
				t.Fatalf("the run made no typed decision:\n%s", strings.Join(said, "\n"))
			}
			for _, id := range []string{"wants", "acts", "op:create", "beyond"} {
				if _, held := decisions[0][id]; !held {
					t.Errorf("the run's first typed decision asked %v, want %q among the questions of the line and the writes", slices.Sorted(maps.Keys(decisions[0])), id)
				}
			}
			if _, held := decisions[0]["records"]; held != (tc.line == agentwire.LineAsk) {
				t.Errorf("the run's first typed decision asked %v; want the answer's first questions in it %t, as a run on the line ask reads its line in the answer's first decision",
					slices.Sorted(maps.Keys(decisions[0])), tc.line == agentwire.LineAsk)
			}
			answer := -1
			for at, questions := range decisions {
				if _, held := questions["records"]; held {
					answer = at
				}
			}
			change := slices.IndexFunc(decisions, func(questions map[string]agentloop.Question) bool {
				_, held := questions["add:DEMO-1"]
				return held
			})
			if tc.replies != (answer >= 0) || tc.plans != (change > 0) {
				t.Errorf("the answer's first decision is decision %d and the change's %d, want an answer %t and a change %t:\n%s",
					answer, change, tc.replies, tc.plans, strings.Join(said, "\n"))
			}
		})
	}
}

func TestACorrectionOfAPlanIsAnsweredOnlyWhenItAsksAQuestionAndItsAnswerKnowsThePlan(t *testing.T) {
	t.Parallel()
	reads := map[string]string{
		"/api/v2/projects?limit=200&offset=0": `{"items":[{"key":"DEMO","name":"Demo"}],"total":1}`,
		"/api/v2/users?limit=200&offset=0":    `{"items":[],"total":0}`,
		"/api/v2/issues/DEMO-1":               `{"key":"DEMO-1","title":"The export page","status":"todo"}`,
		"/api/v2/projects/DEMO/labels":        `{"labels":["wontfix"]}`,
	}
	waiting := agentwire.EarlierTurn{Words: "label DEMO-1 duplicate"}
	for _, tc := range []struct {
		name     string
		earlier  []agentwire.EarlierTurn
		yes      string
		answered bool
	}{
		{"a correction that reads as a text to write", []agentwire.EarlierTurn{waiting}, question.Drafts, false},
		{"a correction that asks a question too", []agentwire.EarlierTurn{waiting}, "asks", true},
		{"a text to write after a plan that was carried out", []agentwire.EarlierTurn{{Words: waiting.Words, Done: true}}, question.Drafts, true},
		{"a text to write after a plan that was discarded", []agentwire.EarlierTurn{{Words: waiting.Words, Dropped: true}}, question.Drafts, true},
		{"a text to write after an answer", []agentwire.EarlierTurn{{Words: "who works on DEMO-1?", Question: true}}, question.Drafts, true},
		{"a text to write in a new conversation", nil, question.Drafts, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wire := &fakeWire{}
			wire.answer = func(_ context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
				switch {
				case request.Kind == agentwire.KindDecision:
					return agentwire.CallAnswer{Status: 200, Decision: decided(map[string]bool{tc.yes: true, "op:label_add": true},
						map[string]string{"wants": question.LineDo, "add:DEMO-1": "wontfix"}, request.Decision)}, nil
				case request.Kind == agentwire.KindPlan:
					return agentwire.CallAnswer{Status: 200, Body: []byte(`{"plan":1,"rows":[{"row":0,"tool":"dispatch","arguments":{}}]}`)}, nil
				case request.Kind == agentwire.KindGrant && request.Prose:
					return agentwire.CallAnswer{Status: 200, Bound: &agentwire.ProseBound{OutputTokens: 4000, Effort: "low"}}, nil
				case readOf(request) != "":
					if answer, known := reads[readOf(request)]; known {
						return agentwire.CallAnswer{Status: 200, Body: []byte(answer)}, nil
					}
					return agentwire.CallAnswer{Status: 404, Body: []byte(`{"code":"NOT_FOUND"}`)}, nil
				}
				return agentwire.CallAnswer{Status: 200}, nil
			}
			writer := &boundWriter{written: changeplan.Written{Words: "DEMO-1 is about the export page."}}
			run := agentwire.ClaimedRun{ID: "run-correct", LeaseToken: "lease-correct", Words: "label DEMO-1 wontfix", Line: agentwire.LineDo, Person: "person@example.com",
				Page: &agentwire.RunPage{Issue: "DEMO-1"}, Earlier: tc.earlier}
			(&Agent{Wire: wire, Writer: writer}).Work(t.Context(), run)
			said := strings.Join(wire.said(), "\n")
			if !strings.Contains(said, "call "+agentwire.KindPlan) {
				t.Fatalf("UNKNOWN: the run kept no plan, so its answer could not be judged:\n%s", said)
			}
			if got := strings.Contains(said, "step model: Replied"); got != tc.answered {
				t.Fatalf("the run answered beside its plan %t, want %t:\n%s", got, tc.answered, said)
			}
			if tc.answered && (len(writer.inputs) != 1 || !strings.Contains(writer.inputs[0], "write nothing that differs from it") || !strings.Contains(writer.inputs[0], `"wontfix"`)) {
				t.Errorf("the writer of the answer was given %q, want what the plan does, with its label", writer.inputs)
			}
		})
	}
}

func TestTheAnswerBesideAPlanThatAsksThePersonKnowsItsQuestion(t *testing.T) {
	t.Parallel()
	reads := map[string]string{
		"/api/v2/projects?limit=200&offset=0": `{"items":[{"key":"DEMO","name":"Demo"}],"total":1}`,
		"/api/v2/users?limit=200&offset=0":    `{"items":[],"total":0}`,
		"/api/v2/issues/DEMO-1":               `{"key":"DEMO-1","title":"The export page","status":"todo"}`,
		"/api/v2/projects/DEMO/labels":        `{"labels":["wontfix"]}`,
	}
	wire := &fakeWire{}
	wire.answer = func(_ context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
		switch {
		case request.Kind == agentwire.KindDecision:
			yes := map[string]bool{"asks": true, "op:label_add": true}
			return agentwire.CallAnswer{Status: 200, Decision: decided(yes, map[string]string{"wants": question.LineDo}, request.Decision)}, nil
		case request.Kind == agentwire.KindGrant && request.Prose:
			return agentwire.CallAnswer{Status: 200, Bound: &agentwire.ProseBound{OutputTokens: 4000, Effort: "low"}}, nil
		case readOf(request) != "":
			if answer, known := reads[readOf(request)]; known {
				return agentwire.CallAnswer{Status: 200, Body: []byte(answer)}, nil
			}
			return agentwire.CallAnswer{Status: 404, Body: []byte(`{"code":"NOT_FOUND"}`)}, nil
		}
		return agentwire.CallAnswer{Status: 200}, nil
	}
	writer := &boundWriter{written: changeplan.Written{Words: "DEMO-1 is about the export page."}}
	run := agentwire.ClaimedRun{ID: "run-asks", LeaseToken: "lease-asks", Words: "what is DEMO-1 about, and label DEMO-9 wontfix", Person: "person@example.com",
		Page: &agentwire.RunPage{Issue: "DEMO-1"}}
	(&Agent{Wire: wire, Writer: writer}).Work(t.Context(), run)
	var replies []string
	for _, e := range wire.seen() {
		for _, frame := range stepFrames(e.step) {
			var reply struct{ Text string }
			if frame.Name == replyFrame && json.Unmarshal(frame.Data, &reply) == nil {
				replies = append(replies, reply.Text)
			}
		}
	}
	if len(replies) != 2 {
		t.Fatalf("the run replied %q, want the answer and then the plan's question:\n%s", replies, strings.Join(wire.said(), "\n"))
	}
	asked := fmt.Sprintf("Dispatch asks the person this before it plans that change: %q.", replies[1])
	if len(writer.inputs) != 1 || !strings.Contains(writer.inputs[0], asked) {
		t.Fatalf("the writer had the inputs %q, want one that holds %q:\n%s", writer.inputs, asked, strings.Join(wire.said(), "\n"))
	}
}

func stepFrames(step *agentwire.StepRequest) []agentwire.Frame {
	if step == nil {
		return nil
	}
	return step.Frames
}

func TestARunReadsItsFirstLineOnThePageItsWordsWereTypedOn(t *testing.T) {
	t.Parallel()
	w := &Work{a: &Agent{Wire: &fakeWire{}}, run: agentwire.ClaimedRun{ID: "run-page", LeaseToken: "lease-page", Person: "person@example.com",
		Words: "make highlights cover titles too, not just the body", Page: &agentwire.RunPage{Path: "/issues/DEMO-9/spec", Issue: "DEMO-9", Project: "DEMO"}}}
	ask, _ := w.lineAsk()
	if page, _ := ask.State["this_page"].(string); page != "the page /issues/DEMO-9/spec" {
		t.Errorf("the run's first line read the page as %q; want the spec of DEMO-9 that the words were typed on, as the line route reads it", page)
	}
}

// TestAWebSearchThatTheServerCountsAsAModelCallLeavesFewerCalls: a web search that the server
// answers with the run's count of model calls, as it does a search through the model, leaves the
// calls that count gives; a search that the server counts as no call leaves them as they were.
func TestAWebSearchThatTheServerCountsAsAModelCallLeavesFewerCalls(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ used, left int }{
		"a search through the model": {used: 2, left: 4},
		"a search service":           {used: 0, left: 5},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wire := &fakeWire{}
			wire.answer = func(_ context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
				if request.Kind != agentwire.KindWebSearch {
					t.Errorf("an unexpected call %+v", request)
				}
				return agentwire.CallAnswer{Status: 200, Body: []byte(`{"results":[]}`), CallsUsed: row.used}, nil
			}
			run := agentwire.ClaimedRun{ID: "run-search-calls", LeaseToken: "lease-search-calls", CallLimit: 6, BudgetUsed: agentwire.Budget{Calls: 1},
				History: []agentwire.SavedStep{{Step: 2, Kind: agentwire.StepModel}}}
			asked := NewWork(&Agent{Wire: wire}, run).Question()
			search := question.OutsideRead{Kind: question.OutsideWebSearch, Query: "ferry timetables"}
			if _, err := asked.Outside(t.Context(), "Searched the web for “ferry timetables”", search); err != nil {
				t.Fatal(err)
			}
			if left, bounded := asked.CallsLeft(); !bounded || left != row.left {
				t.Errorf("after the search the run has %d calls left (bounded %t), want %d", left, bounded, row.left)
			}
		})
	}
}

func TestAQuestionKnowsTheCallsItsLevelLeaves(t *testing.T) {
	t.Parallel()
	wire := &fakeWire{}
	wire.answer = func(_ context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
		switch {
		case request.Kind == agentwire.KindDecision:
			answer := decided(nil, nil, request.Decision)
			answer.CallsUsed = 4
			return agentwire.CallAnswer{Status: 200, Decision: answer}, nil
		case request.Kind == agentwire.KindGrant && request.Prose:
			return agentwire.CallAnswer{Status: 200, Bound: &agentwire.ProseBound{OutputTokens: 4000, Effort: "low"}}, nil
		}
		return agentwire.CallAnswer{Status: 200}, nil
	}
	agent := &Agent{Wire: wire, Writer: &boundWriter{written: changeplan.Written{Words: "The ferry leaves at noon."}}}
	run := agentwire.ClaimedRun{ID: "run-calls", LeaseToken: "lease-calls", Words: "when does the ferry leave", Person: "person@example.com",
		CallLimit: 6, BudgetUsed: agentwire.Budget{Calls: 1}}
	asked := NewWork(agent, run).Question()
	left := func(step string, want int) {
		t.Helper()
		if got, bounded := asked.CallsLeft(); !bounded || got != want {
			t.Errorf("%s, the run has %d calls left (bounded %t), want %d", step, got, bounded, want)
		}
	}
	left("as it is claimed after one call", 5)
	state, questions := json.RawMessage(`{"request":"when does the ferry leave"}`), map[string]agentloop.Question{"asks": {Type: "noul", Instructions: "Does it ask?"}}
	if _, err := asked.Decide(t.Context(), state, questions); err != nil {
		t.Fatal(err)
	}
	left("after a decision the server counts as the fourth call", 2)
	if _, err := asked.Decide(t.Context(), state, map[string]agentloop.Question{"drafts": {Type: "noul", Instructions: "Does it ask for a draft?"}}); err != nil {
		t.Fatal(err)
	}
	left("after one more decision", 1)
	if _, err := asked.Write(t.Context(), "Answer.", "when does the ferry leave", func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	left("after the answer's prose call", 0)
	run.CallLimit = 0
	if _, bounded := NewWork(agent, run).Question().CallsLeft(); bounded {
		t.Error("a run that names no bound of calls says it has one")
	}
}

func TestReadsOfEachRecordGoSideBySideAndAreSavedInTheirOrder(t *testing.T) {
	t.Parallel()
	var paths, labels []string
	for n := 1; n <= 6; n++ {
		paths = append(paths, fmt.Sprintf("/api/v2/projects/P%d/access", n))
		labels = append(labels, fmt.Sprintf("Read who may see P%d", n))
	}
	var mu sync.Mutex
	inFlight, most := 0, 0
	reached, release := make(chan struct{}), make(chan struct{})
	go func() {
		select {
		case <-reached:
			time.Sleep(200 * time.Millisecond)
		case <-time.After(2 * time.Second):
			t.Errorf("the reads were never %d at once", readsAtOnce)
		}
		close(release)
	}()
	wire := &fakeWire{}
	wire.answer = func(_ context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
		mu.Lock()
		inFlight++
		most = max(most, inFlight)
		if inFlight == readsAtOnce {
			select {
			case <-reached:
			default:
				close(reached)
			}
		}
		mu.Unlock()
		<-release
		mu.Lock()
		inFlight--
		mu.Unlock()
		return agentwire.CallAnswer{Status: 200, Body: []byte(`{"read":"` + readOf(request) + `"}`)}, nil
	}
	run := agentwire.ClaimedRun{ID: "run-each", LeaseToken: "lease-each", History: []agentwire.SavedStep{{Step: 4, Kind: agentwire.StepModel}}}
	reads, err := NewWork(&Agent{Wire: wire}, run).Question().GetEach(t.Context(), labels, paths)
	if err != nil {
		t.Fatal(err)
	}
	if most != readsAtOnce {
		t.Errorf("at most %d reads were made at once, want %d", most, readsAtOnce)
	}
	const first = 6
	for at, read := range reads {
		if read.Step != first+at || read.Status != 200 || string(read.Body) != `{"read":"`+paths[at]+`"}` {
			t.Errorf("read %d = step %d, %d %s, want step %d with the answer of %s", at, read.Step, read.Status, read.Body, first+at, paths[at])
		}
	}
	var running, saved []string
	for _, e := range wire.seen() {
		switch {
		case e.frames != nil:
			running = append(running, string(e.frames.Frames[0].Data))
		case e.step != nil && e.step.Kind == agentwire.StepTool && len(e.step.Frames) == 1:
			saved = append(saved, fmt.Sprintf("%d %s %s", e.step.Step, e.step.Note, e.step.Frames[0].Data))
		case e.step != nil && e.step.Kind == agentwire.StepTool:
			saved = append(saved, fmt.Sprintf("%d %s with %d frames", e.step.Step, e.step.Note, len(e.step.Frames)))
		}
	}
	var wantRunning, wantSaved []string
	for at, label := range labels {
		wantRunning = append(wantRunning, fmt.Sprintf(`{"label":%q,"step":%d,"call":1,"state":"running"}`, "Reading"+strings.TrimPrefix(label, "Read"), first+at))
		wantSaved = append(wantSaved, fmt.Sprintf(`%d %s {"label":%q,"step":%d,"call":1,"state":"done"}`, first+at, label, label, first+at))
	}
	if !slices.Equal(running, wantRunning) || !slices.Equal(saved, wantSaved) {
		t.Errorf("the reads showed\n%s\nand saved\n%s\nwant\n%s\nand\n%s", strings.Join(running, "\n"), strings.Join(saved, "\n"), strings.Join(wantRunning, "\n"), strings.Join(wantSaved, "\n"))
	}
}

func TestAQuestionsReadOfSeveralIdsSendsAndSavesEachOfThem(t *testing.T) {
	t.Parallel()
	const path = "/api/v2/agents/states?id=session-impl-01&id=session-impl-02"
	wire := &fakeWire{}
	wire.answer = func(_ context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
		return agentwire.CallAnswer{Status: 200, Body: []byte(`{"read":"` + readOf(request) + `"}`)}, nil
	}
	run := agentwire.ClaimedRun{ID: "run-ids", LeaseToken: "lease-ids", History: []agentwire.SavedStep{{Step: 4, Kind: agentwire.StepModel}}}
	read, err := NewWork(&Agent{Wire: wire}, run).Question().Get(t.Context(), "Read the states of the sessions", path)
	if err != nil {
		t.Fatalf("a read of two ids of a key that takes a list was refused: %v", err)
	}
	if read.Status != 200 || string(read.Body) != `{"read":"`+path+`"}` {
		t.Errorf("the read answered %d %s, want the answer of %s", read.Status, read.Body, path)
	}
	var sent, saved []string
	for _, e := range wire.seen() {
		switch {
		case e.call != nil:
			sent = append(sent, string(e.call.Arguments))
		case e.step != nil && e.step.Kind == agentwire.StepTool:
			saved = append(saved, string(e.step.Body))
		}
	}
	if len(sent) != 1 || !strings.Contains(sent[0], `"id":["session-impl-01","session-impl-02"]`) {
		t.Errorf("the server was sent %v, want one call with both ids in order", sent)
	}
	if len(saved) != 1 || !strings.Contains(saved[0], "session-impl-01") || !strings.Contains(saved[0], "session-impl-02") {
		t.Errorf("the run saved %v, want one read step with both ids", saved)
	}
}

func startsOnly(frames []agentwire.Frame) bool {
	for _, frame := range frames {
		var step question.StepData
		if frame.Name != question.FrameStep || json.Unmarshal(frame.Data, &step) != nil || step.State != question.StepRunning {
			return false
		}
	}
	return true
}

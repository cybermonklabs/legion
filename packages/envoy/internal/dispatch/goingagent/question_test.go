package goingagent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func TestAQuestionsReadIsSavedAsADispatchGetOfItsPath(t *testing.T) {
	t.Parallel()
	const path = "/api/v2/issues/DEMO-1/comments?limit=5&offset=10"
	const label = "Read the comments on DEMO-1"
	comments := `{"items":[{"body":"It shipped."}],"total":11}`
	wire := &fakeWire{}
	wire.answer = func(_ context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
		if request.Read != path {
			t.Errorf("a read of %q, want %q", request.Read, path)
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
	if started := seen[1].frames.Frames[0].Data; string(started) != `{"label":"`+label+`","step":6,"call":1,"state":"running"}` {
		t.Errorf("the read showed %s as it started, want its label as step 6, call 1, running", started)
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
	var arguments map[string]any
	if err := json.Unmarshal(saved.Arguments, &arguments); err != nil {
		t.Fatal(err)
	}
	if saved.Tool != agentwire.ReadTool || saved.Call != 1 || saved.Status != 200 || string(saved.Body) != comments {
		t.Errorf("the saved result = %+v, want the comments as call 1 of %s", saved, agentwire.ReadTool)
	}
	if arguments["path"] != "/api/v2/issues/DEMO-1/comments" || arguments["limit"] != 5.0 || arguments["offset"] != 10.0 || len(arguments) != 3 {
		t.Errorf("the saved arguments = %s, want the path with its limit and offset as numbers", saved.Arguments)
	}
	before := len(wire.seen())
	for _, refused := range []string{
		"https://example.com/api/v2/issues",
		"//example.com/api/v2/issues",
		"/web/issues/DEMO-1",
		"/api/v2/issues?limit=five",
		"/api/v2/issues?offset=-x",
		"%zz",
	} {
		_, err := asked.Get(t.Context(), label, refused)
		var refusal *agentwire.Error
		if !errors.As(err, &refusal) || refusal.Code != apicode.AgentBadRequest.FrameName() {
			t.Errorf("a read of %q = %v, want BAD_REQUEST", refused, err)
		}
	}
	if after := wire.seen(); len(after) != before {
		t.Errorf("a refused read reached the server: %s", after[before:])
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
	if started := wire.seen()[1].frames.Frames[0].Data; string(started) != `{"label":"`+label+`","step":4,"call":1,"state":"running"}` {
		t.Errorf("the search showed %s as it started, want its label as step 4, call 1, running", started)
	}
	tool := wire.seen()[3].step
	if tool.Kind != agentwire.StepTool || tool.Step != 4 || len(tool.Frames) != 1 || string(tool.Frames[0].Data) != `{"label":"`+label+`","step":4,"call":1,"state":"done"}` {
		t.Fatalf("the search's step = %+v, want a tool step that shows its label alone, done", tool)
	}
	saved, err := agentwire.ReadSavedResult(tool.Body)
	if err != nil || saved.Tool != agentwire.KindWebSearch || string(saved.Arguments) != `{"query":"ferry timetables"}` || string(saved.Body) != results {
		t.Errorf("the saved search = %+v, %v", saved, err)
	}
	for name, outside := range map[string]question.OutsideRead{
		"a GitHub answer cut to nothing": {Kind: question.OutsideGitHub, Path: "/repos/acme/ferry/pulls/7", Query: "per_page=30"},
		"a refused address":              {Kind: question.OutsideWeb, URL: "http://10.0.0.1/"},
	} {
		before := len(wire.seen())
		var unread question.OutsideUnread
		if _, err := asked.Outside(t.Context(), "Read it", outside); !errors.As(err, &unread) || unread.Reason == "" {
			t.Errorf("%s answered %v, want the reason it was not read", name, err)
		}
		if after := wire.said()[before:]; strings.Join(after, "\n") != strings.Join([]string{"frames " + question.FrameStep, "call " + string(outside.Kind), "frames " + question.FrameStep}, "\n") {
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

package goingagent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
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
	if got, want := strings.Join(wire.said(), "\n"), strings.Join([]string{"read " + path, "step model: " + savedNote, "step tool: " + label}, "\n"); got != want {
		t.Fatalf("the read did\n%s\nwant\n%s", got, want)
	}
	seen := wire.seen()
	tool := seen[len(seen)-1].step
	if tool.Step != 6 || read.Step != 6 || read.Status != 200 || string(read.Body) != comments {
		t.Errorf("the read saved step %d and answered %+v, want step 6 with the comments", tool.Step, read)
	}
	if len(tool.Frames) != 1 || tool.Frames[0].Name != question.FrameStep || string(tool.Frames[0].Data) != `{"label":"`+label+`"}` {
		t.Errorf("the step shows %+v, want one step frame with its label", tool.Frames)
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
		if !errors.As(err, &refusal) || refusal.Code != agentwire.CodeBadRequest {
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

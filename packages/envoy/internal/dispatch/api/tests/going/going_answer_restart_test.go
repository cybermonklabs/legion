//go:build testhooks

package going_test

import (
	"encoding/json"
	"regexp"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var barFrameShape = regexp.MustCompile(`(?m)^event: (\w+)\ndata: (.*)$`)

func TestAnAnswerBegunBeforeARestartIsTakenBack(t *testing.T) {
	t.Parallel()
	const whole = "The winter timetable is on its way."
	half := agentwire.Frame{Name: question.FrameText, Data: json.RawMessage(`{"text":"The summer"}`)}
	table := agentwire.Frame{Name: question.FrameBlock, Data: json.RawMessage(`{"kind":"table","title":"open issues","spec":{},"rows":[]}`)}
	for name, tc := range map[string]struct {
		before []agentwire.Frame
		back   bool
	}{
		"nothing was shown":                         {},
		"half of the words were shown":              {[]agentwire.Frame{half}, true},
		"a table was shown":                         {[]agentwire.Frame{table}, true},
		"an answer before a plan was already given": {[]agentwire.Frame{half, {Name: question.FrameReply, Data: json.RawMessage(`{"text":"The summer.","items":[],"then":"plan"}`)}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, w := t.Context(), testserver.NewCommandWitness(t)
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
			first := w.Claimed(t, w.Bob, "what is FERRY-1 about")
			for _, frame := range tc.before {
				if err := first.Show(ctx, frame.Name, frame.Data); err != nil {
					t.Fatalf("show %s before the restart: %v", frame.Name, err)
				}
			}
			var last int
			if err := w.Db.Pool.QueryRow(ctx, `select coalesce(max(sequence), 0) from going_run_events where run_id = $1::uuid`, core.QuestionWorkRunForTest(&first).ID).Scan(&last); err != nil {
				t.Fatal(err)
			}
			w.ExpireLease(t, core.QuestionWorkRunForTest(&first).ID)
			testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, "", func(a *core.AgentListener) {
				api.ServerDepsForTest(api.AgentListenerSForTest(a)).ChangeWriter = &apitest.RecordedWriter{Answer: whole}
			})
			if ends := barRunEnds(t, w.Bob, core.QuestionWorkRunForTest(&first).ID); ends != "done" {
				t.Fatalf("the run ends %q after the restart, want done", ends)
			}
			var shown []string
			words := ""
			for _, frame := range barFrameShape.FindAllStringSubmatch(barRunSaysAfter(t, w.Bob, core.QuestionWorkRunForTest(&first).ID, last), -1) {
				switch frame[1] {
				case question.FrameText:
					var piece question.TextData
					if err := json.Unmarshal([]byte(frame[2]), &piece); err != nil {
						t.Fatal(err)
					}
					words += piece.Text
				case question.FrameReplace:
					words = ""
				case question.FrameBlock:
				default:
					continue
				}
				shown = append(shown, frame[1])
			}
			if words != whole {
				t.Errorf("after the restart the stream shows %q, want %q", words, whole)
			}
			if back := len(shown) > 0 && shown[0] == question.FrameReplace; back != tc.back || !tc.back && slices.Contains(shown, question.FrameReplace) {
				t.Errorf("after the restart the stream sends %v, want what was shown before taken back first: %t", shown, tc.back)
			}
		})
	}
}

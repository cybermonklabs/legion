//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func answerTreeOf(paragraphs ...[]string) map[string]any {
	var content []any
	for _, lines := range paragraphs {
		var children []any
		for index, line := range lines {
			if index > 0 {
				children = append(children, map[string]any{"type": "hardbreak"})
			}
			children = append(children, map[string]any{"type": "text", "text": line})
		}
		content = append(content, map[string]any{"type": "paragraph", "content": children})
	}
	return map[string]any{"type": "doc", "content": content}
}

func requireAnswerTree(t *testing.T, read string, plain, frames []model.GraphFrame, want map[string]any) {
	t.Helper()
	if len(frames) == 0 || len(frames) != len(plain) {
		t.Fatalf("%s gives %d frames with trees and %d without", read, len(frames), len(plain))
	}
	last := len(frames) - 1
	got, held := frames[last].Data["text_tree"]
	delete(frames[last].Data, "text_tree")
	if !reflect.DeepEqual(frames, plain) {
		t.Errorf("%s with trees gives, beside the tree, the frames\n%+v\nwant\n%+v", read, frames, plain)
	}
	if want == nil {
		if held {
			t.Errorf("%s ends with the tree %s, want none", read, got)
		}
		return
	}
	wantJSON, _ := json.Marshal(want)
	if !held || !apitest.JsonEqual(t, got, string(wantJSON)) {
		t.Errorf("%s ends with the tree\n%s\nwant\n%s", read, got, wantJSON)
	}
}

func TestTheFrameThatEndsAnAnswerCarriesTheTreeOfTheWholeAnswer(t *testing.T) {
	t.Parallel()
	rig := newGoingRoutesRig(t, nil)
	crowded := "a " + strings.Repeat(`<span data-proof="comment">`, 99) + strings.Repeat("x*y*", 400)
	for _, row := range []struct {
		name   string
		frames []going.Event
		tree   map[string]any
	}{
		{"an answer that ended",
			[]going.Event{going.Text("Nobody "), going.Text("has\\."), going.End(2, 0)},
			answerTreeOf([]string{"Nobody has."})},
		{"an answer with a single line break inside a paragraph",
			[]going.Event{going.Text("First line\nsecond "), going.Text("line\n\nNext"), going.End(5, 0)},
			answerTreeOf([]string{"First line", "second line"}, []string{"Next"})},
		{"an answer whose text was replaced part-way",
			[]going.Event{going.Text("Four children "), going.Replace(), going.Text("Three "), going.Text("children"), going.End(2, 0)},
			answerTreeOf([]string{"Three children"})},
		{"an answer that failed after it showed text",
			[]going.Event{going.Text("It is the "), going.Text("second"), going.Fault(contracts.GoingErrorAnswerFailed)},
			answerTreeOf([]string{"It is the second"})},
		{"an answer that a person stopped after it showed text",
			[]going.Event{going.Text("It is"), going.Fault(going.AnswerStopped)},
			answerTreeOf([]string{"It is"})},
		{"an answer with more marks on its pieces than the limit",
			[]going.Event{going.Text(crowded), going.Text("\n\n**after**"), going.End(2, 0)},
			map[string]any{"type": "doc", "content": []any{
				map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": crowded}}},
				map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": "after", "marks": []any{map[string]any{"type": "strong", "attrs": map[string]any{"marker": "*"}}}}}},
			}}},
		{"an answer that failed with no text",
			[]going.Event{going.Wait(time.Time{}), going.Fault(contracts.GoingErrorAnswerFailed)}, nil},
		{"an answer whose replacement had no text",
			[]going.Event{going.Text("Four children"), going.Replace(), going.None(), going.End(0, 0)}, nil},
		{"a last frame that withdraws an answer that had shown text",
			[]going.Event{going.Text("The note says so"), graphstore.RunWithdrawal}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			contract := testserver.NewTourContract(t)
			id := rig.RecordAnswer(t, row.frames...)
			stored := rig.StoredFrames(t, id)
			stream := "/api/v2/going-requests/" + id + "/stream"
			reads := []string{stream}
			for _, version := range []string{"v1", "v2"} {
				reads = append(reads, "/api/"+version+"/references?"+url.Values{"to": {"dispatch://interaction/" + id}}.Encode())
			}
			for _, read := range reads {
				plain := rig.AnswerFrames(t, contract, read, "", false)
				if !reflect.DeepEqual(plain, stored) {
					t.Errorf("%s without trees gives\n%+v\nwant the stored frames\n%+v", read, plain, stored)
				}
				requireAnswerTree(t, read, plain, rig.AnswerFrames(t, contract, read, "", true), row.tree)
			}
			beforeTheEnding := strconv.Itoa(stored[len(stored)-2].Sequence)
			requireAnswerTree(t, "the stream resumed before its ending",
				rig.AnswerFrames(t, contract, stream, beforeTheEnding, false), rig.AnswerFrames(t, contract, stream, beforeTheEnding, true), row.tree)
			if again := rig.StoredFrames(t, id); !reflect.DeepEqual(again, stored) {
				t.Errorf("after the reads the run stores\n%+v\nwant\n%+v", again, stored)
			}
		})
	}
}

func TestAnAnswerReadWithTreesKeepsTheBytesOfItsFrames(t *testing.T) {
	t.Parallel()
	rig := newGoingRoutesRig(t, nil)
	key := apitest.CreateInteractionIssue(t, rig.Handler, "BYTE", "Fish & chips", "# The issue\n").Key
	hit := going.Hit{Kind: "issue", ID: key, Title: "Fish & chips", Href: "/issues/" + key}
	const ending = `{"items":1,"text_tree":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Fish \u0026 chips."}]}]},"words":3}`
	const withdrawn = `{"code":"ANSWER_WITHDRAWN"}`
	for _, row := range []struct {
		name          string
		frames        []going.Event
		stream, graph []string
	}{
		{"an answer that ended", []going.Event{going.Text("Fish & chips."), going.Item(hit), going.End(3, 1)},
			[]string{
				"id: 2\nevent: item\ndata: " + `{"id":"` + key + `","href":"/issues/` + key + `","kind":"issue","title":"Fish \u0026 chips"}` + "\n\n",
				"id: 3\nevent: end\ndata: " + ending + "\n\n",
			},
			[]string{
				`{"sequence":2,"name":"item","data":{"href":"/issues/` + key + `","id":"` + key + `","kind":"issue","title":"Fish \u0026 chips"}}`,
				`{"sequence":3,"name":"end","data":` + ending + `}`,
			}},
		{"an answer that a last frame withdraws", []going.Event{going.Text("Fish & chips."), graphstore.RunWithdrawal},
			[]string{"id: 2\nevent: error\ndata: " + withdrawn + "\n\n"},
			[]string{`{"sequence":2,"name":"error","data":` + withdrawn + `}`}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			id := rig.RecordAnswer(t, row.frames...)
			stored := rig.StoredFrames(t, id)
			references := "/references?" + url.Values{"to": {"dispatch://interaction/" + id}}.Encode()
			contract := testserver.NewTourContract(t)
			for _, read := range []struct {
				target, route string
				want          []string
			}{
				{"/api/v2/going-requests/" + id + "/stream", "GET /api/v2/going-requests/{id}/stream", row.stream},
				{"/api/v1" + references, "", row.graph},
				{"/api/v2" + references, "GET /api/v2/references", row.graph},
			} {
				answer := rig.Answer(t, read.target, "", true)
				if read.route != "" {
					contract.Hold(t, testserver.TableRoute(t, read.route), answer)
				}
				body := answer.Body.String()
				for _, want := range read.want {
					if !strings.Contains(body, want) {
						t.Errorf("%s with trees answers\n%s\nwant it to hold\n%s", read.target, body, want)
					}
				}
				var frames []model.GraphFrame
				switch read.route {
				case "":
					frames = apitest.DecodeBody[graph.GraphReferencesReadForTest](t, answer).Node.Frames
				case "GET /api/v2/references":
					frames = apitest.DecodeBody[graph.ReferencesV2ForTest](t, answer).Node.Frames
				default:
					continue
				}
				if last := len(stored) - 1; len(frames) != len(stored) || frames[last].Sequence != stored[last].Sequence || frames[last].Name != stored[last].Name {
					t.Errorf("%s with trees reads as the frames\n%+v\nwant the run's stored frames\n%+v", read.target, frames, stored)
				}
			}
		})
	}
}

func TestAReaderThatConnectsBeforeTheFirstPieceGetsTheTreeOfTheWholeAnswer(t *testing.T) {
	t.Parallel()
	polls := clocktest.New(time.Now())
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held(), GoingStreamPollClock: polls})
	rig := testserver.GoingRoutesRig{Handler: handler, Server: testserver.DirectServer(deps), Database: database}
	id := rig.RecordAnswer(t)

	sink := &apitest.GoingStreamSink{HeaderField: http.Header{}, Flushed: make(chan struct{}, 8)}
	request := httptest.NewRequest(http.MethodGet, "/api/v2/going-requests/"+id+"/stream", nil)
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set("Dispatch-Trees", "1")
	served := make(chan struct{})
	go func() {
		defer close(served)
		handler.ServeHTTP(sink, request)
	}()
	for _, frame := range []going.Event{going.Text("Three "), going.Text("open "), going.Text("children")} {
		polls.AwaitArmedAt(t, "the stream's wait after a poll that read nothing new", polls.Now().Add(apigoing.GoingStreamPollForTest))
		if _, err := apigoing.AppendGoingEventForTest(context.Background(), database.Pool, id, frame); err != nil {
			t.Fatal(err)
		}
		polls.Advance(apigoing.GoingStreamPollForTest)
	}
	polls.AwaitArmedAt(t, "the stream's wait after the last piece", polls.Now().Add(apigoing.GoingStreamPollForTest))
	if _, err := apigoing.EndGoingRunForTest(context.Background(), database.Pool, id, going.End(3, 0)); err != nil {
		t.Fatal(err)
	}
	polls.Advance(apigoing.GoingStreamPollForTest)
	testwait.Receive(t, "the stream's end after the answer's ending", served)

	frames := apitest.StreamedFrames(t, sink.Text())
	requireAnswerTree(t, "the stream of a reader that came first", rig.StoredFrames(t, id), frames,
		answerTreeOf([]string{"Three open children"}))
}

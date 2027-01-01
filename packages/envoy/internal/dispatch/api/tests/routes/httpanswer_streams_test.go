//go:build testhooks

package routes_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/going"
	askrows "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/draftstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingrun"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/httpanswer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func openAnswerStream(t *testing.T, handler http.Handler, bounds httpanswer.Bounds, logger *slog.Logger, path string) (*bufio.Reader, *http.Response, <-chan time.Time) {
	t.Helper()
	server, closed := apitest.AnswerSocketServer(t, handler, httpanswer.Options{Bounds: bounds, Logger: logger})
	response, err := http.ReadResponse(bufio.NewReader(apitest.SendAnswerRequest(t, server, path)), nil)
	if err != nil || response.StatusCode != 200 {
		t.Fatalf("stream %s = %v %v", path, response, err)
	}
	return bufio.NewReader(response.Body), response, closed
}

type frameFlushRecorder struct {
	*httptest.ResponseRecorder
	flushedAfter []int
}

func (w *frameFlushRecorder) Flush() {
	w.flushedAfter = append(w.flushedAfter, strings.Count(w.Body.String(), "\n\n"))
	w.ResponseRecorder.Flush()
}

// TestHTTPAnswerGoingRunStreamFlushesEachFrame proves that the going-run stream flushes each
// frame before it writes the next, so the client gets each frame without waiting for the rest of
// its batch.
func TestHTTPAnswerGoingRunStreamFlushesEachFrame(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	run := apitest.StartCommandBarRun(t, handler, "alice")
	lease, err := goingrun.Claim(t.Context(), database.Pool, "worker", 1)
	if err != nil || lease == nil || lease.ID != run {
		t.Fatalf("claim run: %+v, %v", lease, err)
	}
	if _, err := goingrun.Append(t.Context(), database.Pool, run, lease.LeaseToken, []goingrun.Frame{
		{Name: "text", Data: []byte(`{"text":"first"}`)},
		{Name: "text", Data: []byte(`{"text":"second"}`)},
	}); err != nil {
		t.Fatal(err)
	}
	if res := apitest.DispatchRequest(t, handler, http.MethodPut, apitest.CommandBarRuns+"/"+run+"/state", map[string]string{"state": "stopped"}, "alice"); res.Code != http.StatusOK {
		t.Fatalf("stop run: status=%d body=%s", res.Code, res.Body)
	}
	recorder := &frameFlushRecorder{ResponseRecorder: httptest.NewRecorder()}
	handler.ServeHTTP(recorder, apitest.NewDispatchRequest(t, http.MethodGet, apitest.CommandBarRuns+"/"+run+"/events", nil, "alice"))
	frames := strings.Count(recorder.Body.String(), "\n\n")
	if recorder.Code != http.StatusOK || frames != 3 {
		t.Fatalf("the stopped run's stream = %d with %d frames, want 200 with its two text frames and its end: %s", recorder.Code, frames, recorder.Body)
	}
	for frame := 1; frame <= frames; frame++ {
		if !slices.Contains(recorder.flushedAfter, frame) {
			t.Fatalf("the going-run stream flushed after %v frames, never right after frame %d of %d", recorder.flushedAfter, frame, frames)
		}
	}
}

func TestHTTPAnswerBothGoingStreamsOutliveWholeAndCutBlockedFrames(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"request", "run"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const whole = 50 * time.Millisecond
			const frameBound = 150 * time.Millisecond
			logged := &logtest.Buffer{}
			logger := slog.New(slog.NewTextHandler(logged, nil))
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held(), Logger: logger})
			var path, id string
			if name == "request" {
				run, err := api.ServerRecordGoingRequestForTest(served, t.Context(), apitest.GoingAsker, "", "a transport answer")
				if err != nil {
					t.Fatal(err)
				}
				id, path = run.ID, "/api/v2/going-requests/"+run.ID+"/stream"
			} else {
				id = apitest.StartCommandBarRun(t, handler, "alice")
				path = apitest.CommandBarRuns + "/" + id + "/events"
			}
			appendFrame := func(text string) {
				t.Helper()
				if name == "request" {
					if _, err := apiMoveGoing.AppendGoingEventForTest(t.Context(), database.Pool, id, going.Text(text)); err != nil {
						t.Fatal(err)
					}
					return
				}
				data, err := json.Marshal(map[string]string{"text": text})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := database.Pool.Exec(t.Context(), `insert into going_run_events(run_id, sequence, name, data) values ($1, coalesce((select max(sequence)+1 from going_run_events where run_id=$1),1), 'reply', $2::jsonb)`, id, data); err != nil {
					t.Fatal(err)
				}
				served.GoingRunEvents.Notify(id)
			}
			appendFrame("healthy frame")
			observed, frameWrites := observeLargeFrameWrite(handler)
			reader, response, closed := openAnswerStream(t, observed, httpanswer.Bounds{Whole: whole, EventFrame: frameBound}, logger, path)
			until := time.Now().Add(3 * whole)
			for time.Now().Before(until) {
				for {
					line, err := reader.ReadString('\n')
					if err != nil {
						t.Fatalf("healthy stream cut: %v", err)
					}
					if strings.HasPrefix(line, "data: ") {
						break
					}
				}
				appendFrame("healthy frame")
			}
			appendFrame(strings.Repeat("x", largeFrame))
			requireBlockedFrameCut(t, "the going "+name+" stream", frameBound, frameWrites, closed)
			if _, err := io.Copy(io.Discard, response.Body); err == nil {
				t.Fatal("blocked stream unexpectedly completed")
			}
			if !strings.Contains(logged.String(), "cut=write_deadline") || !strings.Contains(logged.String(), "aborted=true") {
				t.Fatalf("going stream deadline row = %s", logged.String())
			}
		})
	}
}

const largeFrame = 8 << 20

type largeFrameWriteObserver struct {
	http.ResponseWriter
	started chan<- time.Time
}

func (w *largeFrameWriteObserver) Write(body []byte) (int, error) {
	if len(body) >= largeFrame {
		w.started <- time.Now()
	}
	return w.ResponseWriter.Write(body)
}

func (w *largeFrameWriteObserver) FlushError() error {
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *largeFrameWriteObserver) Flush() { _ = w.FlushError() }

func (w *largeFrameWriteObserver) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func observeLargeFrameWrite(handler http.Handler) (http.Handler, <-chan time.Time) {
	started := make(chan time.Time, 1)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(&largeFrameWriteObserver{ResponseWriter: w, started: started}, r)
	}), started
}

func requireBlockedFrameCut(t *testing.T, stream string, frameBound time.Duration, writes, closed <-chan time.Time) {
	t.Helper()
	started := testwait.Receive(t, stream+"'s large frame to reach its response write", writes)
	cutWithin := frameBound + time.Second
	expired := time.NewTimer(time.Until(started.Add(cutWithin)))
	defer expired.Stop()
	var ended time.Time
	select {
	case ended = <-closed:
	case <-expired.C:
		select {
		case ended = <-closed:
		default:
			t.Fatalf("%s did not cut its blocked frame within %s of its write", stream, cutWithin)
		}
	}
	if elapsed := ended.Sub(started); elapsed > cutWithin {
		t.Fatalf("%s cut its blocked frame after %s, want within %s of its write", stream, elapsed, cutWithin)
	}
}

// A model-draft stream is an event stream: a reader that keeps reading is not cut at the
// whole-answer bound, nor by a pause between frames longer than the frame bound, and gets the end
// frame, and a reader that stops is cut within the frame bound.
func TestHTTPAnswerModelDraftStreamOutlivesWholeAndCutsABlockedFrame(t *testing.T) {
	t.Parallel()
	const whole = 300 * time.Millisecond
	const frameBound = 500 * time.Millisecond
	bounds := httpanswer.Bounds{Whole: whole, EventFrame: frameBound}
	logged := &logtest.Buffer{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	rig := testserver.NewRewriteRigWith(t, []string{"steer"}, apitest.RewriteRigOptions{Logger: logger})
	steady, blocked := rig.Ask(apitest.RewriteQuestion), rig.Ask(apitest.RewriteQuestion)
	rig.PressStopped(steady)
	setDraft := func(id, text string) {
		t.Helper()
		if _, err := rig.Database.Pool.Exec(t.Context(), `update ask_rewrites set draft = $2 where ask_id = $1::uuid`, id, text); err != nil {
			t.Fatal(err)
		}
	}
	readFrame := func(reader *bufio.Reader) string {
		t.Helper()
		var block strings.Builder
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("the draft stream was cut before its next frame: %v", err)
			}
			if line == "\n" {
				return apitest.StreamFrames(block.String())[0]
			}
			block.WriteString(line)
		}
	}
	path := func(id string) string { return "/api/v2/asks/" + id + "/rewrites/stream" }

	setDraft(steady, "draft 0")
	reader, _, _ := openAnswerStream(t, rig.Handler, bounds, logger, path(steady))
	until := time.Now().Add(3 * whole)
	for n := 1; ; n++ {
		if frame := readFrame(reader); !strings.HasPrefix(frame, "draft ") {
			t.Fatalf("frame %d of the steady stream = %q, want a draft", n, frame)
		}
		if !time.Now().Before(until) {
			break
		}
		setDraft(steady, fmt.Sprintf("draft %d", n))
	}
	paused := time.NewTimer(frameBound + draftstream.Poll)
	defer paused.Stop()
	<-paused.C
	setDraft(steady, "the draft after a pause")
	if frame := readFrame(reader); frame != `draft {"body":"the draft after a pause"}` {
		t.Fatalf("the steady stream's frame after a pause longer than its frame bound = %q, want the new draft", frame)
	}
	rig.AgeHeartbeat(steady, askrows.RewriteHeartbeatLapse+time.Second)
	if frame := readFrame(reader); frame != "end {}" {
		t.Fatalf("the steady stream's frame after its run stopped = %q, want the end frame", frame)
	}

	rig.PressStopped(blocked)
	setDraft(blocked, "draft 0")
	observed, frameWrites := observeLargeFrameWrite(rig.Handler)
	reader, response, closed := openAnswerStream(t, observed, bounds, logger, path(blocked))
	if frame := readFrame(reader); !strings.HasPrefix(frame, "draft ") {
		t.Fatalf("the blocked stream's first frame = %q, want a draft", frame)
	}
	setDraft(blocked, strings.Repeat("x", largeFrame))
	requireBlockedFrameCut(t, "the draft stream", frameBound, frameWrites, closed)
	if _, err := io.Copy(io.Discard, response.Body); err == nil {
		t.Fatal("the blocked draft stream unexpectedly completed")
	}
	rows := 0
	for _, line := range strings.Split(logged.String(), "\n") {
		if !strings.Contains(line, `msg="dispatch: request"`) || !strings.Contains(line, " path="+path(blocked)+" ") {
			continue
		}
		rows++
		if !strings.Contains(line, "status=200") || !strings.Contains(line, "cut=write_deadline") || !strings.Contains(line, "aborted=true") {
			t.Fatalf("the draft stream's deadline row = %s", line)
		}
	}
	if rows != 1 {
		t.Fatalf("the blocked draft stream has %d access rows, want one: %s", rows, logged.String())
	}
}

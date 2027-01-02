//go:build testhooks

package going_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	dispatchtext "github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const goingModelBearer = "going-test-bearer"

func newGoingModelAnswerer(t *testing.T, replies ...goingtest.Reply) (*going.Answerer, *goingtest.Model) {
	t.Helper()
	model := goingtest.NewModel(t, replies...)
	answerer, err := going.NewAnswerer(going.AnswererConfig{Model: agentloop.Model{
		Endpoint: agentloop.Endpoint{
			Kind:    agentloop.OpenAIChat,
			BaseURL: model.URL + "/openai/v1",
			Token:   func(context.Context) (string, error) { return goingModelBearer, nil },
		},
		ID: "going-test-deployment",
	}})
	if err != nil {
		t.Fatalf("build the answerer: %v", err)
	}
	return answerer, model
}

type liveGoingFrame struct {
	name string
	data string
}

type liveGoingStream struct {
	reads  <-chan liveGoingRead
	frames []liveGoingFrame
}

type liveGoingRead struct {
	frame liveGoingFrame
	err   error
}

func openLiveGoingStream(t *testing.T, server *httptest.Server, id, login string) *liveGoingStream {
	t.Helper()
	ctx := t.Context()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/v2/going-requests/"+id+"/stream", nil)
	if err != nil {
		t.Fatalf("build the stream request: %v", err)
	}
	request.Header.Set("X-Dispatch-User", login)
	reads := make(chan liveGoingRead)
	go func() {
		send := func(read liveGoingRead) bool {
			select {
			case reads <- read:
				return true
			case <-ctx.Done():
				return false
			}
		}
		response, err := server.Client().Do(request)
		if err != nil {
			send(liveGoingRead{err: fmt.Errorf("open the stream: %w", err)})
			return
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			send(liveGoingRead{err: fmt.Errorf("stream: status=%d", response.StatusCode)})
			return
		}
		var frame liveGoingFrame
		reader := bufio.NewReader(response.Body)
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				send(liveGoingRead{err: err})
				return
			}
			switch line = strings.TrimSuffix(line, "\n"); {
			case line == "":
				if frame.name != "" && !send(liveGoingRead{frame: frame}) {
					return
				}
				frame = liveGoingFrame{}
			case strings.HasPrefix(line, "event: "):
				frame.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				frame.data = strings.TrimPrefix(line, "data: ")
			}
		}
	}()
	return &liveGoingStream{reads: reads}
}

func (s *liveGoingStream) Next(t *testing.T, what string) liveGoingRead {
	t.Helper()
	read := testwait.Receive(t, what, s.reads)
	if read.err == nil {
		s.frames = append(s.frames, read.frame)
	}
	return read
}

func (s *liveGoingStream) until(t *testing.T, name, what string) liveGoingFrame {
	t.Helper()
	for {
		read := s.Next(t, what)
		if read.err != nil {
			t.Fatalf("the stream stopped after %d frames %v (%v) before %s", len(s.frames), goingFrameNames(s.frames), read.err, what)
		}
		if read.frame.name == name {
			return read.frame
		}
	}
}

func (s *liveGoingStream) rest(t *testing.T) []liveGoingFrame {
	t.Helper()
	for {
		read := s.Next(t, fmt.Sprintf("frame %d of the stream, or its end", len(s.frames)+1))
		if read.err != nil {
			if len(s.frames) == 0 || !(going.Event{Name: s.frames[len(s.frames)-1].name}).Terminal() {
				t.Fatalf("the stream stopped after %d frames (%v), want it to end on its terminal frame", len(s.frames), read.err)
			}
			return s.frames
		}
	}
}

func answerText(t *testing.T, frames []liveGoingFrame) string {
	t.Helper()
	var out strings.Builder
	for _, frame := range frames {
		if frame.name != contracts.GoingEventText {
			continue
		}
		var data struct {
			Text string `json:"text"`
		}
		decodeGoingFrameData(t, frame, &data)
		out.WriteString(data.Text)
	}
	return out.String()
}

func decodeGoingFrameData(t *testing.T, frame liveGoingFrame, value any) {
	t.Helper()
	if err := json.Unmarshal([]byte(frame.data), value); err != nil {
		t.Fatalf("decode the %s frame %s: %v", frame.name, frame.data, err)
	}
}

func firstGoingFrame(t *testing.T, frames []liveGoingFrame, name string) liveGoingFrame {
	t.Helper()
	for _, frame := range frames {
		if frame.name == name {
			return frame
		}
	}
	t.Fatalf("the stream holds no %s frame, only %v", name, goingFrameNames(frames))
	return liveGoingFrame{}
}

func goingFrameNames(frames []liveGoingFrame) []string {
	names := make([]string, len(frames))
	for index, frame := range frames {
		names[index] = frame.name
	}
	return names
}

// The whole answer, end to end, with the answerer a deployment runs: Dispatch's own search and
// stored text reach the model, and what the model writes reaches a reader as the stream's frames.
// The item the answer links is named as an item frame carrying that item's own href, the link's
// visible text reaches the reader in the text frames while no byte of its target does, and the
// text the model was given is the item's own stored text - goingItemText's, the text search
// ranked.
//
// The reader here is a real connection, because what it proves is a matter of order and not only
// of bytes: the model is held after the frames that write the answer's first words until this
// test has read those words from the stream (goingtest.Reply.Hold), so they were readable while
// the model still had the rest to write. A recorder would buffer the whole response and say
// nothing about what reached a reader before the run ended.
func TestGoingAnswersFromWhatDispatchHoldsWhileTheModelIsStillWriting(t *testing.T) {
	t.Parallel()
	const project = "GOA"
	const issueKey = project + "-1"
	const href = "/issues/" + issueKey
	const linkText = "The pelican migration"
	link := "[" + linkText + "](1)"
	held := make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	answerer, model := newGoingModelAnswerer(t, goingtest.Reply{
		Final: &goingtest.Final{
			Answer: "The pelicans arrive in spring, and the note Dispatch holds says so: " + link + ".",
		},
		Chunk:     6,
		HoldAfter: 5,
		Hold:      held,
	})
	rig := newGoingRoutesRig(t, answerer)
	seededKey, issueTitle := testserver.SeedGoingProject(t, rig.Handler, project)
	if seededKey != issueKey {
		t.Fatalf("the seeded issue is %s, want %s: the model's reply links that href", seededKey, issueKey)
	}
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	testcleanup.Add(t, release)

	const words = "what is the pelican migration?"
	response := rig.Ask(t, "alice", map[string]any{"words": words, "project": project})
	if response.Code != http.StatusCreated {
		t.Fatalf("ask: status=%d body=%s", response.Code, response.Body.String())
	}
	run := apitest.DecodeBody[apitest.AskedRun](t, response)

	stream := openLiveGoingStream(t, server, run.ID, "alice")
	stream.until(t, contracts.GoingEventText, "the answer's first text frame, while the model holds the rest of its reply")
	release()
	frames := stream.rest(t)
	ended := frames[len(frames)-1]
	if ended.name != contracts.GoingEventEnd {
		t.Fatalf("the stream ended with %s %s, want %s: %v", ended.name, ended.data, contracts.GoingEventEnd, goingFrameNames(frames))
	}

	item := firstGoingFrame(t, frames, contracts.GoingEventItem)
	var cited struct {
		ID    string `json:"id"`
		Href  string `json:"href"`
		Kind  string `json:"kind"`
		Title string `json:"title"`
		Owner struct {
			Kind  string `json:"kind"`
			Key   string `json:"key"`
			Title string `json:"title"`
		} `json:"owner"`
	}
	decodeGoingFrameData(t, item, &cited)
	if cited.Kind != "issue" || cited.ID != issueKey || cited.Href != href || cited.Title != issueTitle {
		t.Errorf("the item frame is %+v, want the seeded issue (issue %s %s %q)", cited, issueKey, href, issueTitle)
	}
	if cited.Owner.Kind != "issue" || cited.Owner.Key != issueKey || cited.Owner.Title != issueTitle {
		t.Errorf("the item frame's owner is %+v, want the seeded issue %s %q", cited.Owner, issueKey, issueTitle)
	}
	answer := answerText(t, frames)
	if !strings.Contains(answer, linkText) {
		t.Errorf("the answer reads %q, want the linked item's own text %q in it", answer, linkText)
	}
	if strings.Contains(answer, href) || strings.Contains(answer, "](") {
		t.Errorf("the answer reads %q, want no target and no link syntax: the item frame is the link", answer)
	}
	for _, unwanted := range []string{contracts.GoingEventChanged, contracts.GoingEventError, contracts.GoingEventNone} {
		for _, frame := range frames {
			if frame.name == unwanted {
				t.Errorf("the stream holds a %s frame (%s), want the answer kept as the model wrote it", unwanted, frame.data)
			}
		}
	}

	requests := model.Requests()
	if len(requests) != 1 {
		t.Fatalf("the model served %d calls, want the one this answer needed", len(requests))
	}
	var asked string
	for _, message := range requests[0].Messages {
		if message.Role == "user" {
			asked = message.Content
		}
	}
	if frame := "\nid: " + issueKey + "\ntitle: " + issueTitle + "\nref: 1\n"; !strings.Contains(asked, words) ||
		!strings.Contains(asked, frame) || strings.Contains(asked, href) {
		t.Fatalf("the model was asked %q, want the question and the issue named as reference 1 (%q), with no href", asked, frame)
	}
	stored, _, err := apigoing.GoingItemTextForTest(context.Background(),
		rig.Database.Pool, goingTestViewer, []going.Hit{{Kind: "issue", ID: issueKey}}, contracts.GoingHitRuneMax)
	if err != nil {
		t.Fatalf("read the issue's stored text: %v", err)
	}
	body := stored["issue:"+issueKey]
	if strings.TrimSpace(body.Passage+body.Fields) == "" {
		t.Fatalf("the seeded issue holds no stored text, so there is nothing to have shown the model")
	}
	if text := body.Passage + "\n" + body.Fields; !strings.Contains(asked, text) {
		t.Errorf("the model was given %q, want the issue's own stored text %q within it", asked, text)
	}
}

// TestTheEndFrameCountsTheItemsTheModelWasGiven: the end frame's given is the number of items the
// run gave its model, and its items the number the answer linked, so the card can say what it read
// also when the answer links only some of those items, or none.
func TestTheEndFrameCountsTheItemsTheModelWasGiven(t *testing.T) {
	t.Parallel()
	const seeded = 12
	for _, tc := range []struct {
		name    string
		project string
		answer  string
		items   int
	}{
		{"two of the twelve linked", "GVA", "The census counts herons [here](1) and egrets [there](2).", 2},
		{"none of the twelve linked", "GVB", "The census counts herons and egrets.", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			answerer, model := newGoingModelAnswerer(t, goingtest.Reply{Final: &goingtest.Final{Answer: tc.answer}})
			rig := newGoingRoutesRig(t, answerer)
			if created := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/projects", map[string]any{
				"key": tc.project, "name": tc.project + " project",
			}, "alice"); created.Code != http.StatusCreated {
				t.Fatalf("create project %s: status=%d body=%s", tc.project, created.Code, created.Body.String())
			}
			for n := 1; n <= seeded; n++ {
				issue := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues", map[string]any{
					"project": tc.project, "title": fmt.Sprintf("Bird census note %d", n),
				}, "alice")
				if issue.Code != http.StatusCreated {
					t.Fatalf("create issue %d in %s: status=%d body=%s", n, tc.project, issue.Code, issue.Body.String())
				}
			}
			response := rig.Ask(t, "alice", map[string]any{"words": "what does the bird census say?", "project": tc.project})
			if response.Code != http.StatusCreated {
				t.Fatalf("ask: status=%d body=%s", response.Code, response.Body.String())
			}
			frames := rig.AwaitTerminal(t, apitest.DecodeBody[apitest.AskedRun](t, response).ID)
			last := frames[len(frames)-1]
			_, data, ended := strings.Cut(last, " "+contracts.GoingEventEnd+" ")
			if !ended {
				t.Fatalf("the run ended with %q, want its end frame: %v", last, frames)
			}
			var end struct {
				Items int  `json:"items"`
				Given *int `json:"given"`
			}
			if err := json.Unmarshal([]byte(data), &end); err != nil {
				t.Fatalf("decode the end frame %s: %v", data, err)
			}
			requests := model.Requests()
			if len(requests) != 1 {
				t.Fatalf("the model served %d calls, want the one this answer needed", len(requests))
			}
			var asked string
			for _, message := range requests[0].Messages {
				if message.Role == "user" {
					asked = message.Content
				}
			}
			if shown := strings.Count(asked, "\n--- item\n"); shown != seeded {
				t.Fatalf("the model was given %d items, want the %d seeded issues: %q", shown, seeded, asked)
			}
			if end.Given == nil || *end.Given != seeded || end.Items != tc.items {
				t.Errorf("the end frame is %s, want given %d (the items the model was given) and items %d (the items the answer linked)",
					data, seeded, tc.items)
			}
		})
	}
}

func TestShortCardRunsAreOnlyServedOnV2(t *testing.T) {
	t.Parallel()
	rig := newGoingRoutesRig(t, &fakeAnswerer{frames: []going.Event{
		going.Text("The ferry left."), going.End(3, 0),
	}})
	question := map[string]any{"words": "When did the ferry leave?"}
	v2 := apitest.KeyedRequest(t, rig.Handler, http.MethodPost, "/api/v2/going-requests", question, "alice", "card-v2-only")
	if v2.Code != http.StatusCreated {
		t.Fatalf("v2 create: status=%d body=%s, want 201", v2.Code, v2.Body.String())
	}
	id := apitest.DecodeBody[apitest.AskedRun](t, v2).ID
	rig.AwaitTerminal(t, id)
	v2Stream := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/going-requests/"+id+"/stream", nil, "alice")
	if v2Stream.Code != http.StatusOK || !strings.Contains(v2Stream.Body.String(), "The ferry left.") {
		t.Fatalf("v2 stream: status=%d body=%s, want completed ferry answer", v2Stream.Code, v2Stream.Body.String())
	}
	v1 := apitest.KeyedRequest(t, rig.Handler, http.MethodPost, "/api/v1/going/requests", question, "alice", "card-v1-retired")
	if v1.Code != http.StatusNotFound {
		t.Errorf("v1 create: status=%d, want 404", v1.Code)
	}
	v1Stream := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/going/requests/"+id+"/stream", nil, "alice")
	if v1Stream.Code != http.StatusNotFound {
		t.Errorf("v1 stream: status=%d, want 404", v1Stream.Code)
	}
}

// One key, one run (INFRA-258): the same POST sent twice under one Idempotency-Key records one
// question and answers that one run's id both times, the repeat replayed from the key rather than
// run again, so a double press or a client's retry never starts a second answer.
//
// A key holds nothing of the answer: this POST's answer is the run row, which is small enough to
// keep, and the frames of the answer are read from a GET of their own, so the key keeps no part of
// what the model wrote and the repeat is not ANSWER_NOT_KEPT.
func TestGoingRequestUnderOneKeyRecordsOneRun(t *testing.T) {
	t.Parallel()
	answerer := &fakeAnswerer{frames: []going.Event{
		going.Text("Once, "), going.Text("and only once."), going.End(4, 0),
	}}
	rig := newGoingRoutesRig(t, answerer)
	question := map[string]any{"words": "how many runs does one key make?"}
	const key = "going-one-key-one-run"

	first := apitest.KeyedRequest(t, rig.Handler, http.MethodPost, "/api/v2/going-requests", question, "alice", key)
	if first.Code != http.StatusCreated || apitest.Replayed(first) {
		t.Fatalf("the first ask: status=%d replayed=%v body=%s, want a 201 that ran", first.Code, apitest.Replayed(first), first.Body.String())
	}
	run := apitest.DecodeBody[apitest.AskedRun](t, first)
	frames := rig.AwaitTerminal(t, run.ID)

	repeat := apitest.KeyedRequest(t, rig.Handler, http.MethodPost, "/api/v2/going-requests", question, "alice", key)
	if repeat.Code != first.Code || repeat.Body.String() != first.Body.String() || !apitest.Replayed(repeat) {
		t.Fatalf("the repeat: %d %s replayed=%v, want the first answer %d %s replayed",
			repeat.Code, repeat.Body.String(), apitest.Replayed(repeat), first.Code, first.Body.String())
	}
	if again := apitest.DecodeBody[apitest.AskedRun](t, repeat); again.ID != run.ID {
		t.Fatalf("the repeat answered run %s, want the first run %s", again.ID, run.ID)
	}
	var runs int
	if err := rig.Database.Pool.QueryRow(context.Background(), `select count(*) from going_requests`).Scan(&runs); err != nil {
		t.Fatalf("count the recorded runs: %v", err)
	}
	if runs != 1 {
		t.Fatalf("%d runs were recorded, want one: the repeat is answered from the key, never run again", runs)
	}
	if asked, _, _ := answerer.Read(); len(asked) != 1 {
		t.Fatalf("the answerer was asked %v, want the one question", asked)
	}

	for _, body := range []string{first.Body.String(), repeat.Body.String()} {
		if strings.Contains(body, "Once, ") || strings.Contains(body, contracts.GoingEventText) {
			t.Errorf("the POST answered %s, want the run row with no part of the answer in it", body)
		}
	}
	if code := repeat.Header().Get(contracts.IdempotencyKeyHeader); code != key {
		t.Errorf("the repeat echoed %s = %q, want the key it was judged under", contracts.IdempotencyKeyHeader, key)
	}
	if strings.Contains(repeat.Body.String(), contracts.IdempotencyAnswerNotKept) {
		t.Errorf("the repeat answered %s, want the kept answer: this POST's own is a few hundred bytes", repeat.Body.String())
	}
	want := []string{
		`1 text {"text":"Once, "}`,
		`2 text {"text":"and only once."}`,
		`3 end {"items":0,"words":4}`,
	}
	if strings.Join(frames, "\n") != strings.Join(want, "\n") {
		t.Fatalf("the one run holds\n%s\nwant\n%s", strings.Join(frames, "\n"), strings.Join(want, "\n"))
	}
	stream := rig.Stream(t, run.ID, "alice", "")
	if stream.Code != http.StatusOK || !strings.Contains(stream.Body.String(), "and only once.") {
		t.Fatalf("the stream of the keyed run: status=%d body=%q, want the answer's own frames", stream.Code, stream.Body.String())
	}
}

// TestGoingAnswerWritesOneBarCardRecord: a run of the answer route logs one run record
// (modelrun.Log) once the answerer returns, beside the records of Rewrite and Define: its aid is
// bar-card, and it names the run, the build this server was built from, that the run answered,
// and the tokens the provider reported its model call used. It holds no first piece and no queue
// time, which a card's run does not measure.
func TestGoingAnswerWritesOneBarCardRecord(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	answerer, _ := newGoingModelAnswerer(t, goingtest.Reply{
		Final: &goingtest.Final{Answer: "The pelicans arrive in spring: [ARZ-1](/issues/ARZ-1)."},
		Usage: json.RawMessage(`{"prompt_tokens":1200,"completion_tokens":40,"total_tokens":1240}`),
	})
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Answerer: answerer, Clock: clocktest.Held(), Logger: logger, BuildCommit: "3482759d",
	})
	rig := testserver.GoingRoutesRig{Handler: handler, Server: testserver.DirectServer(deps), Database: database}
	if key, _ := testserver.SeedGoingProject(t, handler, "ARZ"); key != "ARZ-1" {
		t.Fatalf("the seeded issue is %s, want ARZ-1", key)
	}
	response := rig.Ask(t, "alice", map[string]any{"words": "what is the pelican migration?", "project": "ARZ"})
	if response.Code != http.StatusCreated {
		t.Fatalf("ask: status=%d body=%s", response.Code, response.Body.String())
	}
	run := apitest.DecodeBody[apitest.AskedRun](t, response)
	frames := rig.AwaitTerminal(t, run.ID)
	api.ServerDetachedForTest(served).Wait()
	records := apitest.RunRecords(t, logged, "bar-card")
	want := map[string]string{"run": run.ID, "build": "3482759d", "outcome": "answered", "input_tokens": "1200", "output_tokens": "40"}
	if len(records) != 1 {
		t.Fatalf("the run %s ended %v and logged the bar-card records %v, want one", run.ID, frames, records)
	}
	for field, value := range want {
		if records[0][field] != value {
			t.Errorf("the bar-card record's %s is %q, want %q: %v", field, records[0][field], value, records[0])
		}
	}
	for _, unmeasured := range []string{"first_piece_ms", "queued_ms"} {
		if value, held := records[0][unmeasured]; held {
			t.Errorf("the bar-card record holds %s=%s, which a card's run does not measure: %v", unmeasured, value, records[0])
		}
	}
}

// TestTheBarCardRecordCountsThinkingTokens: the bar-card record counts the reasoning tokens the
// provider reported, and carries the card's own observations: its model calls and searches, its
// first call's prompt tokens with those served from the cache, and each seed body's characters. A
// provider that reports no reasoning gives a record with no thinking_tokens at all, never a 0.
func TestTheBarCardRecordCountsThinkingTokens(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, usage, thinking string
	}{
		{"reported", `{"prompt_tokens":1200,"completion_tokens":130,"total_tokens":1330,"prompt_tokens_details":{"cached_tokens":800},"completion_tokens_details":{"reasoning_tokens":90}}`, "90"},
		{"not reported", `{"prompt_tokens":1200,"completion_tokens":40,"total_tokens":1240,"prompt_tokens_details":{"cached_tokens":800}}`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			logged, logger := apitest.ServerLog()
			answerer, _ := newGoingModelAnswerer(t, goingtest.Reply{
				Final: &goingtest.Final{Answer: "The pelicans arrive in spring: [ARZ-1](/issues/ARZ-1)."},
				Usage: json.RawMessage(c.usage),
			})
			handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				Answerer: answerer, Clock: clocktest.Held(), Logger: logger, BuildCommit: "3482759d",
			})
			rig := testserver.GoingRoutesRig{Handler: handler, Server: testserver.DirectServer(deps), Database: database}
			testserver.SeedGoingProject(t, handler, "ARZ")
			response := rig.Ask(t, "alice", map[string]any{"words": "what is the pelican migration?", "project": "ARZ"})
			if response.Code != http.StatusCreated {
				t.Fatalf("ask: status=%d body=%s", response.Code, response.Body.String())
			}
			run := apitest.DecodeBody[apitest.AskedRun](t, response)
			rig.AwaitTerminal(t, run.ID)
			api.ServerDetachedForTest(served).Wait()
			records := apitest.RunRecords(t, logged, "bar-card")
			if len(records) != 1 {
				t.Fatalf("the run logged the bar-card records %v, want one", records)
			}
			record := records[0]
			if got, logged := record["thinking_tokens"]; got != c.thinking || logged != (c.thinking != "") {
				t.Errorf("the record's thinking_tokens is %q (logged %t), want %q: %v", got, logged, c.thinking, record)
			}
			for field, value := range map[string]string{
				"model_calls": "1", "searches": "1", "first_call_input_tokens": "400", "first_call_cache_read_tokens": "800",
				"first_call_cache_write_tokens": "0",
			} {
				if record[field] != value {
					t.Errorf("the record's %s is %q, want %q: %v", field, record[field], value, record)
				}
			}
			if record["seed_body_chars"] == "" {
				t.Errorf("the record names no seed body sizes: %v", record)
			}
		})
	}
}

// TestGoingAnswerEndedUnderItsAnswerKeepsItsTokens: a run that a reader ends under its answer, as
// one past ends_at by goingRunEndingGrace does, stores none of the answer's frames, so the
// answerer returns on the failed write and tells the route no outcome. Its one bar-card record is
// failed, and it still carries the tokens the provider reported for the model call the run made:
// the record counts the run's model calls on every path, as Rewrite's and Define's records do
// (modelAidRecord).
//
// A provider reports a call's tokens at the end of its reply, and watchShortCard cancels the call
// once it reads the run ended, so a call it cancels carries only what had arrived by then: often
// none. The row therefore ends the run in a transaction that it commits once the answer's own
// write waits on the run's node. That write follows the whole reply, and the watcher reads the
// ending only after the commit.
func TestGoingAnswerEndedUnderItsAnswerKeepsItsTokens(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	hold := make(chan struct{})
	answerer, model := newGoingModelAnswerer(t, goingtest.Reply{
		Final: &goingtest.Final{Answer: "Dispatch holds no answer to that question."},
		Usage: json.RawMessage(`{"prompt_tokens":1200,"completion_tokens":40,"total_tokens":1240}`),
		Chunk: 100_000, Hold: hold, HoldAfter: 1,
	})
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Answerer: answerer, Clock: clocktest.Held(), Logger: logger, BuildCommit: "3482759d",
	})
	rig := testserver.GoingRoutesRig{Handler: handler, Server: testserver.DirectServer(deps), Database: database}
	if created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": "ZQD", "name": "ZQD project"}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project ZQD: status=%d body=%s", created.Code, created.Body.String())
	}
	response := rig.Ask(t, "alice", map[string]any{"words": "zzqx frobnicate quuxle", "project": "ZQD"})
	if response.Code != http.StatusCreated {
		t.Fatalf("ask: status=%d body=%s", response.Code, response.Body.String())
	}
	run := apitest.DecodeBody[apitest.AskedRun](t, response)
	testwait.Eventually(t, "the model call to be out", func() bool { return model.Calls() >= 1 })
	ending, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the run's ending: %v", err)
	}
	testcleanup.Add(t, func() { _ = ending.Rollback(context.Background()) })
	if _, err := apigoing.EndGoingRunForTest(t.Context(), ending, run.ID, going.Fault(contracts.GoingErrorAnswerDidNotArrive)); err != nil {
		t.Fatalf("end the run under its answer: %v", err)
	}
	close(hold)
	storetest.WaitForLockWaiters(t, ending, 1)
	if err := ending.Commit(t.Context()); err != nil {
		t.Fatalf("commit the run's ending: %v", err)
	}
	testwait.Returns(t, "the detached run to return", api.ServerDetachedForTest(served).Wait)
	records := apitest.RunRecords(t, logged, "bar-card")
	if len(records) != 1 || records[0]["outcome"] != "failed" || records[0]["input_tokens"] != "1200" || records[0]["output_tokens"] != "40" {
		t.Fatalf("the run ended under its answer logged the bar-card records %v, want one failed record with the call's 1200 input and 40 output tokens", records)
	}
}

func TestAStoredAnswerLeavesOutTheJSONOfABlockTheRunDrew(t *testing.T) {
	t.Parallel()
	var block any
	if err := json.Unmarshal([]byte(`{"kind":"chart","title":"By status"}`), &block); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, answer, want string }{
		{"on lines of its own", "Open work:\n\n```json\n{\"kind\": \"chart\",\n \"title\": \"By status\"}\n```\n\nAsk Ana first.", ""},
		{"in a quote", "Open work:\n\n> ```json\n> {\"kind\": \"chart\",\n>  \"title\": \"By status\"}\n> ```\n\nAsk Ana first.", ""},
		{"other JSON", "Send:\n\n> ```json\n> {\"kind\": \"table\"}\n> ```\n", "Send:\n\n> ```json\n> {\"kind\": \"table\"}\n> ```\n"},
		{"an unquoted greater-than is not a container", "Send:\n\n```json\n> {\"kind\":\"chart\",\"title\":\"By status\"}\n```\n\nAsk Ana first.", "Send:\n\n```json\n> {\"kind\":\"chart\",\"title\":\"By status\"}\n```\n\nAsk Ana first."},
		{"a greater-than inside a quoted body is not a second container", "Send:\n\n> ```json\n> > {\"kind\":\"chart\",\"title\":\"By status\"}\n> ```\n\nAsk Ana first.", "Send:\n\n> ```json\n> > {\"kind\":\"chart\",\"title\":\"By status\"}\n> ```\n\nAsk Ana first."},
		{"invalid JSON", "Send:\n\n```json\n{\"kind\":\"chart\",\n```\n\nAsk Ana first.", "Send:\n\n```json\n{\"kind\":\"chart\",\n```\n\nAsk Ana first."},
		{"an open draw block that also holds words", "Open work:\n\n```draw\n{\"kind\":\"chart\"}\nAsk Ana first.", "Open work:\n\n```draw\n{\"kind\":\"chart\"}\nAsk Ana first."},
		{"an open draw block in a quote that also holds words", "Open work:\n\n> ```draw\n> {\"kind\":\"chart\"}\n> Ask Ana first.", "Open work:\n\n> ```draw\n> {\"kind\":\"chart\"}\n> Ask Ana first."},
		{"a no-break space behind the closing marks of a draw block", "Open work:\n\n```draw\n{\"kind\":\"chart\"}\n```\u00a0\nAsk Ana first.", "Open work:\n\n```draw\n{\"kind\":\"chart\"}\n```\u00a0\nAsk Ana first."},
		{"an open draw block that holds JSON alone", "Open work:\n\n> ```draw\n> {\"kind\":\"chart\"}\n\nAsk Ana first.", ""},
		{"an open draw block that holds two JSON values", "Open work:\n\n> ```draw\n> {\"kind\":\"chart\"}\n> {\"kind\":\"metric\"}\n\nAsk Ana first.", ""},
		{"an open draw block whose JSON is cut off", "Open work:\n\n> ```draw\n> {\"kind\":\"chart\",\n\nAsk Ana first.", ""},
	} {
		got, err := apigoing.GoingStoredAnswerForTest(c.answer, apigoing.GoingRunResultsFieldsForTest{Drawn: true, Blocks: []any{block}})
		if err != nil {
			t.Fatal(err)
		}
		if c.want != "" {
			if got != c.want {
				t.Errorf("%s: goingStoredAnswer(%q) = %q, want %q", c.name, c.answer, got, c.want)
			}
			continue
		}
		if strings.Contains(got, "```") || strings.Contains(got, `"kind"`) || strings.Contains(got, `"title"`) {
			t.Errorf("%s: drawn JSON remains: %q", c.name, got)
		}
		ranges := dispatchtext.CodeRanges(got)
		for _, prose := range []string{"Open work:", "Ask Ana first."} {
			if at := strings.Index(got, prose); at < 0 || strings.Count(got, prose) != 1 || dispatchtext.InCode(ranges, at) {
				t.Errorf("%s: retained prose changed: %q in %q", c.name, prose, got)
			}
		}
	}
	for _, c := range []struct {
		name, answer string
		code         string
		notDrawn     bool
		rules        int
	}{
		{"nested list and quote markers", "> 10. > ```json\n>     > {\"kind\":\"chart\",\"title\":\"By status\"}\n>     > ```\n>     > Ask Ana first.", "", false, 0},
		{"an open JSON fence ends with its quote", "> ```json\n> {\"kind\":\"chart\",\"title\":\"By status\"}\nAsk Ana first.", "", false, 0},
		{"an open JSON fence ends with its list", "10. ```json\n    {\"kind\":\"chart\",\"title\":\"By status\"}\nAsk Ana first.", "", false, 0},
		{"a byte order mark before a removed list head", "\ufeff- > ```json\n  > {\"kind\":\"chart\",\"title\":\"By status\"}\n  > ```\n  > Ask Ana first.", "", false, 0},
		{"JSON between thematic breaks", "---\n\n```json\n{\"kind\":\"chart\",\"title\":\"By status\"}\n```\n\n---\n\nAsk Ana first.", "", false, 2},
		{"a command remains after a removed list head", "-   ```json\n    {\"kind\":\"chart\",\"title\":\"By status\"}\n    ```\n\n        make test\n\n    Ask Ana first.", "make test", false, 0},
		{"an unrelated SQL fence remains", "```json\n{\"kind\":\"chart\",\"title\":\"By status\"}\n```\n~~~sql\nselect 1;\n~~~\nAsk Ana first.", "select 1;", false, 0},
		{"valid JSON that was not drawn remains", "```json\n{\"kind\":\"chart\",\"title\":\"By status\"}\n```\nAsk Ana first.", "{\"kind\":\"chart\",\"title\":\"By status\"}", true, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			blocks := []any{block}
			if c.notDrawn {
				blocks = nil
			}
			got, err := apigoing.GoingStoredAnswerForTest(c.answer, apigoing.GoingRunResultsFieldsForTest{Read: true, Drawn: true, Blocks: blocks})
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(got, "\"kind\":\"chart\"") != c.notDrawn {
				t.Errorf("drawn JSON kept: %t, want %t, in %q", strings.Contains(got, "\"kind\":\"chart\""), c.notDrawn, got)
			}
			ranges := dispatchtext.CodeRanges(got)
			if at := strings.Index(got, "Ask Ana first."); at < 0 || dispatchtext.InCode(ranges, at) {
				t.Errorf("later prose was lost or became code: %q", got)
			}
			if c.code != "" {
				if at := strings.Index(got, c.code); at < 0 || !dispatchtext.InCode(ranges, at) {
					t.Errorf("nondrawn code %q was lost or became prose: %q", c.code, got)
				}
			}
			if c.notDrawn && got != c.answer {
				t.Errorf("changed an answer with no drawn block: got %q, want %q", got, c.answer)
			}
			if strings.HasPrefix(c.answer, dispatchtext.ByteOrderMark) && !strings.HasPrefix(got, dispatchtext.ByteOrderMark) {
				t.Errorf("lost the byte order mark: %q", got)
			}
			unmarked, _ := dispatchtext.WithoutLeadingMark(got)
			frontMatter, _ := dispatchtext.FrontMatterEnd(unmarked)
			if c.rules > 0 && (strings.Count(got, "---") != c.rules || frontMatter != 0) {
				t.Errorf("want %d thematic breaks and no front matter: %q", c.rules, got)
			}
		})
	}
}

func TestAStoredAnswerReadsEachLineEndingAsALineFeedBeforeItLeavesOutABlock(t *testing.T) {
	t.Parallel()
	block := map[string]any{"kind": "chart", "title": "By status"}
	stored := func(t *testing.T, answer string) string {
		t.Helper()
		got, err := apigoing.GoingStoredAnswerForTest(answer, apigoing.GoingRunResultsFieldsForTest{Read: true, Drawn: true, Blocks: []any{block}})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for _, c := range []struct {
		name, answer, lineFeeds string
		prose, code             []string
	}{
		{"a lone carriage return after a quoted closer", "> ~~~draw\n> ~~~\rX", "> ~~~draw\n> ~~~\nX", []string{"X"}, nil},
		{"a carriage return and line feed at each line", "> ~~~draw\r\n> ~~~\r\nX", "> ~~~draw\n> ~~~\nX", []string{"X"}, nil},
		{"both endings in one quote", "> ~~~draw\r\n> ~~~\rX", "> ~~~draw\n> ~~~\nX", []string{"X"}, nil},
		{"a lone carriage return whose block a blank line follows", "> ~~~draw\r> ~~~\n\nX", "> ~~~draw\n> ~~~\n\nX", []string{"X"}, nil},
		{
			"every ending around a list item's command",
			"Open work:\r\r- ~~~draw\r\n  {\"kind\":\"chart\"}\r  ~~~\n\r\n      make test\r\n\r  Ask Ana first.",
			"Open work:\n\n- ~~~draw\n  {\"kind\":\"chart\"}\n  ~~~\n\n      make test\n\n  Ask Ana first.",
			[]string{"Open work:", "Ask Ana first."}, []string{"make test"},
		},
		{
			"lone carriage returns around the JSON of a block",
			"Open work:\r\r```json\r{\"kind\":\"chart\",\r \"title\":\"By status\"}\r```\r\rAsk Ana first.",
			"Open work:\n\n```json\n{\"kind\":\"chart\",\n \"title\":\"By status\"}\n```\n\nAsk Ana first.",
			[]string{"Open work:", "Ask Ana first."}, nil,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := stored(t, c.answer)
			if want := stored(t, c.lineFeeds); got != want {
				t.Errorf("goingStoredAnswer(%q) = %q, want %q, as with line feeds alone", c.answer, got, want)
			}
			for _, gone := range []string{"\r", "~~~", "```", `"kind"`} {
				if strings.Contains(got, gone) {
					t.Errorf("the stored answer still holds %q: %q", gone, got)
				}
			}
			ranges := dispatchtext.CodeRanges(got)
			for _, group := range []struct {
				words []string
				code  bool
			}{{c.prose, false}, {c.code, true}} {
				for _, words := range group.words {
					if at := strings.Index(got, words); at < 0 || strings.Count(got, words) != 1 || dispatchtext.InCode(ranges, at) != group.code {
						t.Errorf("%q must stand once with code=%t: %q", words, group.code, got)
					}
				}
			}
		})
	}
}

func TestAStoredAnswerWithNoDrawnBlockKeepsItsTextWithLineFeeds(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, answer, want string }{
		{"prose and a list", "Open work:\r\n\r\n- Ask Ana first.\rThen wait.", "Open work:\n\n- Ask Ana first.\nThen wait."},
		{"a command", "Run it:\r\r```sh\r\nmake test\r```\n", "Run it:\n\n```sh\nmake test\n```\n"},
		{"line feeds alone", "Open work:\n\n- Ask Ana first.\nThen wait.\n", "Open work:\n\n- Ask Ana first.\nThen wait.\n"},
	} {
		got, err := apigoing.GoingStoredAnswerForTest(c.answer, apigoing.GoingRunResultsFieldsForTest{Read: true, Drawn: true})
		if err != nil || got != c.want {
			t.Errorf("%s: goingStoredAnswer(%q) = %q, %v, want %q", c.name, c.answer, got, err, c.want)
		}
	}
}

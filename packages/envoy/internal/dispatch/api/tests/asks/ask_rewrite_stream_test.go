//go:build testhooks

package asks_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The stream of a running Rewrite sends the question as the model writes it, a draft that is part
// of the rewrite before the whole, and one end frame once the run applied it.
func TestARewriteStreamSendsTheDraftThenEnds(t *testing.T) {
	t.Parallel()
	rest, release := apitest.HeldReply(t)
	rig := testserver.NewRewriteRig(t, []string{"steer"}, modeltest.Rule{
		Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: apitest.KeptRewrite(t), ChunkDelay: 250 * time.Millisecond, Rest: rest},
	})
	id := rig.Ask(apitest.RewriteQuestion)
	rig.Rewrite(id)
	response := apitest.StreamUntilDrafted(t, rig.Handler, rewriteOfAsk(id), "alice", release)
	if response.Code != http.StatusOK || !strings.HasPrefix(response.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("the stream answered %d %q %s", response.Code, response.Header().Get("Content-Type"), response.Body.String())
	}
	frames := apitest.StreamFrames(response.Body.String())
	if len(frames) < 2 || frames[len(frames)-1] != "end {}" {
		t.Fatalf("the frames = %q, want drafts then one end frame", frames)
	}
	partial := false
	for _, frame := range frames[:len(frames)-1] {
		data, ok := strings.CutPrefix(frame, "draft ")
		var draft struct {
			Body string `json:"body"`
		}
		if !ok || json.Unmarshal([]byte(data), &draft) != nil || draft.Body == "" || !strings.HasPrefix(apitest.RewriteBody, draft.Body) {
			t.Fatalf("frame %q is no draft of the rewrite %q", frame, apitest.RewriteBody)
		}
		partial = partial || len(draft.Body) < len(apitest.RewriteBody)
	}
	if !partial {
		t.Fatalf("the frames = %q, want a draft that is part of the rewrite before its end", frames)
	}
	if state := rig.RunRow(id).State; state != model.RewriteRewritten {
		t.Fatalf("the stream ended with the run %s, want it rewritten first", state)
	}
}

// The draft holds the presser's own reader words and Preserve has not checked it yet, so the
// stream serves it to the person who pressed alone: another reader of the ask, and a credential
// that acts for no person, read no word of it, only the end frame once the run applied its
// rewrite.
func TestARewriteStreamServesTheDraftToThePresserAlone(t *testing.T) {
	t.Parallel()
	rest, release := apitest.HeldReply(t)
	rig := testserver.NewRewriteRig(t, []string{"steer"}, modeltest.Rule{
		Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: apitest.KeptRewrite(t), ChunkDelay: 250 * time.Millisecond, Rest: rest},
	})
	id := rig.Ask(apitest.RewriteQuestion)
	rig.Rewrite(id)
	target := rewriteOfAsk(id)
	serve := func(request *http.Request) <-chan *httptest.ResponseRecorder {
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			rig.Handler.ServeHTTP(response, request)
			answered <- response
		}()
		return answered
	}
	token := httptest.NewRequest(http.MethodGet, target, nil)
	token.Header.Set("Authorization", "Bearer agent-token")
	apitest.Accepting(apitest.EventStream, token)
	others := map[string]<-chan *httptest.ResponseRecorder{
		"bob":              serve(apitest.Accepting(apitest.EventStream, apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "bob"))),
		"the shared token": serve(token),
	}
	presser := apitest.StreamUntilDrafted(t, rig.Handler, target, "alice", release)
	if frames := apitest.StreamFrames(presser.Body.String()); len(frames) < 2 || !strings.HasPrefix(frames[0], "draft ") ||
		frames[len(frames)-1] != "end {}" {
		t.Fatalf("alice's stream of her own run sent %q, want her drafts then the end frame", frames)
	}
	for name, answered := range others {
		response := apitest.AwaitResponse(t, answered)
		if frames := apitest.StreamFrames(response.Body.String()); response.Code != http.StatusOK || len(frames) != 1 || frames[0] != "end {}" {
			t.Errorf("%s's stream of alice's run answered %d with frames %q, want the end frame alone", name, response.Code, frames)
		}
	}
}

func TestARewriteStreamSendsNoDraftToAReaderWhoLosesTheProjectBeforeTheFirst(t *testing.T) {
	t.Parallel()
	commits := storetest.NewCommitBetweenReads("with sight_visibility as")
	rig := testserver.NewRewriteRigWith(t, []string{"steer"}, apitest.RewriteRigOptions{Tracer: commits})
	id := rig.Ask(apitest.RewriteQuestion)
	rig.PressStopped(id)
	apitest.SeedExec(t, rig.Database, "the run's draft", `update ask_rewrites set draft = 'a visible draft', heartbeat_at = now() where ask_id = $1::uuid`, id)
	read := func() (*httptest.ResponseRecorder, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		first := errors.New("the first draft came")
		stopped, stop := context.WithCancelCause(ctx)
		defer stop(nil)
		stream := &apitest.DefinitionStreamRecorder{ResponseRecorder: httptest.NewRecorder(), OnFirstFrame: func() { stop(first) }}
		rig.Handler.ServeHTTP(stream, apitest.Accepting(apitest.EventStream, apitest.NewDispatchRequest(t, http.MethodGet, rewriteOfAsk(id), nil, "alice")).WithContext(stopped))
		if errors.Is(context.Cause(stopped), first) {
			return stream.ResponseRecorder, nil
		}
		return stream.ResponseRecorder, stopped.Err()
	}
	if control, err := read(); err != nil || !strings.Contains(control.Body.String(), "a visible draft") {
		t.Fatalf("control: the stream sent %d %q (%v), want the draft", control.Code, control.Body, err)
	}
	commits.Arm(func() {
		apitest.SeedExec(t, rig.Database, "the reader's loss of the project", `
			update projects set owner = 'carol', visibility = 'private' where key = (select project_key from issues where key = $1)`, rig.Issue)
	})
	lost, err := read()
	if !commits.Fired() {
		t.Fatal("the stream asked nothing that the change waits for")
	}
	if err != nil {
		t.Errorf("the stream went on after its reader lost the project: %v", err)
	}
	if strings.Contains(lost.Body.String(), "a visible draft") {
		t.Errorf("the stream sent %q to a reader who had lost the project", lost.Body)
	}
}

// A stream judges its reader before each draft: one who loses the ask's project while the run goes on
// gets no later word of it, at the final address and at the one it replaces.
func TestARewriteStreamSendsNoDraftToAReaderWhoLostTheProject(t *testing.T) {
	t.Parallel()
	for _, address := range []string{"/rewrite", "/rewrites/stream"} {
		t.Run(address, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewRewriteRig(t, []string{"steer"})
			id := rig.Ask(apitest.RewriteQuestion)
			rig.PressStopped(id)
			writeDraft := func(words string) {
				t.Helper()
				apitest.SeedExec(t, rig.Database, "the run's draft", `update ask_rewrites set draft = $2, heartbeat_at = now() where ask_id = $1::uuid`, id, words)
			}
			writeDraft("first visible draft")
			stream := &apitest.DefinitionStreamRecorder{ResponseRecorder: httptest.NewRecorder(), OnFirstFrame: func() {
				apitest.SeedExec(t, rig.Database, "the reader's loss of the project", `
					update projects set owner = 'carol', visibility = 'private' where key = (select project_key from issues where key = $1)`, rig.Issue)
				writeDraft("draft after the loss")
			}}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			target := "/api/v2/asks/" + id + address
			rig.Handler.ServeHTTP(stream, apitest.Accepting(apitest.EventStream, apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice")).WithContext(ctx))
			if ctx.Err() != nil {
				t.Error("the stream went on after its reader lost the project")
			}
			if body := stream.Body.String(); !strings.Contains(body, "first visible draft") || strings.Contains(body, "draft after the loss") {
				t.Errorf("the stream sent %q, want the draft from before the loss alone", body)
			}
			if after := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, "alice"); after.Code != http.StatusNotFound {
				t.Errorf("after the loss %s answers %d %s, want 404", target, after.Code, after.Body)
			}
		})
	}
}

// An ask with no run in progress, none ever or one that ended, answers one end frame at once.
func TestARewriteStreamOfAnAskWithNoRunEndsAtOnce(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"steer"})
	id := rig.Ask(apitest.RewriteQuestion)
	for _, when := range []string{"with no run", "after its run ended"} {
		if when == "after its run ended" {
			rig.Rewrite(id)
			rig.WaitRewrite(id, model.RewriteRewritten)
		}
		response := apitest.StreamRequest(t, rig.Handler, rewriteOfAsk(id), "alice")
		if frames := apitest.StreamFrames(response.Body.String()); response.Code != http.StatusOK || len(frames) != 1 || frames[0] != "end {}" {
			t.Fatalf("%s: the stream answered %d with frames %q, want one end frame", when, response.Code, frames)
		}
	}
}

func TestARewriteStreamReadsOnlyTheRequestedRun(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"steer"})
	id := rig.Ask(apitest.RewriteQuestion)
	rig.PressStopped(id)
	first := rig.RunRow(id).StartedAt
	rig.AgeHeartbeat(id, askrows.RewriteHeartbeatLapse+time.Second)
	rig.PressStopped(id)
	second := rig.RunRow(id).StartedAt
	if !second.After(first) {
		t.Fatalf("retry started at %v, want it later than the first run at %v", second, first)
	}
	if _, err := rig.Database.Pool.Exec(context.Background(), `
		update ask_rewrites set draft = 'The second run' where ask_id = $1::uuid`, id); err != nil {
		t.Fatal(err)
	}

	served := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, served.Close)
	client := &http.Client{Timeout: 5 * time.Second}
	for _, address := range []string{"/api/v2/asks/" + id + "/rewrites/stream", rewriteOfAsk(id)} {
		for _, trial := range []struct{ query, frame string }{
			{"?at=" + url.QueryEscape(second.Format(time.RFC3339Nano)), `draft {"body":"The second run"}`},
			{"?at=" + url.QueryEscape(first.Format(time.RFC3339Nano)), "end {}"},
			{"?at=invalid", "end {}"},
			{"?at=", "end {}"},
			{"", `draft {"body":"The second run"}`},
		} {
			request, err := http.NewRequest(http.MethodGet, served.URL+address+trial.query, nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("X-Dispatch-User", "alice")
			if address == rewriteOfAsk(id) {
				apitest.Accepting(apitest.EventStream, request)
			}
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			reader := bufio.NewReader(response.Body)
			var frame strings.Builder
			for range 2 {
				line, readErr := reader.ReadString('\n')
				frame.WriteString(line)
				if readErr != nil {
					break
				}
			}
			response.Body.Close()
			received := apitest.StreamFrames(frame.String())
			if response.StatusCode != http.StatusOK || len(received) != 1 || received[0] != trial.frame {
				t.Errorf("%s%s: status %d, frames %q, want 200 and %q", address, trial.query, response.StatusCode, received, trial.frame)
			}
		}
	}
}

// The stream reads as the ask reads: once the ask's project is private and the shared token does
// not read it, the token's read of the stream answers exactly as an ask that does not exist, and
// the project's owner still reads it.
func TestARewriteStreamIsRefusedToACallerWhoCannotReadTheAsk(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"steer"})
	id := rig.Ask(apitest.RewriteQuestion)
	const missing = "00000000-0000-4000-8000-000000000001"
	if _, err := rig.Database.Pool.Exec(context.Background(), `
		update projects set owner = 'alice', visibility = 'private' where key = (select project_key from issues where key = $1)`,
		rig.Issue); err != nil {
		t.Fatalf("make the ask's project private: %v", err)
	}
	stream := func(id string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		rig.Handler.ServeHTTP(response, apitest.Accepting(apitest.EventStream, apitest.NewAgentRequest(t, http.MethodGet, rewriteOfAsk(id), nil, "agent-token")))
		return response
	}
	absent, hidden := stream(missing), stream(id)
	if want := strings.ReplaceAll(absent.Body.String(), missing, id); absent.Code != http.StatusNotFound ||
		hidden.Code != absent.Code || hidden.Body.String() != want {
		t.Fatalf("the stream of an ask the token cannot read: %d %s, want what a missing ask answers: %d %s",
			hidden.Code, hidden.Body.String(), absent.Code, want)
	}
	owner := apitest.StreamRequest(t, rig.Handler, rewriteOfAsk(id), "alice")
	if frames := apitest.StreamFrames(owner.Body.String()); owner.Code != http.StatusOK || len(frames) != 1 || frames[0] != "end {}" {
		t.Fatalf("the owner's stream answered %d with frames %q, want one end frame", owner.Code, frames)
	}
}

// While a Rewrite runs, its stream carries the words of the ask. A caller who does not read the
// ask's project gets what an ask that does not exist answers, and the project's owner gets the draft.
func TestARunningRewriteStreamIsRefusedToACallerWhoCannotReadTheAsk(t *testing.T) {
	t.Parallel()
	rest, release := apitest.HeldReply(t)
	rig := testserver.NewRewriteRig(t, []string{"steer"}, modeltest.Rule{
		Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: apitest.KeptRewrite(t), ChunkDelay: 250 * time.Millisecond, Rest: rest},
	})
	id := rig.Ask(apitest.RewriteQuestion)
	rig.Rewrite(id)
	if _, err := rig.Database.Pool.Exec(context.Background(), `
		update projects set owner = 'alice', visibility = 'private' where key = (select project_key from issues where key = $1)`,
		rig.Issue); err != nil {
		t.Fatalf("make the ask's project private: %v", err)
	}
	const missing = "00000000-0000-4000-8000-000000000001"
	absent := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/asks/"+missing+"/rewrites/stream", nil, "bob")
	hidden := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/asks/"+id+"/rewrites/stream", nil, "bob")
	if want := strings.ReplaceAll(absent.Body.String(), missing, id); absent.Code != http.StatusNotFound ||
		hidden.Code != absent.Code || hidden.Body.String() != want {
		t.Errorf("the running stream of an ask bob cannot read: %d %s, want what a missing ask answers: %d %s",
			hidden.Code, hidden.Body.String(), absent.Code, want)
	}
	owner := apitest.StreamUntilDrafted(t, rig.Handler, "/api/v2/asks/"+id+"/rewrites/stream", "alice", release)
	if frames := apitest.StreamFrames(owner.Body.String()); owner.Code != http.StatusOK || len(frames) < 2 || !strings.HasPrefix(frames[0], "draft ") {
		t.Fatalf("the owner's running stream answered %d with frames %q, want a draft first", owner.Code, frames)
	}
}

// A Rewrite records when its first words were stored for the page: its first draft's time, which
// comes before the whole rewrite while the model still writes it. Its run record says when the
// model's own first piece came, at or before those first words, so a reader of the records sees
// which of the two the wait went to.
func TestARewriteRecordsWhenItsFirstWordsWereStored(t *testing.T) {
	t.Parallel()
	const every = 300 * time.Millisecond
	logged, logger := apitest.ServerLog()
	rig := testserver.NewRewriteRigWith(t, []string{"steer"}, apitest.RewriteRigOptions{Logger: logger, Rules: []modeltest.Rule{{
		Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: apitest.KeptRewrite(t), ChunkDelay: every},
	}}})
	id := rig.Ask(apitest.RewriteQuestion)
	rig.Rewrite(id)
	rig.WaitRewrite(id, model.RewriteRewritten)
	row := rig.RunRow(id)
	if row.FirstTextAt == nil || row.FinishedAt == nil || row.FirstTextAt.Before(row.StartedAt) ||
		row.FinishedAt.Sub(*row.FirstTextAt) < every {
		t.Fatalf("the run started at %v, stored its first words at %v and its rewrite at %v, want the first words at least %s before the rewrite",
			row.StartedAt, row.FirstTextAt, row.FinishedAt, every)
	}
	record := apitest.AwaitRunRecord(t, logged, row.Run)
	if records := apitest.RunRecords(t, logged, "rewrite"); len(records) != 1 {
		t.Fatalf("the Rewrite logged %d run records, want one: %v", len(records), records)
	}
	piece, text := recordMS(t, record, "first_piece_ms"), recordMS(t, record, "first_text_ms")
	if piece <= 0 || piece > text {
		t.Fatalf("the run record is %v, want the model's first piece after the start and at or before the first words at %d ms", record, text)
	}
}

func recordMS(t *testing.T, record map[string]string, field string) int64 {
	t.Helper()
	ms, err := strconv.ParseInt(record[field], 10, 64)
	if err != nil {
		t.Fatalf("the run record's %s is %q: %v", field, record[field], err)
	}
	return ms
}

// A process that stops right after a Rewrite's commit runs nothing of it, and the heartbeat the
// commit wrote lapses: 14 s on the run still reads rewriting, and 20 s on it reads failed with
// "the rewrite did not finish".
func TestARewriteKilledRightAfterItsCommitReadsFailedWithinTwentySeconds(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"steer"})
	id := rig.Ask(apitest.RewriteQuestion)
	rig.PressStopped(id)
	rig.AgeHeartbeat(id, 14*time.Second)
	if rewrite := apitest.RewriteOf(t, rig.Handler, "/api/v2/asks/"+id, "alice", id); rewrite == nil || rewrite.State != model.RewriteRewriting {
		t.Fatalf("14 s after the commit the ask's read carries %+v, want rewriting", rewrite)
	}
	rig.AgeHeartbeat(id, 20*time.Second)
	if rewrite := apitest.RewriteOf(t, rig.Handler, "/api/v2/asks/"+id, "alice", id); rewrite == nil ||
		rewrite.State != model.RewriteFailed || rewrite.Reason != apitest.AskRewriteStopped {
		t.Fatalf("20 s after the commit the ask's read carries %+v, want failed with %q", rewrite, apitest.AskRewriteStopped)
	}
	if calls := len(rig.RewriteRequests()); calls != 0 {
		t.Fatalf("the stopped run made %d model calls, want none", calls)
	}
}

// A press while a run's heartbeat is fresh starts nothing, and a press once it lapsed replaces the
// run at once, long before the run's age bound, with none of its draft.
func TestANewPressAfterTheHeartbeatLapsedReplacesTheRunAtOnce(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"steer"})
	id := rig.Ask(apitest.RewriteQuestion)
	stopped := rig.PressStopped(id)
	if _, err := rig.Database.Pool.Exec(context.Background(), `
		update ask_rewrites set draft = 'Ship the rev' where ask_id = $1::uuid`, id); err != nil {
		t.Fatalf("leave a draft on the run: %v", err)
	}
	rig.AgeHeartbeat(id, 10*time.Second)
	if early := rig.Rewrite(id); early.Started {
		t.Fatalf("a press while the heartbeat is 10 s old answered %+v, want the running run's state", early)
	}
	rig.AgeHeartbeat(id, 16*time.Second)
	if again := rig.Rewrite(id); !again.Started || again.Rewrite.State != model.RewriteRewriting {
		t.Fatalf("a press once the heartbeat lapsed answered %+v, want a new run started", again)
	}
	var (
		run   string
		draft *string
		fresh bool
	)
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select run::text, draft, heartbeat_at > now() - interval '5 seconds' from ask_rewrites where ask_id = $1::uuid`,
		id).Scan(&run, &draft, &fresh); err != nil {
		t.Fatal(err)
	}
	if run == stopped || draft != nil || !fresh {
		t.Fatalf("the row holds run %s (the stopped one was %s), draft %v and a fresh heartbeat %v, want a new run with no draft and a fresh heartbeat",
			run, stopped, draft, fresh)
	}
}

// The stream of a run whose process stopped sends the draft the run left, and ends once the run's
// heartbeat lapsed.
func TestTheStreamEndsWhenTheRunStops(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"steer"})
	id := rig.Ask(apitest.RewriteQuestion)
	rig.PressStopped(id)
	if _, err := rig.Database.Pool.Exec(context.Background(), `
		update ask_rewrites set draft = 'Ship the rev' where ask_id = $1::uuid`, id); err != nil {
		t.Fatalf("leave a draft on the run: %v", err)
	}
	served := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, served.Close)
	request, err := http.NewRequest(http.MethodGet, served.URL+rewriteOfAsk(id), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Dispatch-User", "alice")
	apitest.Accepting(apitest.EventStream, request)
	client := &http.Client{Timeout: 30 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	lines := bufio.NewReader(response.Body)
	frame := func() string {
		var block strings.Builder
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				return apitest.StreamFrames(block.String() + line)[0]
			}
			if line == "\n" {
				return apitest.StreamFrames(block.String())[0]
			}
			block.WriteString(line)
		}
	}
	if first := frame(); first != `draft {"body":"Ship the rev"}` {
		t.Fatalf("the stream's first frame = %q, want the run's draft", first)
	}
	rig.AgeHeartbeat(id, askrows.RewriteHeartbeatLapse+time.Second)
	if last := frame(); last != "end {}" {
		t.Fatalf("the frame after the heartbeat lapsed = %q, want the end frame", last)
	}
}

// A run of the build before the heartbeat, whose row has none, is still read by its age: it reads
// rewriting and holds the ask's row until askRewriteBound has passed since it started, then reads
// failed with "the rewrite did not finish" and the next press replaces it.
func TestARunOfTheBuildBeforeStillReadsByItsAge(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"steer"})
	id := rig.Ask(apitest.RewriteQuestion)
	stopped := rig.PressStopped(id)
	if _, err := rig.Database.Pool.Exec(context.Background(), `
		update ask_rewrites set heartbeat_at = null where ask_id = $1::uuid`, id); err != nil {
		t.Fatalf("write the row as the build before writes it: %v", err)
	}
	if rewrite := apitest.RewriteOf(t, rig.Handler, "/api/v2/asks/"+id, "alice", id); rewrite == nil || rewrite.State != model.RewriteRewriting {
		t.Fatalf("the young run's read carries %+v, want rewriting", rewrite)
	}
	if early := rig.Rewrite(id); early.Started {
		t.Fatalf("a press within the run's age bound answered %+v, want the running run's state", early)
	}
	if _, err := rig.Database.Pool.Exec(context.Background(), `
		update ask_rewrites set started_at = started_at - $2::interval where ask_id = $1::uuid`,
		id, conversationkit.IntervalOfForTest(core.AskRewriteBoundForTest()+time.Minute)); err != nil {
		t.Fatalf("date the run back: %v", err)
	}
	if rewrite := apitest.RewriteOf(t, rig.Handler, "/api/v2/asks/"+id, "alice", id); rewrite == nil ||
		rewrite.State != model.RewriteFailed || rewrite.Reason != apitest.AskRewriteStopped {
		t.Fatalf("the read of a run past its bound carries %+v, want failed with %q", rewrite, apitest.AskRewriteStopped)
	}
	if again := rig.Rewrite(id); !again.Started {
		t.Fatalf("the press after the run's bound answered %+v, want a new run started", again)
	}
	if run := rig.RunRow(id).Run; run == stopped {
		t.Fatalf("the ask's run is still %s, want the new press's", stopped)
	}
}

// During a rolling deploy the build before the heartbeat starts a run on a row this build
// finished: its upsert sets started_at and leaves the heartbeat the finished run wrote, which is
// not the new run's. So that run is read by its age, as any run of the build before: it reads
// rewriting and holds the ask's row against a press on this build, and once past its bound it
// stopped at its bound's end, not before it started, and a press replaces it.
func TestARunTheBuildBeforeStartsOnARowThisBuildFinishedReadsByItsAge(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"steer"})
	id := rig.Ask(apitest.RewriteQuestion)
	rig.Rewrite(id)
	rig.WaitRewrite(id, model.RewriteRewritten)
	if _, err := rig.Database.Pool.Exec(context.Background(), `
		update ask_rewrites set started_at = started_at - interval '1 minute', heartbeat_at = heartbeat_at - interval '1 minute',
			finished_at = finished_at - interval '1 minute'
		where ask_id = $1::uuid`, id); err != nil {
		t.Fatalf("date this build's finished run back a minute: %v", err)
	}
	person, err := json.Marshal(model.Actor{Kind: "user", ID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	original, err := json.Marshal(model.TextWording{Body: rig.Question(id)})
	if err != nil {
		t.Fatal(err)
	}
	if tag, err := rig.Database.Pool.Exec(context.Background(), `
		insert into ask_rewrites (ask_id, run, state, asked_by, original)
		values ($1, $2, 'rewriting', $3, $4)
		on conflict (ask_id) do update
		set run = excluded.run, state = 'rewriting', asked_by = excluded.asked_by, original = excluded.original,
			question_message = null, reason = null, calls = '[]', started_at = now(), finished_at = null,
			first_text_at = null, refined_at = null
		where ask_rewrites.state <> 'rewriting' or ask_rewrites.started_at <= now() - $5::interval`,
		id, uuid.NewString(), person, original, conversationkit.IntervalOfForTest(core.AskRewriteBoundForTest())); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("start a run as the build before starts one: %d rows, %v", tag.RowsAffected(), err)
	}
	if rewrite := apitest.RewriteOf(t, rig.Handler, "/api/v2/asks/"+id, "alice", id); rewrite == nil || rewrite.State != model.RewriteRewriting {
		t.Fatalf("the build before's new run reads %+v on this build, want rewriting", rewrite)
	}
	if again := rig.Rewrite(id); again.Started {
		t.Fatalf("a press on this build answered %+v, want the build before's run's state", again)
	}
	back := core.AskRewriteBoundForTest() + time.Minute
	var (
		startedAt   time.Time
		heartbeatAt *time.Time
	)
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		update ask_rewrites set started_at = started_at - $2::interval, heartbeat_at = heartbeat_at - $2::interval
		where ask_id = $1::uuid returning started_at, heartbeat_at`, id, conversationkit.IntervalOfForTest(back)).Scan(&startedAt, &heartbeatAt); err != nil {
		t.Fatalf("date the run back past its bound: %v", err)
	}
	if _, err := rig.Database.Pool.Exec(context.Background(), `
		update events set created_at = created_at - $2::interval where type = 'ask.edited' and payload->>'id' = $1`,
		id, conversationkit.IntervalOfForTest(back)); err != nil {
		t.Fatalf("date the finished run's edit back with the run: %v", err)
	}
	want := startedAt.Add(core.AskRewriteBoundForTest())
	if read := apitest.RewriteOf(t, rig.Handler, "/api/v2/asks/"+id, "alice", id); read == nil || read.State != model.RewriteFailed || !read.At.Equal(want) {
		t.Fatalf("the run that started at %v, with the heartbeat %v the run before left, reads %+v, want failed at its bound's end %v",
			startedAt, heartbeatAt, read, want)
	}
	if again := rig.Rewrite(id); !again.Started {
		t.Fatalf("a press after the run's bound answered %+v, want a new run started", again)
	}
}

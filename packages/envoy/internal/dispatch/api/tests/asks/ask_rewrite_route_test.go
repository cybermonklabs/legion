//go:build testhooks

package asks_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func rewriteOfAsk(id string) string { return "/api/v2/asks/" + id + "/rewrite" }

func startedRewrite(t *testing.T, what string, response *httptest.ResponseRecorder) askroutes.AskRewriteAnswer {
	t.Helper()
	if response.Code != http.StatusAccepted {
		t.Fatalf("%s: %d %s, want 202", what, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[askroutes.AskRewriteAnswer](t, response)
}

// A PUT of an ask's rewrite joins the run that runs, whatever instructions it carries, and one
// after that run ended starts another. A repeat under the key of the PUT that started the first
// run gets that PUT's answer and starts none, also once the run has ended.
func TestAPutOfARewriteJoinsTheRunThatRuns(t *testing.T) {
	t.Parallel()
	hold, release := apitest.HeldReply(t)
	rig := testserver.NewRewriteRig(t, []string{"steer"},
		modeltest.Rule{Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: apitest.KeptRewrite(t), Hold: hold}})
	id := rig.Ask(apitest.RewriteQuestion)
	put := func(body any, key string) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, rig.Handler, http.MethodPut, rewriteOfAsk(id), body, "alice", key)
	}
	first := put(nil, "the-first-press")
	if answer := startedRewrite(t, "the first PUT", first); !answer.Started || answer.AskID != id || answer.Rewrite.State != model.RewriteRewriting {
		t.Fatalf("the first PUT answered %+v, want a run started", answer)
	}
	run := rig.RunRow(id).Run
	if joined := startedRewrite(t, "a PUT while the run runs", put(map[string]any{"instructions": "Make it shorter."}, "")); joined.Started || joined.Rewrite.Instructions != "" {
		t.Fatalf("a PUT while the run runs answered %+v, want that run's rewrite and none started", joined)
	}
	if now := rig.RunRow(id).Run; now != run {
		t.Fatalf("the PUT while run %s ran left run %s, want the same", run, now)
	}
	release()
	rig.WaitRewrite(id, model.RewriteRewritten)
	if repeated := put(nil, "the-first-press"); repeated.Code != http.StatusAccepted || repeated.Body.String() != first.Body.String() {
		t.Fatalf("the repeat of the first PUT answered %d %s, want the first's answer %s", repeated.Code, repeated.Body, first.Body)
	}
	if now, calls := rig.RunRow(id).Run, len(rig.RewriteRequests()); now != run || calls != 1 {
		t.Fatalf("after the repeat the ask's run is %s and the model was asked %d times, want run %s and once", now, calls, run)
	}
	if again := startedRewrite(t, "a PUT after the run ended", put(nil, "")); !again.Started {
		t.Fatalf("a PUT after the run ended answered %+v, want a run started", again)
	}
	if now := rig.RunRow(id).Run; now == run {
		t.Fatalf("a PUT after the run ended left run %s, want another", run)
	}
}

// The words of an approval request stand: a PUT of its rewrite is refused as the routes it takes the
// place of refuse it, and starts no run.
func TestAPutOfARewriteRefusesAnApprovalRequest(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"steer"})
	document := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue, "runbook.md", "# Runbook\n\nThe store holds the held texts.\n").Artifact.ID
	id := testserver.OpenApprovalAsk(t, rig.Handler, document)
	refused := rig.RewriteWithout(id)
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusConflict || code != "ASK_KIND_FIXED" {
		t.Fatalf("a PUT of an approval request's rewrite: %d %s, want 409 ASK_KIND_FIXED", refused.Code, refused.Body)
	}
	if replaced := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/asks/"+id+"/rewrites", nil, "alice"); replaced.Code != refused.Code || replaced.Body.String() != refused.Body.String() {
		t.Errorf("the replaced route refuses it with %d %s, want %d %s", replaced.Code, replaced.Body, refused.Code, refused.Body)
	}
	if runs := apitest.CountRows(t, rig.Database, `select count(*) from ask_rewrites where ask_id = $1::uuid`, id); runs != 0 {
		t.Errorf("the refused PUT left %d runs, want none", runs)
	}
}

// GET /asks/{id}/rewrite answers the value that the ask's read carries as rewrite, with its display
// trees where the request asks for them, and null where the ask was never rewritten.
func TestTheReadOfARewriteIsTheAskReadsOwn(t *testing.T) {
	t.Parallel()
	const instructions = "Make it shorter."
	rig := testserver.NewRewriteRig(t, []string{"steer"},
		modeltest.Rule{Contains: "<reader_instructions>", Reply: modeltest.Reply{Text: apitest.KeptAgainst(t)}})
	id := rig.Ask(apitest.RewriteQuestion)
	get := func(target, trees string) []byte {
		t.Helper()
		request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice")
		if trees != "" {
			request.Header.Set(texttrees.Header, trees)
		}
		response := httptest.NewRecorder()
		rig.Handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s, want 200", target, response.Code, response.Body)
		}
		return bytes.TrimSpace(response.Body.Bytes())
	}
	if never := get(rewriteOfAsk(id), ""); string(never) != "null" {
		t.Fatalf("the rewrite of an ask never rewritten reads %s, want null", never)
	}
	if started := apitest.DispatchRequest(t, rig.Handler, http.MethodPut, rewriteOfAsk(id), map[string]any{"instructions": instructions}, "alice"); started.Code != http.StatusAccepted {
		t.Fatalf("the Rewrite: %d %s, want 202", started.Code, started.Body)
	}
	rig.WaitRewrite(id, model.RewriteRewritten)
	block := rig.UploadBlock(apitest.RewriteDocument("Wait."))
	rig.Rewrite(block)
	rig.WaitRewrite(block, model.RewriteRewritten)
	for _, asked := range []string{id, block} {
		for _, trees := range []string{"", "1"} {
			var ask struct {
				Rewrite json.RawMessage `json:"rewrite"`
			}
			if err := json.Unmarshal(get("/api/v2/asks/"+asked, trees), &ask); err != nil {
				t.Fatal(err)
			}
			read := get(rewriteOfAsk(asked), trees)
			if len(ask.Rewrite) == 0 || !bytes.Equal(read, ask.Rewrite) {
				t.Errorf("with %s %q the rewrite reads %s, want what the ask's read carries: %s", texttrees.Header, trees, read, ask.Rewrite)
			}
			if held := bytes.Contains(read, []byte(`"body_tree"`)); held != (trees == "1") {
				t.Errorf("with %s %q the rewrite holds trees = %t: %s", texttrees.Header, trees, held, read)
			}
			if held := bytes.Contains(read, []byte(`"block_receipt"`)); held != (asked == block) {
				t.Errorf("the rewrite of the ask %s, where the decision block's is %s, holds a block receipt = %t: %s", asked, block, held, read)
			}
		}
	}
}

// at names a run to the stream of its draft alone. The JSON read refuses it in every form, also
// where it names the run that runs, and reads the rewrite without it.
func TestTheJSONReadOfARewriteRefusesARun(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"steer"})
	id := rig.Ask(apitest.RewriteQuestion)
	rig.PressStopped(id)
	running := url.QueryEscape(rig.RunRow(id).StartedAt.Format(time.RFC3339Nano))
	for _, at := range []string{running, "invalid", ""} {
		refused := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, rewriteOfAsk(id)+"?at="+at, nil, "alice")
		if code, text := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "INVALID_QUERY" ||
			!strings.HasPrefix(text, "at ") || !strings.Contains(text, apitest.EventStream) {
			t.Errorf("the JSON read with at=%s: %d %s, want 400 INVALID_QUERY that names at and the Accept it needs", at, refused.Code, refused.Body)
		}
	}
	read := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, rewriteOfAsk(id), nil, "alice")
	if state := apitest.DecodeBody[struct{ State string }](t, read).State; read.Code != http.StatusOK || state != model.RewriteRewriting {
		t.Errorf("the JSON read without at: %d %s, want the rewrite that runs", read.Code, read.Body)
	}
}

func TestTheReadOfARewriteStreamsWhenItsAcceptNamesAStream(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"steer"})
	id := rig.Ask(apitest.RewriteQuestion)
	apitest.RequireStreamWhenNamed(t, rig.Handler, rewriteOfAsk(id), "alice")
	rig.Rewrite(id)
	rig.WaitRewrite(id, model.RewriteRewritten)
	apitest.RequireStreamWhenNamed(t, rig.Handler, rewriteOfAsk(id), "alice")
}

// The JSON read of a rewrite tells every reader of the ask that a run runs and holds no word of
// its draft, which only the stream sends, to the person who pressed alone.
func TestTheReadOfARunningRewriteHoldsNoWordOfItsDraft(t *testing.T) {
	t.Parallel()
	const word = "zarquon"
	rig := testserver.NewRewriteRig(t, []string{"steer"})
	id := rig.Ask(apitest.RewriteQuestion)
	rig.PressStopped(id)
	if _, err := rig.Database.Pool.Exec(context.Background(), `update ask_rewrites set draft = $2 where ask_id = $1::uuid`, id, word); err != nil {
		t.Fatalf("leave a draft on the run: %v", err)
	}
	for _, login := range []string{"bob", "alice"} {
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, rewriteOfAsk(id), nil, login)
		state := apitest.DecodeBody[struct{ State string }](t, response).State
		if response.Code != http.StatusOK || state != model.RewriteRewriting || strings.Contains(response.Body.String(), word) {
			t.Errorf("%s's read of alice's running rewrite: %d %s, want that it runs and no word of its draft", login, response.Code, response.Body)
		}
	}
}

// The routes that PUT and GET /asks/{id}/rewrite take the place of answer as they did: each POST
// starts a run, and the stream of an ended run is its end frame.
func TestTheReplacedRoutesOfARewriteStillAnswer(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"steer"},
		modeltest.Rule{Contains: "<reader_instructions>", Reply: modeltest.Reply{Text: apitest.KeptAgainst(t)}})
	for _, row := range []struct {
		route        string
		body         any
		instructions string
	}{
		{"/rewrites", nil, ""},
		{"/instructed-rewrites", map[string]any{"instructions": "Make it shorter."}, "Make it shorter."},
	} {
		id := rig.Ask(apitest.RewriteQuestion)
		answer := startedRewrite(t, "POST "+row.route, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/asks/"+id+row.route, row.body, "alice"))
		if !answer.Started || answer.Rewrite.Instructions != row.instructions {
			t.Errorf("POST %s answered %+v, want a run started with the instructions %q", row.route, answer, row.instructions)
		}
		rig.WaitRewrite(id, model.RewriteRewritten)
		stream := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/asks/"+id+"/rewrites/stream", nil, "alice")
		if frames := apitest.StreamFrames(stream.Body.String()); stream.Code != http.StatusOK || len(frames) != 1 || frames[0] != "end {}" {
			t.Errorf("the stream at its replaced address: %d %q, want one end frame", stream.Code, frames)
		}
	}
}

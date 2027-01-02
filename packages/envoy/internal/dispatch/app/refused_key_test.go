//go:build testhooks

package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type scratchRemark struct {
	Text string `json:"text"`
}

type remarkInput struct {
	RawBody []byte `contentType:"application/json"`
}

type remarkOutput struct {
	Status int
	Body   scratchRemark
}

const longestRemark = 60

type pausedWhileRead struct{}

func (in *remarkInput) Resolve(ctx huma.Context) []error {
	if pause, paused := ctx.Context().Value(pausedWhileRead{}).(func()); paused {
		pause()
	}
	if len(in.RawBody) > longestRemark {
		return []error{apicode.RefuseInput("text", apicode.CapExceeded, "text is too long")}
	}
	return nil
}

type remarks struct {
	server   apptest.Server
	database *store.Store
	runs     atomic.Int32
}

func newRemarks(t *testing.T) *remarks {
	t.Helper()
	served := &remarks{database: storetest.Open(t)}
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, visibility) values ('ACME', 'Acme', 'bob', 'public')`,
		`create table scratch_remarks (text text not null)`,
	} {
		if _, err := served.database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	operation := routing.Declare(routing.NewSet("scratch", routing.Policy{}), routing.Operation[remarkInput, remarkOutput]{
		Huma: huma.Operation{Method: http.MethodPost, Path: "/projects/{key}/scratch-remarks", Description: "Add a remark to a project."},
		Policy: routing.Policy{
			Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath, Kind: routing.KindCollection,
			Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject, Versions: routing.OnlyV2, Undecoded: true,
		},
		Body:    routing.RequestBody{Kind: routing.BodyJSON, Type: scratchRemark{}},
		Answers: routing.AnswerSet{Status: http.StatusCreated, Response: scratchRemark{}},
	})
	served.server = apptest.New(t, apptest.WithDatabase(served.database),
		apptest.WithModule(apptest.Serving("scratch", routing.BindInputForTest(operation, served.add, scratchHooks))))
	return served
}

func (served *remarks) add(ctx context.Context, in *remarkInput) (*remarkOutput, error) {
	served.runs.Add(1)
	var remark scratchRemark
	if err := json.Unmarshal(in.RawBody, &remark); err != nil {
		return nil, err
	}
	switch remark.Text {
	case "answered":
		return nil, apicode.Refuse(apicode.AskAnswered, "the remark is answered")
	case "answered, as a problem":
		return nil, routing.ProblemFor(ctx, "add a remark", apicode.Refuse(apicode.AskAnswered, "the remark is answered"))
	case "gone":
		return nil, apicode.Refuse(apicode.NotFound, "the remark is gone")
	case "unfit":
		return nil, apicode.Refuse(apicode.InvalidBody, "the remark is unfit")
	}
	if _, err := served.database.Pool.Exec(ctx, `insert into scratch_remarks (text) values ($1)`, remark.Text); err != nil {
		return nil, err
	}
	return &remarkOutput{Status: http.StatusCreated, Body: remark}, nil
}

func (served *remarks) send(ctx context.Context, text, key string) *httptest.ResponseRecorder {
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v2/projects/ACME/scratch-remarks", strings.NewReader(`{"text":"`+text+`"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(identity.UserHeader, "alice")
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	response := httptest.NewRecorder()
	served.server.Mux.ServeHTTP(response, request)
	return response
}

func (served *remarks) column(t *testing.T, query string, args ...any) []string {
	t.Helper()
	held := []string{}
	if err := served.database.Pool.QueryRow(t.Context(), query, args...).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

func (served *remarks) stored(t *testing.T) []string {
	t.Helper()
	return served.column(t, `select coalesce(array_agg(text), '{}') from scratch_remarks`)
}

func (served *remarks) keys(t *testing.T) []string {
	t.Helper()
	return served.column(t, `select coalesce(array_agg(path), '{}') from request_keys`)
}

func remarkAnswered(t *testing.T, why string, response *httptest.ResponseRecorder, status int, holds string, replayed bool) {
	t.Helper()
	if said := response.Header().Get(contracts.IdempotencyReplayedHeader) == "?1"; response.Code != status || !strings.Contains(response.Body.String(), holds) || said != replayed {
		t.Errorf("%s: answered %d %s, replayed %t, want %d with %s, replayed %t", why, response.Code, response.Body, said, status, holds, replayed)
	}
}

var (
	tooLong    = strings.Repeat("a", longestRemark)
	codeOf     = func(name string) string { return `"code":"` + name + `"` }
	usedByMore = codeOf(contracts.IdempotencyKeyReused)
)

// TestARequestThatHumaRefusesLeavesItsKeyFree sends a text that is too long, and then the corrected one
// under the same Idempotency-Key.
func TestARequestThatHumaRefusesLeavesItsKeyFree(t *testing.T) {
	t.Parallel()
	served := newRemarks(t)
	for range 2 {
		refused := served.send(t.Context(), tooLong, "a-remark")
		remarkAnswered(t, "a text that is too long", refused, http.StatusBadRequest, codeOf(apicode.CapExceeded.Name()), false)
		if echoed := refused.Header().Get(contracts.IdempotencyKeyHeader); echoed != "" {
			t.Errorf("the refusal names the key %q, want none, since nothing is kept under it", echoed)
		}
		if held := served.keys(t); len(held) != 0 {
			t.Errorf("the refusal left the keys of %v, want none", held)
		}
	}
	remarkAnswered(t, "the corrected text", served.send(t.Context(), "short", "a-remark"), http.StatusCreated, `"text":"short"`, false)
	remarkAnswered(t, "the corrected text again", served.send(t.Context(), "short", "a-remark"), http.StatusCreated, `"text":"short"`, true)
	remarkAnswered(t, "the long text under the key of the kept answer", served.send(t.Context(), tooLong, "a-remark"), http.StatusUnprocessableEntity, usedByMore, false)
	if stored, runs := served.stored(t), served.runs.Load(); !slices.Equal(stored, []string{"short"}) || runs != 1 {
		t.Errorf("%d runs stored %v, want one run that stored one remark", runs, stored)
	}
}

// TestARefusalOfTheHandlerKeepsItsKey sends what the handler refuses, as an error that the server's
// error writer knows and as a finished problem.
func TestARefusalOfTheHandlerKeepsItsKey(t *testing.T) {
	t.Parallel()
	served := newRemarks(t)
	for index, refusal := range []struct {
		text   string
		status int
		code   apicode.Code
	}{
		{"answered", http.StatusConflict, apicode.AskAnswered},
		{"answered, as a problem", http.StatusConflict, apicode.AskAnswered},
		{"gone", http.StatusNotFound, apicode.NotFound},
		{"unfit", http.StatusBadRequest, apicode.InvalidBody},
	} {
		key := "a-refusal-of-" + strings.ReplaceAll(strings.ReplaceAll(refusal.text, ",", ""), " ", "-")
		code := codeOf(refusal.code.Name())
		remarkAnswered(t, refusal.text, served.send(t.Context(), refusal.text, key), refusal.status, code, false)
		remarkAnswered(t, refusal.text+", again", served.send(t.Context(), refusal.text, key), refusal.status, code, true)
		remarkAnswered(t, refusal.text+", another text under its key", served.send(t.Context(), "short", key), http.StatusUnprocessableEntity, usedByMore, false)
		if runs := served.runs.Load(); runs != int32(index+1) {
			t.Errorf("%s: the handler ran %d times, want %d", refusal.text, runs, index+1)
		}
	}
	if stored := served.stored(t); len(stored) != 0 {
		t.Errorf("the refused requests stored %v, want nothing", stored)
	}
}

// TestARequestBesideOneThatHumaRefusesRunsOnce sends requests under the key of one that Huma still
// reads and will refuse.
func TestARequestBesideOneThatHumaRefusesRunsOnce(t *testing.T) {
	t.Parallel()
	served := newRemarks(t)
	reading, goOn, refused := make(chan struct{}), make(chan struct{}), make(chan *httptest.ResponseRecorder, 1)
	paused := context.WithValue(t.Context(), pausedWhileRead{}, func() {
		close(reading)
		<-goOn
	})
	go func() { refused <- served.send(paused, tooLong, "a-remark") }()
	select {
	case <-reading:
	case early := <-refused:
		t.Fatalf("the long text was answered %d %s before its check ran", early.Code, early.Body)
	}
	beside := served.send(t.Context(), "short", "a-remark")
	same := served.send(t.Context(), tooLong, "a-remark")
	close(goOn)
	remarkAnswered(t, "the long text", <-refused, http.StatusBadRequest, codeOf(apicode.CapExceeded.Name()), false)
	remarkAnswered(t, "another text while the long one is read", beside, http.StatusUnprocessableEntity, usedByMore, false)
	remarkAnswered(t, "the long text while the long text is read", same, http.StatusConflict, codeOf(contracts.IdempotencyKeyInFlight), false)
	if runs := served.runs.Load(); runs != 0 {
		t.Errorf("the handler ran %d times beside the refused request, want none", runs)
	}
	remarkAnswered(t, "the short text after the refusal", served.send(t.Context(), "short", "a-remark"), http.StatusCreated, `"text":"short"`, false)
	remarkAnswered(t, "the short text again", served.send(t.Context(), "short", "a-remark"), http.StatusCreated, `"text":"short"`, true)
	if stored, runs := served.stored(t), served.runs.Load(); !slices.Equal(stored, []string{"short"}) || runs != 1 {
		t.Errorf("%d runs stored %v, want one run that stored one remark", runs, stored)
	}
}

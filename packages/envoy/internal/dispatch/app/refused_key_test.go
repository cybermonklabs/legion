//go:build testhooks

package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc"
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
	Project string `path:"key"`
	Body    scratchRemark
}

type remarkOutput struct{ Body scratchRemark }

const longestRemark = 60

type pausedWhileRead struct{}

func (in *remarkInput) Resolve(ctx huma.Context) []error {
	if pause, paused := ctx.Context().Value(pausedWhileRead{}).(func()); paused {
		pause()
	}
	if len(in.Body.Text) >= longestRemark {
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
	served := openRemarks(t)
	served.server = served.serving(t, remarkOperation(http.MethodPost, "/projects/{key}/scratch-remarks", routing.Policy{Versions: routing.OnlyV2}))
	return served
}

func openRemarks(t *testing.T) *remarks {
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
	return served
}

func remarkOperation(method, path string, stated routing.Policy) routing.Operation[remarkInput, remarkOutput] {
	return routing.Declare(routing.NewSet("scratch", routing.Policy{}), routing.Operation[remarkInput, remarkOutput]{
		Huma: huma.Operation{Method: method, Path: path, Description: "Add a remark to a project.", DefaultStatus: http.StatusCreated},
		Policy: stated.WithDefaults(routing.Policy{
			Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath, Kind: routing.KindCollection,
			Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject,
		}),
	})
}

func (served *remarks) serving(t *testing.T, operations ...routing.Operation[remarkInput, remarkOutput]) apptest.Server {
	t.Helper()
	bindings := make([]routing.Binding, len(operations))
	for index, operation := range operations {
		bindings[index] = routing.Bind(operation, served.add, scratchHooks)
	}
	return apptest.New(t, apptest.WithDatabase(served.database), apptest.WithModule(apptest.Serving("scratch", bindings...)))
}

func (served *remarks) add(ctx context.Context, in *remarkInput) (*remarkOutput, error) {
	served.runs.Add(1)
	remark := in.Body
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
	return &remarkOutput{Body: remark}, nil
}

func (served *remarks) send(ctx context.Context, text, key string) *httptest.ResponseRecorder {
	return sendRemark(ctx, served.server, http.MethodPost, "/api/v2/projects/ACME/scratch-remarks", text, key)
}

func sendRemark(ctx context.Context, server apptest.Server, method, target, text, key string) *httptest.ResponseRecorder {
	request := httptest.NewRequestWithContext(ctx, method, target, strings.NewReader(`{"text":"`+text+`"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(identity.UserHeader, "alice")
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	response := httptest.NewRecorder()
	server.Mux.ServeHTTP(response, request)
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

type keptWriteInput struct {
	Project string `path:"key"`
	Body    *scratchRemark
}

type keptWriteOutput struct {
	Body struct {
		Runs int32 `json:"runs"`
	}
}

type keptWrites struct {
	server   apptest.Server
	database *store.Store
	runs     atomic.Int32
}

func newKeptWrites(t *testing.T, methods ...string) *keptWrites {
	t.Helper()
	served := &keptWrites{database: storetest.Open(t)}
	if _, err := served.database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee, visibility) values ('ACME', 'Acme', 'bob', 'public')`); err != nil {
		t.Fatal(err)
	}
	set := routing.NewSet("scratch", routing.Policy{})
	var bindings []routing.Binding
	for _, method := range methods {
		operation := routing.Declare(set, routing.Operation[keptWriteInput, keptWriteOutput]{
			Huma: huma.Operation{Method: method, Path: "/projects/{key}/scratch-kept", Description: "Count a write."},
			Policy: routing.Policy{
				Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath, Kind: routing.KindSingleton,
				Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject, Versions: routing.OnlyV2,
			},
		})
		bindings = append(bindings, routing.Bind(operation, func(context.Context, *keptWriteInput) (*keptWriteOutput, error) {
			output := &keptWriteOutput{}
			output.Body.Runs = served.runs.Add(1)
			return output, nil
		}, scratchHooks))
	}
	served.server = apptest.New(t, apptest.WithDatabase(served.database), apptest.WithModule(apptest.Serving("scratch", bindings...)))
	return served
}

func sendKept(t *testing.T, server apptest.Server, method, target, body string, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	var sent io.Reader
	if body != "" {
		sent = strings.NewReader(body)
	}
	request := httptest.NewRequestWithContext(t.Context(), method, target, sent)
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set(identity.UserHeader, "alice")
	for index := 0; index < len(headers); index += 2 {
		request.Header.Set(headers[index], headers[index+1])
	}
	response := httptest.NewRecorder()
	server.Mux.ServeHTTP(response, request)
	return response
}

// TestEachWriteThatHumaReadsKeepsItsKey sends each method of a write two times under one
// Idempotency-Key. At /api/v2 a PUT and a DELETE take a key as a POST does, and not at /api/v1, so the
// server asks who reads the request.
func TestEachWriteThatHumaReadsKeepsItsKey(t *testing.T) {
	t.Parallel()
	methods := []string{http.MethodPost, http.MethodPatch, http.MethodPut, http.MethodDelete}
	served := newKeptWrites(t, methods...)
	for index, method := range methods {
		for _, replayed := range []bool{false, true} {
			response := sendKept(t, served.server, method, "/api/v2/projects/ACME/scratch-kept", "", contracts.IdempotencyKeyHeader, "a-kept-"+strings.ToLower(method))
			remarkAnswered(t, method, response, http.StatusOK, fmt.Sprintf(`"runs":%d`, index+1), replayed)
		}
	}
}

var queriesThatHumaRefuses = []struct {
	query string
	code  apicode.Code
}{
	{"session=%zz", apicode.InvalidInput},
	{"session=a;x", apicode.InvalidInput},
	{"session=a&session=b", apicode.InvalidInput},
	{"session=%00;bad", apicode.InvalidInput},
	{"number=1", apicode.QueryKeyUnknown},
}

// TestAQueryIsRefusedBeforeItsKeyIsRead sends a write with a body and one without, whose queries Huma
// refuses, under a key that holds an answer, under a text that is no key and in a new invocation. Each is
// refused in the words of the request without a key, beside the steps of its invocation, of which none ran.
func TestAQueryIsRefusedBeforeItsKeyIsRead(t *testing.T) {
	t.Parallel()
	bodies := map[string]string{http.MethodPatch: `{"text":"short"}`, http.MethodDelete: ""}
	served := newKeptWrites(t, http.MethodPatch, http.MethodDelete)
	const target = "/api/v2/projects/ACME/scratch-kept"
	rows := func() (keys, invocations int) {
		if err := served.database.Pool.QueryRow(t.Context(), `select (select count(*) from request_keys), (select count(*) from request_invocations)`).Scan(&keys, &invocations); err != nil {
			t.Fatal(err)
		}
		return keys, invocations
	}
	for index, method := range []string{http.MethodPatch, http.MethodDelete} {
		body, kept, invocation := bodies[method], "a-kept-"+strings.ToLower(method), "an-invocation-of-"+strings.ToLower(method)
		first := fmt.Sprintf(`"runs":%d`, 2*index+1)
		remarkAnswered(t, method, sendKept(t, served.server, method, target, body, contracts.IdempotencyKeyHeader, kept), http.StatusOK, first, false)
		keysBefore, invocationsBefore := rows()
		for _, refused := range queriesThatHumaRefuses {
			unkeyed := sendKept(t, served.server, method, target+"?"+refused.query, body)
			for why, headers := range map[string][]string{
				"no key":                         nil,
				"a key that holds an answer":     {contracts.IdempotencyKeyHeader, kept},
				"a text that is no key":          {contracts.IdempotencyKeyHeader, "no key"},
				"a new key in a new invocation":  {contracts.IdempotencyKeyHeader, "a-step", contracts.DispatchInvocationIDHeader, invocation, contracts.DispatchInvocationDigestHeader, strings.Repeat("a", 64)},
				"a new invocation without a key": {contracts.DispatchInvocationIDHeader, invocation, contracts.DispatchInvocationDigestHeader, strings.Repeat("a", 64)},
			} {
				why = fmt.Sprintf("%s ?%s with %s", method, refused.query, why)
				response := sendKept(t, served.server, method, target+"?"+refused.query, body, headers...)
				remarkAnswered(t, why, response, http.StatusBadRequest, codeOf(refused.code.Name()), false)
				if said := strings.Replace(response.Body.String(), `,"invocation_steps":[]`, "", 1); said != unkeyed.Body.String() {
					t.Errorf("%s: answered %s, want what the request without a key is answered, %s", why, response.Body, unkeyed.Body)
				}
				if echoed := response.Header().Get(contracts.IdempotencyKeyHeader); echoed != "" {
					t.Errorf("%s: the refusal names the key %q, want none, since nothing is kept under it", why, echoed)
				}
			}
			if keys, invocations := rows(); keys != keysBefore || invocations != invocationsBefore {
				t.Errorf("%s ?%s left %d keys and %d invocations, want the %d and %d before it", method, refused.query, keys, invocations, keysBefore, invocationsBefore)
			}
		}
		remarkAnswered(t, method+" again", sendKept(t, served.server, method, target, body, contracts.IdempotencyKeyHeader, kept), http.StatusOK, first, true)
		corrected := sendKept(t, served.server, method, target, body, contracts.IdempotencyKeyHeader, "a-step",
			contracts.DispatchInvocationIDHeader, invocation, contracts.DispatchInvocationDigestHeader, strings.Repeat("b", 64))
		remarkAnswered(t, method+" corrected, in the same invocation", corrected, http.StatusOK, fmt.Sprintf(`"runs":%d`, 2*index+2), false)
	}
}

const (
	hiddenDocument = "0c0f8f1e-55a7-4d8e-9a53-0d6a4c7d9b10"
	noDocument     = "0c0f8f1e-55a7-4d8e-9a53-0d6a4c7d9b11"
)

type keptDocumentInput struct {
	ID string `path:"id"`
}

// TestAQueryIsRefusedAfterWhatItsCallerMayNotDo sends queries that Huma refuses to a document that
// the caller does not see and to one that does not exist, which must answer alike, and to a write whose
// module refuses the caller the key.
func TestAQueryIsRefusedAfterWhatItsCallerMayNotDo(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, visibility, owner) values ('ACME', 'Acme', 'bob', 'public', null), ('HIDDEN', 'Hidden', 'bob', 'private', 'bob')`,
		`insert into artifacts (id, project_key, slug, name, kind, created_by) values ('` + hiddenDocument + `', 'HIDDEN', 'notes', 'notes.md', 'doc', '{"kind":"user","id":"bob"}')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	set := routing.NewSet("scratch", routing.Policy{})
	policy := routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath, Kind: routing.KindSingleton, Scope: routing.ScopeProject,
		Versions: routing.OnlyV2, IDs: &routing.IDRoute{Reason: "a document's id"}, Refusals: []apicode.Refusal{core.DocumentMissingRefusal},
	}
	owner := func(_ context.Context, path routing.PathValues) (string, bool, error) {
		if path.PathValue("id") == hiddenDocument {
			return "HIDDEN", true, nil
		}
		return "", false, nil
	}
	held := routing.Bind(routing.Declare(set, routing.Operation[keptDocumentInput, keptWriteOutput]{
		Huma: huma.Operation{Method: http.MethodDelete, Path: "/artifacts/{id}/scratch-held", Description: "Count a write of a document."}, Policy: policy,
	}), func(context.Context, *keptDocumentInput) (*keptWriteOutput, error) { return &keptWriteOutput{}, nil }, routing.Hooks{Project: owner, DocumentOwner: owner})
	refusing := scratchHooks
	refusing.AuthorizeRequestKey = func(context.Context, *routing.Request) error {
		return apicode.Refuse(apicode.AskAnswered, "the key is not yours")
	}
	remarked := routing.Bind(remarkOperation(http.MethodPost, "/projects/{key}/scratch-remarks", routing.Policy{Versions: routing.OnlyV2}),
		func(_ context.Context, in *remarkInput) (*remarkOutput, error) {
			return &remarkOutput{Body: in.Body}, nil
		}, refusing)
	server := apptest.New(t, apptest.WithDatabase(database), apptest.WithModule(apptest.Serving("scratch", held, remarked)))

	keyed := []string{contracts.IdempotencyKeyHeader, "a-key", contracts.DispatchInvocationIDHeader, "an-invocation", contracts.DispatchInvocationDigestHeader, strings.Repeat("a", 64)}
	for _, refused := range queriesThatHumaRefuses {
		for why, headers := range map[string][]string{"no key": nil, "a key": keyed[:2], "a key and an invocation": keyed} {
			of := func(document string) *httptest.ResponseRecorder {
				return sendKept(t, server, http.MethodDelete, "/api/v2/artifacts/"+document+"/scratch-held?"+refused.query, "", headers...)
			}
			hidden, missing := of(hiddenDocument), of(noDocument)
			if hidden.Code != missing.Code || !reflect.DeepEqual(hidden.Header(), missing.Header()) ||
				strings.ReplaceAll(hidden.Body.String(), hiddenDocument, noDocument) != missing.Body.String() {
				t.Errorf("?%s with %s: a hidden document answered %d %v %s, and a missing one %d %v %s", refused.query, why,
					hidden.Code, hidden.Header(), hidden.Body, missing.Code, missing.Header(), missing.Body)
			}
		}
		notTheirs := sendKept(t, server, http.MethodPost, "/api/v2/projects/ACME/scratch-remarks?"+refused.query, `{"text":"short"}`, keyed[:2]...)
		remarkAnswered(t, "a key that the module refuses, with ?"+refused.query, notTheirs, http.StatusConflict, codeOf(apicode.AskAnswered.Name()), false)
	}
}

type countedInput struct {
	Project string `path:"key"`
	Number  int    `query:"number" doc:"How many." minimum:"1" default:"1"`
	Dry     bool   `query:"dry_run" doc:"Only try."`
	Body    *scratchRemark
}

// TestHumaChecksNoQueryOfAWriteAfterItsKey reads the parameters of each write that takes a key and that
// Huma reads: a key other than a switch or a plain text would be refused by Huma's schema once the
// request's Idempotency-Key was looked up, unless PassedOver learns to judge it. A scratch write shows
// that such a key is found.
func TestHumaChecksNoQueryOfAWriteAfterItsKey(t *testing.T) {
	t.Parallel()
	set := routing.NewSet("scratch", routing.Policy{})
	counted := routing.Bind(routing.Declare(set, routing.Operation[countedInput, keptWriteOutput]{
		Huma: huma.Operation{Method: http.MethodPost, Path: "/projects/{key}/scratch-counted", Description: "Count a write."},
		Policy: routing.Policy{
			Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath, Kind: routing.KindSingleton,
			Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject, Versions: routing.OnlyV2,
		},
	}), func(context.Context, *countedInput) (*keptWriteOutput, error) { return &keptWriteOutput{}, nil }, scratchHooks)
	composition := app.BuildSets(append(app.Modules(), apptest.Serving("scratch", counted)), append(humadoc.Sets(), set), everyRouteDeps)
	documents, err := composition.RenderOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	stated := map[string]json.RawMessage{}
	for _, document := range documents {
		for path, methods := range readDocument(t, document.Bytes).Paths {
			for method, operation := range methods {
				stated[strings.ToUpper(method)+" "+path] = operation
			}
		}
	}
	type schema struct {
		Type    string
		Default any
		Items   *schema
	}
	var late []string
	for _, route := range composition.Routes {
		if route.Route.Route.PassedOver == nil || !usecases.KeyedMethodForTest(route.Route.Route) {
			continue
		}
		var operation struct {
			Parameters []struct {
				Name, In string
				Required bool
				Schema   json.RawMessage
			}
		}
		if err := json.Unmarshal(stated[route.Key()], &operation); err != nil {
			t.Fatalf("%s: read its operation: %v", route.Key(), err)
		}
		for _, parameter := range operation.Parameters {
			if parameter.In != "query" {
				continue
			}
			var checked schema
			decoder := json.NewDecoder(bytes.NewReader(parameter.Schema))
			decoder.DisallowUnknownFields()
			unchecked := decoder.Decode(&checked) == nil
			if checked.Items != nil {
				checked = *checked.Items
			}
			if !unchecked || parameter.Required || checked.Type != "string" && checked.Type != "boolean" {
				late = append(late, route.Key()+" ?"+parameter.Name)
			}
		}
	}
	if want := []string{"POST /api/v2/projects/{key}/scratch-counted ?number"}; !slices.Equal(late, want) {
		t.Errorf("Huma's schema refuses a value of the query keys %q after the request's key was looked up, want those of the scratch write alone, %q: "+
			"have inputShape.passedOver judge them", late, want)
	}
}

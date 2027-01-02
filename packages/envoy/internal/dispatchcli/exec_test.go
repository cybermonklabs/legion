package dispatchcli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/spf13/cobra"
)

type executorClient struct {
	events   []string
	requests []dispatchclient.Request
	checkErr error
	mode     dispatchclient.Mode
}

func (d *executorClient) Check(_ context.Context, route tools.Route, query, members []string) error {
	d.events = append(d.events, fmt.Sprintf("check:%s:%s:%s", route.Path, strings.Join(query, ","), strings.Join(members, ",")))
	return d.checkErr
}

func (d *executorClient) Mode(context.Context) (dispatchclient.Mode, error) {
	d.events = append(d.events, "mode")
	return d.mode, nil
}

func (d *executorClient) Send(_ context.Context, req dispatchclient.Request, answer any) (dispatchclient.Answer, error) {
	d.events = append(d.events, "send:"+req.Route.Path)
	d.requests = append(d.requests, req)
	if a, ok := answer.(*executorAnswer); ok {
		a.OK = true
	}
	return dispatchclient.Answer{Status: http.StatusOK}, nil
}

func (d *executorClient) Raw(context.Context, string, string, http.Header, []byte) (dispatchclient.Answer, error) {
	d.events = append(d.events, "raw")
	return dispatchclient.Answer{Status: http.StatusOK}, nil
}

type executorInput struct {
	Given   string `json:"given"`
	Omitted string `json:"omitted,omitempty"`
}

type executorAnswer struct {
	OK bool `json:"ok"`
}

func TestExecutorStepOrder(t *testing.T) {
	for _, caller := range []bool{false, true} {
		t.Run(fmt.Sprintf("caller-key=%t", caller), func(t *testing.T) {
			backend := &executorClient{mode: dispatchclient.Keyed}
			cmd := &cobra.Command{Use: "sample"}
			cmd.Flags().String("idempotency-key", "", "")
			if caller {
				if err := cmd.ParseFlags([]string{"--idempotency-key", "caller-key"}); err != nil {
					t.Fatal(err)
				}
			}
			decl := tools.Declaration{
				Steps: []tools.Step{
					{Name: "view", Route: tools.Route{Method: http.MethodGet, Path: "/view"}},
					{Name: "update", Route: tools.Route{Method: http.MethodPost, Path: "/update"}, Writes: true},
				},
				Guards: []tools.Guard{{Step: "update", Description: "Check fixture", ServerTwin: "checkFixture"}},
			}
			guards := map[string]Guard{"update": func(context.Context, Exec, StepInput) error {
				backend.events = append(backend.events, "guard")
				return nil
			}}
			x := &commandExec{cmd: cmd, declaration: decl, client: backend, index: backend, guards: guards}
			if _, err := x.Step(t.Context(), "view", StepInput{Query: url.Values{"key": {"one"}}}, nil); err != nil {
				t.Fatal(err)
			}
			var answer executorAnswer
			if _, err := x.Step(t.Context(), "update", StepInput{Body: executorInput{Given: "value"}}, &answer); err != nil {
				t.Fatal(err)
			}
			if !answer.OK {
				t.Error("Client received no typed answer destination")
			}
			want := []string{"check:/view:key:", "send:/view", "check:/update::given"}
			if !caller {
				want = append(want, "guard")
			}
			want = append(want, "send:/update")
			if !reflect.DeepEqual(backend.events, want) {
				t.Errorf("Step order = %v, want %v", backend.events, want)
			}
			if got := backend.requests[1]; got.Invocation != nil || got.Key == "" || caller && got.Key != "caller-key" {
				t.Errorf("Single write key = %q, invocation = %#v", got.Key, got.Invocation)
			}
			if len(x.records) != 2 || x.records[1].Name != "update" || x.records[1].Route.Path != "/update" || x.records[1].Body != reflect.TypeFor[executorInput]() || x.records[1].Answer != reflect.TypeFor[*executorAnswer]() {
				t.Errorf("Step record = %#v", x.records)
			}
		})
	}
}

func TestExecutorAsksForRecipientsOnTheStepsThatDeclareIt(t *testing.T) {
	backend := &executorClient{}
	x := &commandExec{cmd: &cobra.Command{Use: "sample"}, client: backend, index: backend, declaration: tools.Declaration{Steps: []tools.Step{
		{Name: "read", Route: tools.Route{Method: http.MethodGet, Path: "/read"}},
		{Name: "plain", Writes: true, Route: tools.Route{Method: http.MethodPost, Path: "/plain"}},
		{Name: "asks", Writes: true, Recipients: true, Route: tools.Route{Method: http.MethodDelete, Path: "/asks"}},
	}}}
	for _, name := range []string{"read", "plain", "asks"} {
		if _, err := x.Step(t.Context(), name, StepInput{}, nil); err != nil {
			t.Fatal(err)
		}
	}
	var asked []string
	for _, request := range backend.requests {
		if request.Recipients {
			asked = append(asked, request.Route.Path)
		}
	}
	if len(backend.requests) != 3 || !reflect.DeepEqual(asked, []string{"/asks"}) {
		t.Fatalf("%d requests, recipients asked on %v, want three requests and only /asks asking", len(backend.requests), asked)
	}
}

func TestExecutorRefusesBeforeModeOrSend(t *testing.T) {
	backend := &executorClient{checkErr: errors.New("the schema misses this operation")}
	x := &commandExec{cmd: &cobra.Command{Use: "sample"}, client: backend, index: backend, declaration: tools.Declaration{
		Steps: []tools.Step{{Name: "write", Writes: true, Route: tools.Route{Method: http.MethodPatch, Path: "/write"}}},
	}}
	if _, err := x.Step(t.Context(), "undefined", StepInput{}, nil); err == nil || len(backend.events) != 0 {
		t.Fatalf("Undeclared step ran: %v, %v", err, backend.events)
	}
	if _, err := x.Step(t.Context(), "write", StepInput{}, nil); !errors.Is(err, backend.checkErr) || !reflect.DeepEqual(backend.events, []string{"check:/write::"}) {
		t.Fatalf("Skew refusal: %v, %v", err, backend.events)
	}
}

func TestExecutorSingleWriteRefusesInvocationIDWithoutReadingMode(t *testing.T) {
	backend := &executorClient{mode: dispatchclient.Invocations}
	cmd := &cobra.Command{Use: "sample"}
	cmd.Flags().String("invocation-id", "", "")
	if err := cmd.ParseFlags([]string{"--invocation-id", "0183e845-86cc-7faa-83b9-e504d7fc995c"}); err != nil {
		t.Fatal(err)
	}
	x := &commandExec{cmd: cmd, client: backend, index: backend, declaration: tools.Declaration{
		Steps: []tools.Step{{Name: "write", Writes: true, Route: tools.Route{Method: http.MethodPost, Path: "/write"}}},
	}}
	_, err := x.Step(t.Context(), "write", StepInput{}, nil)
	var usage *clikit.CommandError
	if !errors.As(err, &usage) || !strings.Contains(strings.Join(usage.Problem.Problems, " "), "several writes") || !reflect.DeepEqual(backend.events, []string{"check:/write::"}) {
		t.Fatalf("refusal %v, events %v, want a usage refusal after the route check alone", err, backend.events)
	}
}

func TestExecutorCompoundWriteKeys(t *testing.T) {
	decl := tools.Declaration{Steps: []tools.Step{
		{Name: "one", Writes: true, Route: tools.Route{Method: http.MethodPost, Path: "/one"}},
		{Name: "two", Writes: true, Route: tools.Route{Method: http.MethodPost, Path: "/two"}},
	}}
	run := func(title string) []dispatchclient.Request {
		cmd := &cobra.Command{Use: "sample"}
		cmd.Flags().String("invocation-id", "", "")
		cmd.Flags().String("title", "", "")
		if err := cmd.ParseFlags([]string{"--invocation-id", "0183e845-86cc-7faa-83b9-e504d7fc995c", "--title", title}); err != nil {
			t.Fatal(err)
		}
		backend := &executorClient{mode: dispatchclient.Invocations}
		x := &commandExec{cmd: cmd, client: backend, index: backend, declaration: decl}
		for _, name := range []string{"one", "two"} {
			if _, err := x.Step(t.Context(), name, StepInput{}, nil); err != nil {
				t.Fatal(err)
			}
		}
		want := []string{"check:/one::", "mode", "send:/one", "check:/two::", "send:/two"}
		if !reflect.DeepEqual(backend.events, want) {
			t.Errorf("Compound events = %v, want %v", backend.events, want)
		}
		return backend.requests
	}
	first, repeat, changed := run("same"), run("same"), run("different")
	for i := range first {
		if first[i].Invocation == nil || repeat[i].Invocation == nil || changed[i].Invocation == nil {
			t.Fatal("Compound write has no invocation")
		}
		if first[i].Key == "" || first[i].Key != repeat[i].Key || first[i].Invocation.Digest == "" || *first[i].Invocation != *repeat[i].Invocation || first[i].Invocation.Digest == changed[i].Invocation.Digest {
			t.Errorf("Compound write did not bind the caller's input: %#v %#v %#v", first[i], repeat[i], changed[i])
		}
	}
	if *first[0].Invocation != *first[1].Invocation || first[0].Key == first[1].Key {
		t.Errorf("Compound writes did not share one invocation and distinct keys: %#v", first)
	}
}

func TestExecutorUnknownWriteExit(t *testing.T) {
	failure := &dispatchclient.Error{Outcome: dispatchclient.Unknown, Sent: true}
	problem, ok := commandFailure(failure, nil).(*clikit.CommandError)
	if !ok || problem.Exit != 75 || problem.Problem.Applied != clikit.AppliedUnknown {
		t.Fatalf("Unknown write outcome: %#v", problem)
	}
}

func TestExecutorMultipart(t *testing.T) {
	type exchange struct {
		contentType string
		body        []byte
		digest      string
	}
	received := make(chan exchange, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/openapi" {
			_, _ = io.WriteString(w, `{
				"openapi":"3.1.0","x-dispatch-invocations":true,
				"paths":{
					"/upload":{"post":{"requestBody":{"content":{
						"multipart/form-data":{"schema":{"properties":{"label":{},"caption":{},"upload":{}}}}
					}}}},
					"/finish":{"post":{}}
				}
			}`)
			return
		}
		if r.URL.Path != "/upload" || r.Method != http.MethodPost {
			t.Errorf("Unexpected operation: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		received <- exchange{r.Header.Get("Content-Type"), body, r.Header.Get("Dispatch-Invocation-Digest")}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	decl := tools.Declaration{Steps: []tools.Step{
		{Name: "upload", Writes: true, Route: tools.Route{Method: http.MethodPost, Path: "/upload", Document: tools.Public}},
		{Name: "finish", Writes: true, Route: tools.Route{Method: http.MethodPost, Path: "/finish", Document: tools.Public}},
	}}
	run := func(field, payload string, pointer bool) error {
		cmd := &cobra.Command{Use: "sample"}
		cmd.Flags().String("invocation-id", "0183e845-86cc-7faa-83b9-e504d7fc995c", "")
		opts := dispatchclient.Options{BaseURL: server.URL, Doer: server.Client()}
		opts.Index = dispatchclient.NewIndex(opts)
		x := &commandExec{
			cmd: cmd, client: dispatchclient.New(opts), index: opts.Index, declaration: decl,
			runtimeFrame: &runtimeFrame{stdio: Stdio{Stdin: strings.NewReader(payload)}},
		}
		content, err := x.ReadFile("upload-file", "-", 100)
		if err != nil {
			return err
		}
		form := Multipart{
			Fields: []FormField{{Name: "label", Value: "one"}, {Name: "caption", Value: "two"}},
			Files:  []FormFile{{Field: field, Name: "test.txt", ContentType: "text/plain", Body: content}},
		}
		var body any = form
		if pointer {
			body = &form
		}
		_, err = x.Step(t.Context(), "upload", StepInput{Body: body}, nil)
		return err
	}
	var observations []exchange
	for _, input := range []struct {
		payload string
		pointer bool
	}{{"payload\r\n", false}, {"payload\r\n", true}, {"changed", false}} {
		if err := run("upload", input.payload, input.pointer); err != nil {
			t.Fatalf("Send declared multipart: %v", err)
		}
		observations = append(observations, <-received)
	}
	first, repeated, changed := observations[0], observations[1], observations[2]
	if first.contentType != repeated.contentType || !bytes.Equal(first.body, repeated.body) || first.digest == "" || first.digest != repeated.digest || first.digest == changed.digest {
		t.Fatalf("Equal multipart input changed its wire encoding or digest, or changed file data kept the same digest: %q %q %q", first.digest, repeated.digest, changed.digest)
	}
	media, params, err := mime.ParseMediaType(first.contentType)
	if err != nil || media != "multipart/form-data" || params["boundary"] == "" {
		t.Fatalf("Content-Type = %q (%v)", first.contentType, err)
	}
	reader := multipart.NewReader(bytes.NewReader(first.body), params["boundary"])
	for _, want := range []struct{ field, filename, content, media string }{
		{"label", "", "one", ""},
		{"caption", "", "two", ""},
		{"upload", "test.txt", "payload\r\n", "text/plain"},
	} {
		part, err := reader.NextPart()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(part)
		if err != nil || part.FormName() != want.field || part.FileName() != want.filename || part.Header.Get("Content-Type") != want.media || string(data) != want.content {
			t.Fatalf("Part = %v %q (%v), want %+v", part.Header, data, err, want)
		}
	}
	if _, err := reader.NextPart(); err != io.EOF {
		t.Fatalf("Trailing multipart part: %v", err)
	}
	err = run("unknown", "payload", false)
	var refusal *dispatchclient.Error
	if !errors.As(err, &refusal) || refusal.Problem.Code != "SERVER_REFUSED_FLAG" || !strings.Contains(refusal.Problem.Detail, `"unknown"`) || len(received) != 0 {
		t.Fatalf("Undeclared multipart body member: error %v, operations %d", err, len(received))
	}
}

func TestExecutorKeylessWriteSendsOnce(t *testing.T) {
	for _, key := range []string{"", "caller-key"} {
		t.Run("key="+key, func(t *testing.T) {
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v2/openapi" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				if _, present := r.Header[http.CanonicalHeaderKey("Idempotency-Key")]; present {
					t.Errorf("Keyless route received an Idempotency-Key header")
				}
				if attempts.Add(1) == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer server.Close()
			cmd := &cobra.Command{Use: "sample"}
			cmd.Flags().String("idempotency-key", key, "")
			client := dispatchclient.New(dispatchclient.Options{BaseURL: server.URL, Doer: server.Client()})
			x := &commandExec{cmd: cmd, client: client, declaration: tools.Declaration{Steps: []tools.Step{{
				Name: "write", Writes: true, Keyless: true, Route: tools.Route{Method: http.MethodPost, Path: "/write", Document: tools.Unlisted},
			}}}}
			reply, err := x.Step(t.Context(), "write", StepInput{Body: executorInput{Given: "payload"}}, nil)
			if err == nil || reply.Status != http.StatusServiceUnavailable || attempts.Load() != 1 {
				t.Fatalf("Keyless write status %d, attempts %d, error %v", reply.Status, attempts.Load(), err)
			}
			if x.key != "" || len(x.writes) != 1 || x.writes[0].Applied != clikit.AppliedUnknown || x.writes[0].Key != "" {
				t.Errorf("Keyless write allocated a key or lost its outcome: key %q, writes %+v", x.key, x.writes)
			}
		})
	}
}

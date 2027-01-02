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
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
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

func TestExecutorGuardRunsOncePerStep(t *testing.T) {
	decl := tools.Declaration{
		Steps: []tools.Step{{Name: "upload", Writes: true, Route: tools.Route{Method: http.MethodPost, Path: "/upload"}}},
		Guards: []tools.Guard{
			{Step: "upload", Description: "Check the file size", Notice: "The size check did not run."},
			{Step: "upload", Description: "Check the name", Notice: "The name check did not run."},
		},
	}
	for _, key := range []string{"", "caller-key"} {
		t.Run("key="+key, func(t *testing.T) {
			cmd := &cobra.Command{Use: "sample"}
			cmd.Flags().String("idempotency-key", key, "")
			calls := 0
			guards := map[string]Guard{"upload": func(context.Context, Exec, StepInput) error {
				calls++
				return nil
			}}
			backend := &executorClient{mode: dispatchclient.Keyed}
			x := &commandExec{cmd: cmd, declaration: decl, client: backend, index: backend, guards: guards}
			if _, err := x.Step(t.Context(), "upload", StepInput{}, nil); err != nil {
				t.Fatal(err)
			}
			wantCalls, wantNotices := 1, []string(nil)
			if key != "" {
				wantCalls, wantNotices = 0, []string{"The size check did not run.", "The name check did not run."}
			}
			if calls != wantCalls || !reflect.DeepEqual(x.notices, wantNotices) || len(backend.requests) != 1 {
				t.Errorf("Guard callback ran %d times with notices %q and %d requests, want %d times with notices %q", calls, x.notices, len(backend.requests), wantCalls, wantNotices)
			}
		})
	}
}

func TestExecutorRepeatedWriteStepKeys(t *testing.T) {
	upload := tools.Step{Name: "upload", Writes: true, Route: tools.Route{Method: http.MethodPost, Path: "/upload"}}
	create := tools.Step{Name: "create", Writes: true, Route: tools.Route{Method: http.MethodPost, Path: "/create"}}
	run := func(t *testing.T, steps []tools.Step, mode dispatchclient.Mode, flags []string, calls ...string) []string {
		t.Helper()
		cmd := &cobra.Command{Use: "sample"}
		cmd.Flags().String("idempotency-key", "", "")
		cmd.Flags().String("invocation-id", "", "")
		if err := cmd.ParseFlags(flags); err != nil {
			t.Fatal(err)
		}
		backend := &executorClient{mode: mode}
		x := &commandExec{cmd: cmd, client: backend, index: backend, declaration: tools.Declaration{Steps: steps}}
		for _, name := range calls {
			if _, err := x.Step(t.Context(), name, StepInput{}, nil); err != nil {
				t.Fatal(err)
			}
		}
		var keys []string
		for _, request := range backend.requests {
			keys = append(keys, request.Key)
		}
		return keys
	}
	distinct := func(keys []string, want int) bool {
		seen := map[string]bool{}
		for _, key := range keys {
			if key == "" || seen[key] {
				return false
			}
			seen[key] = true
		}
		return len(seen) == want
	}
	compound := []tools.Step{upload, create}
	invocation := []string{"--invocation-id", "0183e845-86cc-7faa-83b9-e504d7fc995c"}
	first := run(t, compound, dispatchclient.Invocations, invocation, "upload", "upload", "create")
	if !distinct(first, 3) || !reflect.DeepEqual(first, run(t, compound, dispatchclient.Invocations, invocation, "upload", "upload", "create")) {
		t.Errorf("Invocation keys %q: want one key for each write, the same on a rerun of the invocation", first)
	}
	if keys := run(t, compound, dispatchclient.Keyed, nil, "upload", "upload", "create"); !distinct(keys, 3) {
		t.Errorf("Keyed compound keys %q: want one key for each write", keys)
	}
	caller := []string{"--idempotency-key", "caller-key"}
	single := run(t, []tools.Step{upload}, dispatchclient.Keyed, caller, "upload", "upload")
	if !distinct(single, 2) || single[0] != "caller-key" || !reflect.DeepEqual(single, run(t, []tools.Step{upload}, dispatchclient.Keyed, caller, "upload", "upload")) {
		t.Errorf("One-step keys %q: want the caller's key, then another key that a rerun repeats", single)
	}
}

func TestExecutorDigestKeepsEveryFileOfAFlag(t *testing.T) {
	dir := t.TempDir()
	first, second := filepath.Join(dir, "first.png"), filepath.Join(dir, "second.png")
	digest := func(t *testing.T, one, two string) string {
		t.Helper()
		for path, body := range map[string]string{first: one, second: two} {
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		cmd := &cobra.Command{Use: "sample"}
		cmd.Flags().String("invocation-id", "", "")
		cmd.Flags().StringArray("image", nil, "")
		if err := cmd.ParseFlags([]string{"--invocation-id", "0183e845-86cc-7faa-83b9-e504d7fc995c", "--image", first, "--image", second}); err != nil {
			t.Fatal(err)
		}
		backend := &executorClient{mode: dispatchclient.Invocations}
		x := &commandExec{runtimeFrame: &runtimeFrame{}, cmd: cmd, client: backend, index: backend, declaration: tools.Declaration{Steps: []tools.Step{
			{Name: "upload", Writes: true, Route: tools.Route{Method: http.MethodPost, Path: "/upload"}},
			{Name: "create", Writes: true, Route: tools.Route{Method: http.MethodPost, Path: "/create"}},
		}}}
		for _, path := range []string{first, second} {
			if _, err := x.ReadFile("image", path, 1024); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := x.Step(t.Context(), "create", StepInput{}, nil); err != nil {
			t.Fatal(err)
		}
		if len(backend.requests) != 1 || backend.requests[0].Invocation == nil || backend.requests[0].Invocation.Digest == "" {
			t.Fatalf("The write carried no invocation digest: %#v", backend.requests)
		}
		return backend.requests[0].Invocation.Digest
	}
	base := digest(t, "one", "two")
	if again := digest(t, "one", "two"); again != base {
		t.Errorf("The same files gave digests %s and %s", base, again)
	}
	if changed := digest(t, "ONE", "two"); changed == base {
		t.Error("A change to the first file of --image left the digest unchanged")
	}
	if swapped := digest(t, "two", "one"); swapped == base {
		t.Error("Reading the files of --image in the other order left the digest unchanged")
	}
}

func TestLeafStepsDecideCompoundWrite(t *testing.T) {
	var mu sync.Mutex
	var sent []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/openapi" {
			_, _ = io.WriteString(w, `{"openapi":"3.1.0","x-dispatch-invocations":true,"paths":{"/api/v2/projects/{key}/results":{"post":{}},"/api/v2/projects/{key}/notes":{"post":{}}}}`)
			return
		}
		key, _ := strconv.Unquote(r.Header.Get("Idempotency-Key"))
		line := r.URL.Path + " key=" + key
		for name := range r.Header {
			if strings.Contains(strings.ToLower(name), "invocation") {
				line += " " + name
			}
		}
		mu.Lock()
		sent = append(sent, line)
		mu.Unlock()
		w.Header().Set("Idempotency-Key", r.Header.Get("Idempotency-Key"))
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	env := func(name string) string {
		switch name {
		case "DISPATCH_URL":
			return server.URL
		case "DISPATCH_RESULTS_TOKEN":
			return "fixture-airlock"
		}
		return ""
	}
	decl := tools.Declaration{Tool: "dispatch_result", Right: tools.RightNone, Steps: []tools.Step{
		{Name: "record", Role: tools.Main, Writes: true, Route: tools.Route{Method: http.MethodPost, Path: "/api/v2/projects/{key}/results", Document: tools.Public}},
		{Name: "note", Role: tools.Main, Writes: true, Route: tools.Route{Method: http.MethodPost, Path: "/api/v2/projects/{key}/notes", Document: tools.Public}},
	}}
	call := func(own []tools.Step, step string) (int, string, []string) {
		mu.Lock()
		sent = nil
		mu.Unlock()
		var stderr bytes.Buffer
		group := func(r Registrar) {
			cmd := &cobra.Command{Use: "record", Short: "Record a result"}
			cmd.Flags().String("project", "", "Project key")
			cmd.Flags().String("idempotency-key", "", "Key of the write")
			cmd.Flags().String("invocation-id", "", "Invocation of the writes")
			r.Add(r.Group("result", "Work with results"), cmd, Command{Tool: "dispatch_result", Steps: own, Run: func(ctx context.Context, x Exec, _ []string) error {
				_, err := x.Step(ctx, step, StepInput{Path: map[string]string{"key": "DSP"}}, nil)
				return err
			}})
		}
		code := Main([]string{"result", "record", "--project", "DSP", "--idempotency-key", "caller-key"}, env, Stdio{Stdout: io.Discard, Stderr: &stderr}, []tools.Declaration{decl}, group)
		mu.Lock()
		defer mu.Unlock()
		return code, stderr.String(), slices.Clone(sent)
	}
	if code, stderr, got := call([]tools.Step{{Name: "record"}}, "record"); code != 0 || stderr != "" || !reflect.DeepEqual(got, []string{"/api/v2/projects/DSP/results key=caller-key"}) {
		t.Errorf("A leaf that names its one write step: exit %d, stderr %q, sent %q", code, stderr, got)
	}
	if code, stderr, got := call(nil, "record"); code != 2 || !strings.Contains(stderr, "Use --invocation-id for a command that makes several writes.") || len(got) != 0 {
		t.Errorf("A leaf that names no steps runs every write of its declaration: exit %d, stderr %q, sent %q", code, stderr, got)
	}
	if code, stderr, got := call([]tools.Step{{Name: "record"}}, "note"); code != 1 || !strings.Contains(stderr, `"note"`) || len(got) != 0 {
		t.Errorf("A leaf sent a step it does not name: exit %d, stderr %q, sent %q", code, stderr, got)
	}
}

func TestBareDashRefusalNamesEveryFlag(t *testing.T) {
	bareDash := func(flag string) string {
		return flag + ` - sends the one character "-". ` + flag + "-file <path> reads " + flag + " from a file, and " + flag + "-file - reads it from stdin. One flag of a call may read stdin."
	}
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	env := func(name string) string {
		switch name {
		case "DISPATCH_URL":
			return server.URL
		case "DISPATCH_RESULTS_TOKEN":
			return "fixture-airlock"
		}
		return ""
	}
	ran := 0
	group := func(r Registrar) {
		cmd := &cobra.Command{Use: "record", Short: "Record a result"}
		cmd.Flags().String("project", "", "Project key")
		for _, name := range []string{"run", "observed", "note"} {
			cmd.Flags().String(name, "", "Text")
			cmd.Flags().String(name+"-file", "", "Text from a file")
		}
		r.Add(r.Group("result", "Work with results"), cmd, Command{Tool: "dispatch_result", Run: func(ctx context.Context, x Exec, _ []string) error {
			ran++
			for _, name := range []string{"run", "observed", "note"} {
				if _, err := x.ReadText(name, flagValue(x.Command(), name), flagValue(x.Command(), name+"-file")); err != nil {
					return err
				}
			}
			_, err := x.Step(ctx, "record", StepInput{Path: map[string]string{"key": "DSP"}}, nil)
			return err
		}})
	}
	decl := tools.Declaration{Tool: "dispatch_result", Right: tools.RightNone, Steps: []tools.Step{{Name: "record", Role: tools.Main, Writes: true, Route: tools.Route{Method: http.MethodPost, Path: "/api/v2/projects/{key}/results", Document: tools.Public}}}}
	for _, extra := range [][]string{nil, {"--dry-run"}} {
		ran = 0
		var stdout, stderr bytes.Buffer
		args := append([]string{"result", "record", "--project", "DSP", "--observed", "-", "--note-file", "-", "--run=-", "--observed", "-"}, extra...)
		code := Main(args, env, Stdio{Stdin: strings.NewReader("stdin text"), Stdout: &stdout, Stderr: &stderr}, []tools.Declaration{decl}, group)
		text := stderr.String()
		observed, run := strings.Index(text, bareDash("--observed")), strings.Index(text, bareDash("--run"))
		if code != 2 || observed < 0 || run < observed || strings.Count(text, "sends the one character") != 2 || strings.Contains(text, "Allowed flags") || strings.Contains(text, "Example:") || stdout.Len() != 0 || ran != 0 || requests.Load() != 0 {
			t.Errorf("%q: exit %d, leaf ran %d times, %d requests, stdout %q, stderr %q", args, code, ran, requests.Load(), stdout.String(), text)
		}
	}
}

func TestOneWriteLeafSendsOneWrite(t *testing.T) {
	var steps []tools.Step
	var names []string
	for _, name := range []string{"set-daemon", "set-architecture", "set-spec", "set-new-issue"} {
		steps = append(steps, tools.Step{Name: name, Writes: true, Route: tools.Route{Method: http.MethodPut, Path: "/" + name}})
		names = append(names, name)
	}
	cmd := &cobra.Command{Use: "set"}
	cmd.Flags().String("idempotency-key", "caller-key", "")
	cmd.Flags().String("invocation-id", "", "")
	backend := &executorClient{mode: dispatchclient.Invocations}
	x := &commandExec{cmd: cmd, client: backend, index: backend, declaration: tools.Declaration{Steps: steps}, own: names, oneWrite: true}
	if _, err := x.Step(t.Context(), "set-spec", StepInput{}, nil); err != nil {
		t.Fatalf("The one write was refused: %v", err)
	}
	if want := []string{"check:/set-spec::", "send:/set-spec"}; !reflect.DeepEqual(backend.events, want) || backend.requests[0].Key != "caller-key" || backend.requests[0].Invocation != nil {
		t.Errorf("One write: events %v, want %v; key %q, invocation %#v", backend.events, want, backend.requests[0].Key, backend.requests[0].Invocation)
	}
	_, err := x.Step(t.Context(), "set-daemon", StepInput{}, nil)
	var refusal *clikit.CommandError
	if !errors.As(err, &refusal) || refusal.Exit != 1 || len(backend.requests) != 1 || len(backend.events) != 2 {
		t.Errorf("A second write of a one-write call: %#v, events %v", err, backend.events)
	}
}

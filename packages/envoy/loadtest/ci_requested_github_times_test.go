package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCIRequestedGitHubAnswerDueUsesHandlerStart(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		path   string
		delay  time.Duration
		status int
	}{
		{"a delayed listing", "/repos/" + crOwner + "/" + crRepo + "/commits/" + crHeadSHA(42) + "/status", 40 * time.Millisecond, http.StatusOK},
		{"a response without modeled delay", "/installation/repositories", 0, http.StatusOK},
		{"a refused request", "/unmodelled", 0, http.StatusNotFound},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake, _, finish, dir := crGitHubTimesRig(t, 40*time.Millisecond)
			client := crGitHubTimesClient(t)
			fake.requests.mu.Lock()
			release := sync.OnceFunc(fake.requests.mu.Unlock)
			t.Cleanup(release)
			request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, fake.baseURL+row.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "token ghs_fixture")
			response, err := client.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			_, readErr := io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			if readErr != nil || response.StatusCode != row.status {
				t.Fatalf("response status %d, body error %v", response.StatusCode, readErr)
			}
			answered := time.Now()
			if state := fake.requests.reached(answered); !state.writing {
				t.Error("the response ended without registering its pending main call evidence")
			}
			release()
			finish()
			calls := crRowsIn[struct {
				crGitHubRequest
				AnswerDue time.Time `json:"answer_due"`
			}](t, filepath.Join(dir, crFileCalls))
			if len(calls) != 1 {
				t.Fatalf("recorded %d calls, want one", len(calls))
			}
			call := calls[0]
			if call.AnswerDue.IsZero() || !call.AnswerDue.Equal(call.T.Add(row.delay)) {
				t.Errorf("answer due %s, want handler start %s plus %s", call.AnswerDue, call.T, row.delay)
			}
			times := crRowsIn[crCallTimesJSON](t, filepath.Join(dir, "github-call-times.jsonl"))
			if len(times) != 1 {
				t.Fatalf("recorded %d timing rows, want one", len(times))
			}
			observed := times[0]
			if !observed.T.Equal(call.T) || observed.Method != call.Method || observed.Path != call.Path || observed.SHA != call.SHA {
				t.Errorf("timing identity %+v does not match call %+v", observed, call)
			}
			if observed.AnswerWritten.IsZero() || observed.AnswerWritten.Before(call.Done) || observed.AnswerWritten.Before(call.AnswerDue) {
				t.Errorf("answer written %s, pending evidence %s, modeled due %s", observed.AnswerWritten, call.Done, call.AnswerDue)
			}
			if !observed.ClientLeft.IsZero() {
				t.Errorf("a completed response recorded client departure at %s", observed.ClientLeft)
			}
		})
	}
}

func TestCIRequestedGitHubWorkflowRunsFollowTheSelectedHead(t *testing.T) {
	t.Parallel()
	const delay = 40 * time.Millisecond
	at := time.Date(2026, time.December, 26, 12, 0, 0, 0, time.UTC)
	sha, other, failing := crHeadSHA(42), crHeadSHA(43), crHeadSHA(44)
	fake, _, finish, dir := crGitHubTimesRig(t, delay, func(fake *crFake) {
		fake.register(crNewHead(crKindWithheld, 42, sha, crShape{Runs: 3, Suites: 2}, at))
		fake.register(crNewHead(crKindSettled, 43, other, crShape{Runs: 1, Suites: 1}, at))
		fake.register(crNewHead(crKindFailing, 44, failing, crShape{Runs: 1, Suites: 1}, at))
		fake.tokens["ghs_actions"] = crToken{expires: time.Now().Add(time.Hour), perms: map[string]string{"actions": "read"}}
		now := time.Now()
		fake.injectFailures(now.Add(-time.Hour), now.Add(time.Hour))
	})
	client := crGitHubTimesClient(t)
	base := fake.baseURL + "/repos/" + crOwner + "/" + crRepo + "/actions/runs?head_sha="
	target := base + sha + "&per_page=100"
	var paths []string
	get := func(target, token, etag string, status int) (http.Header, []byte) {
		t.Helper()
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "token "+token)
		request.Header.Set("If-None-Match", etag)
		paths = append(paths, request.URL.RequestURI())
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil || response.StatusCode != status {
			t.Fatalf("GET %s answered %d, body %s, error %v; want %d", target, response.StatusCode, body, err, status)
		}
		return response.Header, body
	}
	type workflowRun struct {
		ID           uint64 `json:"id"`
		CheckSuiteID uint64 `json:"check_suite_id"`
		HeadSHA      string `json:"head_sha"`
		Event        string `json:"event"`
		Path         string `json:"path"`
		RunAttempt   int    `json:"run_attempt"`
		RunStartedAt string `json:"run_started_at"`
		Status       string `json:"status"`
		Conclusion   string `json:"conclusion"`
	}
	requirePage := func(body []byte, total int, want ...workflowRun) {
		t.Helper()
		var page struct {
			Total int           `json:"total_count"`
			Runs  []workflowRun `json:"workflow_runs"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatal(err)
		}
		if page.Total != total || !slices.Equal(page.Runs, want) {
			t.Fatalf("workflow page %+v, want total %d and runs %+v", page, total, want)
		}
	}
	first := workflowRun{4201, 4201, sha, "pull_request", ".github/workflows/ci-requested-01.yml", 1, "2026-12-26T11:55:00Z", "in_progress", ""}
	second := workflowRun{4202, 4202, sha, "pull_request", ".github/workflows/ci-requested-02.yml", 1, "2026-12-26T11:55:00Z", "completed", "success"}
	get(target, "ghs_fixture", "", http.StatusForbidden)
	header, body := get(target, "ghs_actions", "", http.StatusOK)
	requirePage(body, 2, first, second)
	etag := header.Get("ETag")
	if etag == "" {
		t.Fatal("the workflow listing has no ETag")
	}
	header, body = get(target, "ghs_actions", etag, http.StatusNotModified)
	if len(body) != 0 || header.Get("ETag") != etag || header.Get("Link") != "" {
		t.Fatalf("conditional response header %v, body %s; want the same ETag and no body or Link", header, body)
	}
	_, body = get(base+other+"&per_page=100", "ghs_actions", "", http.StatusOK)
	requirePage(body, 1, workflowRun{4301, 4301, other, "pull_request", ".github/workflows/ci-requested-01.yml", 1, "2026-12-26T11:55:00Z", "completed", "success"})
	header, body = get(base+sha+"&per_page=1", "ghs_actions", "", http.StatusOK)
	requirePage(body, 2, first)
	next := fake.baseURL + "/repos/" + crOwner + "/" + crRepo + "/actions/runs?head_sha=" + sha + "&page=2&per_page=1"
	if want := "<" + next + `>; rel="next", <` + next + `>; rel="last"`; header.Get("Link") != want {
		t.Fatalf("workflow Link %q, want %q", header.Get("Link"), want)
	}
	header, body = get(next, "ghs_actions", "", http.StatusOK)
	requirePage(body, 2, second)
	if header.Get("Link") != "" {
		t.Fatalf("the last workflow page has Link %q", header.Get("Link"))
	}
	if err := fake.complete(sha); err != nil {
		t.Fatal(err)
	}
	first.Status, first.Conclusion = "completed", "success"
	header, body = get(target, "ghs_actions", etag, http.StatusOK)
	requirePage(body, 2, first, second)
	if header.Get("ETag") == "" || header.Get("ETag") == etag {
		t.Fatal("workflow completion kept the old validator")
	}
	etag = header.Get("ETag")
	fake.register(crNewHead(crKindSettled, 42, sha, crShape{Runs: 4, Suites: 3}, at))
	header, body = get(target, "ghs_actions", etag, http.StatusOK)
	requirePage(body, 3, first, second, workflowRun{4203, 4203, sha, "pull_request", ".github/workflows/ci-requested-03.yml", 1, "2026-12-26T11:55:00Z", "completed", "success"})
	if header.Get("ETag") == "" || header.Get("ETag") == etag {
		t.Fatal("workflow growth kept the old validator")
	}
	get(base+sha+"&page=0", "ghs_actions", "", http.StatusUnprocessableEntity)
	get(base+failing+"&per_page=100", "ghs_actions", "", http.StatusBadGateway)
	fake.injectFailures(time.Time{}, time.Time{})
	_, body = get(base+failing+"&per_page=100", "ghs_actions", "", http.StatusOK)
	requirePage(body, 0)
	finish()
	calls := crRowsIn[crGitHubRequest](t, filepath.Join(dir, crFileCalls))
	wantCalls := []struct {
		sha               string
		status, number    int
		page, perPage     int
		objects, total    int
		delayed, injected bool
	}{
		{sha, 403, 0, 0, 0, 0, 0, false, false},
		{sha, 200, 42, 1, 100, 2, 2, true, false},
		{sha, 304, 42, 1, 100, 2, 2, true, false},
		{other, 200, 43, 1, 100, 1, 1, true, false},
		{sha, 200, 42, 1, 1, 1, 2, true, false},
		{sha, 200, 42, 2, 1, 1, 2, true, false},
		{sha, 200, 42, 1, 100, 2, 2, true, false},
		{sha, 200, 42, 1, 100, 3, 3, true, false},
		{sha, 422, 0, 0, 0, 0, 0, false, false},
		{failing, 502, 44, 0, 0, 0, 0, true, true},
		{failing, 200, 44, 1, 100, 0, 0, true, false},
	}
	if len(calls) != len(wantCalls) {
		t.Fatalf("recorded %d workflow calls, want %d", len(calls), len(wantCalls))
	}
	for i, want := range wantCalls {
		call := calls[i]
		if call.Method != http.MethodGet || call.Route != "/repos/{owner}/{repo}/actions/runs" || call.Path != paths[i] ||
			call.Auth != "token" || call.SHA != want.sha || call.Status != want.status || call.Number != want.number ||
			call.Page != want.page || call.PerPage != want.perPage || call.Objects != want.objects || call.Total != want.total ||
			call.NotModified != (want.status == http.StatusNotModified) || call.Injected != want.injected {
			t.Errorf("workflow call %d has incorrect evidence: %+v, want %+v", i, call, want)
		}
		due := call.T
		if want.delayed {
			due = due.Add(delay)
		}
		if !call.AnswerDue.Equal(due) || call.Done.Before(due) || call.DelayMs != float64(call.Done.Sub(call.T))/float64(time.Millisecond) {
			t.Errorf("workflow call %d has incorrect delay evidence: %+v, want answer due %s", i, call, due)
		}
	}
}

func TestCIRequestedGitHubClientDepartureDoesNotRecordASuccessfulWrite(t *testing.T) {
	t.Parallel()
	for _, stalled := range []bool{false, true} {
		name := "during the planned delay"
		if stalled {
			name = "while answer work holds the fake lock"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake, server, finish, dir := crGitHubTimesRig(t, time.Minute)
			entered := make(chan context.Context, 1)
			server.server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				entered <- r.Context()
				fake.ServeHTTP(w, r)
			})
			release := func() {}
			if stalled {
				fake.mu.Lock()
				release = sync.OnceFunc(fake.mu.Unlock)
				t.Cleanup(release)
			}
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, fake.baseURL+"/repos/"+crOwner+"/"+crRepo+"/commits/"+crHeadSHA(42)+"/status", nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "token ghs_fixture")
			returned := make(chan error, 1)
			client := crGitHubTimesClient(t)
			go func() {
				response, err := client.Do(request)
				if response != nil {
					_ = response.Body.Close()
				}
				returned <- err
			}()
			serverContext := testwait.Receive(t, "the server to accept the request", entered)
			left := time.Now()
			cancel()
			if err := testwait.Receive(t, "the canceled client call to return", returned); !errors.Is(err, context.Canceled) {
				t.Fatalf("client returned %v, want context cancellation", err)
			}
			testwait.Receive(t, "the server to observe client cancellation", serverContext.Done())
			if stalled {
				testwait.Span(t, 100*time.Millisecond, "the request context ended while answer work holds the fake lock; no later handler action can expose whether its departure callback timestamps the event immediately")
			}
			released := time.Now()
			release()
			finish()
			times := crRowsIn[crCallTimesJSON](t, filepath.Join(dir, "github-call-times.jsonl"))
			if len(times) != 1 {
				t.Fatalf("recorded %d timing rows, want one", len(times))
			}
			observed := times[0]
			if observed.ClientLeft.IsZero() || observed.ClientLeft.Before(left) {
				t.Errorf("departure %s, client canceled at %s", observed.ClientLeft, left)
			}
			if stalled && !observed.ClientLeft.Before(released) {
				t.Errorf("departure %s was not captured before answer work resumed at %s", observed.ClientLeft, released)
			}
			if !observed.AnswerWritten.IsZero() {
				t.Errorf("canceled request recorded a successful response at %s", observed.AnswerWritten)
			}
		})
	}
}

func TestCIRequestedGitHubLegacyCallsLeaveTimingUnknown(t *testing.T) {
	t.Parallel()
	var call crGitHubRequest
	if err := json.Unmarshal([]byte(`{"t":"2026-12-27T00:00:00Z","done":"2026-12-27T00:00:00.025Z","method":"GET","path":"/legacy","status":200,"delay_ms":25}`), &call); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(call)
	if err != nil {
		t.Fatal(err)
	}
	var row struct {
		AnswerDue time.Time `json:"answer_due"`
	}
	if err := json.Unmarshal(encoded, &row); err != nil {
		t.Fatal(err)
	}
	if !row.AnswerDue.IsZero() {
		t.Errorf("a legacy call gained inferred answer_due %s", row.AnswerDue)
	}
}

type crCallTimesJSON struct {
	T             time.Time `json:"t"`
	Method        string    `json:"method"`
	Path          string    `json:"path"`
	SHA           string    `json:"sha"`
	AnswerWritten time.Time `json:"answer_written"`
	ClientLeft    time.Time `json:"client_left"`
}

func crGitHubTimesRig(t *testing.T, delay time.Duration, configure ...func(*crFake)) (*crFake, *crGitHubServer, func(), string) {
	t.Helper()
	dir := t.TempDir()
	calls, err := crCreateJSONL(filepath.Join(dir, crFileCalls))
	if err != nil {
		t.Fatal(err)
	}
	history, err := crCreateJSONL(filepath.Join(dir, crFileHistory))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = calls.close()
		_ = history.close()
	})
	fake := newCrFake(nil, delay, calls, history)
	now := time.Now().UTC()
	fake.register(crNewHead(crKindSettled, 42, crHeadSHA(42), crShape{Runs: 1, Suites: 1, Statuses: 1}, now))
	fake.tokens["ghs_fixture"] = crToken{expires: now.Add(time.Hour), perms: map[string]string{"metadata": "read", "checks": "read", "statuses": "read"}}
	for _, change := range configure {
		change(fake)
	}
	server, err := startCrGitHub(fake, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closeServer := sync.OnceValue(server.close)
	t.Cleanup(func() { _ = closeServer() })
	finish := func() {
		t.Helper()
		if err := closeServer(); err != nil {
			t.Fatal(err)
		}
		if err := calls.close(); err != nil {
			t.Fatal(err)
		}
	}
	return fake, server, finish, dir
}

func crGitHubTimesClient(t *testing.T) *http.Client {
	t.Helper()
	transport := &http.Transport{MaxConnsPerHost: 1}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport}
}

func crGitHubTimesGet(t *testing.T, client *http.Client, fake *crFake, wantReused bool) {
	t.Helper()
	reused := false
	ctx := httptrace.WithClientTrace(testwait.Context(t), &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { reused = info.Reused }})
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, fake.baseURL+"/installation/repositories", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "token ghs_fixture")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_, readErr := io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	if readErr != nil || response.StatusCode != http.StatusOK || reused != wantReused {
		t.Fatalf("response status %d, reused %t, body error %v; want status 200 and reused %t", response.StatusCode, reused, readErr, wantReused)
	}
}

func TestCIRequestedGitHubDiagnosticsCannotHoldHTTPOrMainEvidence(t *testing.T) {
	t.Parallel()
	for _, failed := range []bool{false, true} {
		name := "a blocked writer with a full queue"
		if failed {
			name = "a failed writer"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var fake *crFake
			entered, release := make(chan struct{}, 8), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			t.Cleanup(func() {
				unblock()
				testwait.ReceiveInCleanup(t, "the diagnostic writer to stop", fake.times.done)
			})
			fake, _, finish, dir := crGitHubTimesRig(t, 0, func(fake *crFake) {
				fake.times.rows = make(chan crCallTime, 1)
				fake.times.open = func() (io.WriteCloser, error) {
					var writer io.Writer = crStallOn{w: io.Discard, row: []byte("\"method\""), entered: entered, release: release}
					if failed {
						writer = &crFailingFile{w: io.Discard, fail: func([]byte) bool { return true }}
					}
					return crTimesWriteCloser{Writer: writer}, nil
				}
			})
			client := crGitHubTimesClient(t)
			crGitHubTimesGet(t, client, fake, false)
			if failed {
				testwait.Receive(t, "the diagnostic write to fail", fake.times.done)
			} else {
				testwait.Receive(t, "the diagnostic write to block", entered)
			}
			for range 3 {
				crGitHubTimesGet(t, client, fake, true)
			}
			began := time.Now()
			finish()
			if elapsed := time.Since(began); elapsed >= crCatchUpBound {
				t.Errorf("optional diagnostics held shutdown for %s, beyond its existing bound %s", elapsed, crCatchUpBound)
			}
			calls := crRowsIn[crGitHubRequest](t, filepath.Join(dir, crFileCalls))
			if len(calls) != 4 {
				t.Fatalf("main evidence contains %d whole calls, want four", len(calls))
			}
			for _, call := range calls {
				if call.Status != http.StatusOK || call.Done.IsZero() || call.Done.Before(call.T) {
					t.Errorf("main evidence lost a completed request: %+v", call)
				}
			}
		})
	}
}

type crTimesWriteCloser struct{ io.Writer }

func (crTimesWriteCloser) Close() error { return nil }

func TestCIRequestedGitHubSlowCallReportUsesOnlyObservedTiming(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, time.December, 27, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name    string
		elapsed time.Duration
		written time.Duration
		left    time.Duration
		want    bool
	}{
		{"below five seconds", 5*time.Second - time.Nanosecond, 0, 0, false},
		{"exactly five seconds without diagnostics", 5 * time.Second, 0, 0, true},
		{"over five seconds without diagnostics", 6 * time.Second, 0, 0, true},
		{"response completed just below five seconds", time.Millisecond, 5*time.Second - time.Nanosecond, 0, false},
		{"response completed at five seconds", time.Millisecond, 5 * time.Second, 0, true},
		{"response completed after five seconds", time.Millisecond, 6 * time.Second, 0, true},
		{"client left without a successful response", time.Millisecond, 0, time.Second, true},
		{"client left before the response completed", time.Millisecond, 2 * time.Second, time.Second, true},
		{"client left after the response completed", time.Millisecond, time.Second, 2 * time.Second, false},
		{"client departure equals response completion", time.Millisecond, time.Second, time.Second, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			call := crGitHubRequest{T: at, Done: at.Add(row.elapsed), Method: "GET", Path: "/fixture", SHA: crHeadSHA(42), Status: 200}
			crAppendLine(t, filepath.Join(dir, crFileCalls), string(crMarshal(t, call)))
			observed := crCallTime{T: at, Method: call.Method, Path: call.Path, SHA: call.SHA}
			if row.written != 0 {
				observed.AnswerWritten = at.Add(row.written)
			}
			if row.left != 0 {
				observed.ClientLeft = at.Add(row.left)
			}
			if row.written != 0 || row.left != 0 {
				crAppendLine(t, filepath.Join(dir, crFileCallTimes), string(crMarshal(t, observed)))
			}
			slow := crReadSlowCalls(dir)
			if (len(slow) == 1) != row.want || len(slow) > 1 {
				t.Fatalf("reported %+v, want call included %t", slow, row.want)
			}
			if row.want && (!slow[0].AnswerWritten.Equal(observed.AnswerWritten) || !slow[0].ClientLeft.Equal(observed.ClientLeft) || !slow[0].AnswerDue.IsZero()) {
				t.Errorf("report inferred or lost timing: %+v, observed %+v", slow[0], observed)
			}
		})
	}
}

func TestCIRequestedGitHubSlowCallReportIgnoresDamagedOrUnrelatedDiagnostics(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, time.December, 27, 0, 0, 0, 0, time.UTC)
	for _, suffix := range []string{"missing", "corrupt", "torn", "wrong time", "wrong method", "wrong path", "wrong sha"} {
		t.Run(suffix, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			call := crGitHubRequest{T: at, Done: at.Add(time.Second), Method: "GET", Path: "/fixture", SHA: crHeadSHA(42), Status: 200}
			long := call
			long.T, long.Done = at.Add(time.Minute), at.Add(time.Minute+5*time.Second)
			for _, call := range []crGitHubRequest{call, long} {
				crAppendLine(t, filepath.Join(dir, crFileCalls), string(crMarshal(t, call)))
			}
			observed := crCallTime{T: at, Method: call.Method, Path: call.Path, SHA: call.SHA, ClientLeft: at.Add(time.Second)}
			path := filepath.Join(dir, crFileCallTimes)
			switch suffix {
			case "missing":
			case "corrupt":
				if err := os.WriteFile(path, []byte("{not-json}\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "torn":
				line, err := json.Marshal(observed)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, line, 0o600); err != nil {
					t.Fatal(err)
				}
			default:
				switch suffix {
				case "wrong time":
					observed.T = observed.T.Add(time.Nanosecond)
				case "wrong method":
					observed.Method = "POST"
				case "wrong path":
					observed.Path = "/other"
				case "wrong sha":
					observed.SHA = crHeadSHA(43)
				}
				crAppendLine(t, path, string(crMarshal(t, observed)))
			}
			slow := crReadSlowCalls(dir)
			if len(slow) != 1 || !slow[0].T.Equal(long.T) || !slow[0].ClientLeft.IsZero() || !slow[0].AnswerWritten.IsZero() {
				t.Errorf("damaged or unrelated diagnostics changed the report: %+v", slow)
			}
		})
	}
}

func TestCIRequestedGitHubAnswerWrittenFollowsSuccessfulWriteAndFlush(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		write bool
		fail  bool
	}{
		{"a blocked write", true, false},
		{"a blocked flush", false, false},
		{"a failed write", true, true},
		{"a failed flush", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake, server, finish, dir := crGitHubTimesRig(t, 0)
			entered, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			t.Cleanup(unblock)
			server.server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fake.ServeHTTP(crHeldCallResponse{ResponseWriter: w, write: row.write, fail: row.fail, entered: entered, release: release}, r)
			})
			result := make(chan error, 1)
			client := crGitHubTimesClient(t)
			request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, fake.baseURL+"/installation/repositories", nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "token ghs_fixture")
			go func() {
				response, err := client.Do(request)
				if err == nil {
					_, err = io.Copy(io.Discard, response.Body)
					_ = response.Body.Close()
				}
				result <- err
			}()
			testwait.Receive(t, "the response write or flush to reach its gate", entered)
			if state := fake.requests.reached(time.Now()); !state.writing && state.Lines != 1 {
				t.Error("a blocked response has neither a pending nor a whole main call row")
			}
			released := time.Now()
			unblock()
			if err := testwait.Receive(t, "the response attempt to return", result); err != nil && !row.fail {
				t.Fatal(err)
			}
			finish()
			times := crRowsIn[crCallTimesJSON](t, filepath.Join(dir, crFileCallTimes))
			if len(times) != 1 {
				t.Fatalf("recorded %d timing rows, want one", len(times))
			}
			observed := times[0]
			if row.fail {
				if !observed.AnswerWritten.IsZero() {
					t.Errorf("a failed response attempt recorded success at %s", observed.AnswerWritten)
				}
			} else if observed.AnswerWritten.IsZero() || observed.AnswerWritten.Before(released) {
				t.Errorf("response completed at %s before the write or flush gate opened at %s", observed.AnswerWritten, released)
			}
		})
	}
}

type crHeldCallResponse struct {
	http.ResponseWriter
	write   bool
	fail    bool
	entered chan struct{}
	release <-chan struct{}
}

func (w crHeldCallResponse) Write(body []byte) (int, error) {
	if w.write {
		close(w.entered)
		<-w.release
		if w.fail {
			return 0, io.ErrClosedPipe
		}
	}
	return w.ResponseWriter.Write(body)
}

func (w crHeldCallResponse) FlushError() error {
	if !w.write {
		close(w.entered)
		<-w.release
		if w.fail {
			return io.ErrClosedPipe
		}
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

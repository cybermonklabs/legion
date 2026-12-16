package proxyreplay

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func capture(t *testing.T, handler http.Handler) (*Recorder, string, *http.Client) {
	t.Helper()
	upstream := httptest.NewTLSServer(handler)
	t.Cleanup(upstream.Close)
	upstreamClient := upstream.Client()
	transport := upstreamClient.Transport.(*http.Transport)
	transport.DisableCompression = true
	t.Cleanup(transport.CloseIdleConnections)
	recorder, err := NewRecorder(upstream.URL, t.TempDir(), upstreamClient)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(recorder.Close)
	proxy := httptest.NewServer(recorder)
	t.Cleanup(proxy.Close)
	return recorder, proxy.URL, httpClient(t)
}

func readCapture(t *testing.T, recorder *Recorder) (Record, string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(recorder.out, "record.json"))
	if err != nil {
		t.Fatal(err)
	}
	record, err := ReadRecord(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return record, string(data)
}

func noRecord(t *testing.T, recorder *Recorder) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(recorder.out, "record.json")); !os.IsNotExist(err) {
		t.Fatalf("failed capture published a record: %v", err)
	}
}

func TestRecorderCapturesExactUniqueResponsesAndMaterializesDiscoveryBodies(t *testing.T) {
	t.Parallel()
	info := []byte(`{"Version":"v1.2.3","Time":"2026-01-02T03:04:05Z","Origin":{"VCS":"git","Hash":"exact-origin"}}` + "\n")
	answers := map[string]clientAnswer{
		"/module/@v/v1.2.3.info":             {200, "application/json", int64(len(info)), info},
		"/module/@v/v1.2.3.mod":              {200, "text/plain", 14, []byte("module example")},
		"/module/@v/v1.2.3.zip":              {200, "application/zip", 4, []byte{'P', 'K', 0, 0xff}},
		"/module/@v/list":                    {200, "text/plain", 7, []byte("v1.2.3\n")},
		"/module/@latest":                    {200, "application/json", int64(len(info)), info},
		"/absent/@v/v1.2.3.mod":              {404, "text/plain", 7, []byte("missing")},
		"/gone":                              {410, "", 5, []byte("gone\r")},
		"/sumdb/sum.golang.org/supported":    {200, "", 0, []byte{}},
		"/sumdb/sum.golang.org/tile/8/0/001": {200, "application/octet-stream", 3, []byte{0, 1, 2}},
	}
	recorder, url, client := capture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer, ok := answers[r.URL.RequestURI()]
		if !ok {
			t.Errorf("unexpected upstream request %s", r.URL.RequestURI())
			writeEmpty(w, 500)
			return
		}
		writeHeaders(w, answer.Status, answer.ContentType, int64(len(answer.Body)))
		_, _ = w.Write(answer.Body)
	}))
	paths := []string{"/module/@v/v1.2.3.zip", "/module/@v/v1.2.3.info", "/module/@v/list", "/module/@latest", "/absent/@v/v1.2.3.mod", "/gone", "/module/@v/v1.2.3.mod", "/sumdb/sum.golang.org/supported", "/sumdb/sum.golang.org/tile/8/0/001", "/module/@v/v1.2.3.info"}
	var expectedLog strings.Builder
	for _, path := range paths {
		got := request(t, client, "GET", url+path)
		want := answers[path]
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s = %#v, want %#v", path, got, want)
		}
		fmt.Fprintf(&expectedLog, "%d %s\n", want.Status, path)
	}
	if err := recorder.Finish(nil); err != nil {
		t.Fatal(err)
	}
	record, first := readCapture(t, recorder)
	if len(record.Responses) != len(answers) {
		t.Fatalf("%d rows for %d paths", len(record.Responses), len(answers))
	}
	for _, response := range record.Responses {
		want := answers[response.Path]
		body, err := os.ReadFile(filepath.Join(recorder.out, "bodies", response.SHA256))
		if err != nil || !bytes.Equal(body, want.Body) || response.Status != want.Status || response.ContentType != want.ContentType {
			t.Fatalf("%s captured %#v, %q, %v", response.Path, response, body, err)
		}
		if versionFixed(response) {
			if response.File != "" {
				t.Errorf("fixed module file has committed body %q", response.File)
			}
		} else {
			if response.File != "responses/"+response.SHA256 {
				t.Fatalf("%s missing committed body name: %#v", response.Path, response)
			}
			committed, err := os.ReadFile(filepath.Join(recorder.out, filepath.FromSlash(response.File)))
			if err != nil || !bytes.Equal(committed, want.Body) {
				t.Fatalf("%s committed bytes %q, %v", response.Path, committed, err)
			}
		}
	}
	entries, err := os.ReadDir(filepath.Join(recorder.out, "bodies"))
	if err != nil || len(entries) != len(answers)-1 {
		t.Fatalf("equal bodies were not shared, or temporary files remain: %d entries, %v", len(entries), err)
	}
	log, err := os.ReadFile(filepath.Join(recorder.out, "requests.log"))
	if err != nil || string(log) != expectedLog.String() {
		t.Fatalf("log %q, want %q, err %v", log, expectedLog.String(), err)
	}
	if err := recorder.Finish(nil); err != nil {
		t.Fatal(err)
	}
	_, second := readCapture(t, recorder)
	if first != second {
		t.Fatal("rewriting a capture changed the sorted record")
	}
}

func TestRecorderFollowsRedirectsAndPreservesRequestedPathAndQuery(t *testing.T) {
	t.Parallel()
	body := []byte("final bytes\r\n")
	recorder, url, client := capture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			w.Header().Set("Location", "/final?raw=%2F")
			w.WriteHeader(302)
			return
		}
		if r.URL.RequestURI() != "/final?raw=%2F" {
			t.Errorf("redirect destination %s", r.URL.RequestURI())
		}
		writeHeaders(w, 410, "text/plain", int64(len(body)))
		_, _ = w.Write(body)
	}))
	got := request(t, client, "GET", url+"/redirect?original=1")
	if got.Status != 410 || !bytes.Equal(got.Body, body) {
		t.Fatalf("final answer %#v", got)
	}
	if err := recorder.Finish(nil); err != nil {
		t.Fatal(err)
	}
	record, _ := readCapture(t, recorder)
	if len(record.Responses) != 1 || record.Responses[0].Path != "/redirect?original=1" || record.Responses[0].Status != 410 {
		t.Fatal(record)
	}
}

func TestRecorderRejectsTransportFailure(t *testing.T) {
	t.Parallel()
	recorder, url, client := capture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connection, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = connection.Close()
	}))
	if got := request(t, client, "GET", url+"/broken"); got.Status != 502 || len(got.Body) != 0 {
		t.Fatal(got)
	}
	if err := recorder.Finish(nil); err == nil || !strings.Contains(err.Error(), "GET /broken") || !strings.Contains(err.Error(), "transport") {
		t.Fatalf("capture error %v", err)
	}
	noRecord(t, recorder)
}

func TestRecorderRejectsNonGETWithoutContactingUpstream(t *testing.T) {
	t.Parallel()
	var contacted atomic.Int32
	recorder, url, client := capture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contacted.Add(1)
		writeEmpty(w, 200)
	}))
	for _, method := range []string{"POST", "HEAD"} {
		if got := request(t, client, method, url+"/not-get"); got.Status != 405 {
			t.Fatal(got)
		}
	}
	if err := recorder.Finish(nil); err == nil || !strings.Contains(err.Error(), "only GET") {
		t.Fatalf("capture error %v", err)
	}
	if contacted.Load() != 0 {
		t.Fatal("non-GET reached the upstream")
	}
	noRecord(t, recorder)
}

func TestRecorderRejectsChangedAnswersForTheSamePath(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"body", "status", "type"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			recorder, url, client := capture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				status, contentType, body := 200, "text/plain", "first"
				if calls.Add(1) > 1 {
					switch change {
					case "body":
						body = "other"
					case "status":
						status = 404
					case "type":
						contentType = "application/octet-stream"
					}
				}
				writeHeaders(w, status, contentType, int64(len(body)))
				_, _ = io.WriteString(w, body)
			}))
			request(t, client, "GET", url+"/repeated")
			request(t, client, "GET", url+"/repeated")
			if err := recorder.Finish(nil); err == nil || !strings.Contains(err.Error(), "/repeated") {
				t.Fatalf("capture error %v", err)
			}
			noRecord(t, recorder)
		})
	}
}

func TestRecorderRejectsCommandFailure(t *testing.T) {
	t.Parallel()
	recorder, _, _ := capture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeHeaders(w, 200, "text/plain", 2)
		_, _ = io.WriteString(w, "ok")
	}))
	var stdout, stderr bytes.Buffer
	commandErr := serveCommand(testContext(t), recorder, invocation{env: clientEnv, command: clientCommand(t, clientSpec{Exit: 29, Requests: []clientRequest{{"GET", "/recorded"}}}), stdout: &stdout, stderr: &stderr})
	if commandStatus(commandErr) != 29 {
		t.Fatalf("command error %v, stderr %s", commandErr, stderr.String())
	}
	if err := recorder.Finish(commandErr); err == nil || !strings.Contains(err.Error(), "exit status 29") {
		t.Fatalf("capture error %v", err)
	}
	noRecord(t, recorder)
}

func TestRecorderRejectsACommandThatMakesNoRequests(t *testing.T) {
	t.Parallel()
	out := t.TempDir()
	args := []string{"--upstream", "https://upstream.example", "--out", out, "--env", clientEnv, "--"}
	args = append(args, clientCommand(t, clientSpec{})...)
	var stdout, stderr bytes.Buffer
	if status := ExecuteRecord(testContext(t), args, nil, &stdout, &stderr); status != 1 || !strings.Contains(stderr.String(), "no request was made") {
		t.Fatalf("status %d, stderr %s", status, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(out, "record.json")); !os.IsNotExist(err) {
		t.Fatalf("empty capture wrote a record: %v", err)
	}
}

func TestRecorderRoundTripsTheSameRequestsWithNoReplayViolation(t *testing.T) {
	t.Parallel()
	recorder, _, _ := capture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status := 200
		if strings.HasPrefix(r.URL.Path, "/missing") {
			status = 404
		}
		body := []byte("exact " + r.URL.RequestURI() + "\r\n")
		writeHeaders(w, status, "application/octet-stream", int64(len(body)))
		_, _ = w.Write(body)
	}))
	spec := clientSpec{Suffix: ",off", Requests: []clientRequest{{"GET", "/module/@v/list"}, {"GET", "/module/@v/v1.2.3.info"}, {"GET", "/missing?x=%2F"}, {"GET", "/sumdb/sum.golang.org/supported"}}}
	var captured, captureErrors bytes.Buffer
	commandErr := serveCommand(testContext(t), recorder, invocation{env: clientEnv, suffix: spec.Suffix, command: clientCommand(t, spec), stdout: &captured, stderr: &captureErrors})
	if err := recorder.Finish(commandErr); err != nil {
		t.Fatalf("capture %v, stderr %s", err, captureErrors.String())
	}
	status, replayed, stderr := runReplay(t, filepath.Join(recorder.out, "record.json"), filepath.Join(recorder.out, "bodies"), spec)
	if status != 0 || stderr != "" || replayed != captured.String() {
		t.Fatalf("status %d, stderr %s, replay %q, capture %q", status, stderr, replayed, captured.String())
	}
}

func TestRecorderLogUsesArrivalRatherThanCompletionOrder(t *testing.T) {
	t.Parallel()
	firstStarted, releaseFirst := make(chan struct{}), make(chan struct{})
	ctx := testContext(t)
	recorder, url, client := capture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/first" {
			close(firstStarted)
			select {
			case <-releaseFirst:
			case <-r.Context().Done():
				return
			}
		}
		writeEmpty(w, 200)
	}))
	firstDone := make(chan error, 1)
	go func() {
		req, err := http.NewRequestWithContext(ctx, "GET", url+"/first", nil)
		if err != nil {
			firstDone <- err
			return
		}
		response, err := client.Do(req)
		if err == nil {
			_, err = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
		firstDone <- err
	}()
	select {
	case <-firstStarted:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	request(t, client, "GET", url+"/second")
	close(releaseFirst)
	select {
	case err := <-firstDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := recorder.Finish(nil); err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(filepath.Join(recorder.out, "requests.log"))
	if err != nil || string(log) != "200 /first\n200 /second\n" {
		t.Fatalf("log %q, err %v", log, err)
	}
}

func TestRecorderRejectsPartialUpstreamBody(t *testing.T) {
	t.Parallel()
	recorder, _, _ := capture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeHeaders(w, 200, "text/plain", 10)
		_, _ = io.WriteString(w, "short")
	}))
	downstream := httptest.NewRecorder()
	recorder.ServeHTTP(downstream, httptest.NewRequest("GET", "/truncated", nil))
	if downstream.Code != 502 || downstream.Body.Len() != 0 {
		t.Fatalf("partial response escaped the recorder: %d %q", downstream.Code, downstream.Body.Bytes())
	}
	if err := recorder.Finish(nil); err == nil || !strings.Contains(err.Error(), "GET /truncated") || !strings.Contains(err.Error(), "upstream body") {
		t.Fatalf("capture error %v", err)
	}
	noRecord(t, recorder)
	entries, err := os.ReadDir(filepath.Join(recorder.out, "bodies"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("partial body remained in the capture: %v, %v", entries, err)
	}
}

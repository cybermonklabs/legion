package githubtest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// Exchange is one request a stand-in answered, or one call to a Go fake of GitHub. Where
// IDENTIFIER_TREE_DUMP_DIR names a directory, Serve records each request of every stand-in a test
// starts, numbered by the stand-in's place among the test's (Server), with its bytes as they came
// and went, and RecordCall each call a Go fake records; the test's exchanges go to
// <dir>/<test name>.requests.json when it ends, for the tree comparison of B's run with H's.
type Exchange struct {
	Server       int             `json:"server"`
	Method       string          `json:"method,omitempty"`
	EscapedPath  string          `json:"escaped_path,omitempty"`
	RawQuery     string          `json:"raw_query"`
	Headers      http.Header     `json:"headers,omitempty"`
	Body         []byte          `json:"body,omitempty"`
	Status       int             `json:"status,omitempty"`
	ResponseBody []byte          `json:"response_body,omitempty"`
	Call         string          `json:"call,omitempty"`
	Arguments    json.RawMessage `json:"arguments,omitempty"`
	Answer       json.RawMessage `json:"answer,omitempty"`
	Error        string          `json:"error,omitempty"`
}

type exchangeRecorder struct {
	mu        sync.Mutex
	servers   int
	exchanges []Exchange
}

var exchangeRecorders sync.Map

// testRecorder joins every stand-in of one test into the file the tree comparison reads.
func testRecorder(t testing.TB) *exchangeRecorder {
	dir := os.Getenv("IDENTIFIER_TREE_DUMP_DIR")
	if dir == "" {
		return nil
	}
	created := &exchangeRecorder{exchanges: []Exchange{}}
	held, loaded := exchangeRecorders.LoadOrStore(t, created)
	recorder := held.(*exchangeRecorder)
	if loaded {
		return recorder
	}
	path := filepath.Join(dir, filepath.FromSlash(t.Name())+".requests.json")
	t.Cleanup(func() {
		exchangeRecorders.Delete(t)
		recorder.mu.Lock()
		raw, err := json.Marshal(recorder.exchanges)
		recorder.mu.Unlock()
		if err == nil {
			err = os.MkdirAll(filepath.Dir(path), 0700)
		}
		if err == nil {
			err = os.WriteFile(path, append(raw, '\n'), 0600)
		}
		if err != nil {
			t.Errorf("write GitHub request dump %s: %v", path, err)
		}
	})
	return recorder
}

func (r *exchangeRecorder) server() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.servers++
	return r.servers
}

func (r *exchangeRecorder) add(exchange Exchange) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.exchanges = append(r.exchanges, exchange)
	r.mu.Unlock()
}

// RecordCall records one call of a Go fake that stands for GitHub, with its arguments and answer.
func RecordCall(t testing.TB, call string, arguments, answer any, err error) {
	t.Helper()
	recorder := testRecorder(t)
	if recorder == nil {
		return
	}
	args, marshalErr := json.Marshal(arguments)
	if marshalErr != nil {
		t.Errorf("record GitHub call %s arguments: %v", call, marshalErr)
		return
	}
	out, marshalErr := json.Marshal(answer)
	if marshalErr != nil {
		t.Errorf("record GitHub call %s answer: %v", call, marshalErr)
		return
	}
	exchange := Exchange{Call: call, Arguments: args, Answer: out}
	if err != nil {
		exchange.Error = err.Error()
	}
	recorder.add(exchange)
}

func recordedHandler(t testing.TB, handler http.HandlerFunc) http.HandlerFunc {
	recorder := testRecorder(t)
	if recorder == nil {
		return handler
	}
	server := recorder.server()
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read GitHub stand-in request: %v", err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_ = r.Body.Close()
		r.Body = io.NopCloser(bytes.NewReader(body))
		recording := &recordingResponse{ResponseWriter: w}
		defer func() {
			recorder.add(Exchange{
				Server: server, Method: r.Method, EscapedPath: r.URL.EscapedPath(), RawQuery: r.URL.RawQuery,
				Headers: r.Header.Clone(), Body: bytes.Clone(body), Status: recording.status, ResponseBody: bytes.Clone(recording.body.Bytes()),
			})
		}()
		handler(recording, r)
		if recording.status == 0 {
			recording.status = http.StatusOK
		}
	}
}

type recordingResponse struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (w *recordingResponse) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *recordingResponse) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(body)
	_, _ = w.body.Write(body[:n])
	return n, err
}

func (w *recordingResponse) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *recordingResponse) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("GitHub stand-in connection cannot be hijacked")
	}
	return hijacker.Hijack()
}

func (w *recordingResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }

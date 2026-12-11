package proxyreplay

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// Clone this concrete transport before tests or callers can wrap DefaultTransport.
// Each recorder owns its connection pool and disables automatic decompression so
// its recorded bytes are the final upstream response's bytes.
var baseTransport = http.DefaultTransport.(*http.Transport).Clone()

type requestLog struct {
	path   string
	status int
}

// Recorder forwards GETs, spools their complete bodies to disk, and remembers one
// answer per exact path and query. It fails rather than choosing between answers
// that differ in status, type or bytes. Finish must run after all handlers stop.
type Recorder struct {
	upstream  string
	out       string
	client    *http.Client
	transport *http.Transport
	mu        sync.Mutex
	responses map[string]Response
	requests  []requestLog
	failures  []error
}

// NewRecorder creates a capture tree. A nil client selects a private transport;
// a supplied client is caller-owned (for example, an httptest TLS client).
func NewRecorder(upstream, out string, client *http.Client) (*Recorder, error) {
	if err := validateUpstream(upstream); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(out, "bodies"), 0o755); err != nil {
		return nil, fmt.Errorf("capture directory %s: %w", out, err)
	}
	recorder := &Recorder{upstream: upstream, out: out, client: client, responses: make(map[string]Response)}
	if client == nil {
		recorder.transport = baseTransport.Clone()
		recorder.transport.DisableCompression = true
		recorder.client = &http.Client{Transport: recorder.transport}
	}
	return recorder, nil
}

// Close releases the recorder's own idle upstream connections.
func (recorder *Recorder) Close() {
	if recorder.transport != nil {
		recorder.transport.CloseIdleConnections()
	}
}

func (recorder *Recorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.RequestURI()
	recorder.mu.Lock()
	index := len(recorder.requests)
	recorder.requests = append(recorder.requests, requestLog{path: path})
	recorder.mu.Unlock()
	fail := func(status int, err error) {
		recorder.mu.Lock()
		recorder.requests[index].status = status
		recorder.failures = append(recorder.failures, fmt.Errorf("%s %s: %w", r.Method, path, err))
		recorder.mu.Unlock()
		writeEmpty(w, status)
	}
	if r.Method != http.MethodGet {
		fail(http.StatusMethodNotAllowed, fmt.Errorf("only GET can be recorded"))
		return
	}
	if err := validatePath(path); err != nil {
		fail(http.StatusBadRequest, err)
		return
	}
	request, err := http.NewRequestWithContext(r.Context(), http.MethodGet, strings.TrimRight(recorder.upstream, "/")+path, nil)
	if err != nil {
		fail(http.StatusBadGateway, err)
		return
	}
	answer, err := recorder.client.Do(request)
	if err != nil {
		fail(http.StatusBadGateway, fmt.Errorf("upstream transport: %w", err))
		return
	}
	body, err := os.CreateTemp(filepath.Join(recorder.out, "bodies"), ".body-")
	if err != nil {
		_ = answer.Body.Close()
		fail(http.StatusBadGateway, err)
		return
	}
	defer body.Close()
	defer os.Remove(body.Name())
	hash := sha256.New()
	size, readErr := io.Copy(io.MultiWriter(body, hash), answer.Body)
	closeErr := answer.Body.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		fail(http.StatusBadGateway, fmt.Errorf("upstream body: %w", err))
		return
	}
	response := Response{Path: path, Status: answer.StatusCode, ContentType: answer.Header.Get("Content-Type"), SHA256: fmt.Sprintf("%x", hash.Sum(nil))}
	if !versionFixed(response) {
		response.File = "responses/" + response.SHA256
	}
	if err := body.Chmod(0o644); err != nil {
		fail(http.StatusBadGateway, err)
		return
	}
	if err := os.Rename(body.Name(), filepath.Join(recorder.out, "bodies", response.SHA256)); err != nil {
		fail(http.StatusBadGateway, err)
		return
	}
	recorder.mu.Lock()
	recorder.requests[index].status = response.Status
	if previous, ok := recorder.responses[path]; ok && previous != response {
		recorder.failures = append(recorder.failures, fmt.Errorf("GET %s: upstream answered differently on a repeated path", path))
	} else {
		recorder.responses[path] = response
	}
	recorder.mu.Unlock()
	writeHeaders(w, response.Status, response.ContentType, size)
	_, _ = io.Copy(w, io.NewSectionReader(body, 0, size))
}

// Finish always writes requests.log, in arrival rather than completion order.
// It publishes record.json last, only if the command and every request succeeded
// as a capture. Negative HTTP answers are successful captures of those statuses.
// Discovery and negative answers also get a copy under responses/<sha256>.
func (recorder *Recorder) Finish(commandErr error) error {
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	var log strings.Builder
	for _, request := range recorder.requests {
		fmt.Fprintf(&log, "%d %s\n", request.status, request.path)
	}
	if err := os.WriteFile(filepath.Join(recorder.out, "requests.log"), []byte(log.String()), 0o644); err != nil {
		return fmt.Errorf("requests.log: %w", err)
	}
	failures := slices.Clone(recorder.failures)
	if commandErr != nil {
		failures = append(failures, fmt.Errorf("command failed: %w", commandErr))
	}
	if len(recorder.requests) == 0 {
		failures = append(failures, fmt.Errorf("no request was made"))
	}
	if len(failures) != 0 {
		return errors.Join(failures...)
	}
	record := Record{Upstream: recorder.upstream, Responses: make([]Response, 0, len(recorder.responses))}
	copied := make(map[string]bool)
	for _, response := range recorder.responses {
		record.Responses = append(record.Responses, response)
		if response.File == "" || copied[response.File] {
			continue
		}
		if len(copied) == 0 {
			if err := os.MkdirAll(filepath.Join(recorder.out, "responses"), 0o755); err != nil {
				return err
			}
		}
		if err := copyBody(filepath.Join(recorder.out, "bodies", response.SHA256), filepath.Join(recorder.out, filepath.FromSlash(response.File))); err != nil {
			return err
		}
		copied[response.File] = true
	}
	file, err := os.CreateTemp(recorder.out, ".record-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	writeErr := WriteRecord(file, record)
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return err
	}
	if err := os.Chmod(file.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(recorder.out, "record.json"))
}

func copyBody(source, destination string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	return errors.Join(copyErr, out.Close())
}

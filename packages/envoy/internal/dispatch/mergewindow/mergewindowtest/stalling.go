package mergewindowtest

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// StallingOrigin serves an Origin's repositories over plain http with git http-backend, as GitHub
// serves a fetch, at URL, the root a conflict worker takes as its origin (URL()+"/o/r.git" is o/r).
// It holds each upload-pack request that wants an object Stall named, and the first that wants an
// object StallOnce or HoldOnce named: it reads the request and answers nothing, not a byte, until
// Release, an individual release, or the client hangs up. Every other request it serves. It counts
// every request it takes (Taken): a fetch's capability request and each of its upload-pack requests,
// the git transport requests GitHub counts.
type StallingOrigin struct {
	URL string

	mu       sync.Mutex
	stalled  map[string]bool
	once     map[string]fetchHold
	free     chan struct{}
	freeOnce sync.Once
	held     atomic.Int64
	taken    atomic.Int64
}

type fetchHold struct {
	held    chan struct{}
	release <-chan struct{}
}

// ServeStalling serves o over http (StallingOrigin) until t ends. Its cleanup lets every held
// request go (Release) before it closes the server, which waits for each request it still serves,
// so a test registers after this call the cleanups that stop the clients of the origin, such as a
// conflict worker's server, and those run first.
func (o *Origin) ServeStalling(t testing.TB) *StallingOrigin {
	t.Helper()
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatalf("git --exec-path: %v", err)
	}
	backend := &cgi.Handler{
		Path: filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend"),
		Env: []string{"GIT_PROJECT_ROOT=" + filepath.Join(o.root, "server"), "GIT_HTTP_EXPORT_ALL=1",
			"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "HOME=" + o.home},
	}
	s := &StallingOrigin{stalled: map[string]bool{}, once: map[string]fetchHold{}, free: make(chan struct{})}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.taken.Add(1)
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git-upload-pack") {
			body, err := requestBody(r)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if hold, ok := s.stalls(body); ok {
				s.held.Add(1)
				if hold.held != nil {
					close(hold.held)
				}
				select {
				case <-s.free:
				case <-hold.release:
				case <-r.Context().Done():
				}
				return
			}
			r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
			r.Header.Del("Content-Encoding")
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(s.Release)
	s.URL = server.URL
	return s
}

func requestBody(r *http.Request) ([]byte, error) {
	body := io.Reader(r.Body)
	if r.Header.Get("Content-Encoding") == "gzip" {
		unzipped, err := gzip.NewReader(r.Body)
		if err != nil {
			return nil, err
		}
		body = unzipped
	}
	return io.ReadAll(body)
}

func (s *StallingOrigin) stalls(body []byte) (fetchHold, bool) {
	select {
	case <-s.free:
		return fetchHold{}, false
	default:
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	wants := func(object string) bool { return bytes.Contains(body, []byte("want "+object)) }
	for object := range s.stalled {
		if wants(object) {
			return fetchHold{}, true
		}
	}
	for object, holding := range s.once {
		if wants(object) {
			delete(s.once, object)
			return holding, true
		}
	}
	return fetchHold{}, false
}

// Stall makes the origin hold each later upload-pack request that wants one of objects.
func (s *StallingOrigin) Stall(objects ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, object := range objects {
		s.stalled[object] = true
	}
}

// StallOnce makes the origin hold the next upload-pack request that wants each of objects, and
// serve every request after it.
func (s *StallingOrigin) StallOnce(objects ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, object := range objects {
		s.once[object] = fetchHold{}
	}
}

// HoldOnce makes the origin hold the next upload-pack request that wants object, as StallOnce does,
// and closes its returned channel when it holds that request. Closing release aborts only that request.
func (s *StallingOrigin) HoldOnce(object string, release <-chan struct{}) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	holding := make(chan struct{})
	s.once[object] = fetchHold{held: holding, release: release}
	return holding
}

// Held counts the requests the origin has held.
func (s *StallingOrigin) Held() int64 { return s.held.Load() }

// Taken counts every request the origin has taken, held or served.
func (s *StallingOrigin) Taken() int64 { return s.taken.Load() }

// Release lets every held request go, answering nothing, and serves every request after it.
func (s *StallingOrigin) Release() { s.freeOnce.Do(func() { close(s.free) }) }

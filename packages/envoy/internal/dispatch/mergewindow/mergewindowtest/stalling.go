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

type StallingOrigin struct {
	URL string

	mu       sync.Mutex
	stalled  map[string]bool
	once     map[string]bool
	free     chan struct{}
	freeOnce sync.Once
	held     atomic.Int64
}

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
	s := &StallingOrigin{stalled: map[string]bool{}, once: map[string]bool{}, free: make(chan struct{})}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git-upload-pack") {
			body, err := requestBody(r)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if s.stalls(body) {
				s.held.Add(1)
				select {
				case <-s.free:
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

func (s *StallingOrigin) stalls(body []byte) bool {
	select {
	case <-s.free:
		return false
	default:
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	wants := func(object string) bool { return bytes.Contains(body, []byte("want "+object)) }
	for object := range s.stalled {
		if wants(object) {
			return true
		}
	}
	for object := range s.once {
		if wants(object) {
			delete(s.once, object)
			return true
		}
	}
	return false
}

func (s *StallingOrigin) Stall(objects ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, object := range objects {
		s.stalled[object] = true
	}
}

func (s *StallingOrigin) StallOnce(objects ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, object := range objects {
		s.once[object] = true
	}
}

func (s *StallingOrigin) Held() int64 { return s.held.Load() }

func (s *StallingOrigin) Release() { s.freeOnce.Do(func() { close(s.free) }) }
